package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// TestR910ClientAutoLoadWindowFromProfiles — клиентское окно остаётся окном
// слота; профильное суммарное окно при P=1 пересчитывается, чтобы автозагрузка
// не получала лишний контекст.
func TestR910ClientAutoLoadWindowFromProfiles(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{
			"qwen": {
				Pinned:        true,
				Parallel:      2,
				ContextLength: 262144,
				ContextPerSeq: 131072,
				BatchSize:     2048,
			},
		},
	}}
	// Явное окно клиента важнее профиля.
	spec := p.ResolveRequestLoadSpec("qwen", []byte(`{"num_ctx":65536,"parallel":4}`), "b1", ResolvedNumCtx{})
	if spec.Request.ContextPerSeq == nil || *spec.Request.ContextPerSeq != 65536 {
		t.Fatalf("explicit client window lost: %v", spec.Request.ContextPerSeq)
	}
	if spec.Request.Parallel == nil || *spec.Request.Parallel != 1 {
		t.Fatalf("parallel = %v, want 1", spec.Request.Parallel)
	}
	if got := spec.Request.LoadSources["contextPerSeq"]; got != LoadSourceRequest {
		t.Fatalf("context source = %q, want request", got)
	}
	// Без клиентского окна — профильное окно на слот.
	spec = p.ResolveRequestLoadSpec("qwen", []byte(`{"model":"qwen"}`), "b1", ResolvedNumCtx{})
	if spec.Request.ContextPerSeq == nil || *spec.Request.ContextPerSeq != 131072 {
		t.Fatalf("profile per-slot window = %v, want 131072 (P=2 total 262144 must not inflate single-slot auto-load)", spec.Request.ContextPerSeq)
	}
	if got := spec.Request.LoadSources["contextPerSeq"]; got != LoadSourceProfile {
		t.Fatalf("context source = %q, want profile", got)
	}
}

// TestR910ClientAutoLoadDefaultAndBuiltinWindow — default-профиль и
// скомпилированный fallback; env/backend-default в этом решении не участвуют.
func TestR910ClientAutoLoadDefaultAndBuiltinWindow(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{
			"pinned": {Pinned: true, IgnoreDefaults: true, Parallel: 2, ContextLength: 131072, ContextPerSeq: 65536},
		},
		DefaultModelProfile: &types.LlamaCppModelProfile{Parallel: 2, ContextLength: 65536, ContextPerSeq: 32768},
	}}
	// Pinned ignoreDefaults=true: default-профиль не подставляется, берётся
	// собственное окно на слот.
	spec := p.ResolveRequestLoadSpec("pinned", []byte(`{}`), "b1", ResolvedNumCtx{})
	if got := spec.Request.ContextPerSeq; got == nil || *got != 65536 {
		t.Fatalf("pinned window = %v, want 65536", got)
	}
	// Без pinned — default-профиль.
	spec = p.ResolveRequestLoadSpec("other", []byte(`{}`), "b1", ResolvedNumCtx{})
	if got := spec.Request.ContextPerSeq; got == nil || *got != 32768 {
		t.Fatalf("default profile window = %v, want 32768", got)
	}
	if got := spec.Request.LoadSources["contextPerSeq"]; got != LoadSourceDefaultProfile {
		t.Fatalf("default source = %q, want default_profile", got)
	}
	// Без профилей и default — скомпилированный дефолт, НЕ backend env.
	p2 := &Proxy{config: &types.LoadBalancerConfig{}}
	spec = p2.ResolveRequestLoadSpec("unknown", []byte(`{}`), "b1", ResolvedNumCtx{Value: 128000, Source: NumCtxSourceBackend})
	if got := spec.Request.ContextPerSeq; got == nil || *got != requestAutoWindowBuiltinR910 {
		t.Fatalf("builtin window = %v, want %d (backend env must not decide it)", got, requestAutoWindowBuiltinR910)
	}
	if got := spec.Request.LoadSources["contextPerSeq"]; got != LoadSourceBuiltin {
		t.Fatalf("builtin source = %q, want builtin", got)
	}
}

