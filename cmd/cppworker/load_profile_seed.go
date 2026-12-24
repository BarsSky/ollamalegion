// load_profile_seed.go — R364 (2026-10-31): профиль модели на legacy
// POST /api/models/load.
//
// ЖИВОЙ ДЕФЕКТ (стенд, первый запуск после пересборки контейнеров).
// Прямая загрузка `POST /api/models/load {"name":"gemma-4-E4B-it-Q4_K_M"}`
// подняла модель МИМО профиля оператора:
//
//	факт (API)            профиль модели
//	context_size=65536    32768
//	kv_cache_type=q8_0    q4_0
//	reasoning_enabled=f   true
//
// Следствие не «косметическое»: KV вырос почти вдвое, VRAM перестало хватать,
// memfit оставил на CPU часть слоёв, и модель выдавала 2.9 tok/s против 25.9 у
// инстанса, поднятого балансером (замер: 116 токенов, тот же профиль).
//
// ПРИЧИНА. Профиль применяли handleLoadWithParams (R26) и handleReloadModel, а
// ленивая загрузка — через applySyncedProfileToLazyLoadOpts (R83/v52). В
// комментарии к последней написано, что handleLoadModel профиль применяет, — но
// он его не применял никогда: в теле обработчика не было ни profileSyncer, ни
// applyProfileToLoadRequest. Комментарий описывал намерение, а не код, поэтому
// расхождение и прожило до этого замера.
//
// ПОЧЕМУ НЕЛЬЗЯ ПРОСТО ВЫЗВАТЬ applyProfileToLoadRequest. Он заполняет только
// ПУСТЫЕ поля (0 / ""), а legacy-обработчик к этому моменту уже подставил
// конфиг/env-дефолты (ContextSize = CPPWORKER_CTX_SIZE и т.п.). Для профиля
// «пусто» неотличимо от «оператор задал в конфиге», и профиль молча проигрывал
// бы дефолту — та же ошибка, только на другом слое.
//
// Поэтому здесь приоритет выражен явно и в одном месте:
//
//	явное поле запроса  >  профиль модели  >  конфиг/env воркера
//
// Это ровно контракт балансера (internal/balancer/model_management.go,
// applyProfileLoadParams: «явные поля запроса > профиль > дефолт cppworker»,
// R83/v62: профиль модели применяется ВСЕГДА, ignoreDefaults гасит только
// применение дефолтного профиля). Воркер обязан вести себя так же: иначе
// результат загрузки зависит от того, кто её попросил — балансер или оператор
// напрямую.
package main

import "ollama-loadbalancer/pkg/types"

// loadProfileSeedR364 — значения, которые профиль модели даёт загрузке.
//
// Нулевые значения означают «профиль это поле не задаёт» (семантика
// applyProfileToLoadRequest: 0 / "" = наследовать). Исключение — GPULayers:
// там 0 у профиля тоже значит «наследовать», а «все слои на GPU» это -1,
// а «авто» это -2, поэтому любое ненулевое значение — содержательное.
type loadProfileSeedR364 struct {
	ContextSize int
	BatchSize   int
	GPULayers   int
	// FlashAttn — сырое значение профиля (nil = профиль молчит). Именно *bool, а
	// не int: перевод в -1/0/1 делает общее правило profileFlashAttnToLoad
	// (R366), чтобы legacy-путь и остальные три считали одинаково.
	FlashAttn *bool
	// Numa — R924: профиль уже принимал numa, но legacy-путь не пробрасывал
	// его в LoadModelOpts. Три состояния, как у FlashAttn.
	Numa        *bool
	KVCacheType string
	// PlacementPolicy — R906.1: auto/require_full_vram/allow_partial_offload.
	PlacementPolicy string
	Parallel        int
	// SlotPlan — R1101: ручной план слотов из профиля.
	SlotPlan *types.SlotPlan
	// OperatorLoad — R1115 A+: operator-only MoE/MTP.
	OperatorLoad *types.OperatorLoadOptions
	// Reasoning — три состояния: nil (профиль молчит), &true / &false.
	Reasoning *bool
}

