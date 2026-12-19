// load_provenance.go — R119 (2026-10-15), пункт 4 плана: ПРОИСХОЖДЕНИЕ
// КАЖДОГО параметра загрузки модели (source per-param).
//
// ЗАЧЕМ. У одного параметра может быть четыре источника, и до этой правки
// оператор не мог понять, какое значение реально действует и кто его поставил:
//
//	явное поле запроса клиента        → request
//	per-model профиль (WebUI)         → profile
//	«настройки по умолчанию» (WebUI)  → default_profile
//	env/config контейнера cppworker   → backend (балансер ничего не задавал)
//
// Живая жалоба оператора: «непонятно, к какой модели применяются настройки и
// применяются ли вообще». Профиль мог быть перебит дефолтом, дефолт — env, а
// увидеть это было негде: в UI и API показывались только значения.
//
// КАК СЧИТАЕТСЯ. Слои применяются последовательно (applyProfileLoadParams), и
// каждый заполняет ТОЛЬКО пустые поля. Поэтому provenance ИЗМЕРЯЕТСЯ сравнением
// снимков до/после слоя, а не описывается второй копией правил приоритета:
//
//	что изменилось после профиля модели          → profile
//	что изменилось после «настроек по умолчанию» → default_profile
//	что так и осталось из исходного запроса      → request
//	что осталось пустым                          → backend (решит cppworker)
//	(при ignoreDefaults=true дефолтный профиль не применяется вовсе — это видно
//	 как profile/default_profile/backend, без домыслов)
package balancer