// TestR910ClientAutoLoadBuiltinLoadFields — без явного запроса, профиля и
// default-профиля клиентская автозагрузка получает скомпилированные дефолты
// batch/GPU/flash/mmap/KV, а не worker-env. R900-план при этом видит
// GPULayers не заданным до своего расчёта (helper применяется после плана).
func TestR910ClientAutoLoadBuiltinLoadFields(t *testing.T) {
	p := &Proxy{}
	spec := p.ResolveRequestLoadSpec("unknown", []byte(`{}`), "b1", ResolvedNumCtx{})
	if spec == nil {
		t.Fatal("ResolveRequestLoadSpec returned nil")
	}
	// До helper GPU-слои не заданы: R900-план в ensure-пути должен успеть
	// посчитать partial/full по доступной памяти, а не быть выключенным builtin.
	if spec.Request.GPULayers != nil {
		t.Fatalf("GPULayers leaked before R900 plan: %v", *spec.Request.GPULayers)
	}

	applyClientAutoloadBuiltinDefaultsR910(&spec.Request)
	checks := []struct {
		name string
		got  interface{}
		want interface{}
	}{
		{"batchSize", spec.Request.BatchSize, requestAutoBatchBuiltinR910},
		{"gpuLayers", spec.Request.GPULayers, requestAutoGPULayersBuiltinR910},
		{"flashAttn", spec.Request.FlashAttn, requestAutoFlashAttnBuiltinR910},
		{"useMmap", spec.Request.UseMmap, requestAutoUseMmapBuiltinR910},
		{"kvCacheType", spec.Request.KVCacheType, requestAutoKVCacheBuiltinR910},
	}
	for _, c := range checks {
		if c.got == nil {
			t.Fatalf("%s = nil, want builtin %v", c.name, c.want)
		}
		var got interface{}
		switch c.name {
		case "batchSize":
			got = *spec.Request.BatchSize
		case "gpuLayers":
			got = *spec.Request.GPULayers
		case "flashAttn":
			got = *spec.Request.FlashAttn
		case "useMmap":
			got = *spec.Request.UseMmap
		case "kvCacheType":
			got = *spec.Request.KVCacheType
		}
		if got != c.want {
			t.Fatalf("%s = %v, want builtin %v", c.name, got, c.want)
		}
		if src := spec.Request.LoadSources[c.name]; src != LoadSourceBuiltin {
			t.Fatalf("%s source = %q, want builtin", c.name, src)
		}
	}

	// Явные поля запроса не перетираются.
	explicit := p.ResolveRequestLoadSpec("unknown", []byte(`{
		"model":"unknown",
		"options":{
			"num_batch":256,
			"num_gpu":20,
			"flash_attn":1,
			"use_mmap":false,
			"kv_cache_type":"f16"
		}
	}`), "b1", ResolvedNumCtx{})
	applyClientAutoloadBuiltinDefaultsR910(&explicit.Request)
	if *explicit.Request.BatchSize != 256 || *explicit.Request.GPULayers != 20 ||
		*explicit.Request.FlashAttn != 1 || *explicit.Request.UseMmap ||
		*explicit.Request.KVCacheType != "f16" {
		t.Fatalf("explicit load fields were overwritten: %+v", explicit.Request)
	}
	for _, key := range []string{"batchSize", "gpuLayers", "flashAttn", "useMmap", "kvCacheType"} {
		if got := explicit.Request.LoadSources[key]; got != LoadSourceRequest {
			t.Fatalf("explicit %s source = %q, want request", key, got)
		}
	}

	// Профильные значения (применены до helper) тоже не перетираются.
	req := ModelOpRequest{LoadOrigin: LoadOriginRequest}
	fa := true
	um := false
	applyProfileLoadParams(&req, types.LlamaCppModelProfile{
		BatchSize:    2048,
		NumGPULayers: 12,
		KVCacheType:  "q4_0",
		FlashAttn:    &fa,
		UseMmap:      &um,
	})
	applyClientAutoloadBuiltinDefaultsR910(&req)
	if *req.BatchSize != 2048 || *req.GPULayers != 12 || *req.FlashAttn != 1 ||
		*req.UseMmap || *req.KVCacheType != "q4_0" {
		t.Fatalf("profile load fields were overwritten by builtins: %+v", req)
	}
}

