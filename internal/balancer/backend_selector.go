package balancer

import (
	"time"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// getAllowedTypesList преобразует одиночный BackendType в список.
// Если bt пустой — возвращает типы из OperatingMode (обратная совместимость).
func (p *Proxy) getAllowedTypesList(bt types.BackendType) []types.BackendType {
	if bt != "" {
		return []types.BackendType{bt}
	}
	return p.getDefaultAllowedTypes()
}

// getDefaultAllowedTypes возвращает допустимые типы бэкендов на основе OperatingMode.
// Используется когда явный BackendType не передан (обратная совместимость).
//
// R-Image (2026-09-27): image_cpp СОЗНАТЕЛЬНО исключён из списка «по умолчанию».
// R-Media (2026-11-25): media_gen — по той же причине.
// R853 (2026-12-04): trainer — тоже: текстовый запрос не должен уходить на
// контроль-плоскость обучения (там нет ни модели, ни /api/generate).
//
// Инвариант: image-, media- и trainer-бэкенды достижимы ТОЛЬКО по явному
// признаку запроса (endpoint /v1/images/*, /sdapi/v1/*, /api/image/* или префикс
// модели sd:; для медиа — /v1/media/* и /api/media/*; для обучения —
// /v1/train/* и /api/train/*), который всегда даёт bt == нужному типу →
// getAllowedTypesList вернёт ровно {image_cpp}, {media_gen} или {trainer}. Если
// же тип не определён (bt == "", типичный случай текстового /api/generate в
// смешанном режиме), в списке допустимых не должно быть этих типов: иначе
// текстовый запрос мог бы уйти на генеративный бэкенд (например, если тот
// единственный здоровый или получил лучший score по ресурсам).
func (p *Proxy) getDefaultAllowedTypes() []types.BackendType {
	allowed, ok := types.ModeBackendTypes[p.config.Balancing.OperatingMode]
	if !ok || len(allowed) == 0 {
		// Неизвестный режим — разрешаем оба текстовых типа для обратной совместимости
		return []types.BackendType{types.BackendTypeOllama, types.BackendTypeLlamaCpp}
	}
	textTypes := make([]types.BackendType, 0, len(allowed))
	for _, t := range allowed {
		if t == types.BackendTypeImage || t == types.BackendTypeMedia || t == types.BackendTypeTrainer || t == types.BackendTypeUnimate {
			continue
		}
		textTypes = append(textTypes, t)
	}
	if len(textTypes) == 0 {
		// Режим, в котором вообще нет текстовых типов (на будущее) — не
		// превращаем список в пустой: пустой allowedTypes означает «разрешено всё».
		return []types.BackendType{types.BackendTypeImage}
	}
	return textTypes
}

// isBackendTypeAllowed проверяет, разрешён ли тип бэкенда в списке allowedTypes.
// Если allowedTypes пустой — разрешены все типы (обратная совместимость).
func isBackendTypeAllowed(bt types.BackendType, allowedTypes []types.BackendType) bool {
	if len(allowedTypes) == 0 {
		return true
	}
	for _, at := range allowedTypes {
		if bt == at {
			return true
		}
	}
	return false
}

// imageGateBlocksTextBackend — R-Image Phase 6 (2026-10-02): не выбирать
// ТЕКСТОВЫЙ бэкенд на GPU, где image-генерация держит эксклюзивный лок.
//
// ПОЧЕМУ ИМЕННО ЗДЕСЬ И ПОЧЕМУ ТАК. Политика exclusive (дефолт) означает «во
// время генерации карта принадлежит image». Реализовано это ДВУМЯ частями:
//  1. image-запросы берут лок на время генерации (image_resources.go);
//  2. текстовый КАНДИДАТ на занятой карте просто не выбирается — минимальный
//     хук в функциях выбора, без блокирующих примитивов.
//
// ЧЕГО ХУК НЕ ДЕЛАЕТ: не держит текстовый запрос в глубине (это опасно: лок под
// p.mu/селектором = риск дедлока и остановки всего трафика). Если подходящих
// кандидатов не осталось, запрос уходит в существующую admission-очередь
// (unified_queue.go) и ждёт освобождения слота там; по истечении лимита
// клиент получает 503 + Retry-After.
//
// ЛИМИТ ЭТОГО ОЖИДАНИЯ (Phase 6 follow-up, 2026-10-02): когда единственная
// причина отсутствия кандидата — именно image-лок, ожидание ограничивается
// balancing.image.queueWaitTimeoutSec, а не LB_ADMISSION_WAIT_SEC (см.
// imageLockWaitCap). Для остальных причин (нет здоровых бэкендов, нет модели,
// обычная перегрузка слотов) поведение не меняется.
//
// image-бэкенды хук не трогает: для них всегда false (иначе exclusive
// заблокировал бы саму генерацию).
func (p *Proxy) imageGateBlocksTextBackend(state *BackendState) bool {
	if !p.imageLockBlocksTextBackend(state) {
		return false
	}
	p.imageRes.noteTextSlotWithheld()
	return true
}

// imageLockBlocksTextBackend — тот же предикат, но БЕЗ счётчика.
//
// ЗАЧЕМ РАЗДЕЛЕНИЕ: детектор «единственная причина — image-лок» (см.
// imageLockWaitCap) обязан спрашивать ровно то же условие, но он не «пропускает
// кандидата» — считать его в text_slots_withheld_total значило бы надувать
// метрику выбора несуществующими событиями.
func (p *Proxy) imageLockBlocksTextBackend(state *BackendState) bool {
	if p == nil || state == nil || state.Backend == nil {
		return false
	}
	res := p.imageRes
	if res == nil {
		return false
	}
	if normalizeBackendType(state.Backend.Type) == types.BackendTypeImage {
		return false
	}
	if state.Backend.Status == types.StatusOffline {
		return false
	}
	// GPU-индекс: (host, индекс) обеих сторон. Если индекс неизвестен ХОТЯ БЫ у
	// одной из сторон (в том числе при nil у текстового бэкенда — именно так
	// выглядит «неизвестно» после R-Image follow-up), gpuLockHeldFor блокирует
	// весь хост — консервативно, см. locksConflict.
	idx, known := state.Backend.EffectiveGPUIndex()
	return res.gpuLockHeldFor(state.Backend.Host, gpuRef{index: idx, known: known})
}

// imageLockWaitCap — предел ожидания слота для текстового запроса, когда
// единственная причина отсутствия кандидата — активный image-лок.
//
// ЧТО ЗНАЧИТ «ЕДИНСТВЕННАЯ ПРИЧИНА» (и почему проверок ровно столько):
//   - у модели есть кандидаты (expandCandidates — тот же отбор, что в
//     selectBackend: healthy, известная/загружаемая модель, живые лимиты);
//   - НИ ОДНОГО кандидата в группах P1 (модель загружена) и P2 (модель
//     загружается) — эти две группы селектор отдаёт, НЕ применяя хук Phase 6,
//     значит их наличие означало бы, что кандидат есть и без лока, то есть
//     причина не в нём;
//   - у КАЖДОГО оставшегося кандидата ЕСТЬ свободный слот (иначе причина
//     ожидания — ёмкость, то есть обычная перегрузка: лок лишь совпал с ней);
//   - КАЖДЫЙ оставшийся кандидат заблокирован image-локом.
//
// Возвращает (лимит, true), только если все условия выполнены.
func (p *Proxy) imageLockWaitCap(model string, bt types.BackendType) (time.Duration, bool) {
	if p == nil || p.imageRes == nil {
		return 0, false
	}
	candidates := p.expandCandidates(model, p.getAllowedTypesList(bt))
	if len(candidates) == 0 {
		return 0, false
	}
	blocked := 0
	for _, group := range candidates {
		if group.Priority == 1 || group.Priority == 2 {
			return 0, false
		}
		for _, backendID := range group.BackendIDs {
			state := p.backends[backendID]
			if state == nil || !p.imageLockBlocksTextBackend(state) {
				return 0, false
			}
			if !p.backendHasFreeSlot(state) {
				return 0, false
			}
			blocked++
		}
	}
	if blocked == 0 {
		return 0, false
	}
	wait := time.Duration(p.imageRes.settings().EffectiveQueueWaitTimeout()) * time.Second
	if wait <= 0 {
		return 0, false
	}
	return wait, true
}

// backendHasFreeSlot — есть ли на бэкенде свободный слот.
//
// Правило то же, что у tryAcquireSlot: EffectiveMaxConcurrentRequests против
// ActiveReqs (<= 0 = лимита нет → слот есть всегда).
func (p *Proxy) backendHasFreeSlot(state *BackendState) bool {
	if state == nil || state.Backend == nil {
		return false
	}
	state.mu.Lock()
	active := state.ActiveReqs
	state.mu.Unlock()
	maxReqs := state.Backend.EffectiveMaxConcurrentRequests()
	return maxReqs <= 0 || active < maxReqs
}

// selectBackend - выбор бэкенда для запроса (pre-step + 4 этапа = 5 шагов)
// bt — требуемый тип бэкенда (если пустой — определяется из OperatingMode)
// skipSyncLoad (variadic bool) — если true, пропускает P3 (Sync Model Load / warmup).
// Используется для read/mgmt endpoints (/api/show, /api/pull, /api/copy, ...),
// которым НЕ нужна загруженная модель — иначе balancer зависает на 10-30s
// timeout ожидая load (Round 22 BUG #1, 2026-08-03).
func (p *Proxy) selectBackend(model string, bt types.BackendType, skipSyncLoad ...bool) string {
	skipWarmup := false
	if len(skipSyncLoad) > 0 {
		skipWarmup = skipSyncLoad[0]
	}
	// RPC Module: Model Replication — если модель в группе репликации, выбираем из реплик
	if p.replicationSelector != nil {
		// R250: репликатор живёт отдельно от селектора и о флаге «не использовать»
		// не знает. Проверяем результат — иначе выключенный узел продолжал бы
		// получать запросы в обход всех фильтров ниже (это был бы тот же живой
		// дефект, только в другом месте).
		if selected := p.replicationSelector.Select(model); selected != "" && !p.backendDisabled(selected) {
			logger.Get().Infow("routed through model replication",
				"model", model, "backend", selected)
			return selected
		}
	}

	// R92 (S3): раскладка (sharded) — модель обслуживается логическим бэкендом,
	// и маршрутизируется только его мастер. Если группа не готова, функция
	// возвращает "" и запрос идёт обычным путём (честная деградация уже решена
	// политикой в ServeHTTP: 503 либо fallback=single).
	//
	// R250: мастер, исключённый оператором, запросов не получает (см. выше про
	// репликацию — та же причина).
	if master := p.shardedMasterForRequestR92(model, bt); master != "" && !p.backendDisabled(master) {
		return master
	}

	allowedTypes := p.getAllowedTypesList(bt)

	candidates := p.expandCandidates(model, allowedTypes)
	if len(candidates) == 0 {
		// R250: различить «нет здоровых» и «все выключены оператором». Без этого
		// 503 в логе не объясняет, что причину создал сам оператор галочкой.
		p.warnIfAllCandidatesDisabled(model, allowedTypes)
	}

	// 1. Model Affinity (LOADED) — P1
	// Выбираем лучший бэкенд по score среди loaded-кандидатов с loadRatio < threshold
	for _, group := range candidates {
		if group.Priority != 1 {
			break
		}
		// R911: leastconn — единый порядок и здесь: первый loaded-кандидат с
		// запасом слота (тот же порог loadThresholdR479), а не «максимальный
		// score». В unified ветка ниже не меняется.
		if selectionOrderModeR493() == selectionOrderLeastConnR493 {
			for _, backendID := range p.orderCandidatesForSelectionR493(group.BackendIDs, model) {
				state := p.backends[backendID]
				if state == nil {
					continue
				}
				state.mu.Lock()
				active, maxReqs := state.usageForModelR1071(model)
				state.mu.Unlock()
				loadRatio := 0.0
				if maxReqs > 0 {
					loadRatio = float64(active) / float64(maxReqs)
				}
				if loadRatio >= p.loadThresholdR479() {
					continue
				}
				if p.queueMgr != nil {
					p.queueMgr.addDispatchAffinity()
				}
				return backendID
			}
			continue
		}
		var bestBackendID string
		var bestScore float64 = -1
		for _, backendID := range group.BackendIDs {
			// R493 (2026-11-11): загрузка считается от ЭФФЕКТИВНОЙ вместимости.
			//
			// Живой дефект (второй стенд): мастер A10 держал одну генерацию при
			// заявленной вместимости 1 и 27B в памяти, а STATIC-лимит конфига у
			// него был 4. Коэффициент 1/4 = 0.25 проходил порог 0.8, загруженный
			// узел выигрывал у свободного A10 (20490 МБ VRAM, 0% GPU), и заявка
			// ждала освобождения слота до 300 с.
			//
			// EffectiveMaxConcurrentRequests — то же правило, по которому работают
			// tryAcquireSlot и очередь (R71): заявка узла, операторский лимит,
			// затем статика. Отсюда коэффициент и есть ответ «примет ли узел
			// запрос сейчас»: active >= effective даёт ratio >= 1 (порог 0.8 его
			// отсекает), а недогруженный узел со свободным слотом остаётся.
			state := p.backends[backendID]
			state.mu.Lock()
			active, maxReqs := state.usageForModelR1071(model)
			state.mu.Unlock()
			loadRatio := 0.0
			if maxReqs > 0 {
				loadRatio = float64(active) / float64(maxReqs)
			}
			if loadRatio >= p.loadThresholdR479() {
				continue
			}

			score := p.calculateScore(backendID)
			if score > bestScore {
				bestScore = score
				bestBackendID = backendID
			}
		}
		if bestBackendID != "" {
			p.queueMgr.addDispatchAffinity()
			return bestBackendID
		}
	}

	// 2. Model Warming (WARMING_UP) — P2
	for _, group := range candidates {
		if group.Priority != 2 {
			continue
		}
		for _, backendID := range group.BackendIDs {
			state := p.backends[backendID]
			state.mu.Lock()
			ws, exists := state.WarmingUpModels[model]
			state.mu.Unlock()

			if !exists {
				continue
			}
			eta := time.Until(ws.EstimatedReadyAt)
			syncTimeout := p.getModelLoadTimeout()
			if eta > 0 && eta < syncTimeout {
				start := time.Now()
				for time.Since(start) < syncTimeout {
					if p.checkModelReadyUnsafe(backendID, model) {
						p.queueMgr.addDispatchAffinity()
						return backendID
					}
					time.Sleep(500 * time.Millisecond)
				}
				logger.Get().Warnw("model warmup timeout", "backend", backendID, "model", model)
			}
		}
	}

	// 3b. R493/R553: НИ ОДИН узел с загруженной моделью не принимает сейчас —
	// выбираем свободный узел, где модель можно ПОДНЯТЬ, вместо очереди к
	// занятому. Загрузку выполнит существующий гейт R325 (ensureModelLoaded…)
	// на выбранном бэкенде; здесь важно только верно выбрать.
	//
	// R553 (F8, вторая половина): этап поднят ВЫШЕ P3, и это не перестановка ради
	// порядка. ИЗМЕРЕНО на этом коде: при включённом `SyncModelLoad.Enabled` P3
	// сначала инициирует прогрев и ждёт его синхронно `ModelLoadTimeout` (120 с по
	// умолчанию), и только потом управление доходило до 3b — то есть запрос
	// проводил две минуты на пути, где модель заведомо не успевает подняться
	// (живые cold-load 140–485 с), после чего всё равно выбирался свободный узел.
	// Теперь сначала выбираем узел (3b), а синхронный прогрев остаётся тем, чем он
	// и должен быть: путём для случая, когда свободного узла с файлом нет.
	//
	// Почему не полагаемся на этап 3 (SyncModelLoad) вовсе: тот ждёт загрузку
	// синхронно своим таймаутом и включается флагом конфигурации; на 27B-модели
	// (загрузка 140-260 с) он истекает и возвращает P4 — то есть очередь.
	//
	// Гейт автозагрузки соблюдается: этап работает только если загрузку вообще
	// разрешено инициировать запросом — async-автозагрузка (LB_AUTO_LOAD_ASYNC,
	// дефолт вкл.) либо синхронная (SyncModelLoad.Enabled). Иначе оператор прямо
	// запретил поднимать модели из запроса, и «свободный узел» превратился бы в
	// обход этого запрета.
	if !skipWarmup && (p.lbAutoLoadAsync || p.config.Balancing.SyncModelLoad.Enabled) {
		if free := p.pickLoadableFreeBackendR493(model, allowedTypes); free != "" {
			// Счётчик диспетчеризации — best-effort: в тестах и на «голом»
			// прокси менеджера очереди может не быть.
			if p.queueMgr != nil {
				p.queueMgr.addDispatchLoad()
			}
			// R813 (2026-11-30): как и pickLoadableFromCandidatesR493 — событие на
			// ПЕРЕХОД (выбрали другой узел), а не на каждый запрос. В прод-архиве
			// 12:47 эта строка повторялась ×215 при неизменном решении.
			if changedR813("stage3b_free:"+model, free) {
				logger.Get().Infow("R493: выбран свободный бэкенд под загрузку модели вместо очереди к занятому",
					"model", model, "backend", free, "async_autoload", p.lbAutoLoadAsync,
					"stage", "3b_before_p3")
			} else {
				logger.Get().Debugw("R493: свободный бэкенд под загрузку не изменился (R813)",
					"model", model, "backend", free, "async_autoload", p.lbAutoLoadAsync,
					"stage", "3b_before_p3")
			}
			return free
		}
	}

	// 3. Sync Model Load (запуск загрузки) — P3
	// Round 22 (2026-08-03): skip для read/mgmt endpoints — они НЕ требуют
	// загруженной модели. Без skip balancer зависает на 10-30s timeout
	// (warmup инициирует POST /load к cppworker, который для /api/show
	// бесполезен — endpoint работает с файлом на диске).
	if !skipWarmup && p.config.Balancing.SyncModelLoad.Enabled {
		for _, group := range candidates {
			if group.Priority != 3 {
				continue
			}
			// R248: порядок по пригодности VRAM. Живой дефект: Qwen3.8-27B
			// (≈15 ГБ) уходил на узел с 8 ГБ, хотя рядом был свободный 20 ГБ —
			// P3 брал первый попавшийся кандидат со свободным слотом.
			// R911: тот же шов порядка, что у свободного выбора; в unified это
			// прежний VRAM-fit, в leastconn — сначала менее занятые кандидаты.
			for _, backendID := range p.orderCandidatesForSelectionR493(group.BackendIDs, model) {
				if !p.canAcceptRequest(backendID) {
					continue
				}
				state := p.backends[backendID]
				if state == nil {
					continue
				}
				p.warmupModel(backendID, state.Backend.Host, state.Backend.OllamaPort, model)
				syncTimeout := p.getModelLoadTimeout()
				start := time.Now()
				for time.Since(start) < syncTimeout {
					if p.checkModelReadyUnsafe(backendID, model) {
						p.queueMgr.addDispatchAffinity()
						return backendID
					}
					time.Sleep(500 * time.Millisecond)
				}
				logger.Get().Warnw("sync model load timeout", "backend", backendID, "model", model)
			}
		}
	}

	// R553: здесь раньше стояла КОПИЯ этапа 3b. Она поднята выше P3 (см. блок
	// «3b. R493/R553» перед этапом 3): при включённом SyncModelLoad P3 сначала
	// ждал прогрев 120 с и только потом доходил сюда, то есть клиент платил две
	// минуты за путь, который всё равно заканчивался выбором свободного узла.
	// Копию не оставляем: два места с одной логикой разъезжаются (класс дефектов,
	// который собирал аудит).

	// 3c. R493 (11b-хвост, 2026-11-14): ХОЛОДНЫЙ СТАРТ — модель не загружена
	// НИГДЕ, значит этап 3b молчит (он работает только когда прогретая копия есть и
	// занята), и выбор падает в 4 (score по ресурсам). А score НЕ ЗНАЕТ МОДЕЛИ:
	// он не проверяет, есть ли на узле файл. Живой факт со стенда (образ
	// r261114-2356, после пересоздания воркера модель была выгружена):
	// запрос /api/chat выбрал cyborg (8 ГБ, файла модели там нет), авто-загрузка
	// провалилась, клиент получил 503 — при том что на мастере файл лежит.
	//
	// Здесь выбираем узел, где ФАЙЛ есть (findLeastLoadedBackendWithModelOnDisk:
	// тот же R91-источник, что у переезда и failover). Если каталог узлов не
	// опрошен или файла нет ни у кого — helper вернёт "", и поведение остаётся
	// прежним (score по ресурсам): выдумывать отказ там, где данных нет, нельзя.
	if model != "" {
		if id := p.findLeastLoadedBackendWithModelOnDiskForColdStart(model, allowedTypes); id != "" {
			if p.queueMgr != nil {
				p.queueMgr.addDispatchLoad()
			}
			logger.Get().Infow("R493: холодный старт — выбран узел, где файл модели есть на диске",
				"model", model, "backend", id)
			return id
		}
	}

	// 4. selectByResources (scoring v2) — P4 (FALLBACK)
	return p.selectByResources(allowedTypes, model)
}

// selectBackendExcluding - выбор бэкенда, исключая указанные
//
// R284 (2026-10-29): вызываем findBackendWithModelExcludingLocked, а НЕ публичную
// версию. Раньше здесь держался p.mu.RLock и вызывалась функция, которая берёт
// p.mu.RLock повторно — рекурсивный RLock, из-за которого под нагрузкой агентских
// метрик весь балансер вставал навсегда (см. lock_deadlock_r284_test.go).
func (p *Proxy) selectBackendExcluding(model string, exclude map[string]bool, bt types.BackendType) string {
	allowedTypes := p.getAllowedTypesList(bt)

	p.mu.RLock()

	if p.config.Balancing.ModelAffinity && model != "" {
		if backend := p.findBackendWithModelExcludingLocked(model, exclude, allowedTypes); backend != "" {
			p.mu.RUnlock()
			return backend
		}
	}
	p.mu.RUnlock()

	backend := p.selectByResourcesExcluding(exclude, allowedTypes, model)
	if backend == "" {
		// R299 (2026-10-29): не спамить этим предупреждением.
		//
		// Живой факт (стенд 793db393): ОДИН прогон дал 299 таких строк —
		// retry-цикл запроса зовёт селектор многократно, и каждая попытка писала
		// строку. Оператор прокручивал страницы одинаковых предупреждений и не
		// видел события, ради которого лог открывают. Первая строка проходит
		// всегда, подавленные считаются и показываются в следующей.
		if ok, dropped := noBackendLogR299.allow(model); ok {
			logger.Get().Warnw("no available backends with exclusions",
				"model", model, "excluded", len(exclude),
				"suppressed_since_last", dropped,
				"suppress_window_sec", int(noBackendLogR299.every.Seconds()))
		}
	}
	return backend
}

// selectBackendExcludingGatedR480 — P1-6 (R480): тот же отбор «исключая
// бэкенд», но с предикатом R459. Нужен обходным путям переезда (занятый слот,
// 503/failover): они выбирали копию ТОЛЬКО по загрузке, и живая сессия могла
// уехать на копию с меньшим окном, минуя гейт.
//
// Реализация через повторный отбор: кандидат, отклонённый предикатом,
// добавляется в исключения и отбор идёт заново. Так не дублируются десятки
// функций выбора (план рефакторинга, P2-13) и сохраняется вся существующая
// логика скоринга/типов/ресурсов.
//
// Ограничение повторов — 16: столько же, сколько maxRetries у вызывающих
// циклов; дальше отбор всё равно вернёт «нет кандидата».
func (p *Proxy) selectBackendExcludingGatedR480(
	model string, exclude map[string]bool, bt types.BackendType, gate func(string) bool,
) string {
	if gate == nil {
		return p.selectBackendExcluding(model, exclude, bt)
	}
	ex := make(map[string]bool, len(exclude)+4)
	for id, v := range exclude {
		ex[id] = v
	}
	for i := 0; i < 16; i++ {
		cand := p.selectBackendExcluding(model, ex, bt)
		if cand == "" {
			return ""
		}
		if gate(cand) {
			return cand
		}
		ex[cand] = true
	}
	return ""
}

// findBackendWithModelExcluding - поиск бэкенда с моделью, исключая указанные.
// Берёт p.mu.RLock сам: вызывать только когда лок НЕ удерживается.
func (p *Proxy) findBackendWithModelExcluding(modelName string, exclude map[string]bool, allowedTypes []types.BackendType) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.findBackendWithModelExcludingLocked(modelName, exclude, allowedTypes)
}

