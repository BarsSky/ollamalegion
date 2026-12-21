// Package balancer — R73 (2026-09-24): единая очередь.
//
// ДО R73 в балансере жили ДВЕ независимые очереди:
//
//  1. admission-очередь (`admission_queue.go`, R67b/R70) — ждёт свободный слот
//     на конкретном бэкенде; работает на llama.cpp-пути и несёт per-session
//     справедливость, `X-Queue-Position`/`X-Queue-Wait-Ms`, keepalive для
//     streaming-клиентов, статистику в `/api/v1/queue/stats` (блок admission);
//  2. legacy `QueueManager` (`queue_manager.go`) — пул worker'ов с каналом и
//     собственной историей; работал на Ollama-пути (`Proxy.ServeHTTP`): если ни
//     на одном бэкенде нет свободного слота, запрос клался в канал, а worker
//     пытался позже его обслужить (`dispatchRequest`).
//
// Из-за этого пороги и поведение расходились: у двух очередей разные лимиты
// (`queueMaxSize`/`queueTimeout` против `LB_ADMISSION_WAIT_SEC`), разная
// справедливость (у legacy её нет вообще) и разная наблюдаемость.
//
// R73 сводит Ollama-путь в admission-очередь: `waitForInferenceBackend` ждёт
// слот на ЛЮБОМ подходящем бэкенде в той же очереди (ключ `any`), с тем же
// пределом ожидания и той же статистикой. Legacy-очередь остаётся только как
// хранилище статистики/истории (`/api/v1/queue/*`), её worker'ы больше не
// участвуют в обслуживании: счётчики и история пополняются из
// `QueueManager.RecordUnified`.
package balancer

