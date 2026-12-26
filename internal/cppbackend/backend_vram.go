package cppbackend

import (
	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/internal/memfit"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
	"os"
)

// refreshGPUDeviceVRAM — R66d (2026-09-23): обновляет свободную/полную VRAM
// каждого устройства из C-bridge (NVML).
//
// Зачем отдельный метод: b.gpuDevices заполняется один раз при инициализации и
// больше не обновляется, а от его VRAMFreeMB зависит решение
// CalculateOptimalGPULayers о числе слоёв на GPU. Устаревший снимок приводил к
// ложному «не хватает VRAM» и частичному CPU-offload сразу после reload
// (подробности — в комментарии в CalculateOptimalGPULayers).
//
// В stub-сборке (--tags llama_stub) bridge.GetGPUInfo всегда возвращает ошибку,
// поэтому инжектированные в тестах значения gpuDevices остаются нетронутыми.
func (b *Backend) refreshGPUDeviceVRAM() {
	if b == nil || b.gpuCount <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := 0; i < b.gpuCount; i++ {
		dev, err := bridge.GetGPUInfo(i)
		if err != nil || dev == nil {
			continue
		}
		if i < len(b.gpuDevices) {
			b.gpuDevices[i].VRAMFreeMB = dev.VRAMFreeMB
			b.gpuDevices[i].VRAMTotalMB = dev.VRAMTotalMB
		}
	}
}

// estimateKVCacheMB вычисляет размер KV Cache в MB для заданных параметров модели.
// Формула:
//
//	KV Cache (bytes) = (head_dim_k + head_dim_v) × n_layers × n_ctx × n_kv_heads × bytes_per_elem
//
// где head_dim_k/v — РЕАЛЬНЫЕ ширины голов K и V (R705: из llama_hparams, то есть
// <arch>.attention.key_length/value_length). Если они не переданы (0), берётся
// прежняя формула n_embd / n_heads — для вызовов без геометрии и для сверки.
// Для GQA моделей n_kv_heads < n_heads, для MHA n_kv_heads = n_heads.
//
// Добавляет 10% буфера безопасности для избежания граничных OOM.
// EstimateKVCacheMB — экспорт расчёта KV-кэша для потребителей вне пакета.
//
// ЗАЧЕМ (R313). cppworker отдаёт `size_vram` в /api/models и /api/ps — «сколько
// модель занимает в VRAM». Раньше это была ГРУБАЯ оценка `size × 3.0` (допущение
// «квантованные веса разворачиваются в fp16»), без KV и без учёта частичной
// выгрузки: на стенде gemma (4.2 ГБ, ctx 32768) показывала 12.6 ГБ VRAM на
// 8-гиговой карте. Число уезжало в балансер (poller → VRAMUsage), а оттуда в
// autotune-бюджет: `min(free + usage, total)` клипуется размером карты, поэтому
// решения не ломались, но оператор видел физически невозможное значение.
//
// R705 (2026-11-24): head_dim_k/head_dim_v — ПАРАМЕТРЫ, а не n_embd/n_heads.
// У Qwen3-4B это 128 против 80 (KV занижался на 60 %), у gemma-4-E4B — 512
// против 320, у Inkling-2-Mini — 128 против 96. size_vram — не только показ: он
// уезжает в балансер (VRAMUsage → autotune-бюджет), поэтому ширина обязана быть
// реальной. Ноль в параметрах означает «геометрии нет» и включает прежнюю
// формулу — обратная совместимость всех существующих вызовов сохранена.
//
// Считать KV здесь, а в воркере — только вызывать: второй формулы быть не должно
// (иначе «в логе одно, в решении другое», ровно как в R83).
func EstimateKVCacheMB(nLayers, nHeads, nKvHeads, nEmbd, headDimK, headDimV, nCtx int, kvType string) int {
	return int(estimateKVCacheMB(nLayers, nHeads, nKvHeads, nEmbd, headDimK, headDimV, nCtx, kvType))
}
func estimateKVCacheMB(nLayers, nHeads, nKvHeads, nEmbd, headDimK, headDimV, nCtx int, kvCacheType string) uint64 {
	if nLayers <= 0 || nCtx <= 0 {
		return 0
	}

	// Ширина головы: сначала РЕАЛЬНАЯ (R705), затем прежняя формула.
	// Safe-fail сохраняется: если ни реальной ширины, ни n_embd/n_heads нет,
	// посчитать корректно нельзя, и лучше вернуть 0, чем выдумать число
	// (caller использует другой метод оценки / консервативный fallback).
	hdK, hdV := headDimK, headDimV
	if hdK <= 0 || hdV <= 0 {
		if nHeads <= 0 || nEmbd <= 0 {
			return 0
		}
		formula := nEmbd / nHeads
		if hdK <= 0 {
			hdK = formula
		}
		if hdV <= 0 {
			hdV = hdK
		}
	}
	if hdK <= 0 || hdV <= 0 {
		return 0
	}

	if nKvHeads <= 0 {
		nKvHeads = nHeads // MHA (no GQA)
	}
	if nKvHeads <= 0 {
		return 0
	}

	// KV Cache = (K+V) × n_layers × n_ctx × n_kv_heads × bytes_per_elem
	//
	// R67a (2026-09-23): bytes_per_elem зависит от kvCacheType (f16 → 2 байта,
	// q8_0 → 34/32, q4_0 → 18/32). Раньше всегда было 2 (fp16), из-за чего при
	// q8_0/q4_0 требования к VRAM завышались в 2-4 раза и n_ctx упирался в
	// заниженный потолок даже на GPU с большим запасом VRAM.
	num, den := kvCacheBytesPerElem(kvCacheType)
	elements := uint64(hdK+hdV) * uint64(nLayers) * uint64(nCtx) * uint64(nKvHeads)
	kvBytes := elements * num / den

	// Конвертируем в MB и добавляем 10% безопасности
	kvMB := kvBytes / (1024 * 1024)
	kvMB = kvMB + kvMB/10 // +10% safety buffer

	return kvMB
}

