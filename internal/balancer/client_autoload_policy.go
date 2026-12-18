// client_autoload_policy.go — R910 (2026-12-18): политика загрузки модели
// по клиентскому запросу (не ручной WebUI/API load).
//
// РЕШЕНИЕ ПОЛЬЗОВАТЕЛЯ.
//   - Запрос одного клиента не должен поднимать модель с чужими слотами:
//     автозагрузка всегда создаёт ОДИН слот (parallel=1), даже если в
//     pinned/default-профиле или env стоит другое число.
//   - Клиентское num_ctx — суммарное окно его сессии. На бэкенде это окно ОДНОГО
//     слота. Автозагрузка P=1, поэтому total = запрошенное окно; профиль даёт
//     окно НА СЛОТ, а не раздувает total через параллельность.
//   - Ручная загрузка (WebUI/админский API) и профили сохраняют parallel.
//
// Здесь только вычисление параметров; фактическая запись/загрузка — в
// существующих путях (load_spec.go, model_management_llamacpp.go).
package balancer

import "ollama-loadbalancer/pkg/types"

const (
	// requestAutoWindowBuiltinR910 — последний скомпилированный fallback, когда
	// нет ни клиентского окна, ни pinned/default-профиля. Это сознательно НЕ
	// CPPWORKER_CTX_SIZE: контейнерный env больше не является источником окна
	// для клиентской автозагрузки.
	requestAutoWindowBuiltinR910 = 32768
	// R910: скомпилированный дефолт reasoning для клиентской автозагрузки:
	// без профиля/default модель по умолчанию не «думает».
	requestAutoReasoningBuiltinR910 = false
	// R910: скомпилированные дефолты остальных load-полей для клиентской
	// автозагрузки. Раньше их без профиля выбирал worker-env (CPPWORKER_*), и
	// одна и та же модель на разных узлах могла ехать с разной раскладкой.
	//
	// gpuLayers = -2 (AUTO), а не -1: R900-план успевает выбрать явное число
	// слоёв для partial_cpu/multi_node до того, как этот fallback применяется.
	// Если же плана нет/он full_gpu, воркер сам подберёт раскладку по памяти, но
	// уже не из env. -1 форсировал бы «все слои» и мог дать CUDA OOM.
	requestAutoBatchBuiltinR910     = 512
	requestAutoGPULayersBuiltinR910 = -2
	requestAutoFlashAttnBuiltinR910 = -1
	requestAutoUseMmapBuiltinR910   = true
	requestAutoKVCacheBuiltinR910   = "q8_0"

	// R910 follow-up: model-level advanced defaults that used to be reached
	// through worker env/config on client auto-load. These values match the
	// effective bridge defaults (only safe, model-agnostic ones are pinned):
	//   * offload_kqv=true      — CPPWORKER_NO_KV_OFFLOAD is not forwarded to C;
	//   * rope_scaling_type=none — the worker string env is not forwarded;
	//   * YaRN factors          — the only advanced fields that really reach C
	//                             from worker defaults.
	// RopeFreqBase/Scale, RopeScalingFactor and RMSNormEps intentionally stay
	// out: their worker env values are not forwarded to the C bridge and forcing
	// them per model would override model metadata.
	requestAutoPlacementPolicyBuiltinR910 = types.PlacementPolicyAuto
	requestAutoOffloadKQVBuiltinR910      = true
	requestAutoRopeScalingBuiltinR910     = "none"
	requestAutoYarnExtBuiltinR910         = float32(1)
	requestAutoYarnAttnBuiltinR910        = float32(1)
	requestAutoYarnBetaFastBuiltinR910    = float32(32)
	requestAutoYarnBetaSlowBuiltinR910    = float32(1)
)

// applyClientAutoloadAdvancedBuiltinsR910 fills only the nil advanced fields
// with the compiled client auto-load defaults. Explicit request/profile values
// win; markBuiltin is called only for fields this helper actually sets.
func applyClientAutoloadAdvancedBuiltinsR910(a *types.LlamaAdvanced, markBuiltin func(string)) {
	if a == nil {
		return
	}
	mark := func(key string) {
		if markBuiltin != nil {
			markBuiltin(key)
		}
	}
	if a.OffloadKQV == nil {
		v := requestAutoOffloadKQVBuiltinR910
		a.OffloadKQV = &v
		mark("offload_kqv")
	}
	if a.RopeScaling == nil {
		v := requestAutoRopeScalingBuiltinR910
		a.RopeScaling = &v
		mark("rope_scaling_type")
	}
	if a.YarnExt == nil {
		v := requestAutoYarnExtBuiltinR910
		a.YarnExt = &v
		mark("yarn_ext_factor")
	}
	if a.YarnAttn == nil {
		v := requestAutoYarnAttnBuiltinR910
		a.YarnAttn = &v
		mark("yarn_attn_factor")
	}
	if a.YarnBetaFast == nil {
		v := requestAutoYarnBetaFastBuiltinR910
		a.YarnBetaFast = &v
		mark("yarn_beta_fast")
	}
	if a.YarnBetaSlow == nil {
		v := requestAutoYarnBetaSlowBuiltinR910
		a.YarnBetaSlow = &v
		mark("yarn_beta_slow")
	}
}

