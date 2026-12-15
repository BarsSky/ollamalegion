package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func intPtrR901(v int) *int { return &v }

// R901: only idle, unpinned models are reclaimable; active and pinned copies are protected.
func TestR901_ReclaimableIdleModels(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{
			"pinned": {ContextLength: 32768, Pinned: true},
		},
	}}
	cap := workerCapacity{Models: []workerModelCapacity{
		{Name: "victim-big", State: "loaded", SizeVRAM: 8 << 30, ActiveQueries: intPtrR901(0)},
		{Name: "victim-small", State: "loaded", SizeVRAM: 3 << 30, ActiveQueries: intPtrR901(0)},
		{Name: "busy", State: "loaded", SizeVRAM: 9 << 30, ActiveQueries: intPtrR901(1)},
		{Name: "pinned", State: "loaded", SizeVRAM: 9 << 30, ActiveQueries: intPtrR901(0)},
		{Name: "unknown", State: "loaded", SizeVRAM: 9 << 30},
		{Name: "loading", State: "loading", SizeVRAM: 9 << 30, ActiveQueries: intPtrR901(0)},
	}}
	got := p.reclaimableIdleModelsR901(cap, "target")
	if len(got) != 2 || got[0].Name != "victim-big" || got[1].Name != "victim-small" {
		t.Fatalf("candidates = %+v, want [victim-big victim-small]", got)
	}
}
