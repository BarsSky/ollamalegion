package balancer

import (
	"sort"
	"strings"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// model_copy_window.go — R118.5 (2026-10-14): выбор КОПИИ модели с учётом
// окна клиента.
//
// ЖИВОЙ ДЕФЕКТ (нашла сценарная проверка на стенде). Одна и та же модель была
// загружена на двух бэкендах: на мастере с окном 32768 (16K на слот) и на доноре
// с окном 8192 (4K на слот). Клиент прислал num_ctx=8192. Балансер выбирал копию
// по «наименее загруженному» — донор простаивал, и запрос ушёл на НЕГО:
//
//	num_ctx decision backend=cppworker-cyborg-bundled-agent
//	окно модели суммарное/на клиента: total_n_ctx=8192 context_per_seq=4096
//	detected n_ctx mismatch loaded_n_ctx=4096 requested_n_ctx=8192
//	  → reload target 16384 → cppworker: 422 n_ctx_infeasible
//	клиент: +33 с и окно МЕНЬШЕ заготовленного оператором
//
// То есть подготовленная копия (32768 на мастере) игнорировалась в пользу копии,
// которая окно клиента не покрывает. Здесь — правило выбора:
//
//  1. сначала копии, чьё окно НА СЛОТ ≥ запрошенного клиентом (покрывают запрос);
//  2. внутри группы — главный бэкенд (мастер): его VRAM не занята отдачей слоёв
//     донору, и именно его готовил оператор;
//  3. затем — наименьшая загрузка, затем лучший score, затем меньший ID
//     (детерминизм: обход карты в Go случаен).
//
// Если НИ ОДНА копия окно не покрывает — берём копию с САМЫМ БОЛЬШИМ окном (а не
// самую свободную): рост окна — задача preflight-reload'а, и растить его дешевле
// от 16K, чем от 4K.

// modelCopyCandidate — кандидат-копия модели с известным окном на слот.
type modelCopyCandidate struct {
	ID     string
	PerSeq int
	Total  int
	Role   string
	// LoadRatio — занятость ИМЕННО этой модели, если воркер сообщил её
	// per-model слоты (R1096); иначе — общая занятость бэкенда. Для двух
	// моделей на одном бэкенде общий 1/2 не означает, что слот запрошенной
	// модели свободен.
	LoadRatio float64
	Score     float64
	// Busy — заняты ли слоты ИМЕННО этой модели на копии (R1096).
	Busy bool
}

// loadedPerSeqWindowFromCache — окно НА СЛОТ для модели по кэшу метрик.
// Возвращает 0, если модель в кэше не найдена.
//
// Логика та же, что в loadedPerSeqNCtx (num_ctx_resolver.go): сначала
// context_per_seq от cppworker, иначе делим суммарное окно на слоты. Отдельная
// функция нужна потому, что здесь мы читаем кэш ОДНИМ захватом metricsMgr.mu
// (внутри цикла по бэкендам) — вложенные RLock на том же мьютексе запрещены.
func (p *Proxy) loadedPerSeqWindowFromCache(backendID, modelName string) (perSeq, total int) {
	if p == nil || p.metricsMgr == nil || backendID == "" {
		return 0, 0
	}
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()
	lm := p.metricsMgr.llamaMetrics[backendID]
	if lm == nil {
		return 0, 0
	}
	for _, m := range lm.LoadedModels {
		if modelName != "" && m.Name != modelName &&
			!containsFold(m.Name, modelName) && !containsFold(modelName, m.Name) {
			continue
		}
		if m.ContextLength <= 0 {
			continue
		}
		total = m.ContextLength
		if m.ContextPerSeq > 0 {
			return m.ContextPerSeq, total
		}
		if m.MaxSlots > 1 {
			return cppbackend.ContextPerSlot(m.ContextLength, m.MaxSlots), total
		}
		if m.Parallel > 1 {
			return cppbackend.ContextPerSlot(m.ContextLength, m.Parallel), total
		}
		return m.ContextLength, total
	}
	return 0, 0
}

// collectModelCopyCandidates — какие бэкенды ГОТОВЫ принять запрос к этой модели
// (модель загружена, бэкенд healthy, лимиты и загрузка позволяют).
//
// Фильтры намеренно те же, что у findLeastLoadedBackendWithModel: иначе
// «предпочтение по окну» отдавало бы запрос узлу, который текущий код считает
// непригодным (перегружен, воркер группы раскладки и т.п.).
func (p *Proxy) collectModelCopyCandidates(modelName string, exclude map[string]bool, allowedTypes []types.BackendType) []modelCopyCandidate {
	if p == nil || modelName == "" {
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()

	out := make([]modelCopyCandidate, 0, len(p.backends))
	for id, state := range p.backends {
		// R304: сюда же донор — его VRAM отдана мастеру, свои копии ему нельзя.
		if p.cannotHostModelR304(id) {
			continue
		}
		if exclude != nil && exclude[id] {
			continue
		}
		// R403.2: выключенный оператором бэкенд не участвует и в выборе «копии
		// под окно». Живой дефект: тумблер «не использовать бэкенд» не действовал
		// на смешанном пути (/api/chat → selectBackendPreferWindow → этот
		// коллектор), выключенный узел продолжал обслуживать запросы, а очередь
		// ожидания бэкенда не могла включиться.
		if isDisabledBackendState(state) {
			continue
		}
		if !isBackendTypeAllowed(normalizeBackendType(state.Backend.Type), allowedTypes) {
			continue
		}
		if state.Backend.Status != types.StatusHealthy {
			continue
		}
		if !p.checkResourceLimitsLocked(id) {
			continue
		}
		state.mu.Lock()
		active := state.ActiveReqs
		maxReqs := state.Backend.EffectiveMaxConcurrentRequests()
		modelActive, modelMax := state.usageForModelR1071(modelName)
		role := state.Backend.Role
		state.mu.Unlock()
		if maxReqs <= 0 {
			continue
		}
		loadRatio := float64(active) / float64(maxReqs)
		if modelMax > 0 {
			loadRatio = float64(modelActive) / float64(modelMax)
		}
		metrics, hasMetrics := p.metricsMgr.SnapshotBackendMetrics(id)
		if !hasMetrics || !p.backendHasModel(metrics, modelName) {
			continue
		}
		perSeq, total := p.loadedPerSeqWindowFromCache(id, modelName)
		out = append(out, modelCopyCandidate{
			ID:        id,
			PerSeq:    perSeq,
			Total:     total,
			Role:      strings.TrimSpace(role),
			LoadRatio: loadRatio,
			Score:     p.calculateScore(id),
			Busy:      modelMax > 0 && modelActive >= modelMax,
		})
	}
	return out
}

// selectModelCopyForWindow — выбрать копию модели под окно клиента.
//
// Возвращает (backendID, причина для лога). Пустая строка — решать прежним
// способом (например, когда ни одна копия ещё не загружена).
func (p *Proxy) selectModelCopyForWindow(modelName string, requestedNCtx int, exclude map[string]bool, allowedTypes []types.BackendType) (string, string) {
	if p == nil || modelName == "" || requestedNCtx <= 0 {
		return "", ""
	}
	cands := p.collectModelCopyCandidates(modelName, exclude, allowedTypes)
	if len(cands) == 0 {
		return "", ""
	}

	covering := make([]modelCopyCandidate, 0, len(cands))
	for _, c := range cands {
		if c.PerSeq > 0 && c.PerSeq >= requestedNCtx {
			covering = append(covering, c)
		}
	}
	pool := covering
	reason := "копия покрывает окно клиента"
	if len(pool) == 0 {
		// Никто не покрывает: берём САМОЕ БОЛЬШОЕ окно (растить его дешевле),
		// а не самую свободную копию.
		pool = cands
		reason = "ни одна копия не покрывает окно клиента — берём копию с самым большим окном"
	}

	sort.SliceStable(pool, func(i, j int) bool {
		a, b := pool[i], pool[j]
		if len(covering) == 0 && a.PerSeq != b.PerSeq {
			// Никто не покрывает — решает размер окна.
			return a.PerSeq > b.PerSeq
		}
		// R910: сначала свободная/менее загруженная копия — «подходящий
		// свободный бэкенд» важнее роли. Роль main — только tie-break при
		// равной загрузке, иначе занятый main заставлял ждать, пока рядом
		// простаивает покрывающая копия.
		if a.LoadRatio != b.LoadRatio {
			return a.LoadRatio < b.LoadRatio
		}
		aMain := a.Role == types.BackendRoleMain
		bMain := b.Role == types.BackendRoleMain
		if aMain != bMain {
			return aMain
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		return a.ID < b.ID
	})

	best := pool[0]
	if best.Role == types.BackendRoleMain {
		reason += " (главный бэкенд)"
	}
	return best.ID, reason
}

// loadedCopyCoversWindowR910 — есть ли на кластере загруженная копия модели,
// чьё окно на слот покрывает запрос. Нужна политике ёмкости: подходящая
// занятая копия → очередь, а не вторая загрузка. Использует тот же коллектор
// кандидатов, что и выбор бэкенда (health/лимиты/донор/тип учитываются).
func (p *Proxy) loadedCopyCoversWindowR910(modelName string, requestedNCtx int) bool {
	if p == nil || modelName == "" || requestedNCtx <= 0 {
		return false
	}
	for _, c := range p.collectModelCopyCandidates(modelName, nil, nil) {
		if c.PerSeq > 0 && c.PerSeq >= requestedNCtx {
			return true
		}
	}
	return false
}

// allCoveringCopiesBusyR1094 — есть ли покрывающая окно копия и заняты ли ВСЕ
// такие копии. Пока хотя бы у одной подходящей копии есть свободный слот,
// вторая загрузка не нужна; если все покрывающие копии загружены полностью,
// R1094 разрешает R659 поднять вторую копию (с учётом R817 fit_only/never/always
// и свободной VRAM выбранного узла).
func (p *Proxy) allCoveringCopiesBusyR1094(modelName string, requestedNCtx int) bool {
	if p == nil || modelName == "" || requestedNCtx <= 0 {
		return false
	}
	found := false
	for _, c := range p.collectModelCopyCandidates(modelName, nil, nil) {
		if c.PerSeq <= 0 || c.PerSeq < requestedNCtx {
			continue
		}
		found = true
		if !c.Busy {
			return false // есть свободный слот ИМЕННО этой модели на подходящей копии
		}
	}
	return found
}

// modelCopyCoversWindow — покрывает ли ЗАГРУЖЕННАЯ на бэкенде копия модели
// запрошенное клиентом окно (сравнение по окну НА СЛОТ).
func (p *Proxy) modelCopyCoversWindow(backendID, modelName string, requestedNCtx int) bool {
	if requestedNCtx <= 0 {
		return true
	}
	perSeq, _ := p.loadedPerSeqWindowFromCache(backendID, modelName)
	return perSeq >= requestedNCtx
}

// preferPlacementOverUnfitCopyR869 — если выбранная копия НЕ покрывает окно
// клиента, спросить соседние узлы (R293), прежде чем растить окно на выбранном.
//
// ЖИВОЙ ДЕФЕКТ (A10-126). На узле-владельце модель загружена с окном меньше
// запрошенного и физически больше не влезает (VRAM занята соседней моделью:
// 43/64 слоя). Соседний узел свободен, файл модели у него есть, окно вмещает.
// Балансер всё равно выбирал владельца — и отвечал 503 «окно не вырастет»,
// хотя обслужить запрос было где.
//
// ПОЧЕМУ ОТДЕЛЬНАЯ ФУНКЦИЯ. Правило «выбранная копия не покрывает окно → ищи
// размещение» должно быть ОДНО для всех путей выбора: llama.cpp-обработчики,
// Ollama-поверхность (mixed mode) и резервный «живой опрос» (R303). До R869 оно
// стояло только в одном месте (llama.cpp-путь, ветка кэша), а на Ollama-
// поверхности и в живом опросе отсутствовало — один и тот же стенд вёл себя
// по-разному в зависимости от того, какой поверхностью пришёл клиент.
//
// Возвращает выбранный узел: либо исходный (переезд не нужен/невозможен), либо
// альтернативный, который загрузит модель с нужным окном.
func (p *Proxy) preferPlacementOverUnfitCopyR869(model string, requestedNCtx int, chosen string) string {
	if p == nil || chosen == "" || requestedNCtx <= 0 {
		return chosen
	}
	if p.modelCopyCoversWindow(chosen, model, requestedNCtx) {
		return chosen
	}
	if alt, reason := p.findPlacementOverReloadR293(model, requestedNCtx, chosen); alt != "" {
		logPlacementOverReloadR293(model, chosen, alt, reason, requestedNCtx)
		return alt
	}
	return chosen
}

// selectBackendPreferWindow — выбор бэкенда с учётом окна клиента: если среди
// УЖЕ загруженных копий есть покрывающая запрос — берём её, иначе прежний путь.
//
// Нужен там, где бэкенд выбирается ДО llama.cpp-транспорта (Ollama-поверхность:
// ServeHTTP → selectBackend). OpenAI-поверхность выбирает бэкенд в
// llamacpp_handlers_inference.go (selectLlamaCppBackendForModelWithNCtx).
func (p *Proxy) selectBackendPreferWindow(model string, bt types.BackendType, requestedNCtx int) string {
	if p != nil && requestedNCtx > 0 && model != "" {
		if id, why := p.selectModelCopyForWindow(model, requestedNCtx, nil, p.getAllowedTypesList(bt)); id != "" {
			// R869: копия может НЕ покрывать окно — тогда сначала размещение на
			// свободном узле, и только если его нет, рост на выбранном.
			id = p.preferPlacementOverUnfitCopyR869(model, requestedNCtx, id)
			logger.Get().Infow(i18n.T("balancer.model_copy_window.select_backend_info"),
				"model", model, "backend", id, "requested_n_ctx", requestedNCtx, "reason", why)
			return id
		}
		// R303 (D4): кэш метрик не знает НИ ОДНОЙ копии — это не значит, что
		// модели нигде нет: свежая загрузка на другом узле видна поллеру через
		// ~30 c. Спрашиваем живой кластер, иначе запрос уходит на пустой узел,
		// preflight планирует загрузку с нуля и клиент ждёт минуты, получая
		// 503 «being reloaded … (loaded=0)» при живой модели рядом.
		if alt, perSeq, ok := p.findLiveLoadedCopyR303(model, requestedNCtx, nil); ok {
			logger.Get().Infow("R303: выбран узел с уже загруженной копией (живой опрос)",
				"model", model, "backend", alt,
				"loaded_per_seq", perSeq, "requested_n_ctx", requestedNCtx)
			// R869: тот же вопрос, что и в ветке кэша — покрывает ли найденная
			// живая копия окно; если нет, ищем размещение.
			return p.preferPlacementOverUnfitCopyR869(model, requestedNCtx, alt)
		}
	}
	return p.selectBackend(model, bt, false)
}

// selectLlamaCppBackendForModelWithNCtx — то же, что selectLlamaCppBackendForModel,
// но с окном клиента: при нескольких ГОТОВЫХ копиях предпочитается та, что
// покрывает запрошенное окно (см. model_copy_window.go).
//
// Группы репликации не трогаем: у них собственный учёт инстансов и счётчик
// выбора (Select меняет состояние), поэтому для моделей группы работает прежний
// путь целиком.
func (lr *LlamaCppRouter) selectLlamaCppBackendForModelWithNCtx(model string, requestedNCtx int) string {
	if lr == nil || lr.proxy == nil || model == "" || requestedNCtx <= 0 {
		if lr == nil {
			return ""
		}
		return lr.selectLlamaCppBackendForModel(model)
	}
	if lr.proxy.replicationSelector != nil && lr.proxy.replicationSelector.IsGroupModel(model) {
		return lr.selectLlamaCppBackendForModel(model)
	}
	allowed := lr.proxy.getAllowedTypesList(types.BackendTypeLlamaCpp)
	if id, why := lr.proxy.selectModelCopyForWindow(model, requestedNCtx, nil, allowed); id != "" {
		// R293 (2026-10-29): если выбранная копия НЕ покрывает окно клиента, то
		// прежний путь означал «перезагрузить модель ЗДЕСЬ» — в том числе когда
		// на этом узле идёт чужой стрим, и он обрывался с «upstream completion».
		// R869: та же проверка вынесена в общую функцию и применяется ещё и на
		// Ollama-поверхности и в ветке живого опроса (R303) — раньше три пути
		// выбора отвечали на этот вопрос по-разному.
		id = lr.proxy.preferPlacementOverUnfitCopyR869(model, requestedNCtx, id)
		logger.Get().Infow(i18n.T("balancer.model_copy_window.llamacpp_info"),
			"model", model, "backend", id, "requested_n_ctx", requestedNCtx, "reason", why)
		return id
	}
	// R303 (D4): копий в кэше нет — спрашиваем живой кластер, где модель уже
	// загружена. Иначе выбор падает на пустой узел, и preflight грузит модель
	// с нуля вместо того, чтобы обслужить её там, где она живая (двухузловой
	// стенд: донор держал gemma, мастер получил 5 минут ожидания и ложное
	// «(loaded=0)»).
	if alt, perSeq, ok := lr.proxy.findLiveLoadedCopyR303(model, requestedNCtx, nil); ok {
		logger.Get().Infow("R303: выбран узел с уже загруженной копией (живой опрос)",
			"model", model, "backend", alt,
			"loaded_per_seq", perSeq, "requested_n_ctx", requestedNCtx)
		return lr.proxy.preferPlacementOverUnfitCopyR869(model, requestedNCtx, alt)
	}
	return lr.selectLlamaCppBackendForModel(model)
}
