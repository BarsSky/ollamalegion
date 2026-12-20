package balancer

// placement_fit_ram_r993_test.go — R993 (2026-12-20): placementFit учитывает
// RAM-fallback, чтобы auto не считал размещение деградированным при живой RAM.

import (
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR993_PlacementFitUsesRamFallback(t *testing.T) {
	proxy := placementAutoProxyR75(t, "m-ram", 20<<30, 4*1024, types.PlacementModelRule{
		Model:    "m-ram",
		Strategy: string(types.PlacementAuto),
		Auto:     &types.PlacementAutoRule{Prefer: []string{"single"}},
	})
	for _, b := range proxy.GetAllBackends() {
		proxy.UpdateMetrics(b.ID, &types.BackendMetrics{
			GPU:    types.GPUMetrics{MemoryTotal: 8192, MemoryFree: 4096},
			System: types.SystemMetrics{MemoryFree: 60000},
		})
	}
	fit := proxy.placementFitForModel("m-ram")
	if len(fit.FitBackends) != 2 {
		t.Fatalf("FitBackends=%v, want 2 through RAM fallback", fit.FitBackends)
	}
	if len(fit.RAMFallbackBackends) != 2 {
		t.Fatalf("RAMFallbackBackends=%v, want 2", fit.RAMFallbackBackends)
	}
	d := proxy.ResolvePlacement("m-ram", 20, "")
	if d.Degraded || d.Strategy != types.PlacementSingle {
		t.Fatalf("decision=%+v, want single without degradation", d)
	}
	if !strings.Contains(d.Reason, "RAM-fallback: 2") {
		t.Fatalf("reason не объясняет RAM-fallback: %s", d.Reason)
	}
}