import (
	"context"
	"errors"
	"time"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// admissionAnyBackend — ключ ожидания «слот на любом подходящем бэкенде».
// Отдельный ключ очереди: его ожидающие не конкурируют с ожидающими конкретного
// бэкенда (llama.cpp-путь), но используют те же приоритеты по сессиям.
const admissionAnyBackend = "any"

// errAdmissionOverloaded — legacy-backpressure: ожидающих больше, чем
// queueMaxSize × backpressure.highWatermark. Отвечаем быстрым 503 (как раньше
// делал queueRequest), чтобы не копить бесконечную очередь.
var errAdmissionOverloaded = errors.New("admission queue overloaded")

// tryAcquireAnyBackendSlot — попытка захватить слот на любом подходящем
// бэкенде (тот же выбор, что в Proxy.ServeHTTP: affinity/Load/Config).
// Возвращает ID бэкенда, на котором слот захвачен, либо "".
func (p *Proxy) tryAcquireAnyBackendSlot(model string, bt types.BackendType) string {
	id, _ := p.tryAcquireAnyBackendSlotDetailed(model, bt)
	return id
}

// tryAcquireAnyBackendSlotDetailed — то же, но сообщает ПОЧЕМУ не получилось
// (второе значение = «кандидатов не нашлось вовсе», а не «слоты заняты»).
//
// ЗАЧЕМ РАЗЛИЧАТЬ: лимит ожидания урезается только тогда, когда причина
// отсутствия слота — активный image-лок (Phase 6 follow-up, см.
// imageLockWaitCap). Если селектор НАШЁЛ бэкенд, а слот на нём занят, причина —
// обычная перегрузка, и трогать лимит нельзя. Различить это можно ровно в
// момент выбора: пустой результат первой же селекции означает «кандидатов нет»,
// а исчерпание retry-цикла — «кандидаты были, но все заняты».
func (p *Proxy) tryAcquireAnyBackendSlotDetailed(model string, bt types.BackendType) (backendID string, noCandidate bool) {
	if p == nil {
		return "", true
	}
	attempted := make(map[string]bool, 4)
	if id := p.selectBackend(model, bt, false); id != "" {
		if p.tryAcquireSlotForModel(id, model) {
			return id, false
		}
		attempted[id] = true
	} else {
		// Ни одного кандидата: либо их нет, либо все заблокированы image-локом.
		noCandidate = true
	}
	const maxRetries = 10
	for retry := 0; retry < maxRetries; retry++ {
		id := p.selectBackendExcluding(model, attempted, bt)
		if id == "" {
			return "", noCandidate
		}
		if p.tryAcquireSlotForModel(id, model) {
			return id, false
		}
		attempted[id] = true
	}
	return "", noCandidate
}

// imageLockWaitReason — машинный код причины «ожидание урезано image-локом».
// Идёт в заголовок X-Queue-Wait-Reason и в тело 503 (см. writeAdmissionUnavailable).
const imageLockWaitReason = "image_gpu_lock"

// waitForInferenceBackend — R73: дождаться слота на любом подходящем бэкенде.
//
// Возвращает ID бэкенда с захваченным слотом и функцию release (обязательна к
// вызову) либо ошибку:
//
//	nil                    — слот получен (waited > 0, если пришлось ждать);
//	errAdmissionDisabled   — ожидание выключено (LB_ADMISSION_WAIT_SEC=0): 503;
//	errAdmissionOverloaded — очередь переполнена (backpressure): быстрый 503;
//	errAdmissionTimeout    — ожидание истекло: 503 + Retry-After;
//	ctx.Err()              — клиент отвалился/отменил запрос.
//
// ЛИМИТ ОЖИДАНИЯ — per-request (Phase 6 follow-up, 2026-10-02). Базовый лимит
// по-прежнему LB_ADMISSION_WAIT_SEC, но когда единственная причина отсутствия
// кандидата — активный image-лок, он сужается до
// balancing.image.queueWaitTimeoutSec: ждать освобождения GPU дольше, чем ждёт
// сам image-запрос, смысла нет. Глобальное поле очереди (aq.wait) при этом НЕ
// трогается — правка per-request, иначе пострадали бы все остальные запросы.
func (p *Proxy) waitForInferenceBackend(
	ctx context.Context, model string, bt types.BackendType, session string,
) (backendID string, release func(), waited time.Duration, position int, err error) {
	if p == nil {
		return "", nil, 0, 0, errAdmissionDisabled
	}

	// Быстрый путь: слот свободен — очередь не нужна.
	id, noCandidate := p.tryAcquireAnyBackendSlotDetailed(model, bt)
	if id != "" {
		lease := p.newAdmissionLease(id, model, session, 0, 0)
		return id, lease.Release, 0, 0, nil
	}

	// R117: бюджет ожидания — max(admission, auto-load), см. admissionWaitBudget.
	// Иначе запрос, вставший за холодной загрузкой, получает 503 раньше, чем
	// загрузка успевает закончиться (живой замер: 300 c против ~345 c загрузки).
	wait := p.admissionWaitBudget()
	if wait <= 0 || p.admission == nil {
		return "", nil, 0, 0, errAdmissionDisabled
	}
	if noCandidate {
		if capped, ok := p.imageLockWaitCap(model, bt); ok && capped < wait {
			logger.Get().Warnw(i18n.T("balancer.unified_queue_r73.image_lock_no_candidates_wait_capped_warn"),
				"model", model, "session", session,
				"reason", imageLockWaitReason,
				"wait_max_sec", int(capped.Seconds()),
				"admission_wait_sec", int(wait.Seconds()))
			if p.imageRes != nil {
				p.imageRes.noteTextWaitCapped()
			}
			wait = capped
		}
	}
	if p.admissionOverloaded() {
		logger.Get().Warnw(i18n.T("balancer.unified_queue_r73.queue_overloaded_fast_503_warn"),
			"model", model, "waiting", p.admission.waitingCount(),
			"max_size", p.queueMaxSize())
		return "", nil, 0, 0, errAdmissionOverloaded
	}

	aq := p.admission
	w := aq.enqueue(admissionAnyBackend, session)
	position = aq.position(admissionAnyBackend, w)
	// R477 (P1-9): ожидание в ЕДИНОЙ очереди — тоже стадия admission. До этой
	// правки стадию ставил только per-backend acquireInferenceSlot, а Ollama-
	// поверхность (Cline/OpenWebUI через /api/chat) ждёт здесь — и в request
	// trace такой ход висел на stage=select_backend, то есть по логу нельзя было
	// отличить «не выбрали бэкенд» от «стоим в очереди за слотом».
	SetStageR477(ctx, stageAdmissionR477)
	enqueued := w.enqueued
	deadline := enqueued.Add(wait)
	// R460 (2026-11-06): очередь — это действие, и у него должна быть видимая
	// причина. Список строится теми же предикатами, что и отбор.
	rejections := p.backendRejectionsR460(model, bt)
	// R700 (2026-11-24): причина ожидания — УВЕДОМЛЕНИЕ (колокольчик + страницы),
	// а не только строка лога. Возвращённый снимок дальше отдаётся странице через
	// /api/v1/queue/stats; здесь он нужен ради публикации в EventBus.
	gateNotices := p.noteGateRejectionsR700(model, rejections)
	logger.Get().Infow(i18n.T("balancer.unified_queue_r73.enqueued_any_backend_info"),
		"model", model, "session", session, "position", position,
		"wait_max_sec", int(wait.Seconds()),
		"rejected_backends", len(rejections),
		"why_queued", rejectionsSummaryR460(rejections),
		"gate_notices", gateNoticesSummaryR700(gateNotices))
	defer aq.remove(admissionAnyBackend, w)

	for {
		// Канал берём ДО попытки захвата: иначе пробуждение между попыткой и
		// select потерялось бы и запрос ждал лишний poll-интервал.
		notify := aq.waitChannel()
		if aq.canProceed(admissionAnyBackend, w) {
			if id := p.tryAcquireAnyBackendSlot(model, bt); id != "" {
				waited = time.Since(enqueued)
				aq.recordServed(waited)
				lease := p.newAdmissionLease(id, model, session, waited, position)
				if p.queueMgr != nil {
					p.queueMgr.RecordUnified(model, id, enqueued)
				}
				logger.Get().Infow(i18n.T("balancer.unified_queue_r73.slot_acquired_after_wait_info"),
					"backend", id, "model", model, "session", session,
					"waited_ms", waited.Milliseconds(), "position", position)
				return id, lease.Release, waited, position, nil
			}
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			aq.recordTimeout()
			logger.Get().Warnw(i18n.T("balancer.unified_queue_r73.slot_wait_timeout_warn"),
				"model", model, "session", session,
				"waited_ms", time.Since(enqueued).Milliseconds(),
				"wait_max_sec", int(wait.Seconds()))
			return "", nil, time.Since(enqueued), position, errAdmissionTimeout
		}
		nap := admissionPollInterval
		if remaining < nap {
			nap = remaining
		}
		timer := time.NewTimer(nap)
		select {
		case <-notify:
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			logger.Get().Infow(i18n.T("balancer.unified_queue_r73.client_canceled_while_waiting_info"),
				"model", model, "session", session,
				"waited_ms", time.Since(enqueued).Milliseconds())
			return "", nil, time.Since(enqueued), position, ctx.Err()
		}
		timer.Stop()
	}
}

// queueMaxSize — legacy-лимит размера очереди (queueMaxSize из конфига).
func (p *Proxy) queueMaxSize() int {
	if p == nil || p.queueMgr == nil {
		return 0
	}
	return p.queueMgr.maxSize
}

// admissionOverloaded — backpressure: ожидающих в admission-очереди больше,
// чем 90% от queueMaxSize из конфига.
//
// Раньше этот порог применялся к legacy-каналу QueueManager
// (`queueRequest`): при заполнении >90% запрос получал 503 сразу. Теперь он
// применяется к единой очереди — так сохраняется защита от бесконечного
// накопления ожидающих.
func (p *Proxy) admissionOverloaded() bool {
	if p == nil || p.admission == nil {
		return false
	}
	maxSize := p.queueMaxSize()
	if maxSize <= 0 {
		return false
	}
	const highWatermark = 0.90 // как в legacy queueRequest
	return float64(p.admission.waitingCount()) >= float64(maxSize)*highWatermark
}
