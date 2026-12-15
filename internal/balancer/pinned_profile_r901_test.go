package balancer

import (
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