import (
	"reflect"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// Источники значения параметра загрузки.
const (
	LoadSourceRequest        = "request"
	LoadSourceProfile        = "profile"
	LoadSourceDefaultProfile = "default_profile"
	LoadSourceBackend        = "backend"
	// R910: политика клиентской автозагрузки (например, parallel=1) и
	// скомпилированный безопасный дефолт балансера. Это НЕ env и не «backend»:
	// оператор должен видеть, что значение выбрал код, а не контейнер.
	LoadSourceAutoloadPolicy = "autoload_policy"
	LoadSourceBuiltin        = "builtin"
)

// loadParamOrigin — значение параметра и откуда оно взято.
type loadParamOrigin struct {
	// Value — действующее значение (nil = никто не задавал, решает cppworker).
	Value interface{} `json:"value"`
	// Source — request | profile | default_profile | backend.
	Source string `json:"source"`
}

// loadProvenance — карта «имя параметра → происхождение».
type loadProvenance map[string]loadParamOrigin

// loadProvenanceRecord — запись хранилища: provenance + когда посчитан.
type loadProvenanceRecord struct {
	provenance loadProvenance
	at         time.Time
}

// trackedLoadParams — параметры, по которым показываем происхождение: ровно те,
// что едут в теле загрузки и которые умеет ставить профиль.
func trackedLoadParams(req ModelOpRequest) map[string]interface{} {
	params := map[string]interface{}{
		"contextLength":         nil,
		"batchSize":             nil,
		"gpuLayers":             nil,
		"flashAttn":             nil,
		"useMmap":               nil,
		"numa":                  nil,
		"kvCacheType":           nil,
		"enableReasoning":       nil,
		"enableBatchedParallel": nil,
		"parallel":              nil,
		"contextPerSeq":         nil,
		// R909: placementPolicy давно едет в теле загрузки и приходит из профиля,
		// но в provenance не попадал. Добавляем, чтобы fallback профиля не
		// выглядел как backend.
		"placementPolicy": nil,
	}
	// R895/P0: 19 advanced-параметров тоже получают source. Ключи — JSON-имена
	// LlamaAdvanced: UI показывает «запрошено/кем задано», не выдавая это за
	// фактически применённое значение llama.cpp.
	if req.Advanced != nil {
		for k, v := range advancedLoadParamValues(req.Advanced) {
			params[k] = v
		}
	} else {
		for k := range advancedLoadParamValues(nil) {
			params[k] = nil
		}
	}
	if req.ContextSize != nil {
		params["contextLength"] = *req.ContextSize
	}
	if req.BatchSize != nil {
		params["batchSize"] = *req.BatchSize
	}
	if req.GPULayers != nil {
		params["gpuLayers"] = *req.GPULayers
	}
	if req.FlashAttn != nil {
		params["flashAttn"] = *req.FlashAttn
	}
	if req.UseMmap != nil {
		params["useMmap"] = *req.UseMmap
	}
	if req.NUMA != nil {
		params["numa"] = *req.NUMA
	}
	if req.KVCacheType != nil {
		params["kvCacheType"] = *req.KVCacheType
	}
	if req.EnableReasoning != nil {
		params["enableReasoning"] = *req.EnableReasoning
	}
	if req.EnableBatchedParallel != nil {
		params["enableBatchedParallel"] = *req.EnableBatchedParallel
	}
	if req.Parallel != nil {
		params["parallel"] = *req.Parallel
	}
	if req.ContextPerSeq != nil {
		params["contextPerSeq"] = *req.ContextPerSeq
	}
	if req.PlacementPolicy != nil && *req.PlacementPolicy != "" {
		params["placementPolicy"] = *req.PlacementPolicy
	}
	return params
}

// advancedLoadParamValues — плоская карта JSON-имён advanced. nil-поле
// остаётся nil: это не «ноль», а «никто не задавал».
func advancedLoadParamValues(a *types.LlamaAdvanced) map[string]interface{} {
	out := map[string]interface{}{
		"n_ubatch": nil, "n_threads_batch": nil, "load_mode": nil,
		"offload_kqv": nil, "op_offload": nil, "kv_unified": nil,
		"swa_full": nil, "no_perf": nil, "n_rs_seq": nil,
		"ctx_type": nil, "pooling_type": nil, "rope_scaling_type": nil,
		"rope_freq_base": nil, "rope_freq_scale": nil,
		"yarn_ext_factor": nil, "yarn_attn_factor": nil,
		"yarn_beta_fast": nil, "yarn_beta_slow": nil, "yarn_orig_ctx": nil,
	}
	if a == nil {
		return out
	}
	// Разыменовываем только НЕ-nil указатели: typed nil в interface{} не равен
	// nil, и observe() ошибочно считал бы поле «заполненным».
	if a.NUbatch != nil {
		out["n_ubatch"] = *a.NUbatch
	}
	if a.NThreadsBatch != nil {
		out["n_threads_batch"] = *a.NThreadsBatch
	}
	if a.LoadMode != nil {
		out["load_mode"] = *a.LoadMode
	}
	if a.OffloadKQV != nil {
		out["offload_kqv"] = *a.OffloadKQV
	}
	if a.OpOffload != nil {
		out["op_offload"] = *a.OpOffload
	}
	if a.KVUnified != nil {
		out["kv_unified"] = *a.KVUnified
	}
	if a.SWAFull != nil {
		out["swa_full"] = *a.SWAFull
	}
	if a.NoPerf != nil {
		out["no_perf"] = *a.NoPerf
	}
	if a.NRsSeq != nil {
		out["n_rs_seq"] = *a.NRsSeq
	}
	if a.CtxType != nil {
		out["ctx_type"] = *a.CtxType
	}
	if a.PoolingType != nil {
		out["pooling_type"] = *a.PoolingType
	}
	if a.RopeScaling != nil {
		out["rope_scaling_type"] = *a.RopeScaling
	}
	if a.RopeFreqBase != nil {
		out["rope_freq_base"] = *a.RopeFreqBase
	}
	if a.RopeFreqScale != nil {
		out["rope_freq_scale"] = *a.RopeFreqScale
	}
	if a.YarnExt != nil {
		out["yarn_ext_factor"] = *a.YarnExt
	}
	if a.YarnAttn != nil {
		out["yarn_attn_factor"] = *a.YarnAttn
	}
	if a.YarnBetaFast != nil {
		out["yarn_beta_fast"] = *a.YarnBetaFast
	}
	if a.YarnBetaSlow != nil {
		out["yarn_beta_slow"] = *a.YarnBetaSlow
	}
	if a.YarnOrigCtx != nil {
		out["yarn_orig_ctx"] = *a.YarnOrigCtx
	}
	return out
}

// loadProvenanceBuilder — накопитель: держит указатель на живой запрос загрузки
// (его меняют слои) и записывает, какой слой что заполнил.
type loadProvenanceBuilder struct {
	req  *ModelOpRequest
	prov loadProvenance
}

func newLoadProvenanceBuilder(req *ModelOpRequest) *loadProvenanceBuilder {
	b := &loadProvenanceBuilder{req: req, prov: loadProvenance{}}
	// R909: auto-load может заранее знать, что часть полей пришла не из
	// запроса (например, ContextPerSeq решил ResolveNumCtx из профиля).
	// Сеем эти источники до применения слоёв, иначе finalize объявил бы их
	// request — ровно та ложь, на которую указывал разбор Qwen4.
	if req != nil && len(req.LoadSources) > 0 {
		tracked := trackedLoadParams(*req)
		for key, src := range req.LoadSources {
			if src == "" {
				continue
			}
			if val, ok := tracked[key]; ok && val != nil {
				b.prov[key] = loadParamOrigin{Value: val, Source: src}
			}
		}
	}
	return b
}

// observe — вызвать слой и записать, какие параметры он заполнил.
//
// source — имя слоя (profile / default_profile). Уже отмеченное значение не
// перезаписывается: слои применяются в порядке приоритета, и первый, кто заполнил
// поле, и есть источник истины.
func (b *loadProvenanceBuilder) observe(source string, apply func()) {
	if b == nil || b.req == nil {
		return
	}
	before := trackedLoadParams(*b.req)
	apply()
	after := trackedLoadParams(*b.req)
	for key, val := range after {
		if val == nil || reflect.DeepEqual(before[key], val) {
			continue
		}
		if _, seen := b.prov[key]; seen {
			continue
		}
		b.prov[key] = loadParamOrigin{Value: val, Source: source}
	}
}

// finalize — дополнить карту: что стоит в запросе сейчас и не отмечено слоями —
// request (значение пришло от клиента/WebUI-формы), что пусто — backend
// (cppworker возьмёт свой env/config-дефолт).
func (b *loadProvenanceBuilder) finalize() loadProvenance {
	if b == nil || b.req == nil {
		return nil
	}
	for key, val := range trackedLoadParams(*b.req) {
		if _, seen := b.prov[key]; seen {
			continue
		}
		if val != nil {
			b.prov[key] = loadParamOrigin{Value: val, Source: LoadSourceRequest}
			continue
		}
		b.prov[key] = loadParamOrigin{Value: nil, Source: LoadSourceBackend}
	}
	return b.prov
}

// RecordLoadProvenance — сохранить происхождение параметров загрузки для
// (бэкенд, модель). Экспортирован для тестов и диагностики; боевой вызов —
// из executeLlamaCppLoadOnce.
func (p *Proxy) RecordLoadProvenance(backendID, modelName string, prov loadProvenance) {
	if p == nil || backendID == "" || modelName == "" || len(prov) == 0 {
		return
	}
	key := modelMissingKey(backendID, modelName) // backendID|model (нижний регистр)
	p.mu.Lock()
	if p.loadProvenance == nil {
		p.loadProvenance = make(map[string]loadProvenanceRecord)
	}
	p.loadProvenance[key] = loadProvenanceRecord{provenance: prov, at: time.Now()}
	p.mu.Unlock()
}

// LoadProvenance — происхождение параметров для (бэкенд, модель).
func (p *Proxy) LoadProvenance(backendID, modelName string) loadProvenance {
	if p == nil || backendID == "" || modelName == "" {
		return nil
	}
	key := modelMissingKey(backendID, modelName)
	p.mu.RLock()
	rec, ok := p.loadProvenance[key]
	p.mu.RUnlock()
	if !ok {
		return nil
	}
	return rec.provenance
}

// LlamaCppMetricsWithProvenance — КОПИЯ метрик бэкенда с приписанным происхождением
// параметров загрузки (R119, пункт 4).
//
// ПОЧЕМУ КОПИЯ, а не GetLlamaCppMetrics: тот отдаёт ЖИВОЙ указатель на снапшот
// поллера, и дописывать в него `parameters` из слоя API нельзя — это гонка с
// поллером, который тот же slice перезаписывает. SnapshotLlamaCppMetrics
// возвращает копию (включая копию LoadedModels), в неё provenance писать безопасно.
func (p *Proxy) LlamaCppMetricsWithProvenance(backendID string) *types.LlamaCppMetrics {
	if p == nil || p.metricsMgr == nil || backendID == "" {
		return nil
	}
	lm, ok := p.metricsMgr.SnapshotLlamaCppMetrics(backendID)
	if !ok || lm == nil {
		return nil
	}
	p.attachProvenance(backendID, lm)
	return lm
}

// attachProvenance — приписать происхождение параметров каждой загруженной модели
// из реестра. Общий помощник: используется и cluster state, и API-слоем, чтобы
// источник был виден на всех поверхностях одинаково.
func (p *Proxy) attachProvenance(backendID string, lm *types.LlamaCppMetrics) {
	if p == nil || lm == nil || len(lm.LoadedModels) == 0 {
		return
	}
	for i := range lm.LoadedModels {
		if prov := p.LoadProvenanceJSON(backendID, lm.LoadedModels[i].Name); len(prov) > 0 {
			lm.LoadedModels[i].Parameters = prov
		}
	}
}

// LoadProvenanceJSON — provenance в виде, готовом для JSON-ответа API:
//
//	{"contextLength":{"value":8192,"source":"profile"},…}
//
// Нужен API-слою: WebUI рисует источник рядом со значением
// (см. internal/api/gguf_backends_handler.go, поле parameters).
func (p *Proxy) LoadProvenanceJSON(backendID, modelName string) map[string]interface{} {
	prov := p.LoadProvenance(backendID, modelName)
	if len(prov) == 0 {
		return nil
	}
	out := make(map[string]interface{}, len(prov))
	for k, v := range prov {
		out[k] = map[string]interface{}{"value": v.Value, "source": v.Source}
	}
	return out
}