// applyClientAutoloadAdvancedAndPlacementToBodyR910 is the warmup-payload
// counterpart: it mirrors the policy built-ins for request-origin loads whose
// spec.Request did not pass through applyClientAutoloadBuiltinDefaultsR910.
// Existing request/profile advanced fields and placementPolicy are never
// overwritten.
func applyClientAutoloadAdvancedAndPlacementToBodyR910(body map[string]interface{}) {
	if body == nil {
		return
	}
	if _, ok := body["placementPolicy"]; !ok {
		body["placementPolicy"] = requestAutoPlacementPolicyBuiltinR910
	}
	var adv *types.LlamaAdvanced
	if raw, ok := body["advanced"]; ok && raw != nil {
		typed, isTyped := raw.(*types.LlamaAdvanced)
		if !isTyped {
			// Do not clobber an advanced object in an unknown representation.
			return
		}
		adv = typed
	}
	if adv == nil {
		adv = &types.LlamaAdvanced{}
	}
	applyClientAutoloadAdvancedBuiltinsR910(adv, nil)
	if !adv.IsZero() {
		body["advanced"] = adv
	}
}

// profilePerSlotWindowR910 — окно ОДНОГО слота из профиля.
//
// ContextPerSeq — уже окно на слот. ContextLength — суммарное окно для
// профильной параллельности; при автозагрузке мы принудительно ставим P=1,
// поэтому делим его на профильные слоты, иначе P=1 молча получил бы всё
// суммарное окно (лишняя KV-память и неожиданно большое окно сессии).
func profilePerSlotWindowR910(prof types.LlamaCppModelProfile) int {
	if prof.ContextPerSeq > 0 {
		return prof.ContextPerSeq
	}
	if prof.ContextLength > 0 {
		slots := prof.Parallel
		if slots < 1 {
			slots = 1
		}
		if slots == 1 {
			return prof.ContextLength
		}
		if per := prof.ContextLength / slots; per > 0 {
			return per
		}
		return prof.ContextLength
	}
	return 0
}

// clientAutoloadPerSeqWindowR910 — окно слота для клиентской автозагрузки.
// Приоритет источников: явный num_ctx запроса > pinned-профиль > default-
// профиль > скомпилированный дефолт. Env/backend-default здесь не участвует.
func (p *Proxy) clientAutoloadPerSeqWindowR910(model string, body []byte, resolved ResolvedNumCtx) (int, string) {
	if w := ExtractNumCtxFromBody(body); w > 0 {
		return w, LoadSourceRequest
	}
	skipDefault := false
	if p != nil {
		if prof, ok := p.GetPinnedModelProfile(model); ok {
			skipDefault = prof.IgnoreDefaults
			if w := profilePerSlotWindowR910(prof); w > 0 {
				return w, LoadSourceProfile
			}
		}
		if !skipDefault {
			if dp, ok := p.GetDefaultModelProfile(); ok {
				if w := profilePerSlotWindowR910(dp); w > 0 {
					return w, LoadSourceDefaultProfile
				}
			}
		}
	}
	// Совместимость с тестовыми/переходными вызовами, где proxy не содержит
	// профиля, а resolved уже посчитан ResolveNumCtx из профиля. В бою сюда
	// попадать не должен: профиль читается выше.
	if resolved.Value > 0 && resolved.Source == NumCtxSourceProfile {
		return resolved.Value, LoadSourceProfile
	}
	return requestAutoWindowBuiltinR910, LoadSourceBuiltin
}

