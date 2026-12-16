package balancer

import (
	"net/http"
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// R901: template context is not used by the n_ctx resolver; pinned is.
func TestR901_PinnedProfileOverridesClientLoadParams(t *testing.T) {
	clientCtx := 131072
	clientParallel := 2
	req := ModelOpRequest{ModelName: "m", ContextSize: &clientCtx, Parallel: &clientParallel}
	prof := types.LlamaCppModelProfile{Pinned: true, ContextLength: 32768, Parallel: 1, KVCacheType: "q8_0"}
	applyPinnedProfileLoadParamsR901(&req, prof)
	if req.ContextSize == nil || *req.ContextSize != 32768 || req.Parallel == nil || *req.Parallel != 1 {
		t.Fatalf("pinned profile did not override client params: %+v", req)
	}
	if req.KVCacheType == nil || *req.KVCacheType != "q8_0" {
		t.Fatalf("pinned kv not applied: %+v", req.KVCacheType)
	}
}

func TestR901_PinnedLoadedProfileRefusesLargerWindow(t *testing.T) {
	const model = "pinned-loaded"
	cppWorker, _, _ := makeMockCppWorkerWithReload(t, model, 32768)
	p := buildProxyWithMockInitialCtx(t, cppWorker.URL, model, 32768)
	p.ReplaceModelProfiles(map[string]types.LlamaCppModelProfile{
		model: {ContextLength: 32768, Pinned: true},
	})
	body := []byte(`{"model":"pinned-loaded","messages":[{"role":"user","content":"x"}],"options":{"num_ctx":131072}}`)
	_, ok, msg, status := p.preflightNCtxReloadIfNeeded(nil, "test-backend", model, body, "/api/chat")
	if ok || status != http.StatusConflict || !strings.Contains(msg, "pinned") {
		t.Fatalf("pinned larger window: ok=%v status=%d msg=%q, want 409 pinned error", ok, status, msg)
	}
}

// TestR902_ColdUsesUnpinnedProfileHint — клиент не задал num_ctx: профиль
// модели (даже незакреплённый) — это load hint, а не повод брать
// backend_default=2048. Явный num_ctx клиента по-прежнему выше профиля.
func TestR902_ColdUsesUnpinnedProfileHint(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{
			"Qwen4-35B-A3B-UD-Q4_K_M": {ContextLength: 65356},
		},
		Backends: []types.Backend{{
			ID: "b1", CppWorkerConfig: &types.LlamaCppConfig{ContextLength: 2048},
		}},
	}}
	res := p.ResolveNumCtx("Qwen4-35B-A3B-UD-Q4_K_M", nil, "b1")
	if res.Value != 65356 || res.Source != NumCtxSourceProfile {
		t.Fatalf("cold ResolveNumCtx = (%d,%q), want (65356,%q)", res.Value, res.Source, NumCtxSourceProfile)
	}
	res = p.ResolveNumCtx("Qwen4-35B-A3B-UD-Q4_K_M",
		[]byte(`{"model":"Qwen4-35B-A3B-UD-Q4_K_M","options":{"num_ctx":8192}}`), "b1")
	if res.Value != 8192 || res.Source != NumCtxSourceRequest {
		t.Fatalf("explicit ResolveNumCtx = (%d,%q), want (8192,%q): профиль не спорит с клиентом",
			res.Value, res.Source, NumCtxSourceRequest)
	}
}

// TestR902_ColdPinnedUsesPerSeq — pinned-профиль с ContextLength=131072 и
// ContextPerSeq=65356 не должен выдавать 131072 каждому из двух слотов:
// иначе суммарное окно требует 262144. Окно на клиента = ContextPerSeq.
func TestR902_ColdPinnedUsesPerSeq(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{
			"m": {ContextLength: 131072, ContextPerSeq: 65356, Pinned: true, Parallel: 2},
		},
	}}
	res := p.ResolveNumCtx("m", nil, "b1")
	if res.Value != 65356 || res.Source != NumCtxSourceProfile {
		t.Fatalf("pinned per-seq ResolveNumCtx = (%d,%q), want (65356,%q)", res.Value, res.Source, NumCtxSourceProfile)
	}
}

func TestR901_TemplateProfileContextIgnored(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{
			"m": {ContextLength: 65536},
		},
	}}
	if got := p.GetPinnedModelProfileNumCtx("m"); got != 0 {
		t.Fatalf("template context = %d, want 0", got)
	}
	p.config.LlamaCppModelProfiles["m"] = types.LlamaCppModelProfile{ContextLength: 65536, Pinned: true}
	if got := p.GetPinnedModelProfileNumCtx("m"); got != 65536 {
		t.Fatalf("pinned context = %d, want 65536", got)
	}
}
