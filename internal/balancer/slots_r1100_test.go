//go:build llama_stub

package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// R1100: model profile parallel is an operator-owned fact and must survive
// client auto-load. The old R910 policy forced every auto-load to one slot.
func TestR1100_AutoLoadHonorsProfileParallel(t *testing.T) {
	prof := types.LlamaCppModelProfile{
		Pinned:   true,
		Parallel: 2,
	}
	p := &Proxy{config: &types.LoadBalancerConfig{
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{"qwen": prof},
	}}
	spec := p.ResolveRequestLoadSpec("qwen", []byte(`{"parallel":8}`), "b1", ResolvedNumCtx{})
	if spec == nil {
		t.Fatal("spec is nil")
	}
	applyProfileLoadParams(&spec.Request, prof)
	normalizeClientAutoLoadR910(&spec.Request)
	finalizeBalancerLoadDefaultsR910(&spec.Request)
	if spec.Request.Parallel == nil || *spec.Request.Parallel != 2 {
		t.Fatalf("auto-load parallel = %v, want profile value 2 (client parallel 8 ignored)", spec.Request.Parallel)
	}
	if spec.Request.EnableBatchedParallel == nil || !*spec.Request.EnableBatchedParallel {
		t.Fatalf("auto-load batched = %v, want true for parallel=2", spec.Request.EnableBatchedParallel)
	}
	if parallel, _ := p.resolveAutoLoadPlanParamsR909("qwen", "b1", spec); parallel != 2 {
		t.Fatalf("R900 plan parallel = %d, want 2", parallel)
	}
}

// R1100: R900 must see a configured positive GPU-layer count (pinned profile/
// default profile) instead of later letting the profile silently override a
// full_gpu plan. R884's RPC conversion to AUTO is preserved.
func TestR1100_R900PlanHonorsConfiguredGPULayers(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{
			"pinned-30": {Pinned: true, NumGPULayers: 30},
		},
		DefaultModelProfile: &types.LlamaCppModelProfile{NumGPULayers: 30, Parallel: 2},
	}}
	layers, ok := p.configuredGPULayersForPlanR1100("unknown", "b1", nil, false)
	if !ok || layers != 30 {
		t.Fatalf("default profile layers = (%d,%v), want (30,true)", layers, ok)
	}
	layers, ok = p.configuredGPULayersForPlanR1100("unknown", "b1", nil, true)
	if ok {
		t.Fatalf("RPC-active default layers = (%d,%v), want AUTO/no configured cap", layers, ok)
	}
	layers, ok = p.configuredGPULayersForPlanR1100("pinned-30", "b1", nil, true)
	if !ok || layers != 30 {
		t.Fatalf("pinned profile layers = (%d,%v), want (30,true) even with RPC", layers, ok)
	}
	if got := p.reloadHintsFor("b1", "unknown").Parallel; got != 2 {
		t.Fatalf("reload hints default parallel = %d, want 2 (R659/R876b must match R900 plan)", got)
	}
}

// R1100: a backend busy with another model is a valid load target when the
// requested model is absent and memory fits. Loading creates new capacity; the
// artificial "free admission slot before loading" condition is the bug.
func TestR1100_BusyBackendCanStartLoadForSecondModel(t *testing.T) {
	restore := setModelSizeBytesForTest(func(name string) int64 {
		if name == "target" {
			return int64(1) << 30
		}
		return 0
	})
	defer restore()

	p := availProxyR493(t, map[string]int{"master": 1, "host": 1})
	setMetricsR493(p, "master", []string{"other"}, 20490)
	setMetricsR493(p, "host", []string{"target"}, 1024)
	p.backends["master"].ActiveReqs = 1
	p.backends["host"].ActiveReqs = 1

	// Emulate two loaded one-slot models / per-model facts from the poller.
	p.mu.RLock()
	master := p.backends["master"]
	host := p.backends["host"]
	p.mu.RUnlock()
	master.mu.Lock()
	master.Backend.RuntimeModelSlots = 1
	master.Backend.RuntimeModelSlotsByModel = map[string]int{"other": 1}
	master.ActiveReqsByModel = map[string]int{"other": 1}
	master.mu.Unlock()
	host.mu.Lock()
	host.Backend.RuntimeModelSlots = 1
	host.Backend.RuntimeModelSlotsByModel = map[string]int{"target": 1}
	host.ActiveReqsByModel = map[string]int{"target": 1}
	host.mu.Unlock()

	if ok, why := p.canLoadModelNowR493("master", "target"); !ok {
		t.Fatalf("busy backend with free VRAM rejected as load target: %s", why)
	}
	if got := p.pickLoadableFreeBackendR493("target", p.getAllowedTypesList(types.BackendTypeLlamaCpp)); got != "master" {
		t.Fatalf("load placement = %q, want master (busy with another model, target absent)", got)
	}
}

// R1100: the real R659 path must start a second copy on a backend busy with
// another model, not only pass a synthetic predicate.
func TestR1100_R659StartsSecondModelOnBusyBackend(t *testing.T) {
	other := r659LoadedModel(8*r659GiB, 8, 2, 64, 131072)
	other.Name = "other-model"
	p, worker := r659Proxy(t,
		r659Node{
			id: "master", port: -1, slots: 1, active: 1,
			totalMB: 23028, freeMB: 20490,
			loaded: []types.LlamaCppModel{other},
		},
		r659Node{
			id: "host", port: -1, slots: 1, active: 1,
			totalMB: 23028, freeMB: 2471,
			loaded: []types.LlamaCppModel{r659LoadedModel(8*r659GiB, 8, 2, 64, 131072)},
		},
	)
	for id, model := range map[string]string{"master": "other-model", "host": r659Model} {
		p.mu.RLock()
		state := p.backends[id]
		p.mu.RUnlock()
		state.mu.Lock()
		state.Backend.RuntimeModelSlots = 1
		state.Backend.RuntimeModelSlotsByModel = map[string]int{model: 1}
		state.ActiveReqs = 1
		state.ActiveReqsByModel = map[string]int{model: 1}
		state.mu.Unlock()
	}

	plan, ok := p.planColdLoadR659(r659Model, types.BackendTypeLlamaCpp, 131072)
	if !ok || plan.BackendID != "master" {
		t.Fatalf("R659 plan = %q/%v, want busy master with target absent", plan.BackendID, ok)
	}
	if !p.startColdLoadR659(plan, r659Model) {
		covers := p.loadedCopyCoversWindowR910(r659Model, 131072)
		busy := p.allCoveringCopiesBusyR1094(r659Model, 131072)
		allowed, reason := p.duplicateCopyAllowedR817("master", r659Model, nil)
		t.Fatalf("R659 did not start the second copy on the busy backend (covers=%v busy=%v dup=%v/%s)", covers, busy, allowed, reason)
	}
	if loads := worker.waitLoads(t, 1); len(loads) != 1 {
		t.Fatalf("POST /load count = %d, want 1", len(loads))
	}
}
