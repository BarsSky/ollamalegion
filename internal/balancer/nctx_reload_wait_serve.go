// nctx_reload_wait_serve.go — R771 (2026-11-26): «не 503, а дождаться
// перезагрузки окна и обслужить тот же запрос».
//
// ЗАЧЕМ. Живая жалоба владельца проекта: «при общении клиента OpenWebUI с уже
// загруженной моделью, но меньшим окном, балансер выдал ответ 503 с просьбой
// повторить через 50 секунд, так как перевыделяет окно; если есть вариант
// держать сессию и перезагружать без выдачи такого ответа — это было бы лучше».
//
// ХРОНОЛОГИЯ СО СТЕНДА (диагностика 2026-11-26, ASTRA-I9, окно 2048 → 4096 → 8192):
//
//	07:49:51 клиент#1 → 413 от воркера → балансер запускает reload и сразу отдаёт
//	         503 «retry in 30s»; reload 2048→4096 завершился ЗА 1.1 с, то есть
//	         клиент ждал 30 с там, где работа заняла секунду;
//	07:51:26 клиент#2 → снова 413 и снова 503, reload 4096→8192 (1.1 с);
//	07:51:27 клиент#3 → 503 «retry in 60 seconds», хотя воркер УЖЕ был загружен
//	         на 8192: балансер считал окно 4096 (кэш обновили целевым значением,
//	         а не фактическим) и планировал перезагрузку, которую воркер отверг
//	         как already_loaded за 1 мс.
//
// ТРИ ПРАВКИ, ВСЕ В ЭТОМ ФАЙЛЕ:
//
//  1. ОЖИДАНИЕ ВМЕСТО ОТКАЗА (waitReloadThenServeR771). Если перезагрузка уже
//     идёт, держим запрос до её завершения (бюджет — LB_NCTX_RELOAD_WAIT_SEC,
//     по умолчанию 120 с; 0 возвращает прежнее поведение «сразу 503»). Клиент
//     получает ответ на СВОЙ запрос, а не «повторите через 50 секунд».
//
//     ПОЧЕМУ НЕ ШЛЁМ РАННИЕ КАДРЫ. Соблазн — отдавать SSE-комментарии раз в
//     5 с, чтобы клиент видел активность. Но до перезагрузки ответ клиенту ещё
//     не начат: после комментариев WriteHeader(200) уже уйдёт, и настоящий ответ
//     нельзя будет отправить (статус/тело в one-shot ResponseWriter не
//     переписываются). Поэтому ожидание молчаливое; если клиент ушёл — его
//     context отменяется, и мы прекращаем ждать (никакой работы в пустоту).
//
//  2. ОДИН ПОВТОР, НЕ ЦИКЛ (nctxServeAttemptR771). Повтор идёт через
//     контекст: повторный 413 на том же запросе НЕ запускает второе ожидание и
//     вторую перезагрузку — клиент получает терминальный отказ с числами.
//     Без этого «дождаться и обслужить» превратилось бы в бесконечный цикл
//     reload → 413 → reload, который уже был живым дефектом R69/R119.
//
//  3. ФАКТ ВМЕСТО НАМЕРЕНИЯ (reloadActualNCtxR771). После успешной перезагрузки
//     воркер сообщает, с каким окном модель РЕАЛЬНО поднялась (`model.contextSize`).
//     Раньше в кэш писалось ЦЕЛЕВОЕ значение — из-за этого балансер считал 4096
//     при фактических 8192 и отказывал запросу, который помещался.
//
// Область действия: этот файл — только ожидание/повтор и сверка факта. Решения
// «когда вообще нужно больше окна» остаются за preflight (R447/R493), а реактивная
// перезагрузка — за handleNCtxReload (R60.47).
package balancer

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/logger"
)

// nctxServeAttemptKeyR771 — ключ контекста: сколько раз этот запрос уже был
// повторён после ожидания перезагрузки. 0 — первая попытка.
type nctxServeAttemptKeyR771 struct{}

