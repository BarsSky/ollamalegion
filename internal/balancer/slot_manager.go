package balancer

import (
	"fmt"
	"os"
	"strings"
	"time"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// tryAcquireSlot — R1071 compatibility wrapper for callers without a model
// (management/tests). Production inference paths use tryAcquireSlotForModel.
func (p *Proxy) tryAcquireSlot(backendID string) bool {
	return p.tryAcquireSlotForModel(backendID, "")
}

// tryAcquireSlotForModel — атомарная проверка и захват слота модели на
// бэкенде. R1071: capacity проверяется и по модели (если воркер сообщил её
// слоты), и по общему потолку бэкенда; ActiveReqsByModel ведётся отдельно.
// Вызывающий обязан вызвать releaseSlotForModel с тем же backend/model.
func (p *Proxy) tryAcquireSlotForModel(backendID, model string) bool {
	p.mu.RLock()
	state, ok := p.backends[backendID]
	p.mu.RUnlock()
	if !ok {
		return false
	}

	state.mu.Lock()
	defer state.mu.Unlock()

	if backendDisabledGloballyState(state) || state.Backend.Status != types.StatusHealthy {
		return false
	}

	if model != "" {
		if capacity, ok := state.Backend.ModelSlotCapacity(model); ok &&
			state.ActiveReqsByModel[model] >= capacity {
			if !p.preemptZombieSlotLocked(state, backendID, model) {
				return false
			}
		}
	}

	maxReqs := state.Backend.EffectiveMaxConcurrentRequests()

	// R501 / аудит C-3: единая трактовка числа (types.CapacityFromValueR501):
	// «не задано» (0) и «без лимита» (-1) не ограничивают admission. Раньше это
	// правило жило только здесь, а соседние пути читали те же числа иначе.
	if capacity := types.CapacityFromValueR501(maxReqs); capacity.Known && !capacity.Unlimited &&
		state.ActiveReqs >= capacity.Value {
		// Все слоты заняты — проверяем, не заняты ли они зомби-сессиями.
		// Если на бэкенде есть зомби-сессия (HasActiveStream=true, но LastRequestAt
		// старше порога), принудительно освобождаем слот для нового запроса.
		//
		// R251 (2026-10-28): порог берём из конфига (AdvancedTiming), а не
		// хардкодом 60 с.
		//
		// ЗАЧЕМ. С R251 флаг «идёт стрим» выставляется и на llama.cpp-путях (до
		// этого он жил только на нативном Ollama-пути), а префилл большой модели с
		// CPU-оффлоадом легко даёт паузу больше минуты ДО первого токена. С порогом
		// 60 с живой запрос помечался зомби, его сессия удалялась, а ActiveReqs
		// уменьшался — слот «освобождался» дважды: живой запрос продолжал занимать
		// движок, а admission пускал на узел лишний запрос.
		if !p.preemptZombieSlotLocked(state, backendID, "") {
			// Нет зомби для preemption — действительно нет свободных слотов.
			return false
		}
	}

	state.ActiveReqs++
	if model != "" {
		if state.ActiveReqsByModel == nil {
			state.ActiveReqsByModel = make(map[string]int)
		}
		state.ActiveReqsByModel[model]++
	}
	state.LastUsed = time.Now()
	return true
}

// preemptZombieSlotLocked освобождает слот зомби-сессии под state.mu.
// model == "" — подходит любой зомби бэкенда; иначе только зомби этой модели.
func (p *Proxy) preemptZombieSlotLocked(state *BackendState, backendID, model string) bool {
	if p.sessionMgr == nil {
		return false
	}
	zombies := p.sessionMgr.DetectZombieSessions(p.getZombieSessionThreshold())
	for _, zombie := range zombies {
		if zombie.BackendID != backendID {
			continue
		}
		if model != "" && zombie.Model != model {
			continue
		}
		logger.Get().Warnw("preempting zombie session slot for new request",
			"backend", backendID,
			"model", model,
			"zombie_session_id", zombie.ID,
			"zombie_model", zombie.Model,
			"zombie_last_request", zombie.LastRequestAt,
		)
		p.sessionMgr.ForceRemove(zombie.ID)
		if state.ActiveReqs > 0 {
			state.ActiveReqs--
		}
		if zombie.Model != "" && state.ActiveReqsByModel[zombie.Model] > 0 {
			state.ActiveReqsByModel[zombie.Model]--
		}
		return true
	}
	return false
}

// releaseSlot — R1071 compatibility wrapper for model-less callers.
func (p *Proxy) releaseSlot(backendID string) {
	p.releaseSlotForModel(backendID, "")
}

// releaseSlotForModel — освобождение слота конкретной модели.
func (p *Proxy) releaseSlotForModel(backendID, model string) {
	p.mu.RLock()
	state, ok := p.backends[backendID]
	p.mu.RUnlock()
	if !ok {
		return
	}

	state.mu.Lock()
	if state.ActiveReqs > 0 {
		state.ActiveReqs--
	}
	if model != "" && state.ActiveReqsByModel[model] > 0 {
		state.ActiveReqsByModel[model]--
		if state.ActiveReqsByModel[model] == 0 {
			delete(state.ActiveReqsByModel, model)
		}
	}
	state.mu.Unlock()

	// R67b (2026-09-23): слот освободился — будим admission-очередь, иначе
	// ожидающие запросы просыпались бы только по poll-интервалу (250 мс).
	p.admission.broadcast()
}

// checkResourceLimits - проверка лимитов ресурсов (SOFT-режим).
//
// R284 (2026-10-29): ВНЕШНЯЯ обёртка. Внутри — checkResourceLimitsLocked, которая
// НЕ берёт p.mu и требует, чтобы вызывающий уже держал p.mu (RLock).
//
// ЗАЧЕМ РАЗДЕЛЕНИЕ. Раньше эта функция брала p.mu.RLock сама, а её вызывали
// селекторы, которые УЖЕ держат p.mu.RLock (expandCandidates, selectByResources,
// selectBackendExcluding и ещё 9 мест). Получался рекурсивный RLock — а он не
// рекурсивен по контракту sync.RWMutex: если между первым и вторым RLock встаёт
// писатель, второй RLock не выдаётся НИКОГДА (писатель ждёт первого читателя,
// новые читатели ждут писателя). Живое следствие: под нагрузкой агентских метрик
// (каждый POST -> UpdateBackendAgentStatus -> p.mu.Lock) балансер вставал
// навсегда, при этом контейнер оставался «healthy», потому что healthcheck ходит
// на /api/v1/ping, который p.mu не трогает. Подробности и регрессионный тест —
// lock_deadlock_r284_test.go.
func (p *Proxy) checkResourceLimits(backendID string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.checkResourceLimitsLocked(backendID)
}

// checkResourceLimitsLocked — та же проверка без захвата p.mu.
//
// ИНВАРИАНТ: вызывающий обязан держать p.mu (RLock или Lock). Внутри берутся
// только ЧУЖИЕ локи (metricsMgr.mu, state.mu) в порядке p.mu -> они, как и во
// всём пакете.
func (p *Proxy) checkResourceLimitsLocked(backendID string) bool {
	p.metricsMgr.mu.RLock()
	metrics, ok := p.metricsMgr.metrics[backendID]
	p.metricsMgr.mu.RUnlock()

	if !ok {
		// p.mu уже держит вызывающий — читаем карту напрямую, БЕЗ повторного
		// RLock (именно это повторение и вешало балансер).
		state, exists := p.backends[backendID]
		if !exists {
			return false
		}
		state.mu.Lock()
		active := state.ActiveReqs
		maxReqs := state.Backend.EffectiveMaxConcurrentRequests()
		state.mu.Unlock()
		// R501 / аудит C-3: одна трактовка числа вместимости
		// (types.CapacityFromValueR501): «не задано» (0) — не ограничиваем,
		// «без лимита» (-1) — тоже. Раньше ноль означал здесь «без лимита», в
		// backend_selector — «слотов нет», в availabilityFirst — «лимит 1»,
		// а UI подставлял 10.
		if cap := types.CapacityFromValueR501(maxReqs); cap.Known && !cap.Unlimited && active >= cap.Value {
			return false
		}
		return true
	}

	limits := p.config.Resources
	hard := resourceLimitsHardBlockEnabled()

	// R118 (2026-10-14): МГНОВЕННАЯ УТИЛИЗАЦИЯ (VRAM-процент, GPU, CPU) больше НЕ
	// исключает здоровый бэкенд из кандидатов — она только логируется.
	//
	// ПОЧЕМУ. Живая жалоба: «второй запрос с той же машины не проходит», «нельзя
	// вести параллельную работу», «OpenWebUI получает 503». Разбор: checkResourceLimits
	// вызывается из 13 точек выбора бэкенда, и блокировка возвращала false —
	// бэкенд выпадал из кандидатов, запрос не вставал в admission-очередь, а
	// получал «all backends busy» (503). При этом на стенде модель загружена
	// частично на GPU, частично на CPU (16 слоёв), поэтому во время ЛЮБОЙ генерации
	// CPU ~96% и GPU ~100% — то есть занятый работой бэкенд блокировался сразу и для
	// всех: и второй экземпляр Cline, и OpenWebUI, и вторая модель.
	//
	// Это ещё и противоречило собственному контракту функции («SOFT-режим» в
	// комментарии) и дублировало admission: параллелизм уже ограничен слотами
	// (EffectiveMaxConcurrentRequests), и лишний запрос должен ЖДАТЬ в очереди, а не
	// получать 503. Процент занятой VRAM при загруженной модели — норма, а не
	// признак «нельзя обслуживать»: влезает ли НОВАЯ модель, решает путь загрузки
	// (preflight/memfit), а не допуск запроса к уже загруженной.
	//
	// Жёсткими остаются ФАКТЫ, при которых обслуживание физически невозможно:
	// критическая занятость RAM (своп/OOM) и нехватка места на диске. Их можно
	// вернуть к прежнему поведению флагом LB_RESOURCE_LIMITS_HARD_BLOCK=true.
	//
	// Headroom reservation: учитываем GPU headroom из конфигурации balancing
	headroom := p.config.Balancing.ResourceReservation.GPUHeadroomPercent
	if headroom > 0 && metrics.GPU.MemoryTotal > 0 {
		vramPercent := float64(metrics.GPU.MemoryUsed) * 100 / float64(metrics.GPU.MemoryTotal)
		if vramPercent > (100 - headroom) {
			if hard {
				logger.Get().Warnw("backend VRAM exceeds headroom reservation, blocking",
					"backend", backendID, "vram_percent", vramPercent, "headroom_pct", headroom)
				return false
			}
			// R488: мягкое наблюдение — не событие хода; без троттлинга оно вытесняло
			// из кольца логов строки request trace (живой архив: 733/2000 строк).
			if softLogAllowedR488(backendID, "vram_headroom", time.Now(), softLogEveryR488) {
				logger.Get().Infow(i18n.T("balancer.slot_manager.vram_above_headroom_soft_info"),
					"backend", backendID, "vram_percent", vramPercent, "headroom_pct", headroom)
			}
		}
	}

	// R499 / аудит S-2 (2026-11-19): порог GPU берётся из КОНФИГА, а не зашит.
	//
	// БЫЛО: `> 90` в коде, а Resources.GPU.MaxUsagePercent (LB_GPU_MAX_USAGE)
	// влиял только как выключатель (`> 0`): оператор менял число в настройках и
	// не видел эффекта. Значение по умолчанию — те же 90, поэтому поведение без
	// настройки не меняется.
	gpuMaxUsage := limits.GPU.MaxUsagePercent
	if gpuMaxUsage <= 0 {
		gpuMaxUsage = 90
	}
	if metrics.GPU.UsagePercent > gpuMaxUsage {
		if hard {
			logger.Get().Warnw("backend GPU usage critical, blocking", "backend", backendID,
				"gpu_usage", metrics.GPU.UsagePercent, "threshold", gpuMaxUsage)
			return false
		}
		if softLogAllowedR488(backendID, "gpu_busy", time.Now(), softLogEveryR488) {
			logger.Get().Infow(i18n.T("balancer.slot_manager.gpu_busy_soft_info"),
				"backend", backendID, "gpu_usage", metrics.GPU.UsagePercent, "threshold", gpuMaxUsage)
		}
	}

	// R499 / аудит S-3 (2026-11-19): у `Resources.GPU.MaxTemperature`
	// (LB_GPU_MAX_TEMP) НЕ БЫЛО ПОТРЕБИТЕЛЯ ВООБЩЕ — значение читалось из env,
	// попадало в конфиг и умирало там. Перегрев — тот самый факт «почему
	// медленно», который R495 S1/S2 видит в throttle-масках; здесь он закрывает
	// допуск при ЯВНО заданном пределе. По умолчанию границы нет: температура
	// зависит от карты и корпуса, выдумывать ей предел нельзя.
	if limits.GPU.MaxTemperature > 0 && metrics.GPU.Temperature > limits.GPU.MaxTemperature {
		if hard {
			logger.Get().Warnw("backend GPU temperature critical, blocking", "backend", backendID,
				"temperature", metrics.GPU.Temperature, "threshold", limits.GPU.MaxTemperature)
			return false
		}
		if softLogAllowedR488(backendID, "gpu_hot", time.Now(), softLogEveryR488) {
			logger.Get().Infow(i18n.T("balancer.slot_manager.gpu_hot_soft_info"),
				"backend", backendID, "temperature", metrics.GPU.Temperature,
				"threshold", limits.GPU.MaxTemperature)
		}
	}

	if limits.GPU.MaxVRAMUsagePercent > 0 && metrics.GPU.MemoryTotal > 0 {
		vramPercent := float64(metrics.GPU.MemoryUsed) * 100 / float64(metrics.GPU.MemoryTotal)
		if vramPercent > limits.GPU.MaxVRAMUsagePercent {
			// R493 (долг про шум): для VRAM — свой, более редкий период; см.
			// softLogEveryVramR493 — почему не 60 с.
			if softLogAllowedR488(backendID, "vram_threshold", time.Now(), softLogEveryVramR493) {
				logger.Get().Warnw("backend VRAM usage above threshold (degraded, not blocked)",
					"backend", backendID, "vram_percent", vramPercent, "threshold", limits.GPU.MaxVRAMUsagePercent)
			}
		}
	}

	// R499 / аудит S-2: порог CPU — из конфига.
	//
	// R551 (T-12 аудита): фолбэк `<= 0` приведён к ДЕФОЛТУ ИЗ КОНФИГА (80), а не к
	// прежним 95. Причина: `config.Load` заполняет `Resources.CPU.MaxUsagePercent`
	// значением 80 (env `LB_CPU_MAX_USAGE`), а здесь при нуле действовали 95 — то
	// есть ОДНА величина имела ДВА разных значения в зависимости от того, прочитан
	// ли конфиг. В документации (`docs/architecture/balancing-guide.ru.md:224`)
	// обещано 80 % — теперь код и документ говорят одно и то же.
	cpuMaxUsage := limits.CPU.MaxUsagePercent
	if cpuMaxUsage <= 0 {
		cpuMaxUsage = 80
	}
	if metrics.System.CPUUsagePercent > cpuMaxUsage {
		if hard {
			logger.Get().Warnw("backend CPU usage critical, blocking", "backend", backendID,
				"cpu_usage", metrics.System.CPUUsagePercent, "threshold", cpuMaxUsage)
			return false
		}
		if softLogAllowedR488(backendID, "cpu_busy", time.Now(), softLogEveryR488) {
			logger.Get().Infow(i18n.T("balancer.slot_manager.cpu_busy_soft_info"),
				"backend", backendID, "cpu_usage", metrics.System.CPUUsagePercent, "threshold", cpuMaxUsage)
		}
	}

	// R499 / аудит S-2: порог RAM — из конфига. Раньше значение использовалось
	// только как выключатель (`> 0`), а порог был зашит 98 — то есть настройка
	// «память выше 85 %» ничего не ограничивала.
	//
	// R551 (T-12 аудита): фолбэк `<= 0` приведён к дефолту из конфига (85), а не к
	// прежним 98. `config.Load` заполняет `Resources.Memory.MaxUsagePercent`
	// значением 85 (env `LB_MEMORY_MAX_USAGE`), и документ обещает те же 85 %
	// (`docs/architecture/balancing-guide.ru.md:225`). Раньше при нуле в конфиге
	// действовало 98 — «настройка 85 %» на таком стенде не ограничивала ничего.
	// R696: порог и арифметика RAM — в ramCriticalR696, чтобы список причин
	// (why_queued) и сам отказ считали одним и тем же кодом.
	if memPercent, threshold, critical := ramCriticalR696(metrics, limits.Memory.MaxUsagePercent); critical {
		// R696: жёсткий отказ — событие, но повторяется на КАЖДОМ проходе
		// каждого из 13 мест выбора; без подавления он вытесняет из кольца
		// строки request trace (живой архив: 1565 WARN за 13 минут).
		if softLogAllowedR488(backendID, "ram_critical", time.Now(), softLogEveryR488) {
			logger.Get().Warnw("backend RAM usage critical, blocking", "backend", backendID,
				"ram_percent", memPercent, "threshold", threshold, "reason", rejectRAMCriticalR460)
		}
		return false
	}

	if freeMB, minMB, low := diskLowR696(metrics, limits.Disk.MinFreeMB); low {
		// R696: тот же троттлинг. Живой архив второго стенда: 1565 строк
		// `backend disk space critical, blocking backend=A10-126 disk_free_mb=9480
		// min_required_mb=10240` за 13 минут — и ни одной строки о том, что из-за
		// этого свободный узел с той же моделью исключён из ВСЕХ мест выбора,
		// поэтому очередь не может переложить на него заявку.
		// Порог НЕ меняется: мало места на диске — реальный факт, а не шум.
		if softLogAllowedR488(backendID, "disk_low", time.Now(), softLogEveryR488) {
			logger.Get().Warnw("backend disk space critical, blocking", "backend", backendID,
				"disk_free_mb", freeMB, "min_required_mb", minMB,
				"reason", rejectDiskLowR460,
				"hint", "узел исключён из выбора, пока свободно меньше resources.disk.minFreeMB")
		}
		return false
	}

	if metrics.Ollama.MaxModels > 0 {
		if len(metrics.Ollama.RunningModels) >= metrics.Ollama.MaxModels {
			logger.Get().Debugw("backend model slots full (degraded, not blocked)",
				"backend", backendID, "loaded_models", len(metrics.Ollama.RunningModels), "max_models", metrics.Ollama.MaxModels)
		}
	}

	// Проверка слотов запросов вынесена в tryAcquireSlot для атомарности.
	// checkResourceLimits отвечает только за аппаратные/ресурсные лимиты.

	return true
}

// hardResourceBlockByIDR696 — ЖЁСТКИЙ ресурсный отказ узла вместе с его числами.
//
// ЗАЧЕМ. checkResourceLimitsLocked (13 мест выбора) отказывал молча для списка
// причин R460: в теле 503 и в why_queued такой узел назывался общим
// `resource_limit (не проходит по лимитам ресурсов (VRAM/RAM))`. Живой архив
// второго стенда: свободный A10-126 с ТОЙ ЖЕ моделью был исключён именно
// дисковым лимитом (9480 МБ < 10240), но ни лог, ни ответ этого не называли —
// оператор видел «свободен, но в очередь» и не мог понять причину.
//
// ПРАВИЛО: причина называется числами того же лимита, что и в
// checkResourceLimitsLocked (одни и те же функции сравнения — diskLowR696 /
// ramCriticalR696), и НИЧЕГО не обходится: узел по-прежнему не выбирается.
//
// R700 (2026-11-24): кроме кода и строки отдаём ЧИСЛА структурой
// (gateNumbersR700). Из них собирается уведомление оператору («свободно 9480 МБ,
// минимум 10240 МБ»); вытаскивать их обратно из текста нельзя — формат строки
// уже менялся, а числа нужны и странице (JSON), и колокольчику.
func (p *Proxy) hardResourceBlockByIDR696(backendID string) (code, detail string, nums *gateNumbersR700) {
	if p == nil || p.metricsMgr == nil || backendID == "" {
		return "", "", nil
	}
	metrics, ok := p.metricsMgr.SnapshotBackendMetrics(backendID)
	if !ok || metrics == nil {
		return "", "", nil
	}
	limits := p.config.Resources
	if freeMB, minMB, low := diskLowR696(metrics, limits.Disk.MinFreeMB); low {
		return rejectDiskLowR460, fmt.Sprintf(
			"мало места на диске: свободно %d МБ < minFreeMB %d МБ (порог resources.disk.minFreeMB)",
			freeMB, minMB), &gateNumbersR700{FreeMB: freeMB, MinFreeMB: minMB}
	}
	if percent, threshold, critical := ramCriticalR696(metrics, limits.Memory.MaxUsagePercent); critical {
		return rejectRAMCriticalR460, fmt.Sprintf(
				"RAM занята %.0f%% > порога %.0f%%", percent, threshold),
			&gateNumbersR700{Percent: percent, Threshold: threshold}
	}
	return "", "", nil
}

// diskLowR696 — мало ли места на диске узла (одна арифметика на все потребители).
func diskLowR696(metrics *types.BackendMetrics, minFreeMB uint64) (freeMB, minMB uint64, low bool) {
	if metrics == nil {
		return 0, 0, false
	}
	// Мерило неизвестно (DiskTotal == 0) — не отказываем: выдумывать «диска нет»
	// нельзя, иначе узел без метрик диска выпадал бы из выбора навсегда.
	if metrics.System.DiskTotal <= 0 {
		return 0, minFreeMB, false
	}
	free := metrics.System.DiskFree
	return free, minFreeMB, free < minFreeMB
}

// ramCriticalR696 — критическая занятость RAM узла (своп/OOM).
//
// R551: фолбэк `<= 0` — дефолт из конфига (85), а не прежние 98.
func ramCriticalR696(metrics *types.BackendMetrics, maxPercent float64) (percent, threshold float64, critical bool) {
	if metrics == nil || metrics.System.MemoryTotal <= 0 {
		return 0, 0, false
	}
	limit := maxPercent
	if limit <= 0 {
		limit = 85
	}
	p := float64(metrics.System.MemoryUsed) * 100 / float64(metrics.System.MemoryTotal)
	return p, limit, p > limit
}

// resourceLimitsHardBlockEnabled — R118 (2026-10-14): возвращать ли прежнее
// ЖЁСТКОЕ поведение сторожа ресурсов (блокировать бэкенд по мгновенной
// утилизации: VRAM-процент выше резерва, GPU > 90%, CPU > 95%).
//
// По умолчанию — нет: занятый работой бэкенд остаётся кандидатом, а лишние
// запросы ждут в admission-очереди (параллелизм ограничен слотами). Жёсткая
// блокировка по утилизации делала 503 из нормальной ситуации «GPU/CPU заняты
// собственной генерацией» — на стенде с частичным offload это блокировало ВСЕ
// запросы, включая второй экземпляр Cline и OpenWebUI.
//
//	LB_RESOURCE_LIMITS_HARD_BLOCK=true — вернуть прежнее поведение.
func resourceLimitsHardBlockEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LB_RESOURCE_LIMITS_HARD_BLOCK"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// findModelOnAnyBackendNoVRAMCheck — ищет backend с загруженной моделью,
// игнорируя VRAM headroom check. Для read/mgmt endpoints (Round 22).
//
// Read operations не нагружают GPU/VRAM (нет inference), поэтому блокировка
// при 95% VRAM некорректна — нужно дать им пройти.
func (p *Proxy) findModelOnAnyBackendNoVRAMCheck(model string, bt types.BackendType) string {
	if model == "" {
		return ""
	}
	allowedTypes := p.getAllowedTypesList(bt)

	p.mu.RLock()
	defer p.mu.RUnlock()

	for id, state := range p.backends {
		// R92 (S2): воркер логического бэкенда не обслуживает запросы сам —
		// модель на нём только частью слоёв (см. backend_group.go).
		// R304: сюда же донор — его VRAM отдана мастеру, свои копии ему нельзя.
		if p.cannotHostModelR304(id) {
			continue
		}
		if backendDisabledGloballyState(state) {
			continue
		}
		if !isBackendTypeAllowed(normalizeBackendType(state.Backend.Type), allowedTypes) {
			continue
		}
		if state.Backend.Status != types.StatusHealthy {
			continue
		}

		p.metricsMgr.mu.RLock()
		// Проверяем оба cache: Ollama-agent и cppworker-poller.
		hasModel := false
		if metrics, ok := p.metricsMgr.metrics[id]; ok {
			if p.backendHasModel(metrics, model) {
				hasModel = true
			}
		}
		if !hasModel {
			if lm, ok := p.metricsMgr.llamaMetrics[id]; ok && lm != nil {
				for _, m := range lm.LoadedModels {
					if m.Name == model {
						hasModel = true
						break
					}
				}
			}
		}
		p.metricsMgr.mu.RUnlock()
		if hasModel {
			return id
		}
	}
	return ""
}

// selectAnyHealthy — выбирает любой healthy бэкенд подходящего типа.
// Для read/mgmt endpoints (Round 22) — fallback когда модель нигде не загружена.
func (p *Proxy) selectAnyHealthy(bt types.BackendType) string {
	allowedTypes := p.getAllowedTypesList(bt)
	p.mu.RLock()
	defer p.mu.RUnlock()
	for id, state := range p.backends {
		// R92 (S2): воркер логического бэкенда не обслуживает запросы сам —
		// модель на нём только частью слоёв (см. backend_group.go).
		// R304: сюда же донор — его VRAM отдана мастеру, свои копии ему нельзя.
		if p.cannotHostModelR304(id) {
			continue
		}
		if backendDisabledGloballyState(state) {
			continue
		}
		if !isBackendTypeAllowed(normalizeBackendType(state.Backend.Type), allowedTypes) {
			continue
		}
		if state.Backend.Status == types.StatusHealthy {
			return id
		}
	}
	return ""
}
