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

// hasLabelFold — R71: есть ли метка (без учёта регистра и пробелов).
// Локальная копия одноимённого хелпера из internal/api: пакет balancer не
// должен зависеть от API-слоя.
func hasLabelFold(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), want) {
			return true
		}
	}
	return false
}

// markCapacityFromNode — R71: если бэкенд саморегистрировался (метка
// auto-registered, её ставит cppworker/agent), то вместимость принадлежит ноде:
// MaxConcurrentReqs = её n_parallel, а runtime-значение — историческое «эхо».
// Единая точка, чтобы признак не зависел от того, какой путь создал запись.
func markCapacityFromNode(backend *types.Backend) {
	if backend == nil || !hasLabelFold(backend.Labels, "auto-registered") {
		return
	}
	if backend.MaxConcurrentReqs <= 0 {
		return
	}
	// R501 / аудит C-1: подтверждение заявки узла — с отметкой времени. Заявка
	// «замерзает» до рестарта агента, поэтому резолвер считает её актуальной
	// только TTL (LB_CAPACITY_NODE_CLAIM_TTL_SEC), а эту отметку обновляют все
	// пути, которые заявку слышат (регистрация, heartbeat, загрузка state.json).
	claimedAt := time.Now().UTC()
	backend.NodeClaimedAt = &claimedAt
	// R910: RuntimeMaxConcurrentRequests принадлежит оператору. Если значение
	// уже есть, НЕ объявляем его значением узла: иначе legacy-путь снова
	// начнёт отдавать заявке узла приоритет над лимитом из WebUI. Заполняем
	// runtime из заявки только когда оператор ничего не задал — это стартовый
	// fallback, а не владение.
	if backend.RuntimeMaxConcurrentRequests <= 0 && !backend.RuntimeCapacityOperatorSet {
		backend.RuntimeMaxConcurrentRequests = backend.MaxConcurrentReqs
		backend.RuntimeCapacityFromNode = true
	}
}

// AddBackend - добавление нового бэкенда
func (p *Proxy) AddBackend(backend types.Backend) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if _, exists := p.backends[backend.ID]; exists {
		return fmt.Errorf("backend with ID %s already exists", backend.ID)
	}

	if backend.Weight == 0 {
		backend.Weight = 1
	}
	// Round 9 (2026-07-28) BUGFIX: type-aware default для MaxConcurrentReqs.
	// До фикса ВСЕ бэкенды получали 10 по умолчанию. Для llama_cpp
	// (cppworker) это слишком много — n_parallel=1 в C-bridge означает
	// что cppworker может обработать только 1 inference одновременно.
	// Balancer всё равно сериализует остальные через slot manager, но
	// "свободные слоты" 2-10 — это впустую зарезервированные ресурсы
	// (дают ложное ощущение что можно слать больше). Round 8 BUGFIX
	// добавил hold-mu-through-infer в cppworker, что делает
	// MaxConcurrentReqs=1 для cppworker правильным default'ом.
	isLlamaCpp := backend.Type == types.BackendTypeLlamaCpp
	if backend.MaxConcurrentReqs == 0 {
		if isLlamaCpp {
			backend.MaxConcurrentReqs = 1 // cppworker: n_parallel=1
		} else {
			backend.MaxConcurrentReqs = 10 // ollama/agent: legacy
		}
	}
	// Defaults зависят от типа бэкенда:
	//   - llama_cpp (cppworker): OllamaPort=0 (неприменимо), CppWorkerPort=18092 (default если не задан).
	//   - ollama (legacy): OllamaPort=11434 (default), CppWorkerPort=0 (неприменимо).
	//   - agent: OllamaPort=11434, AgentPort=18032 (если не заданы).
	//
	// Round 7 fix: не выставляем OllamaPort=11434 для llama_cpp бэкендов,
	// потому что это вызывало dedup-collision с ollama-агентами на том же
	// физическом endpoint (test setup). backendEffectivePort() корректно
	// обрабатывает 0 OllamaPort для llama_cpp, используя CppWorkerPort.
	if isLlamaCpp {
		if backend.CppWorkerPort == 0 {
			backend.CppWorkerPort = 18092
		}
	} else {
		if backend.OllamaPort == 0 {
			backend.OllamaPort = 11434
		}
		if backend.AgentPort == 0 {
			backend.AgentPort = 18032
		}
	}
	if backend.Status == "" {
		backend.Status = types.StatusStarting
	}

	// R71: саморегистрация ноды → вместимость принадлежит ноде (её n_parallel).
	markCapacityFromNode(&backend)

	p.backends[backend.ID] = &BackendState{
		Backend:         &backend,
		ActiveReqs:      0,
		LastUsed:        time.Time{},
		WarmingUpModels: make(map[string]*types.WarmupState),
	}

	p.PublishEvent(types.Event{
		Type:      types.EventBackendAdd,
		Timestamp: time.Now().UTC(),
		BackendID: backend.ID,
		Data: map[string]interface{}{
			"name": backend.Name,
			"host": backend.Host,
		},
	})

	p.scheduleSave()

	// R91 (2026-10-09): у нового бэкенда сразу читаем список моделей на диске —
	// иначе первый же выбор бэкенда для незагруженной модели шёл бы «вслепую»
	// (любой healthy узел) до следующего цикла обновления каталога. Асинхронно:
	// AddBackend держит p.mu, а опрос воркера — сеть.
	go p.refreshStaleModelCatalogs()

	// R78 (P3): состав бэкендов изменился — раскладка по политике может
	// требовать пересборки. Планируем асинхронно: синхронизация берёт RLock
	// через callbacks менеджера репликации, поэтому под уже взятым p.mu её
	// вызывать нельзя.
	p.schedulePlacementResync("backend added")

	return nil
}