// nctxServeAttemptR771 — счётчик повторов из контекста запроса.
func nctxServeAttemptR771(ctx context.Context) int {
	if ctx == nil {
		return 0
	}
	if v, ok := ctx.Value(nctxServeAttemptKeyR771{}).(int); ok {
		return v
	}
	return 0
}

// withNctxServeAttemptR771 — помеченный контекст для повтора.
func withNctxServeAttemptR771(ctx context.Context, n int) context.Context {
	if ctx == nil {
		return context.WithValue(context.Background(), nctxServeAttemptKeyR771{}, n)
	}
	return context.WithValue(ctx, nctxServeAttemptKeyR771{}, n)
}

// defaultNCtxReloadWaitR771 — бюджет ожидания по умолчанию.
//
// 120 с — сознательно вдвое меньше типичного клиентского таймаута ожидания
// первого байта у агентов (OpenWebUI/Cline: 180-300 с) и совпадает с уже
// принятым в проекте бюджетом отсрочки разрушительных операций
// (LB_RELOAD_DEFER_MAX_SEC=120): перезагрузка 27B на стенде занимает 100-250 с,
// 9B — около 1 с. Меньше 30 с ставить бессмысленно (холодная загрузка дольше),
// больше 300 с — клиент уже ушёл, и ожидание станет работой в пустоту.
const defaultNCtxReloadWaitR771 = 120 * time.Second

// nctxReloadWaitTimeoutR771 — бюджет ожидания завершения перезагрузки.
//
// LB_NCTX_RELOAD_WAIT_SEC:
//   - не задано        → 120 с (ожидаем);
//   - 0                → ожидания нет, прежний ответ 503 сразу;
//   - отрицательное/мусор → 120 с (как «не задано»: опечатка не должна менять
//     политику незаметно — тот же принцип, что у LB_CONTEXT_GUARD).
func nctxReloadWaitTimeoutR771() time.Duration {
	raw := strings.TrimSpace(os.Getenv("LB_NCTX_RELOAD_WAIT_SEC"))
	if raw == "" {
		return defaultNCtxReloadWaitR771
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		logger.Get().Warnw("nctx_reload wait: LB_NCTX_RELOAD_WAIT_SEC is not a non-negative number — using the default",
			"value", raw, "default_sec", int(defaultNCtxReloadWaitR771.Seconds()))
		return defaultNCtxReloadWaitR771
	}
	if n == 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}