// applyClientAutoloadBuiltinDefaultsR910 — заполнить только пустые поля
// клиентской автозагрузки скомпилированными дефолтами балансера: окно,
// reasoning, batch, gpuLayers, flashAttn, useMmap, KV, placementPolicy и
// безопасные model-level advanced-поля (offload_kqv, rope_scaling_type=none,
// YaRN). Профильные значения (pinned/default) и явные поля запроса к этому
// моменту уже применены и не перезаписываются.
//
// Применяется в executeLlamaCppLoadOnce ПОСЛЕ R900-плана ensure-пути: план
// успевает выбрать явное число GPU-слоёв для partial/multi. R659/R876b идут
// warmup-ом напрямую и получают те же значения в payload через
// applyBuiltinLoadFieldsToWarmupPayloadR910 (после профильных hints).
func applyClientAutoloadBuiltinDefaultsR910(req *ModelOpRequest) {
	if req == nil || req.LoadOrigin != LoadOriginRequest {
		return
	}
	if req.LoadSources == nil {
		req.LoadSources = make(map[string]string, 24)
	}
	markBuiltin := func(key string) {
		if req.LoadSources[key] == "" {
			req.LoadSources[key] = LoadSourceBuiltin
		}
	}
	if req.EnableReasoning == nil {
		v := requestAutoReasoningBuiltinR910
		req.EnableReasoning = &v
		markBuiltin("enableReasoning")
	}
	if req.BatchSize == nil {
		v := requestAutoBatchBuiltinR910
		req.BatchSize = &v
		markBuiltin("batchSize")
	}
	if req.GPULayers == nil {
		v := requestAutoGPULayersBuiltinR910
		req.GPULayers = &v
		markBuiltin("gpuLayers")
	}
	if req.FlashAttn == nil {
		v := requestAutoFlashAttnBuiltinR910
		req.FlashAttn = &v
		markBuiltin("flashAttn")
	}
	if req.UseMmap == nil {
		v := requestAutoUseMmapBuiltinR910
		req.UseMmap = &v
		markBuiltin("useMmap")
	}
	if req.KVCacheType == nil {
		v := requestAutoKVCacheBuiltinR910
		req.KVCacheType = &v
		markBuiltin("kvCacheType")
	}
	if req.PlacementPolicy == nil {
		v := requestAutoPlacementPolicyBuiltinR910
		req.PlacementPolicy = &v
		markBuiltin("placementPolicy")
	}
	if req.Advanced == nil {
		req.Advanced = &types.LlamaAdvanced{}
	}
	applyClientAutoloadAdvancedBuiltinsR910(req.Advanced, markBuiltin)
	// Окно для клиентской автозагрузки обычно уже задано явным решением
	// clientAutoloadPerSeqWindowR910. Последний fallback — скомпилированное окно
	// (никогда не CPPWORKER_CTX_SIZE).
	if req.ContextPerSeq == nil && req.ContextSize == nil {
		v := requestAutoWindowBuiltinR910
		req.ContextPerSeq = &v
		markBuiltin("contextPerSeq")
	}
}

// finalizeBalancerLoadDefaultsR910 — R901/R910: для любой загрузки,
// инициированной балансером, решение о parallel и batched должно быть явным.
// Профильные/ручные значения уже непустые и сохраняются; если оператор/профиль
// не задали parallel, используется 1 (а не CPPWORKER_N_PARALLEL). Batched
// выводится из итогового parallel и тоже передаётся явно — worker env больше не
// решает за эту загрузку.
func finalizeBalancerLoadDefaultsR910(req *ModelOpRequest) {
	if req == nil {
		return
	}
	if req.Parallel == nil {
		one := 1
		req.Parallel = &one
	}
	if req.EnableBatchedParallel == nil {
		v := req.Parallel != nil && *req.Parallel > 1
		req.EnableBatchedParallel = &v
	}
}

// normalizeClientAutoLoadR910 — страховка после применения профильных слоёв:
// для LoadOriginRequest параллельность всегда 1, batched всегда явно выключен,
// а окно на слот не должно отсутствовать. Не трогает ручные загрузки.
func normalizeClientAutoLoadR910(req *ModelOpRequest) {
	if req == nil || req.LoadOrigin != LoadOriginRequest {
		return
	}
	one := 1
	req.Parallel = &one
	off := false
	req.EnableBatchedParallel = &off
	if req.LoadSources == nil {
		req.LoadSources = make(map[string]string, 2)
	}
	// Не перезаписываем source, если окно/параллель уже пришли с конкретного
	// слоя: diagnostics должен показывать, что именно сработало. Для parallel
	// источник — политика автозагрузки (P=1) поверх профиля/запроса.
	if req.LoadSources["parallel"] == "" {
		req.LoadSources["parallel"] = LoadSourceAutoloadPolicy
	}
	if req.LoadSources["enableBatchedParallel"] == "" {
		req.LoadSources["enableBatchedParallel"] = LoadSourceAutoloadPolicy
	}
}
