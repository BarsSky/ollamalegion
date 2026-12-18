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
