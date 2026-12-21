package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// TestR1072_LastKnownNCtxIsPerModel — PM Stage 2 artifact: two loaded models
// on one backend must not share a window fact or a reload-cycle counter.
func TestR1072_LastKnownNCtxIsPerModel(t *testing.T) {
	c := NewNCtxReloadCoordinator(DefaultNCtxReloadConfig())
	p := &Proxy{
		config:     &types.LoadBalancerConfig{},
		backends:   map[string]*BackendState{},
		metricsMgr: NewMetricsManager(),
		nctxReload: c,
	}
	c.SetLastKnownNCtxForModel("bk", "A", 32768)
	c.SetLastKnownNCtxForModel("bk", "B", 8192)
	if got := p.loadedWindowNCtx("bk", "A"); got != 32768 {
		t.Fatalf("A window=%d, want 32768", got)
	}
	if got := p.loadedWindowNCtx("bk", "B"); got != 8192 {
		t.Fatalf("B window=%d, want 8192", got)
	}
	c.RecordCycleAttemptForModel("bk", "A")
	if !c.IsCycleDetectedForModel("bk", "A", 1) {
		t.Fatal("A cycle was not detected")
	}
	if c.IsCycleDetectedForModel("bk", "B", 1) {
		t.Fatal("B inherited A's reload-cycle counter")
	}
	c.ResetCycleCounterForModel("bk", "A")
	if c.IsCycleDetectedForModel("bk", "A", 1) {
		t.Fatal("A cycle counter was not reset")
	}
}

func TestR1072_ReloadPendingOnlyBlocksSameModel(t *testing.T) {
	if !reloadPendingForModelR1072("A", "A") {
		t.Fatal("pending A must block A")
	}
	if reloadPendingForModelR1072("B", "A") {
		t.Fatal("pending B must not block A")
	}
	if reloadPendingForModelR1072("", "A") {
		t.Fatal("empty pending must not block")
	}
}

// TestR1072_GrowthGuardUsesTargetModel — a live stream of B must not block
// growth of A; A's own stream still blocks it.
func TestR1072_GrowthGuardUsesTargetModel(t *testing.T) {
	p := newGrowthGuardProxyR299()
	releaseB := beginClientStreamR271(p, "bk-1", "B")
	active, pending := growthBlockersR288(p, "bk-1", "A")
	if active != 0 || pending {
		t.Fatalf("A growth blocked by B: active=%d pending=%v", active, pending)
	}
	releaseA := beginClientStreamR271(p, "bk-1", "A")
	active, _ = growthBlockersR288(p, "bk-1", "A")
	if active != 1 {
		t.Fatalf("A growth active streams=%d, want 1", active)
	}
	releaseA()
	releaseB()
}
