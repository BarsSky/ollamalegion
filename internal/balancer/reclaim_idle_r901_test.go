package balancer

import (
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

func intPtrR901(v int) *int { return &v }

// R901: only idle, unpinned models are reclaimable; active and pinned copies are protected.
// TestR910_ReclaimProtectsActiveOwnerLease — R910: owner-аренда защищает
// загруженную копию от idle-reclaim, пока чат считается активным. После
// истечения аренды копия снова обычный кандидат.
func TestR910_ReclaimProtectsActiveOwnerLease(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{}}
	p.claimModelOwnershipR910("b1", "victim", ChatIdentityR910{ID: "chat-1", Key: "chat:key", Source: "test"})
	cap := workerCapacity{Models: []workerModelCapacity{
		{Name: "victim", State: "loaded", SizeVRAM: 8 << 30, ActiveQueries: intPtrR901(0)},
		{Name: "free", State: "loaded", SizeVRAM: 4 << 30, ActiveQueries: intPtrR901(0)},
	}}
	got := p.reclaimableIdleModelsForBackendR910(cap, "target", "b1")
	if len(got) != 1 || got[0].Name != "free" {
		t.Fatalf("active owner lease was ignored by reclaim: %+v", got)
	}
	p.modelOwnersMu.Lock()
	rec := p.modelOwners[modelOwnershipKeyR910("b1", "victim")]
	rec.LeaseUntil = time.Now().Add(-time.Minute)
	p.modelOwners[modelOwnershipKeyR910("b1", "victim")] = rec
	p.modelOwnersMu.Unlock()
	got = p.reclaimableIdleModelsForBackendR910(cap, "target", "b1")
	if len(got) != 2 || got[0].Name != "victim" {
		t.Fatalf("expired owner lease still blocked reclaim: %+v", got)
	}
}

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