// loadDefaultsR364 — значения из конфига/env воркера, то есть ПОСЛЕДНИЙ слой
// приоритета. Вынесено в структуру, чтобы разрешение параметров было чистой
// функцией и его можно было проверить без запуска загрузки.
type loadDefaultsR364 struct {
	GPULayers     int
	ContextSize   int
	BatchSize     int
	FlashAttnType int
	Numa          bool
}

// loadParamsR364 — итог разрешения по полям, в которых участвует профиль.
type loadParamsR364 struct {
	GPULayers     int
	ContextSize   int
	BatchSize     int
	FlashAttnType int
	Numa          bool
	Parallel      int
	SlotPlan      *types.SlotPlan
	OperatorLoad  *types.OperatorLoadOptions
	KVCacheType   string
	// PlacementPolicy — R906.1. PlacementPolicyInvalid/Raw — для честного 400
	// при неизвестном значении (не подменяем auto молча).
	PlacementPolicy        string
	PlacementPolicyRaw     string
	PlacementPolicyInvalid bool
	// KVCacheRaw — что просили (запрос или профиль), если тип оказался
	// неподдержанным: нужно для предупреждения с конкретным значением.
	KVCacheRaw string
	// KVCacheInvalid — тип KV не поддержан; caller предупреждает и грузит с
	// дефолтом llama.cpp (прежнее поведение legacy-пути).
	KVCacheInvalid bool
}

// profileForLoadR364 — найденный профиль модели вместе с ключом, по которому он
// нашёлся (ключ нужен логу: при загрузке под алиасом он отличается от имени
// запроса, см. R154).
type profileForLoadR364 struct {
	Key     string
	Profile *types.LlamaCppModelProfile
	Seed    loadProfileSeedR364
}

// readProfileForLoadR364 — профиль модели для этой загрузки. nil = профиля нет
// (или syncer не поднят: тогда поведение остаётся прежним, на дефолтах).
//
// Профиль ищется у ВЛАДЕЛЬЦА ФАЙЛА, а не у имени запроса (R154): загрузка под
// коротким алиасом (`gemma-4`) поднимает тот же файл, и профиль алиаса молча
// подменял бы параметры оператора.
func readProfileForLoadR364(modelName, modelPath string) *profileForLoadR364 {
	return readProfileForLoadModeR364(modelName, modelPath, false)
}

// readPinnedProfileForLoadR901 — только закреплённый профиль. Шаблон
// (Pinned=false) не подставляется в параметры загрузки.
func readPinnedProfileForLoadR901(modelName, modelPath string) *profileForLoadR364 {
	return readProfileForLoadModeR364(modelName, modelPath, true)
}

func readProfileForLoadModeR364(modelName, modelPath string, pinnedOnly bool) *profileForLoadR364 {
	if profileSyncer == nil {
		return nil
	}
	key := profileLookupNameForPath(modelName, modelPath)
	var prof *types.LlamaCppModelProfile
	if pinnedOnly {
		prof = profileSyncer.applyPinnedProfileOnLoad(key)
	} else {
		prof = profileSyncer.applyProfileOnLoad(key)
	}
	if prof == nil {
		return nil
	}
	return &profileForLoadR364{
		Key:     key,
		Profile: prof,
		Seed: loadProfileSeedR364{
			ContextSize:     prof.ContextLength,
			BatchSize:       prof.BatchSize,
			GPULayers:       prof.NumGPULayers,
			FlashAttn:       prof.FlashAttn,
			Numa:            prof.NUMA,
			KVCacheType:     prof.KVCacheType,
			PlacementPolicy: prof.PlacementPolicy,
			Parallel:        prof.Parallel,
			SlotPlan:        prof.SlotPlan,
			OperatorLoad:    prof.OperatorLoad,
			Reasoning:       prof.EnableReasoning,
		},
	}
}