// EvacuateBackend — плавная эвакуация бэкенда: переключает все активные сессии
// на другие healthy бэкенды без обрыва соединений. Возвращает количество
// перемещённых сессий.
func (p *Proxy) EvacuateBackend(backendID string) (int, error) {
	p.mu.RLock()
	state, exists := p.backends[backendID]
	p.mu.RUnlock()
	if !exists {
		return 0, fmt.Errorf("backend with ID %s not found", backendID)
	}

	// Помечаем как Draining — новые запросы не будут направляться
	//
	// R66c (2026-09-22): запись под state.mu. Раньше статус писался вообще без
	// блокировки, и это гоняло с любым читателем полей бэкенда —
	// GetAllBackends (в т.ч. фоновый llamaCppMetricsPoller), scoring,
	// selectBackend. Детектор гонок ловил это в
	// TestBackend_Scenario_EvacuateBackend.
	state.mu.Lock()
	oldStatus := state.Backend.Status
	state.Backend.Status = types.StatusDraining
	state.mu.Unlock()

	if oldStatus != types.StatusDraining {
		p.PublishEvent(types.Event{
			Type:      types.EventStatusChange,
			Timestamp: time.Now().UTC(),
			BackendID: backendID,
			Data: map[string]interface{}{
				"oldStatus": string(oldStatus),
				"newStatus": string(types.StatusDraining),
			},
		})
	}

	// Находим все сессии, привязанные к этому бэкенду.
	//
	// R66c: берём СНИМКИ сессий, а не общие указатели. GetAll() возвращал
	// *types.Session, которые параллельно мутирует SessionManager.Set под
	// своим мьютексом (BackendID/Model/...), поэтому чтение их полей здесь
	// было гонкой; см. также GetBackendID в session_manager.go.
	allSessions := p.sessionMgr.GetAllSnapshots()
	var evacuatedCount int

	for _, session := range allSessions {
		if session.BackendID != backendID {
			continue
		}

		// Ищем альтернативный healthy бэкенд для модели сессии
		altBackend := p.findHealthyBackendForModel(session.Model, backendID)
		if altBackend == "" {
			logger.Get().Warnw("evacuation: no alternative backend for session",
				"session_id", session.ID,
				"model", session.Model,
				"backend", backendID,
			)
			continue
		}

		// Обновляем привязку сессии
		p.sessionMgr.Set(session.ID, altBackend, session.Model, session.ClientName, session.ClientIP, session.UserAgent)
		evacuatedCount++

		logger.Get().Infow("evacuation: session reassigned",
			"session_id", session.ID,
			"from", backendID,
			"to", altBackend,
			"model", session.Model,
		)
	}

	// Принудительно сохраняем state
	if err := p.FlushState(); err != nil {
		logger.Get().Errorw("failed to flush state after evacuation", "backend", backendID, "error", err)
	}

	logger.Get().Infow("backend evacuation completed",
		"backend", backendID,
		"evacuated_sessions", evacuatedCount,
		"total_sessions", len(allSessions),
	)
	return evacuatedCount, nil
}