// findBackendWithModelExcludingLocked — тело поиска без захвата p.mu.
// ИНВАРИАНТ: вызывающий держит p.mu (RLock).
func (p *Proxy) findBackendWithModelExcludingLocked(modelName string, exclude map[string]bool, allowedTypes []types.BackendType) string {
	var bestBackendID string
	var bestScore float64 = -1

	for id, state := range p.backends {
		// R92 (S2): воркер логического бэкенда держит только часть слоёв
		// раскладки — как самостоятельная цель запроса он не годится. Его
		// обслуживает мастер группы (см. sharded_master.go).
		// R304: сюда же донор — его VRAM отдана мастеру, свои копии ему нельзя.
		if p.cannotHostModelR304(id) {
			continue
		}
		// R250 (2026-10-28): бэкенд исключён оператором («не использовать»).
		// Он остаётся в списке, в метриках и в раскладке, но целью ВЫБОРА не
		// становится — ровно этого оператор и просил (см. backend_disable.go).
		if isDisabledBackendState(state) {
			continue
		}
		if exclude[id] {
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

		metrics, hasMetrics := p.metricsMgr.SnapshotBackendMetrics(id)
		if !hasMetrics {
			continue
		}

		state.mu.Lock()
		active, maxReqs := state.usageForModelR1071(modelName)
		state.mu.Unlock()

		// Согласно документации: model affinity только при loadRatio < threshold
		threshold := p.config.Balancing.Prewarm.TriggerLoadThreshold
		if threshold <= 0 {
			threshold = 0.80
		}
		if maxReqs > 0 && float64(active)/float64(maxReqs) >= threshold {
			continue
		}

		// R318: фильтр по прогнозу — настройка (LB_PREDICTION_FILTER), а не
		// константа: тумблер в панели раньше принимался и молча не применялся.
		if predictedCriticalR318(state.Prediction.SecondsToCritical) {
			continue
		}

		if !p.backendHasModel(metrics, modelName) {
			continue
		}

		score := p.calculateScore(id)
		if score > bestScore {
			bestScore = score
			bestBackendID = id
		}
	}

	return bestBackendID
}

// modelIsRunningOnBackendUnsafe — проверяет, запущена ли модель на бэкенде (без блокировки)
func (p *Proxy) modelIsRunningOnBackendUnsafe(backendID, modelName string) bool {
	if modelName == "" {
		return false
	}
	metrics, ok := p.metricsMgr.SnapshotBackendMetrics(backendID)
	if !ok {
		return false
	}
	return p.backendHasModel(metrics, modelName)
}

// selectByResourcesExcluding - выбор по ресурсам с исключением бэкендов.
//
// R1120 (2026-12-25): необязательный model — модель запроса. Живой архив
// 07:18:56Z: после неудачного слота на cppworker-gpu (файл есть) fallback выбрал
// HOST-RTX-1, где файла НЕТ, начал там автозагрузку и вернул клиенту 404, хотя
// nodes_with_file=[cppworker-gpu, WIN-I9]. Здесь исключаем только доказанное
// отсутствие файла: если каталог узла прочитан без ошибки и файла в нём нет, а
// хотя бы у одного узла файл подтверждён, такой узел не может быть целью
// холодной загрузки. Неопрошенный каталог и «файла нет нигде» поведение НЕ
// меняют (без догадок). Без model (image/media/trainer/unimate-роутеры) — как
// раньше.
func (p *Proxy) selectByResourcesExcluding(exclude map[string]bool, allowedTypes []types.BackendType, modelOpt ...string) string {
	model := ""
	if len(modelOpt) > 0 {
		model = modelOpt[0]
	}
	p.mu.RLock()
	defer p.mu.RUnlock()

	filterFileAbsent := model != "" && p.modelFileKnownSomewhereUnderLockR1120(model)
	var bestBackend string
	var bestScore float64 = -1

	for id, state := range p.backends {
		// R92 (S2): воркер логического бэкенда держит только часть слоёв
		// раскладки — как самостоятельная цель запроса он не годится. Его
		// обслуживает мастер группы (см. sharded_master.go).
		// R304: сюда же донор — его VRAM отдана мастеру, свои копии ему нельзя.
		if p.cannotHostModelR304(id) {
			continue
		}
		// R250 (2026-10-28): бэкенд исключён оператором («не использовать»).
		// Он остаётся в списке, в метриках и в раскладке, но целью ВЫБОРА не
		// становится — ровно этого оператор и просил (см. backend_disable.go).
		if isDisabledBackendState(state) {
			continue
		}
		if exclude[id] {
			continue
		}
		if !isBackendTypeAllowed(normalizeBackendType(state.Backend.Type), allowedTypes) {
			continue
		}
		if state.Backend.Status != types.StatusHealthy {
			continue
		}
		// R1120: не отдаём узел с доказанно отсутствующим файлом, если файл
		// модели подтверждён на другом узле (иначе автозагрузка → 404).
		if filterFileAbsent && p.modelFileKnownAbsentUnderLockR1120(id, model) {
			continue
		}
		// Phase 6: хост занят image-генерацией (exclusive) — текстовый кандидат
		// не подходит, ждём освобождения в admission-очереди.
		if p.imageGateBlocksTextBackend(state) {
			continue
		}

		if !p.checkResourceLimitsLocked(id) {
			continue
		}

		state.mu.Lock()
		if state.ActiveReqs >= state.Backend.EffectiveMaxConcurrentRequests() {
			state.mu.Unlock()
			continue
		}
		state.mu.Unlock()

		score := p.calculateScore(id)
		if score > bestScore {
			bestScore = score
			bestBackend = id
		}
	}

	if bestBackend != "" {
		if p.config.Balancing.UseEnhancedScoring {
			p.queueMgr.addDispatchLoad()
		} else {
			p.queueMgr.addDispatchConfig()
		}
	}

	return bestBackend
}

// findLeastLoadedBackendWithModel — наименее загруженный узел, на котором модель
// УЖЕ загружена (R91, 2026-10-08).
//
// ЧЕМ ОТЛИЧАЕТСЯ ОТ findLessLoadedBackendWithModel. Тот тоже ищет минимум
// loadRatio, но при РАВНОЙ загрузке побеждает первый, попавшийся при обходе
// КАРТЫ p.backends — а порядок обхода карты в Go случаен от вызова к вызову. Для
// переезда «от перегруженного узла» это неважно, а для выбора узла под каждый
// новый запрос — важно: клиент прыгал бы между двумя свободными узлами
// (проверено тестом: два вызова подряд дали bk-a и bk-b). Здесь tie-break
// детерминированный: выше score, затем меньший id — как в findLessLoadedBackendAny.
func (p *Proxy) findLeastLoadedBackendWithModel(modelName string, allowedTypes []types.BackendType) string {
	if p == nil || modelName == "" {
		return ""
	}
	p.mu.RLock()
	defer p.mu.RUnlock()

	var bestBackendID string
	var bestLoadRatio float64 = 2.0
	var bestScore float64 = 0

	for id, state := range p.backends {
		// R92 (S2): воркер логического бэкенда держит только часть слоёв
		// раскладки — как самостоятельная цель запроса он не годится. Его
		// обслуживает мастер группы (см. sharded_master.go).
		// R304: сюда же донор — его VRAM отдана мастеру, свои копии ему нельзя.
		if p.cannotHostModelR304(id) {
			continue
		}
		// R250 (2026-10-28): бэкенд исключён оператором («не использовать»).
		// Он остаётся в списке, в метриках и в раскладке, но целью ВЫБОРА не
		// становится — ровно этого оператор и просил (см. backend_disable.go).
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
		active, maxReqs := state.usageForModelR1071(modelName)
		state.mu.Unlock()
		if maxReqs <= 0 {
			continue
		}
		metrics, hasMetrics := p.metricsMgr.SnapshotBackendMetrics(id)
		if !hasMetrics || !p.backendHasModel(metrics, modelName) {
			continue
		}
		loadRatio := float64(active) / float64(maxReqs)
		if bestBackendID == "" || loadRatio < bestLoadRatio {
			bestBackendID, bestLoadRatio, bestScore = id, loadRatio, p.calculateScore(id)
			continue
		}
		if loadRatio == bestLoadRatio {
			score := p.calculateScore(id)
			if score > bestScore || (score == bestScore && id < bestBackendID) {
				bestBackendID, bestScore = id, score
			}
		}
	}
	return bestBackendID
}

// findLessLoadedBackendWithModelWhere — то же, но кандидат можно ОТКЛОНИТЬ
// предикатом.
//
// R459 (2026-11-06): нужно, чтобы «менее загруженный» не означал «хуже по
// окну/готовности». Живой дефект: живую сессию увели на копию с МЕНЬШИМ окном,
// и агентский ход сломался. Предикат решает это в том же проходе, а не
// отдельной проверкой уже выбранного (иначе второй по загрузке кандидат, вполне
// годный, остаётся нерассмотренным).
func (p *Proxy) findLessLoadedBackendWithModelWhere(
	modelName, excludeBackendID string, allowedTypes []types.BackendType,
	allow func(id string) bool,
) string {
	p.mu.RLock()
	defer p.mu.RUnlock()

	var bestBackendID string
	var bestLoadRatio float64 = 2.0

	for id, state := range p.backends {
		// R92 (S2): воркер логического бэкенда держит только часть слоёв
		// раскладки — как самостоятельная цель запроса он не годится. Его
		// обслуживает мастер группы (см. sharded_master.go).
		// R304: сюда же донор — его VRAM отдана мастеру, свои копии ему нельзя.
		if p.cannotHostModelR304(id) {
			continue
		}
		// R250 (2026-10-28): бэкенд исключён оператором («не использовать»).
		// Он остаётся в списке, в метриках и в раскладке, но целью ВЫБОРА не
		// становится — ровно этого оператор и просил (см. backend_disable.go).
		if isDisabledBackendState(state) {
			continue
		}
		if id == excludeBackendID {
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
		active, maxReqs := state.usageForModelR1071(modelName)
		state.mu.Unlock()

		if maxReqs <= 0 {
			continue
		}

		metrics, hasMetrics := p.metricsMgr.SnapshotBackendMetrics(id)
		if !hasMetrics {
			continue
		}

		if !p.backendHasModel(metrics, modelName) {
			continue
		}
		// R459: предикат вызывающего (например, «копия покрывает окно сессии»).
		if allow != nil && !allow(id) {
			continue
		}

		loadRatio := float64(active) / float64(maxReqs)
		if loadRatio < bestLoadRatio {
			bestLoadRatio = loadRatio
			bestBackendID = id
		}
	}

	return bestBackendID
}

// findLessLoadedBackendAnyWhere — вариант findLessLoadedBackendAny с предикатом
// кандидата (R459: не уводить живую сессию туда, где окно меньше/модели нет).
func (p *Proxy) findLessLoadedBackendAnyWhere(
	modelName, excludeBackendID string, allowedTypes []types.BackendType,
	allow func(id string) bool,
) string {
	p.mu.RLock()

	var bestBackendID string
	var bestLoadRatio float64 = 2.0
	var bestScore float64 = -1
	// R1120: warmup нельзя звать под p.mu.RLock — warmupModel → GetBackend
	// берёт p.mu заново, и при ожидающем писателе это lock_stuck. Запоминаем
	// цель под локом, а прогрев запускаем после RUnlock.
	warmupBackendID, warmupHost := "", ""
	warmupPort := 0

	for id, state := range p.backends {
		// R92 (S2): воркер логического бэкенда держит только часть слоёв
		// раскладки — как самостоятельная цель запроса он не годится. Его
		// обслуживает мастер группы (см. sharded_master.go).
		// R304: сюда же донор — его VRAM отдана мастеру, свои копии ему нельзя.
		if p.cannotHostModelR304(id) {
			continue
		}
		// R250 (2026-10-28): бэкенд исключён оператором («не использовать»).
		// Он остаётся в списке, в метриках и в раскладке, но целью ВЫБОРА не
		// становится — ровно этого оператор и просил (см. backend_disable.go).
		if isDisabledBackendState(state) {
			continue
		}
		if id == excludeBackendID {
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
		state.mu.Unlock()

		if maxReqs <= 0 {
			continue
		}
		// R459: предикат вызывающего (окно/готовность модели на кандидате).
		if allow != nil && !allow(id) {
			continue
		}

		loadRatio := float64(active) / float64(maxReqs)

		// При равном loadRatio используем score для deterministic выбора
		if loadRatio < bestLoadRatio || (loadRatio == bestLoadRatio && bestScore < 0) {
			bestLoadRatio = loadRatio
			bestBackendID = id
			bestScore = p.calculateScore(id)
		} else if loadRatio == bestLoadRatio {
			score := p.calculateScore(id)
			if score > bestScore {
				bestScore = score
				bestBackendID = id
			}
		}
	}

	// Если нашли бэкенд без модели — запомнили для warmup ПОСЛЕ снятия лока.
	if bestBackendID != "" && modelName != "" {
		state := p.backends[bestBackendID]
		if state != nil && state.Backend != nil {
			metrics, hasMetrics := p.metricsMgr.SnapshotBackendMetrics(bestBackendID)
			if hasMetrics && !p.backendHasModel(metrics, modelName) {
				state.mu.Lock()
				warmupHost, warmupPort = state.Backend.Host, state.Backend.OllamaPort
				state.mu.Unlock()
				warmupBackendID = bestBackendID
			}
		}
	}
	p.mu.RUnlock()

	if warmupBackendID != "" {
		p.warmupModel(warmupBackendID, warmupHost, warmupPort, modelName)
		logger.Get().Infow("rebalance: triggering model warmup on new backend",
			"backend", warmupBackendID, "model", modelName)
	}

	return bestBackendID
}

// backendHasModel проверяет, загружена ли модель на бэкенде (Ollama или llama.cpp)
func (p *Proxy) backendHasModel(metrics *types.BackendMetrics, modelName string) bool {
	// Проверяем Ollama модели
	for _, m := range metrics.Ollama.RunningModels {
		if modelNameMatches(m.Name, modelName) {
			return true
		}
	}
	// Проверяем llama.cpp модели
	for _, m := range metrics.LlamaCpp.LoadedModels {
		if modelNameMatches(m.Name, modelName) {
			return true
		}
	}
	return false
}

// backendHasModelStrict — строгая проверка (без Contains), для prewarm
func (p *Proxy) backendHasModelStrict(metrics *types.BackendMetrics, modelName string) bool {
	for _, m := range metrics.Ollama.RunningModels {
		if m.Name == modelName {
			return true
		}
	}
	for _, m := range metrics.LlamaCpp.LoadedModels {
		if m.Name == modelName {
			return true
		}
	}
	return false
}

// findBackendWithModel - поиск бэкенда с загруженной моделью
func (p *Proxy) findBackendWithModel(modelName string, allowedTypes []types.BackendType) string {
	p.mu.RLock()
	defer p.mu.RUnlock()

	var bestBackendID string
	var bestScore float64 = -1

	for id, state := range p.backends {
		// R92 (S2): воркер логического бэкенда держит только часть слоёв
		// раскладки — как самостоятельная цель запроса он не годится. Его
		// обслуживает мастер группы (см. sharded_master.go).
		// R304: сюда же донор — его VRAM отдана мастеру, свои копии ему нельзя.
		if p.cannotHostModelR304(id) {
			continue
		}
		// R250 (2026-10-28): бэкенд исключён оператором («не использовать»).
		// Он остаётся в списке, в метриках и в раскладке, но целью ВЫБОРА не
		// становится — ровно этого оператор и просил (см. backend_disable.go).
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
		active, maxReqs := state.usageForModelR1071(modelName)
		state.mu.Unlock()

		// Согласно документации: model affinity только при loadRatio < threshold
		threshold := p.config.Balancing.Prewarm.TriggerLoadThreshold
		if threshold <= 0 {
			threshold = 0.80
		}
		if maxReqs > 0 && float64(active)/float64(maxReqs) >= threshold {
			continue
		}

		// R318: фильтр по прогнозу — настройка (LB_PREDICTION_FILTER), а не
		// константа: тумблер в панели раньше принимался и молча не применялся.
		if predictedCriticalR318(state.Prediction.SecondsToCritical) {
			continue
		}

		metrics, hasMetrics := p.metricsMgr.SnapshotBackendMetrics(id)

		if !hasMetrics {
			continue
		}

		if !p.backendHasModel(metrics, modelName) {
			continue
		}

		score := p.calculateScore(id)
		if score > bestScore {
			bestScore = score
			bestBackendID = id
		}
	}

	return bestBackendID
}

// checkModelReadyUnsafe — готова ли модель на бэкенде (без блокировки)
func (p *Proxy) checkModelReadyUnsafe(backendID, model string) bool {
	metrics, ok := p.metricsMgr.SnapshotBackendMetrics(backendID)
	if !ok {
		return false
	}
	return p.backendHasModel(metrics, model)
}

// selectFreeBackendAny — выбор любого свободного healthy бэкенда с наименьшей загрузкой
func (p *Proxy) selectFreeBackendAny(allowedTypes []types.BackendType) string {
	p.mu.RLock()
	defer p.mu.RUnlock()

	var bestBackend string
	var bestLoadRatio float64 = 2.0

	for id, state := range p.backends {
		// R92 (S2): воркер логического бэкенда держит только часть слоёв
		// раскладки — как самостоятельная цель запроса он не годится. Его
		// обслуживает мастер группы (см. sharded_master.go).
		// R304: сюда же донор — его VRAM отдана мастеру, свои копии ему нельзя.
		if p.cannotHostModelR304(id) {
			continue
		}
		// R250 (2026-10-28): бэкенд исключён оператором («не использовать»).
		// Он остаётся в списке, в метриках и в раскладке, но целью ВЫБОРА не
		// становится — ровно этого оператор и просил (см. backend_disable.go).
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
		state.mu.Unlock()

		// R501 / аудит C-3: единая трактовка вместимости. «Слотов нет/не задано»
		// (0) — кандидат пропускается (не знаем, сколько пускать); «без лимита»
		// (-1) — не пропускается никогда. До правки здесь стояло `maxReqs >= 0`,
		// и одно и то же число -1 читалось в соседних функциях по-разному.
		if cap := types.CapacityFromValueR501(maxReqs); !cap.Unlimited && (!cap.Known || active >= cap.Value) {
			continue
		}

		// Phase 6: см. imageGateBlocksTextBackend — на хосте идёт image-генерация.
		if p.imageGateBlocksTextBackend(state) {
			continue
		}

		loadRatio := 0.0
		if maxReqs > 0 {
			loadRatio = float64(active) / float64(maxReqs)
		}

		if loadRatio < bestLoadRatio {
			bestLoadRatio = loadRatio
			bestBackend = id
		}
	}

	if bestBackend != "" {
		logger.Get().Infow("selectFreeBackendAny: selected", "backend", bestBackend, "load_ratio", bestLoadRatio)
		p.queueMgr.addDispatchLoad()
	}
	return bestBackend
}

// selectByResources - выбор бэкенда по ресурсам.
//
// R1120: необязательный model не даёт P4 выбрать узел с доказанно отсутствующим
// файлом, если файл подтверждён на другом узле (см. selectByResourcesExcluding).
// Без model — прежнее поведение для image/media/trainer/unimate-роутеров.
func (p *Proxy) selectByResources(allowedTypes []types.BackendType, modelOpt ...string) string {
	model := ""
	if len(modelOpt) > 0 {
		model = modelOpt[0]
	}
	p.mu.RLock()
	defer p.mu.RUnlock()

	filterFileAbsent := model != "" && p.modelFileKnownSomewhereUnderLockR1120(model)
	var bestBackend string
	var bestScore float64 = -1
	var bestLoadRatio float64 = 2.0
	var bestLastUsed time.Time
	leastconn := selectionOrderModeR493() == selectionOrderLeastConnR493

	for id, state := range p.backends {
		// R92 (S2): воркер логического бэкенда держит только часть слоёв
		// раскладки — как самостоятельная цель запроса он не годится. Его
		// обслуживает мастер группы (см. sharded_master.go).
		// R304: сюда же донор — его VRAM отдана мастеру, свои копии ему нельзя.
		if p.cannotHostModelR304(id) {
			continue
		}
		// R250 (2026-10-28): бэкенд исключён оператором («не использовать»).
		// Он остаётся в списке, в метриках и в раскладке, но целью ВЫБОРА не
		// становится — ровно этого оператор и просил (см. backend_disable.go).
		if isDisabledBackendState(state) {
			continue
		}
		if !isBackendTypeAllowed(normalizeBackendType(state.Backend.Type), allowedTypes) {
			continue
		}
		if state.Backend.Status != types.StatusHealthy {
			continue
		}
		// R1120: файл модели отсутствует по достоверному каталогу, а на другом
		// узле он есть — этот узел не цель холодной загрузки.
		if filterFileAbsent && p.modelFileKnownAbsentUnderLockR1120(id, model) {
			continue
		}

		if !p.checkResourceLimitsLocked(id) {
			continue
		}

		// Phase 6: см. imageGateBlocksTextBackend — на хосте идёт image-генерация.
		if p.imageGateBlocksTextBackend(state) {
			continue
		}

		state.mu.Lock()
		active := state.ActiveReqs
		maxReqs := state.Backend.EffectiveMaxConcurrentRequests()
		lastUsed := state.LastUsed
		state.mu.Unlock()

		// Не отсеиваем бэкенд если слоты заняты — пусть tryAcquireSlot в dispatchRequest
		// решает можно ли захватить. Если слот занят — dispatch вернёт ErrNoBackendAvailable
		// и queue requeue'ит запрос, дожидаясь освобождения.
		// R318: фильтр по прогнозу — настройка (LB_PREDICTION_FILTER), а не
		// константа: тумблер в панели раньше принимался и молча не применялся.
		if predictedCriticalR318(state.Prediction.SecondsToCritical) {
			continue
		}

		score := p.calculateScore(id)

		loadRatio := 0.0
		if maxReqs > 0 {
			loadRatio = float64(active) / float64(maxReqs)
		}

		better := false
		if leastconn {
			// R911: leastconn в resource-scoring — сначала доля занятых слотов,
			// затем score, LastUsed и id как детерминированный тай-брейк.
			if bestBackend == "" {
				better = true
			} else {
				switch {
				case loadRatio != bestLoadRatio:
					better = loadRatio < bestLoadRatio
				case score != bestScore:
					better = score > bestScore
				case !lastUsed.Equal(bestLastUsed):
					better = lastUsed.Before(bestLastUsed)
				default:
					better = id < bestBackend
				}
			}
		} else {
			better = score > bestScore ||
				(score == bestScore && loadRatio < bestLoadRatio) ||
				(score == bestScore && loadRatio == bestLoadRatio && lastUsed.Before(bestLastUsed))
		}
		if better {
			bestScore = score
			bestBackend = id
			bestLoadRatio = loadRatio
			bestLastUsed = lastUsed
		}
	}

	if bestBackend != "" {
		if state, ok := p.backends[bestBackend]; ok {
			state.mu.Lock()
			state.LastUsed = time.Now()
			state.mu.Unlock()
		}
		if p.config.Balancing.UseEnhancedScoring {
			p.queueMgr.addDispatchLoad()
		} else {
			p.queueMgr.addDispatchConfig()
		}
	}

	return bestBackend
}
