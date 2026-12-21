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
