package balancer

import (
	"os"
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR909ExtractRequestLoadParams_OllamaOptions(t *testing.T) {
	body := []byte(`{
		"model":"qwen",
		"options":{
			"num_batch":512,
			"num_gpu":20,
			"parallel":3,
			"kv_cache_type":"f16",
			"flash_attn":true,
			"use_mmap":false,
			"advanced":{"n_ubatch":256}
		}
	}`)
	got := ExtractRequestLoadParams(body)
	if got.BatchSize == nil || *got.BatchSize != 512 {
		t.Fatalf("num_batch = %v, want 512", got.BatchSize)
	}
	if got.GPULayers == nil || *got.GPULayers != 20 {
		t.Fatalf("num_gpu = %v, want 20", got.GPULayers)
	}
	if got.Parallel == nil || *got.Parallel != 3 {
		t.Fatalf("parallel = %v, want 3", got.Parallel)
	}
	if got.KVCacheType == nil || *got.KVCacheType != "f16" {
		t.Fatalf("kv_cache_type = %v, want f16", got.KVCacheType)
	}
	if got.FlashAttn == nil || *got.FlashAttn != 1 {
		t.Fatalf("flash_attn = %v, want 1", got.FlashAttn)
	}
	if got.UseMmap == nil || *got.UseMmap != false {
		t.Fatalf("use_mmap = %v, want false", got.UseMmap)
	}
	if got.Advanced == nil || got.Advanced.NUbatch == nil || *got.Advanced.NUbatch != 256 {
		t.Fatalf("advanced.n_ubatch = %+v, want 256", got.Advanced)
	}
}

func TestR909ExtractRequestLoadParams_OpenAITopLevel(t *testing.T) {
	body := []byte(`{
		"model":"qwen",
		"num_batch":256,
		"num_gpu":0,
		"parallel":2,
		"kv_cache_type":"q4_0",
		"flash_attn":"auto",
		"use_mmap":true,
		"n_ubatch":128
	}`)
	got := ExtractRequestLoadParams(body)
	if got.BatchSize == nil || *got.BatchSize != 256 {
		t.Fatalf("num_batch = %v, want 256", got.BatchSize)
	}
	if got.GPULayers == nil || *got.GPULayers != 0 {
		t.Fatalf("num_gpu = %v, want explicit 0 (CPU-only)", got.GPULayers)
	}
	if got.Parallel == nil || *got.Parallel != 2 {
		t.Fatalf("parallel = %v, want 2", got.Parallel)
	}
	if got.KVCacheType == nil || *got.KVCacheType != "q4_0" {
		t.Fatalf("kv_cache_type = %v, want q4_0", got.KVCacheType)
	}
	if got.FlashAttn == nil || *got.FlashAttn != -1 {
		t.Fatalf("flash_attn = %v, want auto (-1)", got.FlashAttn)
	}
	if got.UseMmap == nil || !*got.UseMmap {
		t.Fatalf("use_mmap = %v, want true", got.UseMmap)
	}
	if got.Advanced == nil || got.Advanced.NUbatch == nil || *got.Advanced.NUbatch != 128 {
		t.Fatalf("direct n_ubatch = %+v, want 128", got.Advanced)
	}
}

func TestR909ExtractRequestLoadParams_OptionsWinOverTopLevel(t *testing.T) {
	body := []byte(`{
		"model":"qwen",
		"num_batch":1024,
		"parallel":4,
		"options":{"num_batch":512,"parallel":2}
	}`)
	got := ExtractRequestLoadParams(body)
	if got.BatchSize == nil || *got.BatchSize != 512 {
		t.Fatalf("options.num_batch = %v, want 512", got.BatchSize)
	}
	if got.Parallel == nil || *got.Parallel != 2 {
		t.Fatalf("options.parallel = %v, want 2", got.Parallel)
	}
}

func TestR909ExtractRequestLoadParams_FalseZeroAreExplicit(t *testing.T) {
	body := []byte(`{"model":"qwen","options":{"use_mmap":false,"flash_attn":false,"num_gpu":0}}`)
	got := ExtractRequestLoadParams(body)
	if got.UseMmap == nil || *got.UseMmap {
		t.Fatalf("use_mmap = %v, want explicit false", got.UseMmap)
	}
	if got.FlashAttn == nil || *got.FlashAttn != 0 {
		t.Fatalf("flash_attn = %v, want explicit 0", got.FlashAttn)
	}
	if got.GPULayers == nil || *got.GPULayers != 0 {
		t.Fatalf("num_gpu = %v, want explicit 0", got.GPULayers)
	}
}

func TestR909ResolveRequestLoadSpecUsesResolverSourceForContext(t *testing.T) {
	p := &Proxy{}
	resolved := ResolvedNumCtx{Value: 8192, Source: NumCtxSourceProfile}
	body := []byte(`{
		"model":"qwen",
		"options":{
			"num_batch":512,
			"parallel":3,
			"kv_cache_type":"f16",
			"use_mmap":true,
			"advanced":{"n_ubatch":256}
		}
	}`)
	spec := p.ResolveRequestLoadSpec("qwen", body, "b1", resolved)
	if spec == nil || spec.Origin != LoadOriginRequest || spec.Request.LoadOrigin != LoadOriginRequest {
		t.Fatalf("origin = %+v, want request", spec)
	}
	if spec.Request.ContextPerSeq == nil || *spec.Request.ContextPerSeq != 8192 {
		t.Fatalf("ContextPerSeq = %v, want 8192", spec.Request.ContextPerSeq)
	}
	// R910: параллельность из клиентского запроса не применяется; один слот.
	if spec.Request.Parallel == nil || *spec.Request.Parallel != 1 {
		t.Fatalf("Parallel = %v, want 1 (client auto-load policy)", spec.Request.Parallel)
	}
	if spec.Request.BatchSize == nil || *spec.Request.BatchSize != 512 ||
		spec.Request.KVCacheType == nil || *spec.Request.KVCacheType != "f16" {
		t.Fatalf("explicit fields lost: %+v", spec.Request)
	}
	if got := spec.Request.LoadSources["contextPerSeq"]; got != LoadSourceProfile {
		t.Fatalf("contextPerSeq source = %q, want %q (must not lie 'request')", got, LoadSourceProfile)
	}
	if got := spec.Request.LoadSources["batchSize"]; got != LoadSourceRequest {
		t.Fatalf("batchSize source = %q, want request", got)
	}
}

func TestR909ProvenanceKeepsProfileSourceForResolverFallback(t *testing.T) {
	p := &Proxy{}
	resolved := ResolvedNumCtx{Value: 8192, Source: NumCtxSourceProfile}
	spec := p.ResolveRequestLoadSpec("qwen", []byte(`{
		"model":"qwen",
		"options":{"num_batch":512,"parallel":3,"use_mmap":true}
	}`), "b1", resolved)
	req := spec.Request
	prof := types.LlamaCppModelProfile{
		Pinned:          true,
		BatchSize:       2048,
		Parallel:        2,
		UseMmap:         boolPtrR909(true),
		KVCacheType:     "q8_0",
		PlacementPolicy: types.PlacementPolicyRequireFullVRAM,
	}
	provenance := newLoadProvenanceBuilder(&req)
	provenance.observe(LoadSourceProfile, func() { applyProfileLoadParams(&req, prof) })
	prov := provenance.finalize()
	if got := prov["batchSize"].Source; got != LoadSourceRequest {
		t.Fatalf("batchSize source = %q, want request", got)
	}
	if got := prov["parallel"].Source; got != LoadSourceAutoloadPolicy {
		t.Fatalf("parallel source = %q, want %q", got, LoadSourceAutoloadPolicy)
	}
	if got := prov["contextPerSeq"].Source; got != LoadSourceProfile {
		t.Fatalf("contextPerSeq source = %q, want profile", got)
	}
	if got := prov["kvCacheType"].Source; got != LoadSourceProfile {
		t.Fatalf("kvCacheType source = %q, want profile fallback", got)
	}
	if got := prov["placementPolicy"].Source; got != LoadSourceProfile {
		t.Fatalf("placementPolicy source = %q, want profile fallback", got)
	}
	if got := prov["useMmap"].Source; got != LoadSourceRequest {
		t.Fatalf("useMmap source = %q, want request", got)
	}
}

func TestR909AutoLoadPlanUsesEffectiveRequestParams(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{
			"qwen": {Pinned: true, Parallel: 2, KVCacheType: "q8_0", IgnoreDefaults: true},
		},
		DefaultModelProfile: &types.LlamaCppModelProfile{Parallel: 4, KVCacheType: "q4_0"},
	}}
	spec := &ResolvedLoadSpec{Origin: LoadOriginRequest, Request: ModelOpRequest{
		Operation:   "load",
		ModelName:   "qwen",
		Parallel:    intPtrR909(3),
		KVCacheType: strPtrR909("f16"),
		LoadOrigin:  LoadOriginRequest,
	}}
	parallel, kvType := p.resolveAutoLoadPlanParamsR909("qwen", "b1", spec)
	// R910: план тоже обязан видеть один слот; KV-тип из запроса сохраняется.
	if parallel != 1 || kvType != "f16" {
		t.Fatalf("plan params = (%d,%q), want (1,f16)", parallel, kvType)
	}
	// Без явных полей KV-тип берётся из pinned-профиля; IgnoreDefaults не даёт
	// default-профилю перебить отсутствующее в pinned значение. Параллельность
	// для request-origin (R910) всегда 1.
	p2 := &Proxy{config: &types.LoadBalancerConfig{
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{
			"qwen": {Pinned: true, Parallel: 2, KVCacheType: "q8_0", IgnoreDefaults: true},
		},
		DefaultModelProfile: &types.LlamaCppModelProfile{Parallel: 4, KVCacheType: "q4_0"},
	}}
	emptySpec := &ResolvedLoadSpec{Origin: LoadOriginRequest, Request: ModelOpRequest{Operation: "load", ModelName: "qwen", LoadOrigin: LoadOriginRequest}}
	parallel, kvType = p2.resolveAutoLoadPlanParamsR909("qwen", "b1", emptySpec)
	if parallel != 1 || kvType != "q8_0" {
		t.Fatalf("plan params = (%d,%q), want auto parallel + pinned kv (1,q8_0)", parallel, kvType)
	}
	// Без pinned — KV из default-профиля, но parallel для автозагрузки всё равно 1.
	p3 := &Proxy{config: &types.LoadBalancerConfig{
		DefaultModelProfile: &types.LlamaCppModelProfile{Parallel: 4, KVCacheType: "q4_0"},
	}}
	parallel, kvType = p3.resolveAutoLoadPlanParamsR909("qwen", "b1", emptySpec)
	if parallel != 1 || kvType != "q4_0" {
		t.Fatalf("plan params = (%d,%q), want auto parallel + default kv (1,q4_0)", parallel, kvType)
	}
}

// R909: все четыре inference-обработчика и generic-путь должны передавать Spec
// в auto-load; иначе явные load-поля снова потеряются.
func TestR909AutoLoadHandlersPassResolvedSpec(t *testing.T) {
	raw, err := os.ReadFile("llamacpp_handlers_inference.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if got := strings.Count(src, "ResolveRequestLoadSpec("); got != 5 {
		t.Fatalf("ResolveRequestLoadSpec in inference handlers = %d, want 5 (4 handlers + embeddings)", got)
	}
	if got := strings.Count(src, "Spec: loadOpts.Spec"); got != 4 {
		t.Fatalf("Spec: loadOpts.Spec = %d, want 4", got)
	}
	raw, err = os.ReadFile("proxy_request.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), "Spec: spec") != 1 {
		t.Fatal("generic proxy auto-load does not pass Spec")
	}
}

func boolPtrR909(v bool) *bool    { return &v }
func intPtrR909(v int) *int       { return &v }
func strPtrR909(v string) *string { return &v }
