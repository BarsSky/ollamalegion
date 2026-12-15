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