// checkVRAMForModel проверяет, достаточно ли видеопамяти для загрузки модели
// и автоматически подбирает оптимальное количество GPU-слоёв.
// Возвращает (opts, error) — модифицированные опции с оптимальными GPU-слоями.
func (b *Backend) checkVRAMForModel(name string, path string, opts LoadModelOpts) (retOpts LoadModelOpts, retErr error) {
	// Panic recovery: readGGUFHeaderInfo может запаниковать если GGUF файл повреждён.
	// В этом случае пропускаем VRAM-проверку и загружаем модель с оригинальными опциями.
	defer func() {
		if r := recover(); r != nil {
			logger.Get().Errorw("panic in checkVRAMForModel (GGUF header read), skipping VRAM check",
				"model", name,
				"path", path,
				"recover", r)
			retOpts = opts // возвращаем оригинальные опции без изменений
			retOpts.PlanUnknown = true
			retErr = nil // не блокируем загрузку
		}
	}()

	// Получаем размер файла модели. R860: у split GGUF os.Stat(first part)
	// даёт только первую часть; берём суммарный размер из инвентаря, иначе
	// планировщик занижает веса и может увести слишком много слоёв на GPU.
	fi, err := os.Stat(path)
	if err != nil {
		// Если файл не существует, пропускаем проверку (может быть ещё не скачан)
		return opts, nil
	}
	modelSizeBytes := fi.Size()

	// Извлекаем метаданные из GGUF header ДО загрузки модели.
	var header *GGUFHeaderInfo
	totalLayers := 0
	nHeads := 0
	nKvHeads := 0
	nEmbd := 0
	specArch := ""
	loopCount, loopStart, loopEnd := 0, 0, 0

	// R760: источник чисел — МЕТАДАННЫЕ ФАЙЛА, а не загруженная модель.
	//
	// ПОЧЕМУ ПОРЯДОК ИЗМЕНЁН. ModelInfo.NLayers приходит из llama.cpp
	// (llama_model_n_layer = n_layer_all − nextn), то есть для loop-схемы это
	// ВИЗИТЫ (48 у Inkling-2), а block_count в файле — физические блоки (24).
	// Раньше загруженная модель давала 48, незагруженная — 24, поэтому один и тот
	// же reload считался по-разному; а memfit.LayerMap поверх 48 «физических»
	// добавлял ещё проходы ядра и получал 72 визита. Физические блоки и loop-ключи
	// теперь всегда из файла (кэш сканера → заголовок → и только потом loaded info).
	meta, _ := b.modelMetaForVRAM(name)
	if meta != nil {
		totalLayers = meta.NLayers
		nHeads = meta.NHeads
		nKvHeads = meta.NKvHeads
		nEmbd = meta.NEmbd
		specArch = meta.Architecture
		loopCount, loopStart, loopEnd = meta.LoopCount, meta.LoopCoreStart, meta.LoopCoreEnd
		if meta.SizeBytes > modelSizeBytes {
			modelSizeBytes = meta.SizeBytes
		}
	}
	if totalLayers <= 0 {
		var readErr error
		header, readErr = readGGUFHeaderInfo(path)
		if readErr == nil && header != nil {
			totalLayers = header.NLayers
			nHeads = header.NHeads
			nKvHeads = header.NKvHeads
			nEmbd = header.NEmbd
			specArch = header.Architecture
			loopCount, loopStart, loopEnd = header.LoopCount, header.LoopCoreStart, header.LoopCoreEnd
		}
	}
	// Метаданных файла нет вообще — остаётся загруженная модель (её NLayers — уже
	// визиты, поэтому loop-схему здесь не восстанавливаем: Physical = Visits даёт
	// заведомо завышенную долю весов на единицу оффлоада, то есть безопасный план).
	if totalLayers <= 0 {
		if info, err := b.GetModel(name); err == nil && info.NLayers > 0 {
			totalLayers = info.NLayers
			nHeads = info.NHeads
			nKvHeads = info.NKvHeads
			nEmbd = info.NEmbd
			specArch = info.Architecture
			logger.Get().Warnw("R760: нет метаданных файла, раскладка по загруженной модели (визиты как блоки)",
				"model", name, "n_layers_of_loaded", info.NLayers)
		}
	}
	// Если GGUF header не дал результатов — fallback на эвристику по размеру файла
	if totalLayers <= 0 {
		totalLayers = estimateLayersFromFileSize(modelSizeBytes)
		// nHeads и nEmbd остаются 0, но nKvHeads=2 чтобы estimateKVCacheMB сработал с fallback
		if nKvHeads <= 0 {
			nKvHeads = 2
		}
	}

	// R67a: в оценке VRAM учитываем фактический тип KV-cache (из запроса/профиля,
	// иначе дефолт cppworker). Без этого при q8_0/q4_0 требования завышались в
	// 2-4 раза и модель уходила в частичный CPU-offload при свободной VRAM.
	effectiveKV := effectiveKVCacheType(opts.KVCacheType, b.cfg.DefaultKVCacheType)

	// R83, шаг 3 миграции: решение «влезает ли модель и сколько слоёв на GPU»
	// принимает internal/memfit — единственный предикат computeSplit. Прежний
	// CalculateOptimalGPULayers считал веса как «размер × 0.7», KV — по всем блокам
	// с head_dim = n_embd/n_heads, а RAM сравнивал с MemTotal; из-за этого
	// llama.cpp получал gpu_layers=0 и грузил модель целиком на CPU.
	spec := MemfitSpecFromValues(name, modelSizeBytes, totalLayers, nHeads, nKvHeads, nEmbd, 0, 0, 0)
	// R760: loop-схема — до всякого расчёта. header.NLayers = block_count (блоки с
	// весами), а llama.cpp получит n_gpu_layers в визитах; без этих ключей план
	// «24 слоя» означал «24 из 48 визитов», то есть ноль блоков на GPU.
	applyLoopSchemaToSpec(&spec, specArch, loopCount, loopStart, loopEnd)
	// R1144: host experts from operatorLoad.nCpuMoe are CPU-only and must not be
	// counted as GPU-offload candidates by memfit.
	if opts.OperatorLoad != nil && opts.OperatorLoad.NCPUMoe != nil && meta != nil {
		spec.HostExperts = hostExpertBytesForNCpuMoeR1144(meta, *opts.OperatorLoad.NCPUMoe)
	}
	// R1095: the RPC-aware budget is only valid if this load will actually use
	// RPC capacity. After R909/disabled/unreachable RPC the planner must use
	// local VRAM+RAM; otherwise remote RAM silently appears in a local plan.
	budgetLocal := b.MemfitBudgetLocal()
	budgetAll := budgetLocal
	if !opts.LocalOnlyR1095 {
		budgetAll = b.MemfitBudgetFor(name)
	}
	slotsForReserve := resolveNParallel(opts.Parallel, b.cfg.DefaultNParallel)
	if slotsForReserve < 1 {
		slotsForReserve = 1
	}
	ApplyOperatorMemoryBudgetForSlotsR1166(opts.OperatorLoad, &budgetLocal, slotsForReserve)
	if !opts.LocalOnlyR1095 {
		ApplyOperatorMemoryBudgetForSlotsR1166(opts.OperatorLoad, &budgetAll, slotsForReserve)
	}
	if meta != nil {
		applyKVPlanToSpec(&spec, meta)
	} else if mm := b.ModelManager(); mm != nil {
		// R83 (2026-10-01): GetModelMetaResolved, а не GetModelMeta — клиент зовёт
		// модель без «.gguf», и прямой lookup молча возвращал ошибку. Тогда KV
		// считался по всем слоям (у gemma-4 3.17 GB вместо 294 MiB) и вердикт
		// уходил в partial_offload/35 слоёв.
		if m2, err := mm.GetModelMetaResolved(name); err == nil && m2 != nil {
			applyKVPlanToSpec(&spec, m2)
		}
	}
	geometryKnown := spec.Complete()
	opts.GeometryKnownR1095 = geometryKnown
	// R396 (2026-11-04): режим mmap решается ДО memfit.
	//
	// 2026-06-26 BUGFIX (сохранено): для больших моделей (model_size > 70% свободной
	// VRAM) принудительно включаем useMmap=true. Без mmap веса форсируются в VRAM,
	// что приводит к OOM на partial offload.
	//
	// ПОЧЕМУ РЕШЕНИЕ ПЕРЕЕХАЛО ВЫШЕ. memfit обязан считать раскладку в том режиме,
	// в котором загрузка реально пойдёт: с mmap веса не обязаны быть резидентными в
	// RAM. Раньше эвристика срабатывала ПОСЛЕ вердикта, поэтому большая модель
	// отвергалась по RAM («does_not_fit») ещё до того, как mmap включался, — хотя
	// именно mmap и делает такую загрузку возможной.
	totalVRAMMB := uint64(0)
	b.mu.RLock()
	for _, dev := range b.gpuDevices {
		totalVRAMMB += uint64(dev.VRAMFreeMB)
	}
	b.mu.RUnlock()
	// S1 (2026-10-13): эвристика «модель больше 70% доступной VRAM → mmap» тоже
	// обязана видеть удалённые узлы: иначе для модели, которая влезает только в
	// паре «локальная карта + узел», mmap включался/выключался по локальной карте.
	if !opts.LocalOnlyR1095 {
		if _, remoteFree, n := b.remoteVRAMBytes(); n > 0 {
			totalVRAMMB += remoteFree / (1024 * 1024)
		}
	}
	modelSizeMB := modelSizeBytes / (1024 * 1024)
	if totalVRAMMB > 0 && uint64(modelSizeMB)*100 > totalVRAMMB*70 && !opts.UseMmap {
		logger.Get().Infow("forcing useMmap=true for large model",
			"model", name,
			"modelSizeMB", modelSizeMB,
			"vramFreeMB", totalVRAMMB,
			"reason", "model > 70% of available VRAM")
		opts.UseMmap = true
	}

	// R1095: a local-only/fallback plan is admitted against local VRAM+RAM
	// (resident CPU weights). mmap may be enabled for the actual partial load
	// after the plan is accepted, but it must not be the reason a model that
	// does not fit local memory is claimed to fit. Remote RAM is never present
	// in MemfitBudgetLocal.
	policy := MemfitPolicyForMmap(opts.UseMmap)
	if opts.LocalOnlyR1095 {
		policy = MemfitPolicyForMmap(false)
	}
	if opts.PlacementPolicy != "" || opts.GPULayersLocked {
		logger.Get().Infow("R906.1: memfit placement request",
			"model", name,
			"placementPolicy", opts.PlacementPolicy,
			"requireFullVRAM", types.RequiresFullVRAM(opts.PlacementPolicy),
			"gpuLayers", opts.GPULayers,
			"gpuLayersLocked", opts.GPULayersLocked)
	}
	placementRequest := memfit.Request{
		Ctx:             opts.ContextSize,
		KVType:          MemfitKVType(effectiveKV),
		GPULayers:       opts.GPULayers, // <= 0 = авто: максимум, что влезает
		GPULayersLocked: opts.GPULayersLocked,
		RequireFullVRAM: types.RequiresFullVRAM(opts.PlacementPolicy),
	}
	planBudget := budgetAll
	if opts.LocalOnlyR1095 {
		planBudget = budgetLocal
	}
	verdict := memfit.Evaluate(spec, placementRequest, planBudget, policy)

	// R871 (2026-12-11): донор — ресурс «когда без него не влезает», а не «всегда,
	// когда настроен».
	//
	// ЖИВОЙ АРХИВ diag-a1af3c1e: на A10-126 (22.5 ГБ локально) модель 7.1 ГБ с
	// окном 131072 помещается локально, но раскладка была включена — в плане
	// учитывались +7.2 ГБ донора (окно раздувалось до 237 771), а загрузка дала
	// `deviceLayers=[CUDA0 0..64]` — на доноре 0 слоёв при зелёном маркере. На
	// ASTRA-I9 (7.8 ГБ локально) локальный вердикт не exact_fit — там донор нужен.
	//
	// Считаем ЛОКАЛЬНЫЙ вердикт на то же окно с автоподбором слоёв: exact_fit →
	// планируем по локальным числам и помечаем opts, чтобы backend_load не отдавал
	// узлы в мост. Сомнение (нет окна/метаданных) трактуется как «донор нужен».
	if !opts.LocalOnlyR1095 && b.RPCEnabled() && len(b.ActiveRPCServers()) > 0 {
		needed, localV := donorNeededR871(spec, placementRequest, policy, b.MemfitBudgetLocal())
		if !needed {
			opts.DonorNotNeededR871 = true
			verdict = localV
			if logger.Get() != nil {
				logger.Get().Infow("R871: донор не нужен — модель с этим окном помещается локально",
					"model", name,
					"n_ctx", opts.ContextSize,
					"stage", string(localV.Stage),
					"gpu_layers", localV.GPULayers,
					"local_vram_used_mb", (localV.GPUWeights + localV.GPUKV).MiB(),
					"local_usable_vram_mb", localV.UsableVRAM.MiB(),
					"servers_configured", b.ActiveRPCServers())
			}
		} else if logger.Get() != nil {
			logger.Get().Debugw("R871: донор нужен — локально не exact_fit",
				"model", name, "n_ctx", opts.ContextSize,
				"local_stage", string(localV.Stage),
				"local_vram_used_mb", (localV.GPUWeights + localV.GPUKV).MiB(),
				"local_usable_vram_mb", localV.UsableVRAM.MiB())
		}
	}

	if logger.Get() != nil {
		logger.Get().Debugw(i18n.T("cppbackend.backend.memory_verdict"),
			"model", name, "kv_cache_type", effectiveKV,
			"requested_gpu_layers", opts.GPULayers, "verdict", verdict.String())
	}

	// R83 (2026-09-30): снимок памяти делается ДО решения о загрузке, и memfit
	// НЕ знает про слоты — но это и не нужно: слоты не умножают KV-cache, они
	// ДЕЛЯТ окно. Проверено на стенде (c/llama.cpp gguf-v0.19.0-1369,
	// kv_unified=false): contextSize=8192 + parallel=2 → llama_context:
	// n_ctx=8192, n_ctx_seq=4096, и свободная VRAM не меняется
	// (parallel=1 → 5197 МБ, parallel=2 → 5197 МБ, parallel=3 → 5191 МБ).
	//
	// Единственное, что важно не перепутать: если оператор задаёт окно НА КЛИЕНТА
	// (opts.ContextPerSeq), суммарный n_ctx считается выше (PAD256(per) × слотов),
	// и в memfit уходит уже он — поэтому «16K на клиента + 2 слота» проверяется
	// как 32K. Предупреждение ниже — про разницу между суммарным окном и окном
	// на клиента, а не про «KV × слотов».
	if slots := resolveNParallel(opts.Parallel, b.cfg.DefaultNParallel); slots > 1 && logger.Get() != nil {
		total, per := EffectiveContextSize(opts.ContextSize, opts.ContextPerSeq, slots)
		logger.Get().Infow(i18n.T("cppbackend.backend.parallel_slots_window_divided"),
			"model", name, "parallel_slots", slots,
			"total_n_ctx", total, "context_per_slot", per,
			"hint", i18n.T("cppbackend.backend.parallel_slots_window_hint"))
	}

	// R83 §3.2/§3.4 (2026-09-26): числа KV-кэша (слои с KV и head_dim KV) —
	// из тех же метаданных, по которым memfit считал раскладку. C-bridge
	// использует их в оценке свободной VRAM; без них он считает KV по всем
	// слоям и n_embd/n_heads, завышая его почти в 10 раз.
	//
	// R83 (2026-10-01): берём ГЛОБАЛЬНУЮ часть раскладки (KVPlan.GlobalLayers).
	// Оконные слои в оценку «KV на токен × n_ctx» не входят: их кэш ограничен
	// окном, а не контекстом (у gemma-4-E4B это 20 слоёв из 24 с окном 512).
	//
	// R760: раскладка берётся из тех же метаданных, что и сам spec (кэш сканера
	// главнее заголовка) — иначе оценка VRAM у C-моста считалась бы по другой
	// раскладке, чем решение memfit.
	if plan, ok := kvPlanForVRAM(meta, header); ok {
		if plan.GlobalLayers > 0 {
			opts.KVLayers = plan.GlobalLayers
		} else if l := plan.KVLayers(); l > 0 {
			opts.KVLayers = l
		}
		if hd := plan.GlobalHeadDim; hd > 0 {
			opts.KVHeadDim = hd
		}
	}

	// R1095: unknown geometry is now fail-closed, not a silent return with
	// AUTO (-2). A C bridge would interpret -2 as "all layers on GPU" and
	// OOM; worse, after R909 it would do that without RPC. The new architecture
	// parser above removes this state for Nemotron-H/MoE and Muse-Glimmer; for
	// a genuinely unknown header the only honest plan is an error with numbers.
	if verdict.Stage == memfit.StageUnknown {
		opts.PlanUnknown = true
		if logger.Get() != nil {
			logger.Get().Debugw(i18n.T("cppbackend.backend.no_model_metadata"),
				"model", name, "requested_gpu_layers", opts.GPULayers)
		}
		// R1095: AUTO (-2) and local-only/fallback planning must not reach the
		// C bridge without geometry: -2 means "all layers on GPU" there. An
		// explicit operator value (0, positive, or -1 = all layers) keeps the
		// historical explicit behavior, but R909 still removes RPC capacity
		// for this load. This preserves stub/explicit-CPU paths while closing
		// the blind AUTO allocation.
		if opts.GPULayers == -2 || opts.LocalOnlyR1095 {
			opts.PlanSourceR1095 = "fail"
			if logger.Get() != nil {
				logger.Get().Warnw("R1095 geometry/plan unknown — refusing AUTO/local-only load instead of passing -2 or guessing a local plan; no blind RPC CPU/RAM allocation",
					"model", name,
					"n_layers", totalLayers,
					"n_heads", nHeads,
					"n_kv_heads", nKvHeads,
					"n_embd", nEmbd,
					"kv_layers", spec.KVLayers,
					"kv_head_dim", spec.KVHeadDim,
					"meta_present", meta != nil,
					"header_present", header != nil,
					"local_only", opts.LocalOnlyR1095)
			}
			code := LoadPlanCodeUnresolved
			detail := "memfit could not produce a load plan"
			if !geometryKnown {
				code = LoadPlanCodeUnknownGeometry
				detail = "GGUF geometry is incomplete; local VRAM+RAM fit cannot be verified"
			} else if verdict.Suggestion != "" {
				detail = verdict.Suggestion
			}
			return opts, loadPlanErrorR1095(code, name, detail,
				planDiagnosticsR1095(name, spec, opts, budgetLocal, budgetAll, policy), nil)
		}
		// Explicit gpu layers from the operator: proceed, but mark the plan
		// unknown so LoadModelWithOpts/R909 drops RPC and the bridge uses the
		// exact explicit value rather than AUTO.
		if opts.PlanSourceR1095 == "" {
			opts.PlanSourceR1095 = "local"
		}
		return opts, nil
	}

	if !verdict.Fits() {
		opts.PlanSourceR1095 = "fail"
		logger.Get().Errorw("cannot load model - insufficient memory (memfit)",
			"model", name,
			"path", path,
			"verdict", verdict.String(),
			"suggestion", verdict.Suggestion)
		code := LoadPlanCodeInsufficientMemory
		if opts.LocalOnlyR1095 {
			code = LoadPlanCodeInsufficientLocal
		}
		return opts, loadPlanErrorR1095(code, name, verdict.Suggestion,
			planDiagnosticsR1095(name, spec, opts, budgetLocal, budgetAll, policy), nil)
	}

	// R906: сохраняем tiered-план для tensor_split. GPULayers — общий
	// n_gpu_layers; VRAMGPULayers — сколько из него получили GPU-устройства;
	// RemoteCPULayers — сколько ушло в RAM доноров. Автоматика не меняет явно
	// запрошенные GPU-слои: memfit сохраняет их как VRAMGPULayers.
	opts.VRAMGPULayers = verdict.VRAMGPULayers
	opts.RemoteCPULayers = verdict.RemoteCPULayers
	opts.TierPlanSet = true
	rpcPlanUsed := !opts.LocalOnlyR1095 && b.RPCEnabled() && len(b.ActiveRPCServers()) > 0 && !opts.DonorNotNeededR871
	if opts.LocalOnlyR1095 {
		opts.PlanSourceR1095 = "local"
	} else if rpcPlanUsed {
		opts.PlanSourceR1095 = "rpc"
	} else {
		opts.PlanSourceR1095 = "local"
	}
	// R1095: precompute the local-only fallback against resident local
	// VRAM+RAM. It is used once if an RPC bridge load fails or the RPC gate
	// rejects the nodes; otherwise the main RPC plan stays unchanged.
	if opts.FallbackR1095 != nil {
		localPolicy := MemfitPolicyForMmap(false)
		localV := memfit.Evaluate(spec, placementRequest, budgetLocal, localPolicy)
		fb := localFallbackFromVerdictR1095(localV, budgetLocal, budgetAll, localPolicy, b.ActiveRPCServers())
		fb.GeometryKnown = geometryKnown
		fb.RPCPlanUsed = rpcPlanUsed
		*opts.FallbackR1095 = *fb
	}
	if layoutPlanMode() != "legacy" {
		planRemote := remoteDevices(b.rpcDeviceSnapshot())
		if opts.DonorNotNeededR871 {
			planRemote = nil
		}
		plan := b.buildLayoutPlan(verdict, planRemote)
		logLayoutPlan(name, plan)
	}

	// Раскладка слоёв и mmap — из вердикта. Вне exact_fit часть модели живёт в RAM,
	// поэтому mmap обязателен.
	if verdict.GPULayers != opts.GPULayers {
		logger.Get().Infow("auto-adapting GPU layers for model (memfit)",
			"model", name,
			"requestedGPULayers", opts.GPULayers,
			"optimalGPULayers", verdict.GPULayers,
			"vramGpuLayers", verdict.VRAMGPULayers,
			"remoteCpuLayers", verdict.RemoteCPULayers,
			"localCpuLayers", verdict.LocalCPULayers,
			"stage", string(verdict.Stage),
			"vramRequiredMB", (verdict.GPUWeights + verdict.GPUKV).MiB(),
			"vramAvailableMB", verdict.UsableVRAM.MiB(),
			"ramRequiredMB", (verdict.CPUWeights + verdict.CPUKV).MiB(),
			"ramAvailableMB", verdict.UsableRAM.MiB(),
			"remoteRamRequiredMB", (verdict.RemoteCPUWeights + verdict.RemoteCPUKV).MiB(),
			"remoteRamAvailableMB", verdict.UsableRemoteRAM.MiB())
		opts.GPULayers = verdict.GPULayers
	}
	if verdict.Stage != memfit.StageExactFit {
		opts.UseMmap = true
	}

	return opts, nil
}