// waitReloadThenServeR771 — дождаться завершения идущей перезагрузки окна.
//
// Возвращает true ТОЛЬКО когда есть доказательство, что окно выросло и запрос
// имеет смысл обслужить заново:
//   - перезагрузка закончилась, и координатор знает фактическое окно на слот
//     (LastKnownNCtx), покрывающее требуемое (minPerSeq);
//   - либо перезагрузки уже нет, но её результат всё равно покрывает требуемое.
//
// minPerSeq — требуемое окно НА СЛОТ (тот же юнит, что у LastKnownNCtx: R505).
// При minPerSeq <= 0 доказать нечего — возвращаем false, и вызывающий отвечает
// прежним 503: лучше отказ с числами, чем повтор, который снова упрётся в 413.
//
// ПОЧЕМУ ОПРОС, А НЕ WaitReloadDone. Координатор умеет ждать по своему dedup-Entry,
// но у записи нет гарантии «один и тот же reload»: пока мы ждём, запись могла
// сняться (перезагрузку отложили из-за чужого стрима) и появиться заново с более
// широкой целью. Опрос IsReloadPending видит именно «идёт ли перезагрузка
// СЕЙЧАС» и одинаково работает для preflight-пути и для реактивного 413-пути.
// Без проверки LastKnownNCtx мы бы повторяли запрос и после ОТЛОЖЕННОЙ
// перезагрузки — это вернуло бы ту же ошибку и лишний цикл, который в проекте
// уже был живым дефектом (R69/R119).
func (p *Proxy) waitReloadThenServeR771(ctx context.Context, backendID, modelName string, minPerSeq int) bool {
	if p == nil || p.nctxReload == nil || backendID == "" || minPerSeq <= 0 {
		return false
	}
	budget := nctxReloadWaitTimeoutR771()
	if budget <= 0 {
		return false
	}
	covers := func() bool {
		known := p.lastKnownNCtxForModel(backendID, modelName)
		return known > 0 && known >= minPerSeq
	}
	if !p.nctxReload.IsReloadPending(backendID, modelName) {
		// Перезагрузки нет: либо она уже завершилась между решением и этим
		// вызовом, либо её отложили. Повторяем только при доказанном окне.
		return covers()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := time.Now().Add(budget)
	start := time.Now()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	logger.Get().Infow("nctx_reload: holding the request until the window reload finishes (R771)",
		"backend", backendID, "model", modelName,
		"required_per_seq", minPerSeq,
		"wait_budget_sec", int(budget.Seconds()))
	for {
		select {
		case <-ctx.Done():
			logger.Get().Infow("nctx_reload: client went away while waiting for the reload (R771)",
				"backend", backendID, "model", modelName,
				"waited_ms", time.Since(start).Milliseconds(),
				"reason", ctx.Err())
			return false
		case <-ticker.C:
			if !p.nctxReload.IsReloadPending(backendID, modelName) {
				waited := time.Since(start).Milliseconds()
				if !covers() {
					logger.Get().Warnw("nctx_reload: reload finished, but the reload never reached the required window — answering as before (R771)",
						"backend", backendID, "model", modelName,
						"required_per_seq", minPerSeq,
						"known_n_ctx", p.lastKnownNCtxForModel(backendID, modelName),
						"waited_ms", waited)
					return false
				}
				logger.Get().Infow("nctx_reload: reload finished while the client waited — serving the same request (R771)",
					"backend", backendID, "model", modelName,
					"waited_ms", waited,
					"known_n_ctx", p.lastKnownNCtxForModel(backendID, modelName))
				return true
			}
			if time.Now().After(deadline) {
				logger.Get().Warnw("nctx_reload: wait budget exhausted — answering as before (R771)",
					"backend", backendID, "model", modelName,
					"waited_ms", time.Since(start).Milliseconds(),
					"wait_budget_sec", int(budget.Seconds()))
				return false
			}
		}
	}
}

// reloadActualNCtxR771 — с каким окном воркер РЕАЛЬНО поднял модель.
//
// cppworker отвечает на POST /api/models/load конвертом
// {"status":"loaded|already_loaded","model":{"contextSize":N,...}}. contextSize —
// фактическое суммарное окно: воркер вправе поднять его выше запрошенного (его
// собственный гейт памяти выравнивает окно и добавляет минимумы). Балансер
// раньше это поле не читал и кэшировал ЦЕЛЬ, поэтому после перезагрузки
// 4096→8192 продолжал считать 4096 (живой 503 на запрос, который помещался).
//
// Возвращает 0, если ответ не содержит окна (старый воркер/другой конверт).
func reloadActualNCtxR771(body []byte) int {
	if len(body) == 0 {
		return 0
	}
	var env struct {
		Model struct {
			ContextSize  int `json:"contextSize"`
			ContextSize2 int `json:"context_size"`
			NCtx         int `json:"n_ctx"`
		} `json:"model"`
		ContextSize int `json:"contextSize"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return 0
	}
	switch {
	case env.Model.ContextSize > 0:
		return env.Model.ContextSize
	case env.Model.ContextSize2 > 0:
		return env.Model.ContextSize2
	case env.Model.NCtx > 0:
		return env.Model.NCtx
	case env.ContextSize > 0:
		return env.ContextSize
	}
	return 0
}

// rememberReloadActualNCtxR771 — записать в кэш ФАКТИЧЕСКОЕ окно после reload.
//
// Пишем только когда факт БОЛЬШЕ запрошенного: меньшее значение означало бы, что
// воркер поднял модель с урезанным окном, и кэш обязан об этом узнать — но
// урезание сейчас приходит и через метрики, а «уменьшить» кэш на основании одного
// поля ответа рискованно (можно перепутать единицы total/per-seq и вызвать
// лавину повторных перезагрузок). Большее значение — безопасно и именно оно
// устраняет дефект R771.
func (p *Proxy) rememberReloadActualNCtxR771(backendID, modelName string, requestedNTokens, actualTotal int) {
	if p == nil || actualTotal <= 0 || modelName == "" {
		return
	}
	if actualTotal <= requestedNTokens {
		return
	}
	p.cacheLoadedContextLength(backendID, modelName, actualTotal)
	if p.nctxReload != nil {
		// Координатор читает LastKnownNCtx при решении «перезагрузка вообще
		// нужна» (R69) — без обновления он считал бы окно меньшим и планировал
		// перезагрузку, которую воркер отвергнет как already_loaded.
		p.nctxReload.SetLastKnownNCtxForModel(backendID, modelName, actualTotal)
	}
	logger.Get().Infow("nctx_reload: worker loaded a bigger window than requested — cache updated to the fact (R771)",
		"backend", backendID, "model", modelName,
		"requested_n_ctx", requestedNTokens, "actual_n_ctx", actualTotal)
}

// replayAfterNCtxReloadR771 — повторить ТОТ ЖЕ запрос после завершения reload.
//
// Вызывается из двух мест, где раньше клиент получал 503:
//   - реактивный 413-путь (handleNCtxReloadActualAsync) после ожидания;
//   - случай «окно уже покрывает запрос» (R69: reload не нужен).
//
// ПОЧЕМУ num_ctx ВЫРЕЗАЕТСЯ ИЗ ТЕЛА. Клиент прислал, например, 2048 (OpenWebUI
// по умолчанию), модель только что поднята на 8192. Если оставить в теле старое
// num_ctx, воркер применит его как верхнюю границу и снова ответит 413 — ровно
// та же ошибка, ради которой делался reload (тот же приём, что в R60.47
// sync-режиме, см. removeNumCtxFromBody там же).
//
// Повтор помечается в контексте запроса (nctxServeAttemptR771): если и он
// упрётся в n_ctx, handleNCtxReload не запустит НИ нового ожидания, НИ новой
// перезагрузки, а ответит терминальным отказом с числами.
func (p *Proxy) replayAfterNCtxReloadR771(
	w http.ResponseWriter, r *http.Request,
	backendID, modelName string, bodyBuf []byte,
) {
	if r == nil {
		return
	}
	attempt := nctxServeAttemptR771(r.Context()) + 1
	ctx := withNctxServeAttemptR771(r.Context(), attempt)
	req := r.WithContext(ctx)
	body := removeNumCtxFromBody(bodyBuf)
	// Решение о стриме берём из плана запроса (streamDecisionR493), а не разбором
	// тела: R493 запрещает НОВЫЕ прямые решения о стриме (страж
	// request_plan_steward_r493_test.go), и у повтора нет причин быть исключением —
	// план уже собран для исходного запроса.
	streaming := streamDecisionR493(r, r.URL.Path, body)
	logger.Get().Infow("nctx_reload: replaying the same request after the reload (R771)",
		"backend", backendID, "model", modelName,
		"attempt", attempt, "path", r.URL.Path,
		"stream", streaming)
	if streaming {
		_ = p.proxyRequestLlamaCpp(w, req, backendID, body)
		return
	}
	_ = p.proxyRequestLlamaCppNonStream(w, req, backendID, body)
}