// resolveLoadIntR364 — приоритет «явное значение клиента > профиль > дефолт».
func resolveLoadIntR364(explicit *int, profileVal, def int) int {
	if explicit != nil {
		return *explicit
	}
	if profileVal != 0 {
		return profileVal
	}
	return def
}

// resolveLoadBoolR364 — приоритет «явное значение клиента > профиль > дефолт»
// для булевых полей с тремя состояниями (nil = не задано).
func resolveLoadBoolR364(explicit, profileVal *bool, def bool) bool {
	if explicit != nil {
		return *explicit
	}
	if profileVal != nil {
		return *profileVal
	}
	return def
}

// resolveLoadParamsR364 — собирает параметры загрузки по контракту приоритета.
func resolveLoadParamsR364(req loadModelRequest, seed loadProfileSeedR364, defs loadDefaultsR364) loadParamsR364 {
	out := loadParamsR364{
		GPULayers:   resolveLoadIntR364(req.GPULayers, seed.GPULayers, defs.GPULayers),
		ContextSize: resolveLoadIntR364(req.ContextSize, seed.ContextSize, defs.ContextSize),
		BatchSize:   resolveLoadIntR364(req.BatchSize, seed.BatchSize, defs.BatchSize),
		// R366: flash attention решается ОДНИМ правилом на всех путях, потому что
		// у поля три содержательных значения (-1 auto / 0 off / 1 on), и «0 =
		// не задано» здесь не работает.
		FlashAttnType: profileFlashAttnToLoad(req.FlashAttnType, seed.FlashAttn, defs.FlashAttnType),
		// R924: запрос > профиль > конфиг/env, как у остальных параметров.
		Numa: resolveLoadBoolR364(req.NUMA, seed.Numa, defs.Numa),
	}

	// Parallel: 0 и отрицательные значения по-прежнему означают «наследовать»
	// (CPPWORKER_N_PARALLEL) — так же, как вёл себя legacy-путь до R364, где
	// применялось только *req.Parallel > 0.
	if v := resolveLoadIntR364(req.Parallel, seed.Parallel, 0); v > 0 {
		out.Parallel = v
	}
	// R1101: план слотов — явный запрос/профиль. Клиентский generic-запрос
	// сюда не попадает; load body формирует балансер/оператор.
	if req.SlotPlan != nil {
		out.SlotPlan = req.SlotPlan.Clone()
	} else if seed.SlotPlan != nil {
		out.SlotPlan = seed.SlotPlan.Clone()
	}
	// R1115 A+: operator-only MoE/MTP: explicit request > profile seed.
	if req.OperatorLoad != nil {
		out.OperatorLoad = req.OperatorLoad.Clone()
	} else if seed.OperatorLoad != nil {
		out.OperatorLoad = seed.OperatorLoad.Clone()
	}

	kv := ""
	switch {
	case req.KVCacheType != nil && *req.KVCacheType != "":
		kv = *req.KVCacheType
	case seed.KVCacheType != "":
		kv = seed.KVCacheType
	}
	if kv != "" && !isValidKVCacheType(kv) {
		// Неподдержанный тип НЕ подменяется профилем: клиент/профиль просили
		// конкретное, и подсунуть вместо него другое — значит соврать о
		// параметрах загрузки. Грузим на дефолте llama.cpp и говорим вслух.
		out.KVCacheInvalid = true
		out.KVCacheRaw = kv
		kv = ""
	}
	out.KVCacheType = kv

	// R906.1: политика размещения — явный запрос > профиль > auto.
	policyRaw := seed.PlacementPolicy
	if req.PlacementPolicy != nil {
		policyRaw = *req.PlacementPolicy
	}
	if policyRaw != "" {
		policy, ok := resolvePlacementPolicyR906(req.PlacementPolicy, seed.PlacementPolicy)
		if !ok {
			out.PlacementPolicyInvalid = true
			out.PlacementPolicyRaw = policyRaw
		} else {
			out.PlacementPolicy = policy
		}
	}
	return out
}