// modelMetaForVRAM — метаданные файла для проверки VRAM (nil, если сканер их не
// знает). Отдельная обёртка, чтобы вызывающий не разбирал ошибку резолва имени:
// «модели нет в каталоге» — это штатный случай, а не сбой.
func (b *Backend) modelMetaForVRAM(name string) (*GGUFModelMeta, error) {
	mm := b.ModelManager()
	if mm == nil {
		return nil, nil
	}
	meta, err := mm.GetModelMetaResolved(name)
	if err != nil {
		return nil, err
	}
	return meta, nil
}

// kvPlanForVRAM — раскладка KV из самого достоверного источника: кэш сканера
// (там же лежат loop-ключи и послойные ширины), иначе заголовок файла.
//
// ok=false — раскладки нет вовсе (нет метаданных): вызывающий не выдумывает числа,
// а оставляет оценку C-моста прежней.
func kvPlanForVRAM(meta *GGUFModelMeta, header *GGUFHeaderInfo) (KVPlan, bool) {
	if meta != nil {
		if plan := meta.KVPlan(); plan.KVLayers() > 0 {
			return plan, true
		}
	}
	if header != nil {
		if plan := header.KVPlan(); plan.KVLayers() > 0 {
			return plan, true
		}
	}
	return KVPlan{}, false
}