// findHealthyBackendForModel — находит healthy бэкенд с моделью, исключая указанный.
func (p *Proxy) findHealthyBackendForModel(model, excludeID string) string {
	p.mu.RLock()
	defer p.mu.RUnlock()

	var best string
	var bestLoad float64 = 2.0 // >1.0 значит не найден

	for id, state := range p.backends {
		if id == excludeID || backendDisabledGloballyState(state) || state.Backend.Status != types.StatusHealthy {
			continue
		}
		// R304: переезд сессии — это тоже «держать модель на узле». Донор свою
		// VRAM отдал мастеру (слои чужой модели), поэтому увезти работу на него
		// значит вернуть ровно тот конфликт, из-за которого вводятся роли.
		if p.cannotHostModelR304(id) {
			continue
		}

		// Проверяем, есть ли модель на бэкенде.
		// R66d (2026-09-22): читаем через снапшот — раньше указатель брался
		// из карты без блокировки, и range по RunningModels гонял с писателями
		// (heartbeat агента / updateRunningModelInMetrics).
		metrics, hasMetrics := p.metricsMgr.SnapshotBackendMetrics(id)
		if hasMetrics {
			found := false
			for _, rm := range metrics.Ollama.RunningModels {
				if rm.Name == model {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}

		maxReqs := state.Backend.EffectiveMaxConcurrentRequests()
		if maxReqs <= 0 {
			continue
		}

		load := float64(state.ActiveReqs) / float64(maxReqs)
		if load < bestLoad {
			bestLoad = load
			best = id
		}
	}

	return best
}

// RemoveBackend - удаление бэкенда с graceful drain активных запросов.
// Помечает бэкенд как Draining, ждёт завершения активных запросов (с таймаутом 30с),
// затем удаляет из backends, metrics и принудительно сохраняет state.json.
func (p *Proxy) RemoveBackend(backendID string) error {
	p.mu.Lock()
	state, exists := p.backends[backendID]
	if !exists {
		p.mu.Unlock()
		return fmt.Errorf("backend with ID %s not found", backendID)
	}

	// Помечаем как Draining — новые запросы не будут направляться
	oldStatus := state.Backend.Status
	state.Backend.Status = types.StatusDraining
	p.mu.Unlock()

	if oldStatus != types.StatusDraining {
		p.PublishEvent(types.Event{
			Type:      types.EventStatusChange,
			Timestamp: time.Now().UTC(),
			BackendID: backendID,
			Data: map[string]interface{}{
				"oldStatus": string(oldStatus),
				"newStatus": string(types.StatusDraining),
			},
		})
	}

	// Ждём завершения активных запросов с таймаутом.
	// Базовый таймаут 30 сек, но если StreamTimeout больше — используем его
	// чтобы не обрывать длительные streaming-соединения.
	drainTimeoutSec := 30
	if p.config.Balancing.StreamTimeout > drainTimeoutSec {
		drainTimeoutSec = p.config.Balancing.StreamTimeout
	}
	drainTimeout := time.After(time.Duration(drainTimeoutSec) * time.Second)
	drainTicker := time.NewTicker(200 * time.Millisecond)
	defer drainTicker.Stop()

drainLoop:
	for {
		select {
		case <-drainTimeout:
			state.mu.Lock()
			remaining := state.ActiveReqs
			state.mu.Unlock()
			logger.Get().Warnw("drain timeout reached, force-removing backend",
				"backend", backendID,
				"timeout_sec", drainTimeoutSec,
				"remaining_active_reqs", remaining,
			)
			break drainLoop
		case <-drainTicker.C:
			state.mu.Lock()
			active := state.ActiveReqs
			state.mu.Unlock()
			if active == 0 {
				logger.Get().Infow("all active requests drained, removing backend",
					"backend", backendID)
				break drainLoop
			}
		}
	}

	// Удаление бэкенда
	p.mu.Lock()
	delete(p.backends, backendID)
	p.mu.Unlock()

	// R91: каталог моделей удалённого бэкенда больше не нужен (а если запись
	// вернётся, каталог прочитается заново).
	p.modelCatalog.drop(backendID)

	p.metricsMgr.mu.Lock()
	delete(p.metricsMgr.metrics, backendID)
	p.metricsMgr.mu.Unlock()

	p.PublishEvent(types.Event{
		Type:      types.EventBackendRemove,
		Timestamp: time.Now().UTC(),
		BackendID: backendID,
		Data:      map[string]interface{}{},
	})

	// Немедленное сохранение state.json, чтобы удалённый бэкенд не восстановился при перезагрузке
	if err := p.FlushState(); err != nil {
		logger.Get().Errorw("failed to flush state after backend removal", "backend", backendID, "error", err)
	}

	logger.Get().Infow("backend removed and state flushed", "backend", backendID)

	// R78 (P3): состав бэкендов изменился — пересобираем раскладку по политике
	// (асинхронно, см. комментарий в AddBackend).
	p.schedulePlacementResync("backend removed")

	return nil
}

// MutateBackend — изменить поля записи бэкенда ПОД блокировками (p.mu + state.mu).
//
// ЗАЧЕМ ЭКСПОРТ. Тестовые стенды (internal/api) воспроизводят состояние живой
// стойки: «в state.json лежала завышенная вместимость», «владелец записи замолчал
// и должен быть вытеснен». Раньше такие тесты писали поля напрямую в указатель из
// GetBackend — без блокировки, и это ГОНКА: читатели (GetAllBackends, cluster
// state, каталог моделей, поллер метрик) берут p.mu+state.mu, а писатель не брал
// ничего. `go test -race ./internal/api` падал:
//
//	Write at ... TestR83_AgentRegister_AttachAdoptsCapacity (stale.MaxConcurrentReqs = 10)
//	Previous read at ... GetAllBackends
//	  ← balancer.(*Proxy).refreshStaleModelCatalogs ← AddBackend
//
// Предупреждение в GetAllBackends (backend_registry.go:460) описывает ровно этот
// класс ошибок: p.mu защищает КАРТУ, а не поля структуры.
//
// Мутация выполняется под state.mu, затем значения зеркалятся в p.config.Backends
// (источник истины, как в UpdateBackend), чтобы правка не потерялась при следующем
// FlushState/heartbeat.
func (p *Proxy) MutateBackend(backendID string, mutate func(b *types.Backend)) error {
	if p == nil || mutate == nil {
		return fmt.Errorf("mutate backend %s: nil proxy or callback", backendID)
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	state, exists := p.backends[backendID]
	if !exists || state == nil || state.Backend == nil {
		return fmt.Errorf("backend with ID %s not found", backendID)
	}

	state.mu.Lock()
	mutate(state.Backend)
	state.mu.Unlock()

	// Держим config согласованным: там же лежит запись, которую читают
	// перерегистрация/heartbeat/FlushState.
	for i := range p.config.Backends {
		if p.config.Backends[i].ID == backendID {
			p.config.Backends[i] = *state.Backend
			state.Backend = &p.config.Backends[i]
			break
		}
	}
	p.scheduleSave()
	return nil
}

// UpdateBackend - обновление бэкенда
func (p *Proxy) UpdateBackend(backendID string, updated types.Backend) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	state, exists := p.backends[backendID]
	if !exists {
		return fmt.Errorf("backend with ID %s not found", backendID)
	}

	currentStatus := state.Backend.Status
	currentActiveReqs := state.ActiveReqs

	updated.ID = backendID
	updated.Status = currentStatus

	// R65d (2026-09-20): записываем и в p.config.Backends — источник истины.
	//
	// Найденный дефект: здесь обновлялся ТОЛЬКО state.Backend, а
	// p.config.Backends оставался со старыми значениями. При этом именно
	// p.config.Backends — источник истины: в него пишут AddBackend (state.go:106),
	// RemoveBackend (state.go:148) и UpdateBackendStatus, а LoadState
	// восстанавливает состоян��е ИЗ него (state.go:76-92, перезаписывая
	// state.Backend указателем на элемент config). Из-за этого правки бэкенда
	// через PUT /api/v1/backends/{id} (в т.ч. host, port, token, лимиты и
	// только что добавленный merge-семантикой cppWorkerApiToken) терялись при
	// любом FlushState → LoadState: state.json содержал старые значения, и
	// указатель state.Backend переводился на них.
	//
	// Теперь ведём обе структуры согласованно: сначала config, затем
	// state.Backend указывает на актуальный элемент config — та же схема, что
	// в LoadState.
	configIdx := -1
	for i := range p.config.Backends {
		if p.config.Backends[i].ID == backendID {
			configIdx = i
			break
		}
	}
	if configIdx >= 0 {
		p.config.Backends[configIdx] = updated
		state.Backend = &p.config.Backends[configIdx]
	} else {
		// Бэкенд есть в runtime-состоянии, но отсутствует в config (например,
		// добавлен только через state). Сохраняем прежнее поведение и добавляем
		// его в config, чтобы дальнейшие FlushState/LoadState не теряли правки.
		p.config.Backends = append(p.config.Backends, updated)
		state.Backend = &p.config.Backends[len(p.config.Backends)-1]
	}
	state.ActiveReqs = currentActiveReqs

	p.scheduleSave()

	return nil
}

// GetBackend - получение бэкенда по ID
func (p *Proxy) GetBackend(backendID string) *types.Backend {
	p.mu.RLock()
	defer p.mu.RUnlock()

	if state, exists := p.backends[backendID]; exists {
		return state.Backend
	}
	return nil
}

// GetBackendSnapshot — КОПИЯ записи бэкенда под её замком (R493-12r-fix).
//
// ЗАЧЕМ ОТДЕЛЬНАЯ ФУНКЦИЯ. `GetBackend` отдаёт ЖИВОЙ указатель под `p.mu`
// (замок карты, а не записи). Читать поля такого указателя без `state.mu` нельзя:
// поллер обновляет идентичность воркера (12i) под `state.mu`, и `-race` честно
// показывает гонку. Живой факт (поймал CI, self-hosted Windows):
//
//	Write at ... setNonEmptyR493 <- applyWorkerIdentityR493 <- refreshWorkerIdentityR493
//	Previous read at ... (*types.Backend) через хелпер теста
//
// Поэтому читателям, которым нужен СНИМОК (а не право менять запись), — сюда:
// копия делается под `state.mu`, дальше это обычная структура без замков.
func (p *Proxy) GetBackendSnapshot(backendID string) (*types.Backend, bool) {
	if p == nil || backendID == "" {
		return nil, false
	}
	p.mu.RLock()
	state, exists := p.backends[backendID]
	p.mu.RUnlock()
	if !exists || state == nil || state.Backend == nil {
		return nil, false
	}
	state.mu.Lock()
	cp := *state.Backend
	state.mu.Unlock()
	return &cp, true
}

// GetBackendFreeSlots — возвращает количество свободных слотов backend'а
// (ЭФФЕКТИВНАЯ вместимость - ActiveReqs) для use в least_loaded selector'ах.
// Phase 8 Item 2 (2026-07-11): LoadProvider wire-up.
//
// Возвращает (freeSlots, ok). Если backend не найден, ok=false.
// Использует thread-safe reads: state.mu.Lock() для ActiveReqs.
func (p *Proxy) GetBackendFreeSlots(backendID string) (int, bool) {
	p.mu.RLock()
	state, exists := p.backends[backendID]
	p.mu.RUnlock()
	if !exists {
		return 0, false
	}
	state.mu.Lock()
	active := state.ActiveReqs
	max := state.Backend.EffectiveMaxConcurrentRequests()
	state.mu.Unlock()
	// R501 / аудит C-2/C-3: считается по ЭФФЕКТИВНОЙ вместимости (раньше — по
	// статике, и операторский лимит на этом пути не соблюдался). Трактовка чисел
	// одна — types.CapacityFromValueR501: «без лимита» (-1) и «не задано» (0) не
	// ограничивают; возвращаем большое число, чтобы selector не skip'ал.
	cap := types.CapacityFromValueR501(max)
	if cap.Unlimited || !cap.Known {
		return 1000, true
	}
	free := cap.Value - active
	if free < 0 {
		free = 0
	}
	return free, true
}

// GetAllBackends - получение всех бэкендов
//
// R66c (2026-09-22): копия структуры снимается под per-backend мьютексом.
//
// Было: только p.mu.RLock() вокруг `*state.Backend`. RLock защищает карту
// p.backends, но НЕ поля самой структуры: их пишут под state.mu
// (recordLatency в adaptive_timeout.go:159 пишет RuntimeRequestTimeout,
// agent_manager.go:40 — HasAgent, EvacuateBackend — Status). Из-за этого
// фоновый llamaCppMetricsPoller, который читает через GetAllBackends, гонял с
// обработкой запроса и с эвакуацией бэкенда. Порядок блокировок —
// p.mu → state.mu, как в filterBackendsByType (backend_type_filter.go:6-22).
func (p *Proxy) GetAllBackends() []types.Backend {
	p.mu.RLock()
	defer p.mu.RUnlock()

	backends := make([]types.Backend, 0, len(p.backends))
	for _, state := range p.backends {
		state.mu.Lock()
		backends = append(backends, *state.Backend)
		state.mu.Unlock()
	}
	return backends
}

// BackendExists - проверка существования бэкенда
func (p *Proxy) BackendExists(backendID string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()

	_, exists := p.backends[backendID]
	return exists
}

// UpdateBackendStatus - обновление статуса бэкенда
func (p *Proxy) UpdateBackendStatus(backendID string, status types.BackendStatus) {
	p.mu.Lock()

	if state, ok := p.backends[backendID]; ok {
		state.mu.Lock()
		oldStatus := state.Backend.Status
		if oldStatus != status {
			state.Backend.Status = status
		}
		// R46 (2026-08-19): фикс — LastHealthCheck обновлялся только
		// при restore из saved state (state.go:79), но никогда при
		// реальном health-check. В результате поле оставалось zero
		// value (`0001-01-01T00:00:00Z`) всегда, что ломало
		// /api/v1/backends и любую логику, проверяющую
		// "когда последний раз был health check". Теперь
		// UpdateBackendStatus (вызывается из health.checkBackend
		// после каждой проверки) обновляет timestamp тоже.
		state.Backend.LastHealthCheck = time.Now().UTC()
		state.mu.Unlock()

		if oldStatus != status {
			p.PublishEvent(types.Event{
				Type:      types.EventStatusChange,
				Timestamp: time.Now().UTC(),
				BackendID: backendID,
				Data: map[string]interface{}{
					"oldStatus": string(oldStatus),
					"newStatus": string(status),
				},
			})
		}
	}
	p.mu.Unlock()
}

// UpdateBackendAgentStatus - обновление флага активного агента
func (p *Proxy) UpdateBackendAgentStatus(backendID string, hasAgent bool) {
	p.mu.Lock()

	if state, ok := p.backends[backendID]; ok {
		state.mu.Lock()
		state.Backend.HasAgent = hasAgent
		state.Backend.LastAgentContact = time.Now()
		if hasAgent {
			// R91: агент на связи — якорь «молчания» снимаем (см.
			// ghost_backend_reaper.go).
			state.Backend.AgentSilentSince = nil
		}
		state.mu.Unlock()
	}
	p.mu.Unlock()
}

// UpdateBackendLimits — обновление runtime-лимитов бэкенда
func (p *Proxy) UpdateBackendLimits(backendID string, maxModels, maxConcurrentRequests int) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	state, exists := p.backends[backendID]
	if !exists {
		return fmt.Errorf("backend with ID %s not found", backendID)
	}

	// R501 / аудит S3 (C-4): поля бэкенда меняются под state.mu.
	//
	// БЫЛО: запись только под p.mu. Снимки читают state.Backend под state.mu
	// (см. контракт R493e), поэтому две разные блокировки на одни данные —
	// та же гонка, что закрывали в ListModels. Порядок локов в пакете:
	// p.mu → state.mu (обратного нет), поэтому берём state.mu внутри p.mu.
	state.mu.Lock()
	state.Backend.RuntimeMaxModels = maxModels
	state.Backend.RuntimeMaxConcurrentRequests = maxConcurrentRequests
	// R71 (2026-09-24): оператор явно задал лимит — снимаем признак «вместимость
	// от ноды», иначе EffectiveMaxConcurrentRequests() продолжил бы брать
	// MaxConcurrentReqs (n_parallel) и лимит оператора не действовал бы.
	state.Backend.RuntimeCapacityFromNode = false
	// Auto (0) is itself an operator decision. Without this flag the next
	// heartbeat would treat 0 as "no limit set" and write n_parallel=1 back,
	// collapsing two one-slot models to a single admission slot.
	state.Backend.RuntimeCapacityOperatorSet = true
	state.mu.Unlock()

	p.PublishEvent(types.Event{
		Type:      types.EventLimitsChange,
		Timestamp: time.Now().UTC(),
		BackendID: backendID,
		Data: map[string]interface{}{
			"maxModels":             maxModels,
			"maxConcurrentRequests": maxConcurrentRequests,
		},
	})

	p.scheduleSave()

	return nil
}

// scheduleRecoveryCheck - планирование проверки восстановления бэкенда
func (p *Proxy) scheduleRecoveryCheck(backendID string) {
	logger.Get().Infow("scheduled recovery check", "backend", backendID)
}

// Restart - инициирует перезапуск балансера через graceful shutdown
func (p *Proxy) Restart() error {
	logger.Get().Infow("restart triggered, flushing state and exiting")

	if err := p.FlushState(); err != nil {
		logger.Get().Errorw("failed to flush state during restart", "error", err)
	}

	time.Sleep(100 * time.Millisecond)

	os.Exit(0)
	return nil
}

// Agent V2 support methods

// FindBackendByHostPort — ищет ID бэкенда по (host, cppWorkerPort).
func (p *Proxy) FindBackendByHostPort(host string, cppWorkerPort int) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for id, state := range p.backends {
		b := state.Backend
		if b.Host == host && b.CppWorkerPort == cppWorkerPort && b.Type == types.BackendTypeLlamaCpp {
			return id
		}
	}
	return ""
}

