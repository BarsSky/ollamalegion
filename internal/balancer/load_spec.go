// load_spec.go — R909: request-driven auto-load.
//
// Контракт auto-load при запросе клиента:
//
//	явное load-поле запроса > pinned-профиль (fallback) > default-профиль > env cppworker
//
// Ручная загрузка (WebUI/админский API) сохраняет прежний приоритет pinned-
// профиля: её LoadOrigin остаётся manual/пустым. R901-перезапись клиентских
// параметров закреплённым профилем теперь применяется только к manual-пути;
// auto-load передаёт pinned-профиль через applyProfileLoadParams, который
// заполняет только незаданные поля.
//
// Здесь же фиксируется происхождение стартовых параметров. Раньше
// ResolveNumCtx мог вернуть значение из профиля, но ModelOpRequest не хранил
// источник, и finalize provenance помечал такое окно как request.
package balancer

const (
	LoadOriginManual  = "manual"
	LoadOriginRequest = "request"
)

// ResolvedLoadSpec — результат разбора inference-запроса для auto-load.
// Request уже содержит все явные load-поля запроса; NumCtx хранит решение
// резолвера окна и его источник.
type ResolvedLoadSpec struct {
	Request ModelOpRequest
	Origin  string
	NumCtx  ResolvedNumCtx
	// R910: чат, инициировавший загрузку. Нужен путям R659/R876b, которые
	// начинают загрузку вне ensureModelLoadedOnBackend, чтобы владелец не терялся.
	Owner *ChatIdentityR910
}

// ResolveRequestLoadSpec собирает request-origin спецификацию загрузки.
// resolved — результат ResolveNumCtx для того же body; передаётся отдельно,
// чтобы вызывающий код использовал одно значение для диагностики и загрузки.
func (p *Proxy) ResolveRequestLoadSpec(model string, body []byte, backendID string, resolved ResolvedNumCtx) *ResolvedLoadSpec {
	fields := ExtractRequestLoadParams(body)
	// R910: параллельность клиентского запроса не управляет загрузкой. Один
	// клиент — один слот; ручное распределение слотов остаётся за оператором.
	// Поэтому fields.Parallel намеренно не переносим (он виден в диагностике,
	// но не в загрузке).
	one := 1
	batchedOff := false
	perSeq, perSeqSource := p.clientAutoloadPerSeqWindowR910(model, body, resolved)
	req := ModelOpRequest{
		Operation: "load",
		ModelName: model,
		// Явные load-поля запроса. Указатели сохраняют false/0 как значения,
		// а не как «не задано».
		BatchSize:             fields.BatchSize,
		GPULayers:             fields.GPULayers,
		Parallel:              &one,
		KVCacheType:           fields.KVCacheType,
		FlashAttn:             fields.FlashAttn,
		UseMmap:               fields.UseMmap,
		Advanced:              fields.Advanced,
		LoadOrigin:            LoadOriginRequest,
		EnableBatchedParallel: &batchedOff,
	}
	sources := make(map[string]string)
	if fields.BatchSize != nil {
		sources["batchSize"] = LoadSourceRequest
	}
	if fields.GPULayers != nil {
		sources["gpuLayers"] = LoadSourceRequest
	}
	sources["parallel"] = LoadSourceAutoloadPolicy
	sources["enableBatchedParallel"] = LoadSourceAutoloadPolicy
	if fields.KVCacheType != nil {
		sources["kvCacheType"] = LoadSourceRequest
	}
	if fields.FlashAttn != nil {
		sources["flashAttn"] = LoadSourceRequest
	}
	if fields.UseMmap != nil {
		sources["useMmap"] = LoadSourceRequest
	}
	if fields.Advanced != nil {
		for key, value := range advancedLoadParamValues(fields.Advanced) {
			if value != nil {
				sources[key] = LoadSourceRequest
			}
		}
	}
	if perSeq > 0 {
		per := perSeq
		req.ContextPerSeq = &per
		sources["contextPerSeq"] = perSeqSource
	}
	req.LoadSources = sources
	return &ResolvedLoadSpec{
		Request: req,
		Origin:  LoadOriginRequest,
		NumCtx:  resolved,
	}
}