// TestR910ColdLoadPayloadGetsBuiltinLoadFields — R659/R876b идут в warmup
// напрямую. Spec остаётся с явными полями, а скомпилированные дефолты
// добавляются в payload ПОСЛЕ профильных/фактических hints: builtin не должен
// перебивать профиль. Окно по-прежнему приходит из плана очереди.
func TestR910ColdLoadPayloadGetsBuiltinLoadFields(t *testing.T) {
	p := &Proxy{}
	spec := p.requestLoadSpecForColdLoadR909("unknown", &parsedRequest{RawBody: []byte(`{}`)})
	if spec == nil {
		t.Fatal("requestLoadSpecForColdLoadR909 returned nil")
	}
	if spec.Request.ContextSize != nil || spec.Request.ContextPerSeq != nil {
		t.Fatalf("cold-load window leaked into spec: size=%v perSeq=%v",
			spec.Request.ContextSize, spec.Request.ContextPerSeq)
	}
	if spec.Request.BatchSize != nil || spec.Request.GPULayers != nil ||
		spec.Request.FlashAttn != nil || spec.Request.UseMmap != nil ||
		spec.Request.KVCacheType != nil {
		t.Fatalf("cold-load spec must not carry builtins before profile hints: %+v", spec.Request)
	}

	// Пустой payload (нет запроса/профиля) получает все встроенные дефолты.
	body := map[string]interface{}{}
	applyBuiltinLoadFieldsToWarmupPayloadR910(body)
	if body["batchSize"] != requestAutoBatchBuiltinR910 ||
		body["gpuLayers"] != requestAutoGPULayersBuiltinR910 ||
		body["flashAttn"] != requestAutoFlashAttnBuiltinR910 ||
		body["useMmap"] != requestAutoUseMmapBuiltinR910 ||
		body["kvCacheType"] != requestAutoKVCacheBuiltinR910 ||
		body["enableReasoning"] != requestAutoReasoningBuiltinR910 {
		t.Fatalf("cold payload builtins missing: %+v", body)
	}

	// Профильные hints не перетираются builtin-ами.
	profiled := map[string]interface{}{
		"batchSize":       2048,
		"gpuLayers":       12,
		"flashAttn":       0,
		"useMmap":         false,
		"kvCacheType":     "q4_0",
		"enableReasoning": true,
	}
	applyBuiltinLoadFieldsToWarmupPayloadR910(profiled)
	if profiled["batchSize"] != 2048 || profiled["gpuLayers"] != 12 ||
		profiled["flashAttn"] != 0 || profiled["useMmap"] != false ||
		profiled["kvCacheType"] != "q4_0" || profiled["enableReasoning"] != true {
		t.Fatalf("cold payload builtins overwrote profile hints: %+v", profiled)
	}
}

// TestR910ClientAutoLoadIgnoresProfileParallelForPlanAndLoadSpec — профиль
// по-прежнему даёт batch/kv, но не число слотов.
func TestR910ClientAutoLoadIgnoresProfileParallelForPlanAndLoadSpec(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{
			"qwen": {
				Pinned:                true,
				Parallel:              8,
				ContextPerSeq:         32768,
				KVCacheType:           "q4_0",
				BatchSize:             1024,
				EnableBatchedParallel: boolPtrR909(true),
			},
		},
	}}
	spec := p.ResolveRequestLoadSpec("qwen", []byte(`{"parallel":8,"num_batch":256}`), "b1", ResolvedNumCtx{})
	if spec.Request.Parallel == nil || *spec.Request.Parallel != 1 {
		t.Fatalf("parallel = %v, want 1", spec.Request.Parallel)
	}
	if spec.Request.EnableBatchedParallel == nil || *spec.Request.EnableBatchedParallel {
		t.Fatalf("batched = %v, want false", spec.Request.EnableBatchedParallel)
	}
	if spec.Request.BatchSize == nil || *spec.Request.BatchSize != 256 {
		t.Fatalf("request batch lost: %v", spec.Request.BatchSize)
	}
	parallel, kv := p.resolveAutoLoadPlanParamsR909("qwen", "b1", spec)
	if parallel != 1 || kv != "q4_0" {
		t.Fatalf("plan = (%d,%q), want (1,q4_0)", parallel, kv)
	}
}