// FindBackendByHostPortExcluding — ищет ID бэкенда по (host, cppWorkerPort),
// исключая бэкенд с ID == excludeID.
//
// Round 30 (2026-08-09): нужен для agent-register dedup. Если есть stale
// standalone бэкенд с тем же agentId, что и регистрирующийся агент, то
// FindBackendByHostPort может вернуть его (iteration order Go maps random).
// В этом случае existingID == req.AgentID → dedup path не срабатывает.
// Решение: ищем бэкенд с ТЕМИ ЖЕ (host, port), но с ДРУГИМ ID.
func (p *Proxy) FindBackendByHostPortExcluding(host string, cppWorkerPort int, excludeID string) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for id, state := range p.backends {
		if id == excludeID {
			continue
		}
		b := state.Backend
		if b.Host == host && b.CppWorkerPort == cppWorkerPort && b.Type == types.BackendTypeLlamaCpp {
			return id
		}
	}
	return ""
}

// AttachAgentToBackend — прикрепляет агента v2 к существующему бэкенду.
//
// R66d (2026-09-22): поля state.Backend пишем под state.mu (а не только под
// p.mu). Иначе получается разная дисциплина блокировок: GetClusterState
// копирует *state.Backend под state.mu, UpdateBackendAgentStatus пишет под
// p.mu+state.mu, а этот метод/agent_manager писали только под p.mu — и
// детектор гонок ловил
//
//	Write at agent_manager.go:40 (state.Backend.HasAgent, под p.mu)
//	Previous read at cluster_state.go:49 (*state.Backend, под state.mu)
//
// Порядок захвата всегда p.mu → state.mu.
// AdoptCapacityFromNode — R83 (2026-09-28): агент сообщил реальный n_parallel
// воркера, и балансер ОБЯЗАН его принять, а не воспроизводить собственное
// унаследованное значение.
//
// Зачем отдельный метод. Путь «агент прикрепился к уже зарегистрированному
// cppworker» (AttachAgentToBackend) исторически менял только HasAgent/AgentPort
// и не трогал вместимость. Из-за этого завышенное значение, однажды записанное в
// state.json старой сборкой (там создание бэкенда ставило константу 10),
// переживало и обновление образа, и рестарт: балансер загружал 10 из state.json,
// heartbeat отдавал 10 агенту, агент «применял» его и возвращал в следующей
// регистрации — самоподдерживающаяся петля.
//
// Ровно это наблюдалось на живой стойке (A10, 2026-09-28): в контейнере агента
// AGENT_MAX_CONCURRENT_REQUESTS=1, а /api/v1/backends отдавал 10 в трёх
// независимых запусках образа.
//
// Правило: узел — источник истины о своём n_parallel. Операторский троттлинг
// живёт отдельно (RuntimeMaxConcurrentRequests) и НЕ затирается: если он задан,
// метод только выравнивает runtime-значение, не меняя его смысла.
//
// reported <= 0 означает «агент не сообщил» → no-op.
func (p *Proxy) AdoptCapacityFromNode(backendID string, reported int) {
	if reported <= 0 {
		return
	}

	p.mu.Lock()
	state, ok := p.backends[backendID]
	if !ok {
		p.mu.Unlock()
		return
	}

	state.mu.Lock()

	// Операторский троттлинг — граница, которую узел не имеет права поднять.
	// R121 (2026-10-15): владелец значения различается по RuntimeCapacityFromNode:
	// если runtime-значение принадлежит УЗЛУ, повторная заявка узла имеет право
	// его обновить (иначе после рестарта балансера запись застревала на статике
	// конфига). Троттлинг оператора (runtime значение без владельца-ноды) не
	// перезаписывается — резолвер применит его сам как понижение.
	// Auto=0 is also operator-managed: heartbeat must not turn it into 1.
	operatorThrottle := state.Backend.RuntimeCapacityOperatorSet ||
		(state.Backend.RuntimeMaxConcurrentRequests > 0 && !state.Backend.RuntimeCapacityFromNode)

	// Заявка узла — ФАКТ о его способности, поэтому она фиксируется всегда, в
	// собственном поле (NodeClaimedCapacity). Оно переживает перезапуск балансера
	// и не путается ни со статикой конфига, ни с «эхом» собственного ответа.
	//
	// R501 / аудит C-1: подтверждение заявки обновляет отметку времени ВСЕГДА,
	// даже когда значение не изменилось: TTL считает возраст от последнего
	// подтверждения, а не от последнего изменения.
	claimedAt := time.Now().UTC()
	state.Backend.NodeClaimedAt = &claimedAt
	old := state.Backend.NodeClaimedCapacity
	if old == reported {
		// heartbeat раз в несколько секунд: подтверждение того же claim не
		// меняет решение и не должно писать INFO на каждый heartbeat. При
		// operatorThrottle=true раньше именно это забивало кольцевой буфер.
		if !operatorThrottle && !state.Backend.RuntimeCapacityFromNode {
			// Repair старых записей, где ownership потерялся, но claim уже тот же.
			state.Backend.MaxConcurrentReqs = reported
			state.Backend.RuntimeCapacityFromNode = true
			state.Backend.RuntimeMaxConcurrentRequests = reported
			state.mu.Unlock()
			p.mu.Unlock()
			logger.Get().Infow(i18n.T("balancer.backend_registry.adopt_capacity_info"),
				"backendId", backendID,
				"oldNodeClaim", old,
				"newNodeClaim", reported,
				"operatorThrottle", operatorThrottle)
			p.scheduleSave()
			return
		}
		state.mu.Unlock()
		p.mu.Unlock()
		return
	}
	state.Backend.NodeClaimedCapacity = reported
	if !operatorThrottle {
		state.Backend.MaxConcurrentReqs = reported
		state.Backend.RuntimeCapacityFromNode = true
		state.Backend.RuntimeMaxConcurrentRequests = reported
	}
	state.mu.Unlock()
	p.mu.Unlock()

	logger.Get().Infow(i18n.T("balancer.backend_registry.adopt_capacity_info"),
		"backendId", backendID,
		"oldNodeClaim", old,
		"newNodeClaim", reported,
		"operatorThrottle", operatorThrottle)

	p.scheduleSave()
}