// requestLoadSpecForColdLoadR909 — спецификация для R659/R876b: загрузка здесь
// запускается по запросу, но окно приходит не из резолвера, а из плана очереди
// (need/window). Поэтому контекст в spec не фиксируем; warmup использует
// opts.NumCtx/ContextPerSeq. Все остальные явные load-поля запроса сохраняются.
func (p *Proxy) requestLoadSpecForColdLoadR909(model string, parsed *parsedRequest) *ResolvedLoadSpec {
	if p == nil || parsed == nil {
		return nil
	}
	spec := p.ResolveRequestLoadSpec(model, parsed.RawBody, "", ResolvedNumCtx{})
	if spec == nil {
		return nil
	}
	// R659/R876b: окно приходит из плана очереди, а не из ResolveNumCtx.
	// Убираем контекст из spec, чтобы он не перебил plan.Window в
	// ensureModelLoadedOnBackend. Явные поля параллельности/профиля при этом
	// остаются (они — часть политики загрузки).
	spec.Request.ContextSize = nil
	spec.Request.ContextPerSeq = nil
	if spec.Request.LoadSources != nil {
		delete(spec.Request.LoadSources, "contextPerSeq")
	}
	return spec
}

// applyRequestLoadFieldsToWarmupPayloadR909 переносит явные load-поля из
// ResolvedLoadSpec в тело warmup POST /load. Окно (contextSize/contextPerSeq)
// здесь не трогаем: R659/R876b передают window из плана очереди, а не из
// клиентского num_ctx.
func applyRequestLoadFieldsToWarmupPayloadR909(body map[string]interface{}, req ModelOpRequest) {
	if body == nil {
		return
	}
	if req.BatchSize != nil {
		body["batchSize"] = *req.BatchSize
	}
	if req.GPULayers != nil {
		body["gpuLayers"] = *req.GPULayers
	}
	if req.Parallel != nil {
		body["parallel"] = *req.Parallel
	}
	if req.KVCacheType != nil {
		body["kvCacheType"] = *req.KVCacheType
	}
	if req.FlashAttn != nil {
		body["flashAttn"] = *req.FlashAttn
	}
	if req.UseMmap != nil {
		body["useMmap"] = *req.UseMmap
	}
	if req.PlacementPolicy != nil && *req.PlacementPolicy != "" {
		body["placementPolicy"] = *req.PlacementPolicy
	}
	if req.EnableReasoning != nil {
		body["enableReasoning"] = *req.EnableReasoning
	}
	if req.EnableBatchedParallel != nil {
		body["enableBatchedParallel"] = *req.EnableBatchedParallel
	}
	if req.Advanced != nil && !req.Advanced.IsZero() {
		body["advanced"] = req.Advanced
	}
}

// applyBuiltinLoadFieldsToWarmupPayloadR910 — скомпилированные дефолты
// клиентской автозагрузки для R659/R876b warmup: заполняют только ключи, которых
// нет ни в запросе, ни в профильных/фактических hints. Окно, parallel и batched
// уже заданы планом/спекой и здесь не трогаются.
func applyBuiltinLoadFieldsToWarmupPayloadR910(body map[string]interface{}) {
	if body == nil {
		return
	}
	if _, ok := body["batchSize"]; !ok {
		body["batchSize"] = requestAutoBatchBuiltinR910
	}
	if _, ok := body["gpuLayers"]; !ok {
		body["gpuLayers"] = requestAutoGPULayersBuiltinR910
	}
	if _, ok := body["flashAttn"]; !ok {
		body["flashAttn"] = requestAutoFlashAttnBuiltinR910
	}
	if _, ok := body["useMmap"]; !ok {
		body["useMmap"] = requestAutoUseMmapBuiltinR910
	}
	if _, ok := body["kvCacheType"]; !ok {
		body["kvCacheType"] = requestAutoKVCacheBuiltinR910
	}
	if _, ok := body["enableReasoning"]; !ok {
		body["enableReasoning"] = requestAutoReasoningBuiltinR910
	}
	// R910 follow-up: the request-driven warmup path must carry the same
	// placement/advanced built-ins as the policy path; otherwise the worker
	// env/config would decide them for a warmup load.
	applyClientAutoloadAdvancedAndPlacementToBodyR910(body)
}

