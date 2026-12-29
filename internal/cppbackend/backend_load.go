package cppbackend

import (
	"context"
	"fmt"
	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/internal/layoutplan"
	"ollama-loadbalancer/pkg/logger"
	"os"
	"strconv"
	"strings"
	"time"
)

// batchedPrefillChunkR1256 — env override для prefill-чанка BatchedScheduler.
// Не задано/мусор → 0 (default 128 внутри NewBatchedScheduler);
// 0/off → -1 (не ограничивать, использовать n_batch); >0 → значение.
func batchedPrefillChunkR1256() int {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_BATCHED_PREFILL_CHUNK")))
	if raw == "" {
		return 0
	}
	if raw == "0" || raw == "off" || raw == "false" || raw == "no" {
		return -1
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// LoadModel загружает GGUF модель с параметрами по умолчанию
//
// R60.57 (2026-09-13): использует context.Background() — load нельзя отменить
// через ctx (нет родительского контекста). Для cancellable load используйте
// LoadModelWithOpts(ctx, ...) с явным context.
func (b *Backend) LoadModel(name string, path string) error {
	return b.LoadModelWithOpts(context.Background(), name, path, LoadModelOpts{
		GPULayers:     b.cfg.DefaultGPULayers,
		ContextSize:   b.cfg.DefaultCtxSize,
		BatchSize:     b.cfg.DefaultBatchSize,
		FlashAttnType: b.cfg.DefaultFlashAttnType,
		NUMA:          b.cfg.DefaultNUMA,
		UseMmap:       b.cfg.DefaultUseMmap,
		// Round 12: проброс DefaultNParallel в opts — даёт CLI/env/JSON
		// default работать через простой LoadModel (без явных opts).
		Parallel: b.cfg.DefaultNParallel,
	})
}

// LoadModelWithOpts загружает GGUF модель с указанными параметрами.
//
// R60.57 (2026-09-13): принимает context.Context для отмены загрузки.
// R60.57 follow-up (2026-09-13): использует bridge.LoadModelWithEarlyHandle
// для early-expose C-уровневого handle в inst.handle.ptr СРАЗУ после
// malloc+atomic_init (в bridge_load_model), ДО blocking llama_model_load_from_file.
// Это позволяет watcher goroutine вызвать bridge.RequestLoadAbort(handle)
// в реальном времени — handle уже валиден к моменту ctx.Done.
//
// Семантика ctx cancellation:
//   - ctx.Done() → spawn watcher goroutine вызывает bridge.RequestLoadAbort
//     на in-flight handle (читает inst.handle.ptr напрямую, без polling).
//   - Cancel возвращает ошибку с errors.Is(err, ErrAborted) == true если
//     C-bridge успел отменить load в checkpoint; иначе — обычная load error.
//   - Если ctx отменён ДО того, как C-bridge успел early-expose ptr
//     (race window в первые микросекунды load), watcher видит ptr==nil
//     и логирует warning — load продолжается до completion. Это
//     edge case (cancel до load started) — приемлемая degradation.
//
// ВНИМАНИЕ: для полноценной cancellable load требуется C-side fix
// (Approach b — out_handle parameter). R60.57 follow-up (commit a62853e)
// завершает эту работу: bridge.LoadModelWithEarlyHandle + раннее
// заполнение inst.handle.ptr в bridge_load_model.
// applyRPCServersR105 — прокинуть RPC-узлы из конфига в параметры моста (S1).
//
// Отдельная функция, а не строка в середине загрузки модели: её можно проверить
// юнит-тестом, тогда как сам путь загрузки требует реального GGUF и GPU. Копия
// среза — намеренно: параметры моста живут дольше вызова и не должны разделять
// память с конфигом (его перезаписывает reload конфигурации).
func applyRPCServersR105(cfg *bridge.ModelConfig, configured []string) []string {
	if cfg == nil || len(configured) == 0 {
		return nil
	}
	servers := make([]string, len(configured))
	copy(servers, configured)
	cfg.RPCServers = servers
	return servers
}

// LoadModelWithOpts — загрузка модели с опциями (кэш, GPU-слои, split).
//
// R1095: wrapper around one load attempt. If RPC was part of the load and the
// C bridge failed, it performs exactly ONE local retry using the plan that
// checkVRAMForModel precomputed against local VRAM+RAM. If no verified local
// plan exists, the error is rpc_load_failed_local_insufficient with numbers.
func (b *Backend) LoadModelWithOpts(ctx context.Context, name string, path string, opts LoadModelOpts) error {
	fallback := &LocalFallbackPlanR1095{}
	opts.FallbackR1095 = fallback
	attempt := func(o LoadModelOpts) error {
		return b.loadModelWithOptsAttempt(ctx, name, path, o)
	}
	return loadWithLocalFallbackR1095(ctx, name, opts, fallback, attempt)
}

// loadWithLocalFallbackR1095 owns the one-retry rule. Keeping it separate from
// the C-bridge attempt makes the decision testable and guarantees the load
// attempt itself never recursively starts another RPC load.
func loadWithLocalFallbackR1095(ctx context.Context, name string, opts LoadModelOpts,
	fallback *LocalFallbackPlanR1095, attempt func(LoadModelOpts) error) error {
	err := attempt(opts)
	if err == nil {
		return nil
	}
	if !fallback.RPCBridgeUsed {
		return err
	}
	if nonRetryableBridgeErrorR1095(err) {
		return err
	}
	if ctx != nil && ctx.Err() != nil {
		// Cancellation is not an RPC failure; a local retry would only add
		// work after the caller asked to stop.
		return err
	}
	if !fallback.Ready {
		details := fallbackPlanDetailsR1095(name, fallback)
		details["rpc_load_error"] = err.Error()
		return loadPlanErrorR1095(LoadPlanCodeRPCLoadFailedLocalInsufficient, name,
			"RPC bridge load failed and precomputed local fallback is not sufficient",
			details, err)
	}
	retry := opts
	retry.LocalOnlyR1095 = true
	retry.PlanSourceR1095 = "local_fallback"
	retry.FallbackReasonR1095 = "rpc_load_failed"
	retry.GPULayers = fallback.GPULayers
	retry.GPULayersLocked = true
	retry.VRAMGPULayers = fallback.VRAMGPULayers
	retry.RemoteCPULayers = 0
	retry.TierPlanSet = true
	retry.UseMmap = fallback.UseMmap
	retry.RPCUnavailableServersR1095 = append([]string(nil), fallback.RPCServers...)
	retry.FallbackR1095 = &LocalFallbackPlanR1095{}
	if logger.Get() != nil {
		logger.Get().Warnw("R1095: RPC bridge load failed — trying one local fallback attempt",
			"model", name,
			"local_gpu_layers", fallback.GPULayers,
			"local_stage", fallback.Stage,
			"error", err)
	}
	if retryErr := attempt(retry); retryErr != nil {
		details := fallbackPlanDetailsR1095(name, fallback)
		details["rpc_load_error"] = err.Error()
		details["local_retry_error"] = retryErr.Error()
		return loadPlanErrorR1095(LoadPlanCodeRPCLoadFailedLocalInsufficient, name,
			"RPC bridge load failed and local fallback retry failed: "+retryErr.Error(),
			details, retryErr)
	}
	return nil
}

// partialOffloadConfiguredR1100 — applied partial offload exactly matches the
// positive layer count requested by the plan/profile. Such partial is not a
// VRAM shortage and must not be logged as "model does not fit VRAM".
func partialOffloadConfiguredR1100(requested, applied, nLayers int) bool {
	return requested > 0 && nLayers > 0 && requested <= nLayers && applied > 0 && applied == requested
}

// loadModelWithOptsAttempt — one load attempt. The public wrapper owns the
// single RPC→local retry; this function never recursively calls itself.
func (b *Backend) loadModelWithOptsAttempt(ctx context.Context, name string, path string, opts LoadModelOpts) error {
	// R1101: план слотов обязан стать источником n_ctx/n_seq_max/kv_unified ДО
	// memfit, RPC-плана и LoadWindowNCtx. Иначе R900/гейт считали бы одно окно,
	// а мост получил бы другое.
	if err := NormalizeSlotPlanLoadOptsR1101(&opts); err != nil {
		return err
	}
	// R1100: запомнить исходное намерение до memfit/рескейла. Иначе явно
	// запрошенные 30/32 слоёв выглядели как «модель не влезла в VRAM».
	requestedGPULayers := opts.GPULayers
	// R902: начало любой загрузки меняет ёмкость/занятость. Старые planning-
	// leases больше не действительны; новый план должен быть построен заново.
	b.InvalidateCapacityPlansR902("load start")
	// R83: single-flight — загрузка одной модели за раз (см. loadSingleFlight).
	// Без него второй запрос проходит checkVRAMForModel на устаревшем снимке
	// свободной VRAM и запускает вторую загрузку того же файла параллельно.
	// R227: захват слота загрузки с дедлайном. Раньше зависшая загрузка держала
	// loadSingleFlight, и КАЖДАЯ следующая загрузка висела молча до рестарта.
	if err := b.acquireLoadFlight(loadFlightWait()); err != nil {
		return err
	}
	defer b.loadSingleFlight.Unlock()

	// R227: сторож. По таймауту — стек горутин в лог и попытка отменить загрузку;
	// без этого клинч выглядел как «модель просто исчезла».
	loadDone := make(chan struct{})
	defer close(loadDone)
	loadStallWatchdog(name, loadStallThreshold(), loadDone, nil, func() {
		if b.AbortLoad(name) {
			logger.Get().Warnw(i18n.T("cppbackend.backend.load_abort_on_timeout"),
				"model", name)
		}
	})

	// R83 (2026-09-30): «окно на клиента» → суммарный n_ctx.
	//
	// ЕДИНСТВЕННАЯ точка пересчёта, ДО checkVRAMForModel: иначе memfit проверял
	// бы суммарное окно, а C-bridge получил бы другое (и наоборот). Семантика
	// llama.cpp в этой сборке: n_ctx_seq = n_ctx / n_seq_max (см. ContextPerSlot),
	// поэтому оператор, задав окно «на клиента», получает его на каждом слоте,
	// а суммарный n_ctx = окно × слоты.
	slotsRequested := resolveNParallel(opts.Parallel, b.cfg.DefaultNParallel)
	if opts.ContextPerSeq > 0 {
		total, per := EffectiveContextSize(opts.ContextSize, opts.ContextPerSeq, slotsRequested)
		logger.Get().Infow(i18n.T("cppbackend.backend.context_per_seq_recomputed"),
			"model", name,
			"context_per_seq", opts.ContextPerSeq,
			"slots", parallelSlotsFor(slotsRequested),
			"total_n_ctx", total,
			"context_per_seq_actual", per)
		opts.ContextSize = total
	}

	// R114 (2026-10-13): ГЕЙТ ГОТОВНОСТИ УЗЛОВ РАСКЛАДКИ.
	//
	// Стоит ДО checkVRAMForModel и до C-моста: недоступный узел должен быть
	// обнаружен, пока llama.cpp к нему ещё не подключился. Иначе загрузка
	// заканчивается `abort()` внутри моста (SIGABRT + перезапуск контейнера,
	// см. docs/architecture/layer-sharding.ru.md §4.6), а планировщик ещё и считает бюджет по
	// мёртвому узлу.
	// R229 (2026-10-22): НЕДОСТУПНЫЙ узел раскладки больше НЕ отменяет загрузку
	// целиком: исключаем его и грузим на живых узлах (или локально), если модель
	// без него влезает. Прежнее «загрузка отменена» оставляло оператора без
	// модели, хотя донор — необязательный ресурс. Планирование использует тот же
	// отфильтрованный список (PlanningRPCServers), поэтому фантомной памяти
	// мёртвого узла в плане уже нет.
	// R1095: an AUTO (-2) load with no usable RPC configuration is a local
	// planning case. Admit it against local VRAM+RAM first; do not let an
	// unrequested disk-backed mmap turn a non-fitting model into a "fit".
	if !opts.LocalOnlyR1095 && opts.GPULayers == -2 && len(b.activeRPCServers()) == 0 {
		opts.LocalOnlyR1095 = true
		if b.cfg.RPCEnabled {
			opts.FallbackReasonR1095 = "rpc_not_configured"
		} else {
			opts.FallbackReasonR1095 = "rpc_disabled"
		}
	}
	var loadRPCServers []string
	if !opts.LocalOnlyR1095 && b.cfg.RPCEnabled && len(b.cfg.RPCServers) > 0 {
		loadRPCServers = b.filterReachableRPC(b.activeRPCServers())
		if excluded := b.ExcludedRPCServers(); len(excluded) > 0 {
			if len(loadRPCServers) == 0 {
				logger.Get().Warnw(i18n.T("cppbackend.backend.all_layout_nodes_unreachable"),
					"model", name, "excluded", strings.Join(excluded, ","))
			} else {
				logger.Get().Warnw(i18n.T("cppbackend.backend.layout_nodes_excluded"),
					"model", name, "use", strings.Join(loadRPCServers, ","),
					"excluded", strings.Join(excluded, ","))
			}
		}
	}
	// R1095: RPC configured but no reachable node means the load must be
	// planned against local VRAM+RAM only. Do not let the RPC-aware budget
	// silently put layers into remote RAM that the bridge will never receive.
	if !opts.LocalOnlyR1095 && len(loadRPCServers) == 0 && b.cfg.RPCEnabled && len(b.activeRPCServers()) > 0 {
		opts.LocalOnlyR1095 = true
		opts.FallbackReasonR1095 = "rpc_unavailable"
		if excluded := b.ExcludedRPCServers(); len(excluded) > 0 {
			opts.RPCUnavailableServersR1095 = append([]string(nil), excluded...)
		} else {
			opts.RPCUnavailableServersR1095 = append([]string(nil), b.activeRPCServers()...)
		}
		logger.Get().Warnw("R1095: RPC nodes are unavailable — planning with local VRAM+RAM only",
			"model", name, "servers_dropped", opts.RPCUnavailableServersR1095)
	}
	if opts.LocalOnlyR1095 {
		if len(loadRPCServers) > 0 {
			opts.RPCUnavailableServersR1095 = append([]string(nil), loadRPCServers...)
			loadRPCServers = nil
		}
	}

	opts.RPCPlanServersR1095 = append([]string(nil), loadRPCServers...)
	// Валидация VRAM перед загрузкой и авто-подбор оптимальных gpuLayers.
	// Выполняется ДО pre-allocation inst, чтобы не плодить phantom entries
	// в b.models при ошибке валидации.
	var err error
	if opts, err = b.checkVRAMForModel(name, path, opts); err != nil {
		return err
	}
	// R1095: never pass the AUTO sentinel to the C bridge. llama.cpp treats
	// any negative n_gpu_layers as "all layers on GPU"; -2 is our internal
	// planning marker and must be resolved to a concrete plan or an error.
	if opts.GPULayers == -2 {
		opts.PlanSourceR1095 = "fail"
		return loadPlanErrorR1095(LoadPlanCodeUnresolved, name,
			"AUTO gpuLayers=-2 survived load planning; refusing to call the bridge",
			map[string]interface{}{
				"model": name, "geometry_known": opts.GeometryKnownR1095,
				"plan_source": opts.PlanSourceR1095, "gpu_layers": opts.GPULayers,
				"local_only": opts.LocalOnlyR1095,
			}, nil)
	}
	logLoadPlanR1095(name, opts, loadRPCServers)
	// R871 (2026-12-11): донор подключается только когда без него не влезает.
	// checkVRAMForModel уже посчитал локальный вердикт (donor_need.go); здесь
	// решение применяется: узлы не уходят в мост, watchdog не запускается.
	if opts.DonorNotNeededR871 && len(loadRPCServers) > 0 {
		logger.Get().Infow("R871: донор не нужен по весу — грузим локально",
			"model", name,
			"servers_not_used", loadRPCServers,
			"note", "модель с запрошенным окном помещается в локальную VRAM; "+
				"раскладка остаётся настроенной, но в эту загрузку не передаётся")
		loadRPCServers = nil
	}
	if kept, dropped := filterRPCServersForUnknownPlanR909(loadRPCServers, opts.PlanUnknown, layoutPlanMode()); len(dropped) > 0 {
		logger.Get().Warnw("R909: layout plan unknown — RPC servers are disabled for this load to avoid blind RPC CPU/RAM allocation",
			"model", name, "servers_not_used", dropped)
		loadRPCServers = kept
	}

	b.mu.Lock()
	if _, exists := b.models[name]; exists {
		b.mu.Unlock()
		return fmt.Errorf("model %s already loaded", name)
	}

	// Round 32 #8 (2026-08-10): dedup по path, не только по name.
	// Раньше проверяли только b.models[name] — если тот же .gguf файл уже
	// загружен под другим именем (например, "gemma-4" vs "gemma-4.gguf"),
	// LoadModelWithOpts проходил проверку и грузил модель второй раз → 2x
	// VRAM занято → балансер начинал блокировать по VRAM headroom.
	// Типичный сценарий: пользователь в OpenWebUI переключается между моделями
	// с похожими именами, или webui/balancer отправляет name с .gguf vs без.
	//
	// Теперь: если path уже загружен — возвращаем *AlreadyLoadedAsError с
	// existing_name. Handler через errors.As извлечёт existing name и вернёт
	// клиенту status=loaded (модель уже в памяти, не нужно дублировать).
	if path != "" {
		for existingName, existingInst := range b.models {
			if existingInst.info.Path == path {
				existingNameCopy := existingName
				b.mu.Unlock()
				logger.Get().Infow("LoadModelWithOpts: same path already loaded, dedup by file",
					"requested_name", name, "existing_name", existingName, "path", path)
				return &AlreadyLoadedAsError{ExistingName: existingNameCopy, Path: path}
			}
		}
	}

	gpuLayers := opts.GPULayers
	ctxSize := opts.ContextSize
	batchSize := opts.BatchSize

	// Оцениваем размер файла модели (если доступен) — для отображения прогресса в UI.
	var loadingSizeBytes int64
	if fi, statErr := os.Stat(path); statErr == nil {
		loadingSizeBytes = fi.Size()
	}
	// R860: split GGUF — прогресс и UI должны видеть сумму частей, а не первый
	// shard (иначе «30 ГБ» на диске и «15 ГБ» в прогрессе).
	if meta, metaErr := b.modelMetaForVRAM(name); metaErr == nil && meta != nil && meta.SizeBytes > loadingSizeBytes {
		loadingSizeBytes = meta.SizeBytes
	}

	// R60.57 follow-up: pre-allocate inst.handle ДО вызова C-bridge.
	// C-bridge (LoadModelWithEarlyHandle) использует out_handle parameter
	// для записи early-allocated C handle в inst.handle.ptr СРАЗУ после
	// malloc + atomic_init, ДО blocking llama_model_load_from_file.
	// Это позволяет watcher goroutine (ниже) вызвать bridge.RequestLoadAbort
	// на этом handle в реальном времени.
	//
	// handle.path будет установлен bridge.LoadModelWithEarlyHandle внутри
	// (earlyHandle.path = cfg.ModelPath) ДО C-вызова. handle.ptr остаётся
	// nil до момента early-expose внутри bridge_load_model.
	//
	// NOTE: ModelHandle struct fields (ptr, path) не экспортированы — мы
	// не можем pre-set path напрямую из этого пакета. bridge.go сам
	// устанавливает path первым делом в LoadModelWithEarlyHandle.
	inst := &modelInstance{
		info: ModelInfo{
			Name:             name,
			Path:             path,
			State:            StateLoading,
			GPULayers:        gpuLayers,
			BatchSize:        opts.BatchSize,
			FlashAttnType:    opts.FlashAttnType,
			NUMA:             opts.NUMA,
			UseMmap:          opts.UseMmap,
			LoadedAt:         time.Now(),
			LoadingStartedAt: time.Now(),
			LoadingSizeBytes: loadingSizeBytes,
		},
		handle: &bridge.ModelHandle{},
	}
	b.models[name] = inst
	b.mu.Unlock()

	// R493e (2026-11-17): ПОСЛЕ этой строки инстанс виден другим горутинам —
	// ListModels/GetModel/GetMetrics копируют inst.info под b.mu.RLock. Всё, что
	// загрузчик пишет в inst.info ДО `b.mu.Lock()` ниже (tensor split, состояние
	// mmproj, деградация раскладки), обязано идти в локальные переменные и
	// попадать в inst.info уже под этим замком.
	//
	// ЖИВОЙ ДЕФЕКТ, ради которого: красный CI (`cmd/...`, -race)
	//   WARNING: DATA RACE
	//   Read at ... by goroutine 1999:  cppbackend.(*Backend).ListModels()   backend.go:2611
	//   Previous write ...:             cppbackend.(*Backend).LoadModelWithOpts() backend.go:1556
	// то есть /api/models отвечал во время загрузки, пока лоадер писал
	// LayoutDegraded. Чтение под b.mu.RLock без записи под b.mu.Lock — гонка по
	// контракту, который уже соблюдался в остальных 170 строках этого метода.
	var (
		infoTensorSplit    []float32
		infoMmprojPath     string
		infoVision         bool
		infoVisionError    string
		infoLayoutDegraded bool
		infoLayoutReason   string
	)

	// R60.57 follow-up: watcher goroutine для ctx.Done() → bridge.RequestLoadAbort.
	// Запускается ПОСЛЕ pre-allocation inst.handle (нужен для direct access),
	// но ДО bridge.LoadModelWithEarlyHandle (чтобы watcher мог прервать load).
	//
	// В отличие от pre-R60.57-follow-up (Phase 3-5, commit 4682f2f), watcher
	// НЕ polling'ает b.GetHandle(name) — он читает inst.handle.ptr напрямую.
	// C-bridge экспонирует early-allocated handle в inst.handle.ptr почти
	// сразу после malloc+atomic_init (микросекунды), поэтому race window
	// минимальна. Если ctx отменён ДО early-expose — watcher видит ptr==nil
	// и логирует warning (load продолжается до completion).
	watcherDone := make(chan struct{})
	defer close(watcherDone)

	if ctx != nil && ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				// ctx отменён — пробуем отменить C-side load через bridge.RequestLoadAbort.
				//
				// R60.57 follow-up: handle уже pre-allocated (inst.handle.path != ""),
				// ptr будет заполнен C-bridge'ом в первые микросекунды load.
				// bridge.RequestLoadAbort nil-safe — вернёт informative error
				// если ptr ещё nil (cancel пришёл слишком рано).
				if abortErr := bridge.RequestLoadAbort(inst.handle); abortErr != nil {
					// ptr==nil → cancel пришёл ДО early-expose (теоретически
					// возможно только при pre-cancelled ctx — race window
					// в норме <1ms). Логируем как Debug (не Warn), т.к.
					// это benign edge case.
					// Также: RequestLoadAbort уже aborted / no-op cases
					// (idempotent, atomic flag уже = 1).
					logger.Get().Debugw("LoadModelWithOpts: RequestLoadAbort no-op or ptr not yet exposed",
						"model", name, "path", path, "error", abortErr)
				} else {
					// R60.59 (2026-09-14): log successful abort — без этого оператор
					// не видит в логах что client cancel реально прервал load, и
					// при балансер-side retry cascade нельзя отличить abort от
					// generic load failure.
					logger.Get().Infow("LoadModelWithOpts: load aborted via watcher",
						"model", name, "path", path,
						"ctx_err", ctx.Err().Error())
				}
			case <-watcherDone:
				// load завершился нормально (success или error) — watcher выходит.
				return
			}
		}()
	}

	// R215 (2026-10-21): прогресс чтения весов для UI.
	//
	// ЗАЧЕМ. До R215 во время загрузки было видно только «loading» и ожидаемое
	// время: оператор не мог понять, осталось 20 секунд или две минуты, а
	// отмена (unload force) отрабатывала лишь ПОСЛЕ возврата загрузки. Теперь
	// llama.cpp сообщает процент через progress-callback (c/bridge: см.
	// bridge_load_progress_cb), и здесь он попадает в ModelInfo.
	//
	// Читаем ПО ПУТИ (bridge.LoadProgressByPath), а не по handle: на пути ошибки
	// C-мост освобождает InternalModel, и разыменование handle из этой горутины
	// было бы use-after-free.
	defer bridge.ClearLoadProgress(path) // объявлен раньше close: снимает запись ПОСЛЕ остановки опроса
	progressDone := make(chan struct{})
	defer close(progressDone)
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-progressDone:
				return
			case <-ticker.C:
				pct := bridge.LoadProgressByPath(path)
				if pct < 0 {
					continue
				}
				b.mu.Lock()
				// R215: процент держим МОНОТОННЫМ. llama.cpp зовёт callback
				// отдельно на каждую группу буферов (CPU_Mapped, CUDA0, ...), и
				// счётчик внутри группы начинается с нуля: без этого UI видел бы
				// «60% → 0% → 30%» на одной загрузке.
				if pct > inst.info.LoadingProgressPct {
					inst.info.LoadingProgressPct = pct
				}
				b.mu.Unlock()
			}
		}
	}()

	// Логгируем старт загрузки (UI может полагаться на наличие этой записи).
	logger.Get().Infow("model load started",
		"name", name,
		"path", path,
		"sizeBytes", loadingSizeBytes,
		"gpuLayers", gpuLayers,
		"ctxSize", ctxSize,
		"batchSize", batchSize)

	// Загружаем модель через bridge
	if opts.OperatorLoad != nil && !opts.OperatorLoad.IsZero() {
		metaOp, metaOpErr := b.modelMetaForVRAM(name)
		if metaOpErr != nil {
			metaOp = nil
		}
		if err := ValidateOperatorLoadModelR1115(opts.OperatorLoad, metaOp); err != nil {
			return fmt.Errorf("operator load: %w", err)
		}
	}
	cfg := bridge.DefaultModelConfig(path)
	cfg.NContext = ctxSize
	cfg.NBatch = batchSize
	cfg.NGPULayers = gpuLayers
	cfg.FlashAttnType = opts.FlashAttnType
	cfg.NUMA = opts.NUMA
	cfg.UseMmap = opts.UseMmap
	cfg.UseMlock = b.cfg.DefaultUseMlock
	// R83 §3.2/§3.4: числа KV-кэша для C-оценки свободной VRAM (см.
	// checkVRAMForModel). 0 = неизвестно → C берёт консервативный верх.
	cfg.KVLayers = opts.KVLayers
	cfg.KVHeadDim = opts.KVHeadDim
	// NThreads override см. ниже — после секции KVCacheType/Parallel.
	// (Раньше cfg.NThreads = b.cfg.DefaultNThreads затирал opts.NThreads;
	//  теперь мы применяем opts > default корректно.)

	// RoPE параметры контекста
	cfg.RopeFreqBase = float32(b.cfg.DefaultRopeFreqBase)
	cfg.RopeFreqScale = float32(b.cfg.DefaultRopeFreqScale)
	cfg.RopeScalingType = b.cfg.DefaultRopeScalingType
	cfg.RopeScalingFactor = float32(b.cfg.DefaultRopeScalingFactor)

	// YaRN параметры
	cfg.YarnExtFactor = float32(b.cfg.DefaultYarnExtFactor)
	cfg.YarnAttnFactor = float32(b.cfg.DefaultYarnAttnFactor)
	cfg.YarnBetaFast = float32(b.cfg.DefaultYarnBetaFast)
	cfg.YarnBetaSlow = float32(b.cfg.DefaultYarnBetaSlow)

	// KV Cache
	cfg.NoKVOffload = b.cfg.DefaultNoKVOffload
	// Session 16 (2026-06-27): KVCacheType и Parallel — пробрасываем opts поверх дефолтов.
	// До этой правки cfg.KVCacheType жёстко затирал opts.KVCacheType значением
	// из b.cfg (DefaultKVCacheType), что делало per-model profile с q8_0/q4_0
	// бесполезным — C-bridge всегда получал default F16.
	if opts.KVCacheType != "" {
		cfg.KVCacheType = opts.KVCacheType
	} else {
		cfg.KVCacheType = b.cfg.DefaultKVCacheType
	}
	// То же для NParallel: 0 в Go = default (=1 в llama.cpp).
	// > 0 = multi-slot batched generation (требует больше VRAM).
	// Round 12 (2026-07-28): если opts.Parallel не задан (0), используем
	// b.cfg.DefaultNParallel — это даёт CLI/env/JSON-конфигурируемый default,
	// который раньше был только per-model в opts.
	//
	// R83 (2026-09-29): значение вычисляется ОДНИМ правилом (resolveNParallel),
	// потому что то же число ниже инициализирует SlotManager. Раньше здесь
	// учитывался DefaultNParallel, а в SlotManager — нет (там было просто
	// max(1, opts.Parallel)); при CPPWORKER_N_PARALLEL=2 llama.cpp получал
	// n_parallel=2 (то есть KV-cache под 2 слота), cppworker объявлял балансеру
	// вместимость 2 (effectiveNParallel), а SlotManager пропускал по одному
	// запросу — второй клиент молча ждал в Acquire и получал 503 по таймауту.
	cfg.NParallel = resolveNParallel(opts.Parallel, b.cfg.DefaultNParallel)
	// S1 (2026-10-13): режим раскладки слоёв между устройствами ОБЯЗАН доехать
	// до моста. До этой правки opts.SplitMode (его считает
	// cmd/cppworker/handlers_model.go из CPPWORKER_SPLIT_MODE/профиля/запроса)
	// нигде не присваивался в bridge.ModelConfig, поэтому мост всегда видел 0 =
	// LLAMA_SPLIT_MODE_NONE. С NONE llama.cpp (src/llama.cpp:284) оставляет из
	// списка устройств ТОЛЬКО main_gpu — и удалённый RPC-узел отбрасывался, даже
	// когда мост честно передал массив из двух устройств. Живая проба: при
	// CPPWORKER_SPLIT_MODE=1 в логе было «using device CUDA0 ... 7097 MiB free»
	// (одна строка) при «устройств в раскладке 2».
	//
	// Соглашение моста (c/bridge/bridge.h): -1 = дефолт llama.cpp (LAYER),
	// 0 = NONE (одно устройство), 1 = LAYER, 2 = ROW, 3 = TENSOR.
	cfg.SplitMode = opts.SplitMode
	// NThreads: было cfg.NThreads = b.cfg.DefaultNThreads (ВСЕГДА затирал opts).
	// Сейчас opts.NThreads > 0 — выигрывает opts, иначе — дефолт.
	if opts.NThreads > 0 {
		cfg.NThreads = opts.NThreads
	} else {
		cfg.NThreads = b.cfg.DefaultNThreads
	}

	// Round 7: override-tensors (parallel arrays, length must match).
	if len(opts.OverrideTensors) > 0 &&
		len(opts.OverrideTensors) == len(opts.OverrideTensorBufts) {
		cfg.OverrideTensors = opts.OverrideTensors
		cfg.OverrideTensorBufts = opts.OverrideTensorBufts
		logger.Get().Infow("override-tensors applied",
			"model", name,
			"count", len(opts.OverrideTensors))
	}

	// R861: расширенные model/context параметры. Ошибка — явный отказ, а не
	// молчаливая загрузка с другим набором, чем просил оператор.
	if err := ApplyAdvancedToBridge(opts.Advanced, &cfg); err != nil {
		return fmt.Errorf("advanced llama parameters: %w", err)
	}
	// R1115 A+: operator-only MoE/MTP. Явный отказ при выключенной функции/
	// неподдерживаемой возможности; никакого тихого игнорирования.
	if err := ApplyOperatorLoadToBridge(opts.OperatorLoad, &cfg,
		b.cfg.EnableMoECache, b.cfg.EnableNCPUMoe, b.cfg.EnableMTP, b.cfg.OperatorLoadShadow); err != nil {
		return fmt.Errorf("operator load: %w", err)
	}
	// R1177: allow bridge to create the multi-seq MTP helper only behind the
	// explicit parallel-MTP gate. The C bridge keeps the same hard guard.
	cfg.MTPParallel = MTPParallelEnabledR1177()

	// Normalization
	cfg.RMSNormEps = float32(b.cfg.DefaultRMSNormEps)

	// Прочее
	cfg.MainGPU = b.cfg.DefaultMainGPU
	cfg.NoMemoryMap = b.cfg.DefaultNoMemoryMap
	cfg.RPCBackend = b.cfg.DefaultRPCBackend
	// R105 (S1 плана 2026-10-07): узлы раскладки — в параметры моста.
	//
	// R108 (2026-10-12): предупреждение «транспорт не подключён» убрано — мост
	// теперь читает rpc_servers и сам сообщает, какие узлы подключились и сколько
	// устройств попало в раскладку. Прежний текст врал бы ровно рядом с этими
	// строками (живой прогон: «узел подключён, устройств 2» сразу после
	// «транспорт не подключён»).
	// R115: узлы берём только у activeRPCServers — при выключенном флаге
	// раскладки нет, и в мост не уходит ни одного адреса (иначе «выключено»
	// продолжало бы подключаться к узлам при загрузке модели).

	// R177 (2026-10-19): ПЕРЕД ЗАГРУЗКОЙ - ДОЖДАТЬСЯ, ПОКА УЗЕЛ СВОБОДЕН.
	//
	// Живая причина R174/R176: при reload узел ещё доигрывает прошлую сессию
	// (он обслуживает одно соединение), загрузка не регистрирует RPC-устройство,
	// и все слои уезжают на локальную карту. Раньше это выяснялось по скорости.
	// Теперь короткий гейт: пробуем РЕАЛЬНУЮ команду протокола (запрос памяти
	// устройства) несколько раз, и только потом грузим.
	// R380 (2026-11-01): результат гейта ОБЯЗАН влиять на список серверов.
	// Раньше при любом исходе адреса уходили в мост, и занятый узел ронял
	// процесс SIGSEGV'ом в cgo (negotiate_hello) вместо локальной загрузки.
	bridgeRPCServers := loadRPCServers
	if servers := b.activeRPCServers(); len(servers) > 0 {
		// R177: «узел ответил на реальную команду» фиксируем ВСЕГДА. Без этого
		// успешный гейт молчал, и по логу нельзя было отличить «узел был готов, а
		// загрузка всё равно не зарегистрировала RPC0» от «узел не был готов».
		//
		// R215: бюджет ожидания больше не 1.2 с. Узел обслуживает одно соединение,
		// и после сбоя мастера освобождается до ~1.5-2 минут (keepalive). За это
		// время лучше подождать, чем сложить все слои на локальную карту.
		budget := rpcReadyWaitBudget()
		attempts := rpcReadyWaitAttempts(budget, rpcReadyProbeDelay)
		ready, attempt := b.waitRPCNodeReadyForLoad(servers, attempts, rpcReadyProbeDelay)
		b.noteRPCReadyGate(ready)
		bridgeRPCServers = bridgeServersForLoadR380(loadRPCServers, ready)
		if ready {
			logger.Get().Infow(i18n.T("cppbackend.backend.layout_node_ready"),
				"model", name, "servers", servers, "attempt", attempt,
				"waited_ms", int64(attempt-1)*rpcReadyProbeDelay.Milliseconds())
		} else {
			// R214 (2026-10-21): узел слушает, но команду не принял — самый частый
			// случай на живом стенде: на узле висит сессия прошлого клиента (его
			// деструктор ещё не сработал), и VRAM держит веса этой сессии, а
			// новые подключения не обслуживаются. Говорим это прямо и называем
			// действие: перезапустить узел, иначе раскладка снова уедет на
			// локальную карту. Подробности — docs/operations/rpc-donor-vram-lifecycle.ru.md.
			logger.Get().Warnw(i18n.T("cppbackend.backend.layout_node_no_devices"),
				"model", name, "servers", servers, "attempts", attempt,
				"waited_ms", int64(attempt-1)*rpcReadyProbeDelay.Milliseconds(),
				"timeout_streak", b.RPCReadyTimeoutStreak(),
				"stuck_suspected", b.RPCLayoutStuckSuspected())
			logger.Get().Warnw("R380: узел не принял загрузку — в мост не передаём ни одного адреса, "+
				"грузим на локальные устройства (иначе llama.cpp падает в negotiate_hello)",
				"model", name, "skipped_servers", servers)
			if b.RPCLayoutStuckSuspected() {
				logger.Get().Errorw(i18n.T("cppbackend.backend.layout_node_stuck"),
					"model", name, "servers", servers, "timeout_streak", b.RPCReadyTimeoutStreak())
			}
		}
	}

	// R1095: RPC was part of the plan but the readiness gate rejected every
	// node. Do not let the bridge load a plan that assumed remote layers while
	// receiving no RPC devices (that ends in the same OOM/plan mismatch).
	// Apply the precomputed local plan if it is sufficient; otherwise fail
	// fast with rpc_load_failed_local_insufficient and explicit numbers.
	if len(loadRPCServers) > 0 && len(bridgeRPCServers) == 0 &&
		opts.FallbackR1095 != nil && opts.FallbackR1095.RPCPlanUsed {
		if !applyLocalFallbackPlanR1095(&opts, opts.FallbackR1095) {
			b.removeOwnInstance(name, inst)
			return loadPlanErrorR1095(LoadPlanCodeRPCLoadFailedLocalInsufficient, name,
				"RPC layout was unavailable before bridge load and no verified local fallback exists",
				fallbackPlanDetailsR1095(name, opts.FallbackR1095), nil)
		}
		opts.FallbackReasonR1095 = "rpc_gate_unavailable"
		opts.RPCUnavailableServersR1095 = append([]string(nil), loadRPCServers...)
		gpuLayers = opts.GPULayers
		cfg.NGPULayers = gpuLayers
		cfg.UseMmap = opts.UseMmap
		loadRPCServers = nil
		logger.Get().Warnw("R1095: RPC gate rejected all nodes — using precomputed local fallback plan",
			"model", name, "local_gpu_layers", gpuLayers,
			"local_stage", opts.FallbackR1095.Stage, "use_mmap", opts.UseMmap)
	}

	if servers := applyRPCServersR105(&cfg, bridgeRPCServers); len(servers) > 0 {
		logger.Get().Infow(i18n.T("cppbackend.backend.rpc_layout_handed_to_bridge"),
			"model", name, "servers", servers)
	}

	// R176 (2026-10-19): СПЛИТ ПРИМЕНЯЕТСЯ ТОЛЬКО К ТОМУ ЧИСЛУ УСТРОЙСТВ, ДЛЯ КОТОРОГО ПОСЧИТАН.
	//
	// Живой случай (reload из WebUI): сплит копировался из прошлого инстанса
	// (manual tensor split applied tensorSplit=[0.538, 0.462]), хотя RPC-узел на
	// этой загрузке не зарегистрировался, и устройство было одно. Лишние пропорции
	// llama.cpp молча игнорирует - ошибка не всплывает, слои уезжают на одну карту.
	if len(opts.TensorSplit) > 0 {
		// R178: ОДНА строка, объясняющая выбор устройств. Мост получает серверы
		// отдельно от сплита, поэтому расхождение «серверы передали, а сплит на одно
		// устройство» до сих пор было невидимым.
		if snap := b.rpcDeviceSnapshot(); true {
			var rem []string
			for _, d := range remoteDevices(snap) {
				rem = append(rem, d.Name)
			}
			logger.Get().Infow(i18n.T("cppbackend.backend.layout_devices_seen"),
				"model", name, "local_gpus", b.gpuCount, "remote_devices", rem,
				"active_servers", b.activeRPCServers(), "admitted_servers", b.admittedRPCServers(),
				"snapshot_devices", len(snap))
		}
		devices := b.gpuCount + len(remoteDevices(b.rpcDeviceSnapshot()))
		if !splitFitsDevices(opts.TensorSplit, devices) {
			logger.Get().Warnw(i18n.T("cppbackend.backend.tensor_split_not_applied"),
				"model", name, "split_len", len(opts.TensorSplit), "devices", devices,
				"split", opts.TensorSplit)
			opts.TensorSplit = nil
		}
	}

	// Пользовательский tensor split (если не авто)
	if len(opts.TensorSplit) > 0 {
		cfg.TensorSplit = opts.TensorSplit
		if b.gpuCount > 0 && len(opts.TensorSplit) > 0 {
			// R493e: в inst.info — только под b.mu (см. комментарий у публикации
			// инстанса выше).
			infoTensorSplit = append([]float32(nil), opts.TensorSplit...)
			cfg.MainGPU = 0
			logger.Get().Infow("manual tensor split applied",
				"model", name,
				"tensorSplit", opts.TensorSplit)
		}
	} else if b.cfg.AutoGPUDistribution && b.gpuManager != nil && b.gpuCount > 0 {
		// Multi-GPU: рассчитываем tensor split если включено авто-распределение
		//
		// S1 (2026-10-13): если подключены RPC-узлы, пропорции обязаны включать и
		// их — иначе llama.cpp раскладывает слои только по локальным картам, а
		// удалённое устройство из списка остаётся без весов (живой симптом:
		// «устройств в раскладке 2», а свободная память узла не используется).
		ts := b.gpuManager.CalculateTensorSplit(0) // 0 = unknown estimate
		// R906: tensor_split обязан описывать ТОТ ЖЕ список устройств, который
		// уйдёт в мост. Если донор не нужен (R871) или узел исключён, его
		// устройства не должны получать доли — иначе длина ratios разойдётся
		// с llama_model_params.devices.
		remote := remoteDevices(b.rpcDeviceSnapshot())
		switch {
		case opts.DonorNotNeededR871 || len(loadRPCServers) == 0:
			remote = nil
		case len(remote) > 0:
			allowed := make(map[string]bool, len(loadRPCServers))
			for _, ep := range loadRPCServers {
				allowed[ep] = true
			}
			kept := make([]bridge.DeviceInfo, 0, len(remote))
			for _, dev := range remote {
				ep := bridge.RPCEndpointForDeviceR901(dev.Name)
				// Пустой endpoint — неизвестная привязка (stub/старый мост);
				// не отбрасываем, чтобы не потерять устройство молча.
				if ep == "" || allowed[ep] {
					kept = append(kept, dev)
				}
			}
			remote = kept
		}
		if len(remote) > 0 {
			mode := layoutPlanMode()
			usedPlan := false
			if opts.TierPlanSet && mode != "legacy" {
				alloc := layoutplan.Allocate(opts.VRAMGPULayers, opts.RemoteCPULayers, b.layoutDevices(remote))
				if mode == "shadow" {
					if logger.Get() != nil {
						logger.Get().Infow("R906 layout plan shadow",
							"model", name,
							"ratios", alloc.Ratios(),
							"main_gpu", alloc.MainGPU,
							"warnings", alloc.Warnings)
					}
				} else if len(alloc.Warnings) == 0 {
					ts = tensorSplitFromAllocation(alloc)
					usedPlan = true
				} else if logger.Get() != nil {
					logger.Get().Warnw("R906 layout plan has warnings; keeping legacy RPC split",
						"model", name, "warnings", alloc.Warnings)
				}
			}
			if !usedPlan {
				if opts.TierPlanSet {
					// R906: VRAM → локальная RAM → RAM доноров. GPU-устройства
					// получают свою долю по VRAM, RPC CPU — только остаток по RAM.
					ts = b.gpuManager.CalculateTensorSplitWithRPCPriority(
						remote, opts.VRAMGPULayers, opts.RemoteCPULayers)
				} else {
					// Нет метаданных/плана — исторический расчёт по свободной
					// памяти всех устройств. Донорская CPU/RAM может участвовать,
					// пока worker не получил метаданные для точного tier-плана.
					if mode != "legacy" && logger.Get() != nil {
						logger.Get().Warnw("R906 layout plan unavailable; legacy RPC split may include RPC CPU/RAM",
							"model", name)
					}
					ts = b.gpuManager.CalculateTensorSplitWithRPC(remote)
				}
			}
		}
		if ts.GPUCount > 1 {
			cfg.TensorSplit = ts.Ratios
			cfg.MainGPU = ts.MainGPU
			// R493e: в inst.info — только под b.mu (см. комментарий у публикации).
			infoTensorSplit = append([]float32(nil), ts.Ratios...)
			logger.Get().Infow("multi-GPU tensor split applied",
				"model", name,
				"gpuCount", ts.GPUCount,
				"mainGPU", ts.MainGPU,
				"tensorSplit", ts.Ratios)
		}
	}

	// R60.57 follow-up: используем LoadModelWithEarlyHandle вместо LoadModel.
	// C-bridge (commit a62853e) теперь принимает out_handle parameter и
	// экспонирует early-allocated C handle в inst.handle.ptr СРАЗУ после
	// malloc+atomic_init. Это позволяет watcher goroutine (выше) вызвать
	// bridge.RequestLoadAbort на этом handle в реальном времени.
	//
	// inst.handle уже pre-allocated (path установлен). LoadModelWithEarlyHandle
	// заполнит ptr во время выполнения.
	// R118.16 (2026-10-14): сбрасываем план ПЕРЕД загрузкой — llama.cpp
	// наполнит его строками `load_tensors: layer N assigned to device X`, и без
	// сброса в план попали бы слои предыдущей модели.
	if opts.FallbackR1095 != nil {
		opts.FallbackR1095.RPCBridgeUsed = len(bridgeRPCServers) > 0
	}
	bridge.ResetDeviceLayers()
	bridge.ResetRecentLogLines()
	handle, err := bridge.LoadModelWithEarlyHandle(cfg, inst.handle)
	// Round 25 (2026-08-04): замеряем реальное время load'а для истории.
	// bridge.LoadModelWithEarlyHandle — blocking CGo, возвращает после
	// успешной загрузки. Эта метрика используется cppworker'ом для
	// динамической оценки estimatedLoadTimeMs (вместо хардкода 100 MB/s).
	loadStartTime := time.Now()
	if err != nil {
		// Сохраняем LoadingError на короткое время, чтобы UI мог показать
		// причину сбоя (даже после того, как inst удалён из b.models).
		// На практике inst удаляется сразу, поэтому ошибка возвращается
		// в ответе на /api/models/load и не попадает в /api/models,
		// но если клиент polling'ом проверял состояние — успеет увидеть state=loading
		// в течение ~миллисекунд до получения HTTP 500.
		//
		// R83 §9.6 D-B (2026-09-27): удаляем ТОЛЬКО СВОЙ инстанс. Раньше здесь
		// было безусловное `delete(b.models, name)`, и при перекрытии
		// load/unload это выбивало из реестра ЧУЖУЮ (уже новую) запись: другая
		// горутина успевала пересоздать inst и зарегистрировать его, а наш
		// провалившийся путь его стирал. Снаружи это выглядело как «model loaded
		// в логе, а /api/models → count=0» — тот самый симптом D-B, при котором
		// балансер не находил загруженную модель.
		b.removeOwnInstance(name, inst)
		// R1254: частично выделенная при неудачной загрузке VRAM могла уже
		// освободиться, но снимок b.gpuDevices обновлялся только после
		// успешного load; следующий memfit считал бы её занятой.
		b.refreshGPUDeviceVRAM()
		if b.metrics != nil {
			b.metrics.RecordRequest(name, 0, 0, false)
		}
		// R697 (2026-11-24): мост на провал загрузки отвечает только «failed to load
		// model from <путь>» — настоящая причина (unknown model architecture и т.п.)
		// остаётся в перехваченном логе llama.cpp. Приклеиваем вердикт ЗДЕСЬ, один
		// раз, чтобы его увидели все потребители: ответ /api/models/load, реестр
		// провалов (load_failures) и уведомление оператору. См. load_error_tail.go.
		return LoadErrorWithTail(fmt.Errorf("load model %s: %w", name, err))
	}

	// R248/B3 (2026-10-27): mmproj passthrough — проектор грузится ПОСЛЕ
	// текстовой модели (mtmd привязывается к llama_model). Ошибка проектора
	// НЕ отменяет загрузку: текстовая модель работоспособна, vision честно
	// остаётся выключенным (415 на картинки), а причина видна в
	// /api/models.visionError и в логе — вместо тихой «модель без глаз».
	if opts.MmprojPath != "" {
		// R493e: результат проектора — в локальных переменных, публикация под b.mu.
		infoMmprojPath = opts.MmprojPath
		if verr := handle.LoadMMProj(opts.MmprojPath); verr != nil {
			infoVision = false
			infoVisionError = verr.Error()
			logger.Get().Warnw("mmproj load failed: images stay unsupported (415)",
				"name", name, "mmproj", opts.MmprojPath, "error", verr.Error())
		} else {
			// R248/B3: приём картинок и буферизованный stream подключены на
			// обеих поверхностях (/api/chat и /v1/chat/completions). Поэтому
			// публикуем capability по факту загрузки проектора; операторский
			// стоп — CPPWORKER_VISION_MMPROJ=0/false/no/off.
			infoVision = handle.MMProjLoaded() && visionInferenceEnabled()
			infoVisionError = ""
			logger.Get().Infow("mmproj loaded",
				"name", name, "mmproj", opts.MmprojPath,
				"vision", infoVision, "marker", handle.MMProjMarker())
		}
	}

	// R83 §3.2 (2026-09-26): C-bridge клампит gpu_layers, если запрошенный
	// план заведомо не помещается в VRAM (см. c/bridge/bridge.c). Проверяем,
	// что фактический offload совпал с планом: молчаливое понижение до
	// CPU-only нельзя оставлять незамеченным в логах.
	// R861: при gpuLayers < 0 (значение по умолчанию — «все слои») мост
	// репортит фактическое число слоёв на GPU, а не -1; это не клампинг.
	if applied := bridge.GetLastGPULayers(); applied >= 0 && gpuLayers >= 0 && applied != gpuLayers {
		logger.Get().Warnw("C-bridge clamped gpu_layers (R83 §3.2): VRAM check rejected the planned offload",
			"name", name,
			"requestedGpuLayers", gpuLayers,
			"appliedGpuLayers", applied)
	}

	var loadedDeviceLayers []bridge.DeviceLayerRange

	// R176 (2026-10-19): СВЕРКА «ПЕРЕДАЛИ / ЗАГРУЗИЛОСЬ».
	//
	// Причина, найденная R174: серверы передавались (`RPC-раскладка передана в мост`),
	// бюджет их учитывал, но llama.cpp на загрузке печатал только `using device CUDA0` -
	// узел не становился устройством модели, и 42 слоя уезжали на локальную карту.
	// Проверяем ПО ФАКТУ и говорим вслух, а не оставляем оператору догадки по скорости.
	{
		// Сверяем именно то, что реально ушло в мост. activeRPCServers() —
		// это настройка узла: при R871 (модель влезает локально) и R380
		// (узел не готов) она непустая, но в эту загрузку серверы намеренно
		// не передавались. Проверка по настройке давала ложный
		// layout_degraded=true, после чего балансер R383 перезагружал
		// локальную модель «для лечения» — параллельно с реальной загрузкой
		// и с чужим окном из CPPWORKER_CTX_SIZE.
		servers := bridgeRPCServers
		layers := bridge.DeviceLayers()
		// R909: тип памяти диапазонов (VRAM/RAM) вычисляем до b.mu: снимок
		// rpcDevMu не должен браться под b.mu (обратный порядок блокировок).
		loadedDeviceLayers = b.annotateDeviceLayersMemoryTypeR909(layers)
		// R493e: результат — в локальные переменные, публикация под b.mu ниже.
		if degraded, reason := layoutRegistration(servers, layers); degraded {
			infoLayoutDegraded = true
			infoLayoutReason = reason
			logger.Get().Warnw(i18n.T("cppbackend.backend.layout_not_applied"),
				"name", name, "servers", servers, "layers", len(layers), "reason", reason)
		} else {
			infoLayoutDegraded = false
			infoLayoutReason = ""
		}
	}

	// Получаем метаданные
	meta, err := handle.GetMetadata()
	if err != nil {
		logger.Get().Warnw("failed to get metadata for model", "name", name, "error", err)
		meta = &bridge.ModelMetadata{
			Architecture:  "unknown",
			ContextLength: ctxSize,
		}
	}

	// Обновляем информацию
	//
	// R60.57 follow-up: НЕ переприсваиваем inst.handle — handle уже
	// pre-allocated (см. выше, перед watcher'ом) и содержит финальный
	// ptr после LoadModelWithEarlyHandle. Переприсвоение здесь создаёт
	// data race с watcher goroutine (которая читает inst.handle при
	// ctx.Done → bridge.RequestLoadAbort). Используем `handle` только
	// локально — он идентичен *inst.handle (тот же C-level ptr).
	b.mu.Lock()
	_ = handle // R60.57 follow-up: handle уже в inst.handle (pre-allocated)
	inst.metadata = meta
	// R714 (D2): публикация «загружено» — под tokenMu, потому что читатель
	// токенизации проверяет State и handle именно под tokenMu.RLock (см.
	// getInstanceForTokenize). Порядок захвата b.mu → tokenMu; handle.ptr к
	// этому моменту уже заполнен мостом (LoadModelWithEarlyHandle), поэтому
	// reader под tokenMu видит либо «ещё грузится», либо полностью готовый
	// handle — «полузагруженный» словарь он увидеть не может.
	inst.tokenMu.Lock()
	inst.info.State = StateLoaded
	inst.tokenMu.Unlock()
	// R493e: публикация того, что загрузчик посчитал ДО этого замка
	// (см. комментарий у публикации инстанса выше). Здесь и только здесь эти
	// поля попадают в inst.info, который читают снимки.
	if infoTensorSplit != nil {
		inst.info.TensorSplit = infoTensorSplit
	}
	// R862: узлы, с которыми реально загружена эта модель. По ним гейт перед
	// генерацией и watchdog не пробуют занятый rpc-server (одно соединение на
	// сервер) и не принимают молчание порта за смерть узла.
	if len(bridgeRPCServers) > 0 {
		inst.info.RPCServers = append([]string(nil), bridgeRPCServers...)
	}
	if infoMmprojPath != "" {
		inst.info.MmprojPath = infoMmprojPath
		inst.info.Vision = infoVision
		inst.info.VisionError = infoVisionError
	}
	inst.info.LayoutDegraded = infoLayoutDegraded
	inst.info.LayoutDegradedReason = infoLayoutReason
	inst.info.Architecture = meta.Architecture
	inst.info.NLayers = meta.NLayers
	if mmMeta, mmErr := b.modelMetaForVRAM(name); mmErr == nil && mmMeta != nil {
		inst.info.ExpertCount = mmMeta.ExpertCount
		inst.info.ExpertUsedCount = mmMeta.ExpertUsedCount
		inst.info.NextNPredictLayers = mmMeta.NextNPredictLayers
	}
	// R248: фактический offload вместо запрошенного. C-bridge клампит
	// gpu_layers под свободную VRAM (R83 §3.2), и до этой правки наружу уходило
	// ЗАПРОШЕННОЕ значение (-1 = «все слои»), хотя в логе могло быть 20/66.
	// Деградация больше не молчит: offloadDegraded + offloadNote видны в
	// /api/models, а не только в логе воркера.
	if applied := bridge.GetLastGPULayers(); applied >= 0 {
		inst.info.GPULayers = applied
		if meta.NLayers > 0 && applied < meta.NLayers {
			inst.info.OffloadDegraded = true
			inst.info.OffloadNote = fmt.Sprintf("%d/%d слоёв на GPU, остальное в RAM/CPU", applied, meta.NLayers)
			// R1100: явно запрошенный partial offload — не нехватка VRAM.
			// Предупреждение «does not fit» оставляем только для AUTO/всех слоёв
			// или когда мост/план реально урезал запрошенное число.
			if partialOffloadConfiguredR1100(requestedGPULayers, applied, meta.NLayers) {
				logger.Get().Infow("partial GPU offload configured by load plan/profile",
					"name", name, "requested_gpu_layers", requestedGPULayers,
					"applied_gpu_layers", applied, "n_layers", meta.NLayers,
					"note", inst.info.OffloadNote)
			} else {
				logger.Get().Warnw("partial GPU offload: model does not fit VRAM",
					"name", name, "requested_gpu_layers", requestedGPULayers,
					"applied_gpu_layers", applied, "n_layers", meta.NLayers,
					"note", inst.info.OffloadNote)
			}
		}
	}
	inst.info.NHeads = meta.NHeads
	inst.info.NKvHeads = meta.NKvHeads // BUG 13
	// R705 (2026-11-24): ширина головы K/V — РЕАЛЬНАЯ, из llama.cpp.
	//
	// Раньше здесь было то, что присылал C-мост, а мост считал n_embd/n_heads
	// (c/bridge/bridge.c, bridge_get_model_metadata): у Qwen3-4B публиковалось 80
	// при реальных 128, у gemma-4-E4B — 320 при 512. Число уезжало в /api/models
	// → балансер (KV/токен, R659, AutoTune) и занижало KV (Qwen3-4B — на 60 %).
	// Теперь мост отдаёт n_embd_head_k_full/v_full из llama_hparams (там лежит
	// <arch>.attention.key_length), а HeadDimSource говорит, факт это или прежняя
	// формула — чтобы занижение больше не выглядело измерением.
	inst.info.HeadDimK = meta.HeadDimK // R705: llama_hparams.n_embd_head_k_full
	inst.info.HeadDimV = meta.HeadDimV // R705: llama_hparams.n_embd_head_v_full
	inst.info.HeadDimSource = resolveHeadDimSourceR705(meta.HeadDimSource, meta.HeadDimK)
	inst.info.NEmbd = meta.NEmbd
	inst.info.NVocab = meta.NVocab
	// R83-fix: реальное окно пишем ниже (после чтения у llama.cpp) — здесь
	// оставляем запрошенное как стартовое значение.
	inst.info.ContextSize = ctxSize
	inst.info.GGUFContextLength = meta.ContextLength
	loadedSizeBytes := meta.SizeTotalBytes
	// R860: llama.cpp отдаёт SizeTotalBytes по первому shard'у split GGUF;
	// для карточки/планировщика нужна сумма всех частей.
	if mmMeta, mmErr := b.modelMetaForVRAM(name); mmErr == nil && mmMeta != nil &&
		mmMeta.SizeBytes > 0 && uint64(mmMeta.SizeBytes) > loadedSizeBytes {
		loadedSizeBytes = uint64(mmMeta.SizeBytes)
	}
	inst.info.SizeBytes = loadedSizeBytes
	inst.info.GPUCount = b.gpuCount
	// R118.16 (2026-10-14): точная раскладка из лога этой загрузки.
	//
	// Ограничение (осознанное): план хранится в мосте глобально, поэтому при
	// ДВУХ одновременных загрузках он относится к последней завершившейся.
	// От перепутывания защищает проверка суммы в потребителе (балансер
	// принимает план только если сумма слоёв = n_layers + 1, см.
	// layerPlanFromExactR118) — при несовпадении он показывает расчёт.
	// R909: тип памяти каждого диапазона (VRAM/RAM) уже проставлен до b.mu.
	inst.info.DeviceLayers = loadedDeviceLayers
	// R901: при AUTO (gpuLayers < 0) C-мост отдаёт последнее отрицательное
	// n_gpu_layers как 0, хотя раскладка уже исполняется на CUDA/RPC. Это
	// рождало ложное «cpu_only» и занижало size_vram. Если запрошен AUTO и
	// device_layers содержит GPU/RPC, восстанавливаем фактическое число слоёв.
	if gpuLayers < 0 && inst.info.GPULayers == 0 {
		if actual := gpuLayersFromDeviceLayersR901(inst.info.DeviceLayers, meta.NLayers); actual > 0 {
			inst.info.GPULayers = actual
			if meta.NLayers > 0 && actual >= meta.NLayers {
				inst.info.OffloadDegraded = false
				inst.info.OffloadNote = ""
			}
			logger.Get().Infow("R901: applied GPU layers derived from device_layers",
				"name", name, "gpu_layers", actual, "n_layers", meta.NLayers)
		}
	}

	// Round 25: записываем реальное время load'а в историю для
	// последующей динамической оценки estimatedLoadTimeMs.
	// sizeBytes = meta.SizeTotalBytes (от llama.cpp, точнее чем os.Stat).
	b.RecordLoadTime(LoadTimeRecord{
		SizeBytes:   int64(loadedSizeBytes),
		ContextSize: ctxSize,
		DurationMs:  time.Since(loadStartTime).Milliseconds(),
		Timestamp:   time.Now(),
	})

	// Session 16 (2026-06-27): Parallel + KVCacheType.
	// Сохраняем реально применённые значения opts в ModelInfo, чтобы:
	//   1. UI мог показать "parallel=4, kv=q8_0" в карточке модели;
	//   2. reload на тот же path через /api/models/reload видел, что
	//      текущая загрузка эквивалентна (sameLoadOptions);
	//   3. metrics broker экспортировал parallel/kvCacheType в /metrics.
	// opts — value type (не pointer), так что он всегда non-nil после
	// LoadModelWithOpts (даже если caller передал zero-value).
	//
	// R83-fix (2026-09-29): пишем ФАКТИЧЕСКОЕ число слотов, а не opts.Parallel.
	//
	// Было: info.Parallel = opts.Parallel, то есть 0, когда параллельность взята
	// из CPPWORKER_N_PARALLEL. При этом SlotManager инициализировался ниже
	// РЕАЛЬНЫМ числом (maxSlots=2), а в /api/models уходило `max_slots: 1`
	// (handlers_model.go берёт его из ModelInfo.Parallel). Из-за этого:
	//   - балансер НЕ мог узнать реальную вместимость воркера («capacity from
	//     model slots» не срабатывал: наблюдалось max_slots=1 при двух слотах);
	//   - WebUI и автотюн видели single-slot, хотя модель обслуживала два
	//     клиента одновременно.
	requestedParallel := resolveNParallel(opts.Parallel, b.cfg.DefaultNParallel)
	inst.info.Parallel = requestedParallel
	inst.info.KVCacheType = opts.KVCacheType
	// R933: сохраняем итоговые параметры раскладки/блокировки — после
	// авто-расчёта tensor split и правок main_gpu выше.
	inst.info.SplitMode = cfg.SplitMode
	inst.info.MainGPU = cfg.MainGPU
	inst.info.UseMlock = cfg.UseMlock
	// R1095: after an RPC-gate fallback this reflects the local plan's mmap
	// decision; publishing here keeps the R493e rule (no inst.info writes
	// between instance publication and this locked section).
	inst.info.UseMmap = opts.UseMmap
	// R861 (2026-12-07): фактически запрошенные расширенные параметры llama.cpp.
	// Храним копию: caller может переиспользовать свой объект, а ModelInfo читают
	// снимки /api/models и reload-путь (наследование при перезагрузке).
	if opts.Advanced != nil && !opts.Advanced.IsZero() {
		inst.info.Advanced = opts.Advanced.Clone()
	}
	if opts.OperatorLoad != nil && !opts.OperatorLoad.IsZero() {
		inst.info.OperatorLoad = opts.OperatorLoad.Clone()
		planned := AppliedOperatorLoadR1115(
			opts.OperatorLoad, b.cfg.EnableMoECache, b.cfg.EnableNCPUMoe, b.cfg.EnableMTP, false)
		inst.info.OperatorLoadPlanned = planned
		if b.cfg.OperatorLoadShadow {
			inst.info.OperatorLoadApplied = nil
		} else {
			inst.info.OperatorLoadApplied = planned
		}
	}
	// Окно на клиента — из фактического суммарного n_ctx и числа слотов.
	//
	// R83-fix (2026-09-30): числа берём у llama.cpp (llama_n_ctx / llama_n_ctx_seq),
	// а не из запроса. llama.cpp выравнивает их (n_ctx_seq = PAD(n_ctx/slots, 256),
	// затем n_ctx = n_ctx_seq × slots), и запрошенное отличалось от фактического:
	// на стенде 31974 против 32256. Из-за этого /api/models отдавал одно, модель
	// имела другое, и балансер, округляя вверх, просил больше реального окна.
	actualCtx, actualCtxSeq := ctxSize, 0
	if handle != nil {
		if c, s, err := bridge.GetContextSizes(handle); err == nil && c > 0 {
			actualCtx, actualCtxSeq = c, s
		} else if err != nil {
			logger.Get().Debugw(i18n.T("cppbackend.backend.ctx_sizes_unreadable"),
				"name", name, "requested_n_ctx", ctxSize, "error", err)
		}
	}
	inst.info.ContextSize = actualCtx
	if actualCtxSeq > 0 {
		inst.info.ContextPerSeq = actualCtxSeq
	} else {
		inst.info.ContextPerSeq = ContextPerSlot(actualCtx, requestedParallel)
	}
	if actualCtx != ctxSize {
		logger.Get().Infow(i18n.T("cppbackend.backend.ctx_window_differs"),
			"name", name, "requested_n_ctx", ctxSize,
			"actual_n_ctx", actualCtx, "context_per_seq", inst.info.ContextPerSeq)
	}

	// Round 13 (2026-07-28): initialize SlotManager после успешной загрузки.
	// maxSlots = resolveNParallel(opts, config) — то же правило, что ушло в
	// C-bridge выше, поэтому SlotManager и llama.cpp всегда согласованы
	// (Parallel=0/1 → single-slot, Round 8 behavior; explicit N или
	// CPPWORKER_N_PARALLEL → N слотов).
	//
	// R83 (2026-09-29): до этого здесь стояло max(1, opts.Parallel) —
	// CPPWORKER_N_PARALLEL в SlotManager не учитывался (см. комментарий у
	// cfg.NParallel выше).
	parallelSlots := parallelSlotsFor(requestedParallel)
	inst.slots = NewSlotManager(parallelSlots)
	// R1101: при ручном плане включаем slotplan.Manager. План уже проверен
	// NormalizeSlotPlanLoadOptsR1101; здесь дополнительно сверяем modelMaxCtx по
	// реальному обучающему окну модели и публикуем фактические поля.
	if opts.SlotPlan != nil {
		mgr, compiled, planErr := NewSlotPlanManagerR1101(opts.SlotPlan, int(meta.ContextLength))
		if planErr != nil {
			return fmt.Errorf("slot plan: %w", planErr)
		}
		inst.slotPlan = mgr
		inst.info.SlotPlan = opts.SlotPlan.Clone()
		inst.info.SlotClasses = mgr.Status()
		inst.info.KVUnified = true
		inst.info.Parallel = compiled.SlotCount()
		inst.info.ContextPerSeq = compiled.MaxSlotCtx()
		inst.info.ContextSize = actualCtx
		logger.Get().Infow("R1101: slot plan active",
			"name", name, "slots", compiled.SlotCount(),
			"total_ctx", actualCtx, "plan_total_ctx", compiled.TotalCtx,
			"max_slot_ctx", compiled.MaxSlotCtx(), "kv_unified", true,
			"classes", len(compiled.Classes))
	}
	logger.Get().Infow("slot manager initialized",
		"name", name,
		"maxSlots", parallelSlots,
		"parallel", opts.Parallel,
		"defaultNParallel", b.cfg.DefaultNParallel)

	// Round 15.1 (2026-07-30): initialize BatchedScheduler если включён
	// (per-model override или global toggle). Требует Parallel >= 2 потому
	// что batched path занимает слоты 0..N-1 (n_seq_max=Parallel) и
	// переиспользует освободившиеся seq_id с очисткой KV. NParallel в
	// BatchedSchedulerConfig = Parallel (max concurrent sessions).
	//
	// Effective flag = opts.EnableBatchedParallel (если != nil) иначе
	// b.cfg.EnableBatchedParallel (env / JSON config). Per-model wins.
	enableBatched := b.cfg.EnableBatchedParallel
	if opts.EnableBatchedParallel != nil {
		enableBatched = *opts.EnableBatchedParallel
	}
	// R1177: the parallel MTP path only exists in BatchedScheduler. If the
	// operator enabled the gate and loaded MTP with n_parallel>1, force the
	// batched path instead of silently falling into the single-seq bridge.
	mtpParallel := cfg.LoadMTP && parallelSlots >= 2 && MTPParallelEnabledR1177()
	if mtpParallel {
		enableBatched = true
	}
	if enableBatched && parallelSlots >= 2 {
		bs, err := NewBatchedScheduler(BatchedSchedulerConfig{
			Model:        handle,
			NParallel:    int32(parallelSlots),
			MTP:          mtpParallel,
			MTPMaxDraft:  cfg.MTPMaxDraft,
			PrefillChunk: batchedPrefillChunkR1256(),
			// R909: лимит ОДНОГО llama_decode. Длинный prompt режется по нему
			// в BatchedScheduler; иначе llama.cpp падает на
			// GGML_ASSERT(n_tokens_all <= n_batch) (Cline: 25 057 > 1024).
			NBatch:    batchSize,
			WindowMs:  5,        // 5ms batching window (per design doc R3)
			ModelLock: &inst.mu, // serialize llama_decode access (Round 8 BUGFIX)
		})
		if err != nil {
			logger.Get().Warnw("BatchedScheduler init failed, falling back to Round 13 path",
				"name", name, "error", err)
		} else {
			bsCtx, bsCancel := context.WithCancel(context.Background())
			inst.batchedScheduler = bs
			inst.batchedSchedulerCancel = bsCancel
			inst.info.BatchedParallel = true
			go bs.Run(bsCtx)
			logger.Get().Infow("BatchedScheduler started (Round 15.1 batched parallel mode)",
				"name", name, "n_parallel", parallelSlots, "n_batch", bs.nBatch, "window_ms", 5)
		}
	} else if enableBatched && parallelSlots < 2 {
		logger.Get().Warnw("EnableBatchedParallel=true but parallel < 2; ignoring (need parallel >= 2 for batched seq_ids)",
			"name", name, "parallel", parallelSlots)
	}

	if inst.info.KVCacheType == "" {
		// Fallback на default (аналогично line 452 для cfg.KVCacheType).
		// Без этого /api/show показывает пустую строку, хотя llama.cpp использует
		// DefaultKVCacheType (f16).
		inst.info.KVCacheType = b.cfg.DefaultKVCacheType
	}
	// Round 17 (2026-07-31): resolve reasoningEnabled для этой модели ОДИН раз
	// при LoadModel. Per-model override (opts.EnableReasoning) имеет приоритет
	// над global default. Это source of truth для parser'а — handler читает
	// через inst.reasoningEnabled, чтобы IsReasoningModel(name) whitelist
	// не пропускал qwen3-instruct с SOFT prompt reasoning.
	enableReasoning := b.cfg.DefaultEnableReasoning
	if opts.EnableReasoning != nil {
		enableReasoning = *opts.EnableReasoning
	}
	inst.reasoningEnabled = enableReasoning
	inst.info.ReasoningEnabled = enableReasoning
	b.mu.Unlock()

	// Инициализируем lastUsedAt моментом загрузки, чтобы IdleUnloadManager
	// не считал только что загруженную модель сразу idle. Дальше Generate/GenerateStream
	// будут обновлять его на каждом запросе.
	inst.lastUsedAt.Store(time.Now())

	// R83 (2026-09-29): обновляем снимок свободной VRAM СРАЗУ после загрузки модели.
	//
	// Зачем. MemfitBudget больше не зовёт bridge.GetGPUInfo (см. memfit_adapter.go:
	// CUDA-вызовы сериализуются и подвешивали GET /api/models на время генерации).
	// Бюджет читает снимок b.gpuDevices, поэтому его надо освежать в точках, где
	// VRAM действительно меняется — то есть после загрузки/выгрузки модели.
	// Здесь инференса нет, CUDA свободна, вызов мгновенный.
	b.refreshGPUDeviceVRAM()

	// Записываем метрики
	if b.metrics != nil {
		b.metrics.RecordLoad(name)
	}

	// Round 22 (2026-08-03): записать name → path в ModelManager.nameHistory
	// чтобы resolveModelPath мог найти alias после idle-unload.
	// Без этого: auto-load для alias "qwen3-4b" (когда в директории 2+ .gguf)
	// падает с HTTP 500 "models/qwen3-4b.gguf not found".
	if mm := b.modelManager; mm != nil {
		mm.RecordModelLoad(name, path)
	}

	logger.Get().Infow("model loaded",
		"name", name,
		"path", path,
		"architecture", meta.Architecture,
		"layers", meta.NLayers,
		"gpuLayers", gpuLayers,
		"ctxSize", ctxSize,
		"batchSize", batchSize,
		"flashAttnType", opts.FlashAttnType,
		"gpuCount", b.gpuCount)

	// R901: health barrier ПОСЛЕ загрузки и ДО объявления модели готовой.
	// Раньше модель считалась loaded, а первый инференс выяснял, что RPC-узел
	// уже недоступен, и клиент получал 502. Проверяем фактический загрузочный
	// состав, только если раскладка реально применилась (не degraded), и при
	// отказе выгружаем модель, чтобы следующий запрос мог перестроить план.
	if len(bridgeRPCServers) > 0 && !infoLayoutDegraded {
		// R901: если мост уже записал фактическую раскладку, занятые RPC-узлы
		// не пробуем — это busy-сессия текущей модели (R885), а не мёртвый узел.
		probe, known := rpcHealthProbeServersForInstanceR901(inst)
		if !known {
			probe = bridgeRPCServers
		}
		if bad := unreachableRPCServers(probe, RPCHealthDialTimeout); len(bad) > 0 {
			logger.Get().Errorw("R901: post-load RPC health check failed — unloading model",
				"name", name, "unreachable", strings.Join(bad, ","),
				"servers", strings.Join(bridgeRPCServers, ","))
			// R1254: loadSingleFlight уже удерживается этой загрузкой —
			// публичный UnloadModel взял бы тот же lock и дал бы deadlock.
			if err := b.unloadModel(name, nil); err != nil {
				logger.Get().Errorw("R901: unload after post-load RPC failure failed",
					"name", name, "error", err)
			}
			return &RPCNodeUnreachableError{
				Endpoint: bad[0],
				Reason:   i18n.T("cppbackend.rpc_health.no_tcp_answer_before_generation"),
			}
		}
	}

	// R114 (2026-10-13): модель загружена с раскладкой — включаем наблюдение за
	// узлами. Пропажа узла ПОСЛЕ загрузки иначе проявляется только на следующем
	// запросе: llama.cpp обращается к мёртвому устройству и падает с abort().
	// Watchdog выгружает модель в простое, и следующий запрос грузит её заново.
	if len(bridgeRPCServers) > 0 {
		b.startRPCWatchdog(name, bridgeRPCServers)
	}

	return nil
}