// AdoptCppWorkerToken — R83 (2026-09-28): агент сообщил токен, который ждёт
// cppworker, и балансер обязан его сохранить.
//
// Зачем отдельный метод. В bundled-стеке Go-side регистрация cppworker выключена
// (CPPWORKER_REGISTER_DISABLE=true) и бэкенд создаёт агент. Токен умела отдавать
// только cppworker-регистрация (registerPayload.CppWorkerApiToken в
// cmd/cppworker/balancer_register.go), агент его не передавал. Поэтому при
// attach к существующему бэкенду Backend.CppWorkerApiToken оставался пустым, а
// proxyToCppWorker (R65d) при пустом токене УДАЛЯЕТ заголовок авторизации —
// «чтобы не отправлять чужой секрет». Итог: правка параметров модели из WebUI
// (/api/v1/gguf/backends/{id}/proxy/api/v1/cppworker/config/update) получала от
// cppworker 401 «invalid or missing API token», хотя токен задан во всех .env и
// одинаков во всех сервисах.
//
// reported == "" означает «агент не сообщил» → сохраняем прежнее значение
// (сборки агента без поля не должны стирать токен).
func (p *Proxy) AdoptCppWorkerToken(backendID, reported string) {
	reported = strings.TrimSpace(reported)
	if reported == "" {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	state, ok := p.backends[backendID]
	if !ok {
		return
	}

	state.mu.Lock()
	defer state.mu.Unlock()

	if state.Backend.CppWorkerApiToken == reported {
		return
	}

	logger.Get().Infow(i18n.T("balancer.backend_registry.adopt_token_info"),
		"backendId", backendID,
		"hadTokenBefore", state.Backend.CppWorkerApiToken != "")

	state.Backend.CppWorkerApiToken = reported
	p.scheduleSave()
}

// SetBackendRole — R118 (2026-10-14): роль бэкенда в раскладке слоёв
// (главный / донор / самодостаточный). Решение оператора, поэтому оно обязано
// ПЕРЕЖИТЬ рестарт балансера: живая проверка показала, что без сохранения роли
// терялись после перезапуска, и главный оставался без узлов (rpcEnabled=false).
// Отдельный метод, а не UpdateBackend: тот не пишет состояние на диск.
func (p *Proxy) SetBackendRole(backendID, role string) bool {
	if p == nil || backendID == "" {
		return false
	}
	p.mu.Lock()
	state, ok := p.backends[backendID]
	if !ok || state == nil || state.Backend == nil {
		p.mu.Unlock()
		return false
	}
	// R501 / аудит S3 (C-4): роль читают снимки под state.mu — пишем так же.
	state.mu.Lock()
	state.Backend.Role = role
	state.mu.Unlock()
	p.mu.Unlock()
	// R304: снимок ролей обновляем ЗДЕСЬ, сразу после записи роли. Иначе
	// предикат «донор не держит своих копий» отставал бы на тик гарда (15 с), и
	// в этом окне селектор мог выбрать новый донор исполнителем — ровно тот
	// живой дефект, ради которого правка.
	p.rebuildDonorIndexR304()
	// R349: роль определяет, ЧЬИ узлы раскладки нам нужны. Кэш проб не должен
	// держать вердикт по узлу, который только что вошёл в раскладку (или вышел):
	// иначе новый донор до истечения TTL (10 с) считался бы «как было».
	p.forgetRPCProbeCache()
	p.scheduleSave()
	return true
}

// SetBackendAssistantPolicyR1049 — пер-бэкендная политика строгого помощника.
// Как и роль, пишется под state.mu и сохраняется через scheduleSave.
func (p *Proxy) SetBackendAssistantPolicyR1049(backendID, policy string, at time.Time, by string) bool {
	if p == nil || backendID == "" {
		return false
	}
	p.mu.Lock()
	state, ok := p.backends[backendID]
	if !ok || state == nil || state.Backend == nil {
		p.mu.Unlock()
		return false
	}
	state.mu.Lock()
	state.Backend.AssistantPolicy = policy
	if at.IsZero() {
		state.Backend.AssistantPolicyAt = nil
	} else {
		t := at.UTC()
		state.Backend.AssistantPolicyAt = &t
	}
	state.Backend.AssistantPolicyBy = by
	// R1061: keep the unified runtime policy in sync with the legacy field.
	// Replace the pointer instead of mutating it: GetBackendSnapshot copies
	// the Backend struct shallowly, so an in-place mutation would race with
	// API/UI readers of the snapshot.
	var rp types.RuntimePolicy
	if state.Backend.RuntimePolicy != nil {
		rp = runtimePolicyCloneR1061(*state.Backend.RuntimePolicy)
	}
	rp.Version = types.RuntimePolicyVersion
	rp.AssistantPolicy = policy
	state.Backend.RuntimePolicy = &rp
	if at.IsZero() {
		state.Backend.RuntimePolicyAt = nil
	} else {
		t := at.UTC()
		state.Backend.RuntimePolicyAt = &t
	}
	state.Backend.RuntimePolicyBy = by
	state.mu.Unlock()
	p.mu.Unlock()
	p.scheduleSave()
	return true
}

// SetBackendBuildInfo — R867-fix: запись сборки llama.cpp под state.mu.
//
// ЗАЧЕМ. Тесты выставляли BuildInfo через живой указатель GetBackend без замка
// записи, а фоновый refreshStaleModelCatalogs/GetAllBackends читает её под
// state.mu — `-race` ловил гонку (CI: TestR862_BuildMismatchRejected). Запись
// обязана идти тем же замком, что и чтение снимков.
func (p *Proxy) SetBackendBuildInfo(backendID, buildInfo string) bool {
	if p == nil || backendID == "" {
		return false
	}
	p.mu.RLock()
	state, ok := p.backends[backendID]
	p.mu.RUnlock()
	if !ok || state == nil || state.Backend == nil {
		return false
	}
	state.mu.Lock()
	state.Backend.BuildInfo = buildInfo
	state.mu.Unlock()
	p.scheduleSave()
	return true
}

// SetBackendModelSlots — R83 (2026-09-29): записать фактические слоты модели.
//
// Отдельный сеттер, а не правка MaxConcurrentReqs: MaxConcurrentReqs — статическая
// вместимость, и её каждые 30 секунд переписывает перерегистрация агента (значение
// из AGENT_MAX_CONCURRENT_REQUESTS). Из-за этого авто-значение из слотов модели не
// выживало: poller ставил 2, ближайший heartbeat возвращал 1 — воспроизведено на
// живом стенде. RuntimeModelSlots хранит ФАКТ и агентом не трогается, а итоговую
// вместимость считает EffectiveMaxConcurrentRequests() (факт, ограниченный
// операторским лимитом).
//
// R117 (2026-10-14): slots == 0 — это СБРОС, а не «нечего записывать». Загруженной
// модели со слотами нет (выгружена / грузится / узел не отдал max_slots), значит
// прежнее значение недействительно. Без сброса балансер жил со слотами ПРЕДЫДУЩЕЙ
// модели: живой замер — unload после загрузки с max_slots=2 оставлял
// maxConcurrentRequests=2 при count=0 на узле, а после следующей загрузки с
// parallel=1 там же оставалось 1. То есть число было следом истории, а не фактом.
// Резолвер (types.ResolveCapacity) при slots == 0 отдаёт консервативную 1.
func (p *Proxy) SetBackendModelSlots(backendID string, slots int) {
	if slots < 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	state, ok := p.backends[backendID]
	if !ok {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()

	if state.Backend.RuntimeModelSlots == slots && len(state.Backend.RuntimeModelSlotsByModel) == 0 {
		return
	}
	state.Backend.RuntimeModelSlots = slots
	// R1071: scalar setter is an explicit backend-wide fact; drop any stale
	// per-model map so it cannot keep an old model's capacity alive.
	state.Backend.RuntimeModelSlotsByModel = nil
	p.scheduleSave()
}

// SetBackendModelSlotsByModel — R1071: сохранить слоты каждой загруженной
// модели. RuntimeModelSlots остаётся суммой для совместимого UI/API и общего
// admission-потолка; конкретная модель проверяется по своей записи.
func (p *Proxy) SetBackendModelSlotsByModel(backendID string, slots map[string]int) {
	p.mu.Lock()
	defer p.mu.Unlock()

	state, ok := p.backends[backendID]
	if !ok {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()

	clean := make(map[string]int, len(slots))
	sum := 0
	for model, n := range slots {
		if model == "" || n <= 0 {
			continue
		}
		clean[model] = n
		sum += n
	}
	if sum == 0 {
		clean = nil
	}
	if state.Backend.RuntimeModelSlots == sum && slotsEqualR1071(state.Backend.RuntimeModelSlotsByModel, clean) {
		return
	}
	state.Backend.RuntimeModelSlots = sum
	state.Backend.RuntimeModelSlotsByModel = clean
	p.scheduleSave()
}

func cloneModelSlotsR1071(src map[string]int) map[string]int {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]int, len(src))
	for model, n := range src {
		if model != "" && n > 0 {
			out[model] = n
		}
	}
	return out
}

func slotsEqualR1071(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for model, n := range a {
		if b[model] != n {
			return false
		}
	}
	return true
}

// AttachAgentToBackend — привязка агента к уже существующему бэкенду.
func (p *Proxy) AttachAgentToBackend(backendID, agentID string, agentPort int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	state, ok := p.backends[backendID]
	if !ok {
		return
	}
	state.mu.Lock()
	state.Backend.HasAgent = true
	state.Backend.AgentPort = agentPort
	state.Backend.AgentID = agentID
	state.AgentID = agentID
	state.Backend.LastAgentContact = time.Now()
	state.Backend.AgentSilentSince = nil // R91: агент на связи
	state.mu.Unlock()
}

// DetachAgentFromBackend — R118.10 (2026-10-14): узел ушёл, запись остаётся.
//
// ЗАЧЕМ. cppworker при штатной остановке (SIGTERM) делает best-effort
// `DELETE /api/v1/backends/{id}` (cmd/cppworker/balancer_register.go). Если у
// записи есть ЯВНАЯ роль в раскладке (main/donor/standalone) — это операторское
// решение, и удалять его вместе с остановленным узлом нельзя: «остановил узел,
// чтобы настроить» превращалось в «потерял роль и раскладку». Поэтому вместо
// удаления снимаем признак агента: запись остаётся в списке (со статусом
// offline), роль и раскладка целы, а вернувшийся агент прикрепится к той же
// записи (dedup по endpoint) и роль вернётся через roleForBackend.
//
// Возвращает true, если запись найдена и агент откреплён.
func (p *Proxy) DetachAgentFromBackend(backendID string) bool {
	if p == nil || backendID == "" {
		return false
	}
	p.mu.Lock()
	state, ok := p.backends[backendID]
	if !ok || state == nil || state.Backend == nil {
		p.mu.Unlock()
		return false
	}
	state.mu.Lock()
	state.Backend.HasAgent = false
	state.AgentID = ""
	state.Backend.Status = types.StatusOffline
	// Отсчёт «молчания» для авто-уборки начинается с этого момента; у записей с
	// ролью уборка выключена (ghost_backend_reaper), но якорь пусть будет честным.
	t := time.Now().UTC()
	state.Backend.AgentSilentSince = &t
	state.mu.Unlock()
	p.mu.Unlock()
	p.scheduleSave()
	return true
}

// MarkAgentContact — обновляет только LastAgentContact уже прикреплённого агента.// Round 13 (2026-07-10): используется в heartbeat-цикле после attach для
// лёжких обновлений (без race-condition на повторный attach).
// Если backendID не найден или agentID не совпадает с прикреплённым — no-op.
func (p *Proxy) MarkAgentContact(backendID, agentID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	state, ok := p.backends[backendID]
	if !ok {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.Backend.AgentID != "" && state.Backend.AgentID != agentID {
		return
	}
	state.Backend.LastAgentContact = time.Now()
	state.Backend.AgentSilentSince = nil // R91: агент на связи
}

// UpdateAgentPort — обновляет только AgentPort бэкенда.
// Round 14 (2026-07-10): используется в heartbeat handler для retrofit
// agentPort в cppworker-бэкенды, которые были созданы без знания про agent.
// Если agentPort = 0 — no-op (нельзя обнулить уже установленный).
func (p *Proxy) UpdateAgentPort(backendID string, agentPort int) {
	if agentPort <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	state, ok := p.backends[backendID]
	if !ok {
		return
	}
	state.mu.Lock()
	state.Backend.AgentPort = agentPort
	state.mu.Unlock()
}

// FindBackendByAgentID — ищет ID бэкенда по agentID (v2).
func (p *Proxy) FindBackendByAgentID(agentID string) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for id, state := range p.backends {
		if state.AgentID == agentID || state.Backend.AgentID == agentID {
			return id
		}
	}
	return ""
}

// TouchAgentContact — обновляет LastAgentContact для бэкенда.
func (p *Proxy) TouchAgentContact(backendID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	state, ok := p.backends[backendID]
	if !ok {
		return
	}
	state.mu.Lock()
	state.Backend.LastAgentContact = time.Now()
	state.Backend.AgentSilentSince = nil // R91: агент на связи
	state.mu.Unlock()
}