// applyReloadHintsToPayloadMissingR909 — request-origin вариант warmup: хинты
// профиля/измерений заполняют только отсутствующие поля, не перебивая явные
// параметры запроса.
func applyReloadHintsToPayloadMissingR909(payload map[string]interface{}, hints ReloadHints) {
	if payload == nil {
		return
	}
	if _, ok := payload["kvCacheType"]; !ok && hints.KVCacheType != "" {
		payload["kvCacheType"] = hints.KVCacheType
	}
	if _, ok := payload["parallel"]; !ok && hints.Parallel > 0 {
		payload["parallel"] = hints.Parallel
	}
	if _, ok := payload["enableReasoning"]; !ok && hints.EnableReasoning != nil {
		payload["enableReasoning"] = *hints.EnableReasoning
	}
	if _, ok := payload["flashAttn"]; !ok && hints.FlashAttn != nil {
		payload["flashAttn"] = *hints.FlashAttn
	}
	if _, ok := payload["useMmap"]; !ok && hints.UseMmap != nil {
		payload["useMmap"] = *hints.UseMmap
	}
}

func loadSourceFromNumCtxR909(src NumCtxSource) string {
	switch src {
	case NumCtxSourceRequest, NumCtxSourceLoadedModel:
		return LoadSourceRequest
	case NumCtxSourceProfile:
		return LoadSourceProfile
	case NumCtxSourceBackend:
		return LoadSourceBackend
	case NumCtxSourceNone:
		return ""
	default:
		return LoadSourceBackend
	}
}

// resolveAutoLoadPlanParamsR909 — параметры, которые R900-план использует для
// KV-расчёта; они обязаны совпасть с итоговым load-запросом.
//
// Для request-origin учитывается pinned-профиль только как fallback (и только
// если закреплённая копия ещё не живёт на другом узле), затем default-профиль,
// если pinned-профиль не просит игнорировать умолчания. Для spec == nil
// сохраняется прежнее поведение R900 (только pinned-профиль).
func (p *Proxy) resolveAutoLoadPlanParamsR909(modelName, backendID string, spec *ResolvedLoadSpec) (parallel int, kvType string) {
	parallel = 1
	kvType = "q8_0"
	if p == nil {
		return parallel, kvType
	}
	if spec == nil {
		if prof, ok := p.GetPinnedModelProfile(modelName); ok {
			if prof.Parallel > 1 {
				parallel = prof.Parallel
			}
			if prof.KVCacheType != "" {
				kvType = prof.KVCacheType
			}
		}
		return parallel, kvType
	}

	req := spec.Request
	if req.Parallel != nil && *req.Parallel > 0 {
		parallel = *req.Parallel
	}
	if req.KVCacheType != nil && *req.KVCacheType != "" {
		kvType = *req.KVCacheType
	}

	ignoreDefaults := false
	if prof, ok := p.GetPinnedModelProfile(modelName); ok {
		if !p.hasLoadedPinnedCopyElsewhereR901(modelName, backendID) {
			if req.Parallel == nil && prof.Parallel > 0 {
				parallel = prof.Parallel
			}
			if req.KVCacheType == nil && prof.KVCacheType != "" {
				kvType = prof.KVCacheType
			}
			if prof.IgnoreDefaults {
				ignoreDefaults = true
			}
		}
	}
	if !ignoreDefaults {
		if dp, ok := p.GetDefaultModelProfile(); ok {
			if req.Parallel == nil && dp.Parallel > 0 {
				parallel = dp.Parallel
			}
			if req.KVCacheType == nil && dp.KVCacheType != "" {
				kvType = dp.KVCacheType
			}
		}
	}
	// R910: клиентская автозагрузка всегда один слот. R900-план обязан видеть
	// то же число, что уедет в загрузку, иначе KV-оценка снова разойдётся с
	// фактом. Ручная загрузка (spec == nil / manual) это правило не затрагивает.
	if spec.Origin == LoadOriginRequest {
		parallel = 1
	}
	return parallel, kvType
}
