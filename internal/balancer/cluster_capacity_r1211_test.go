package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR1211_ClusterCapacityPhysicalVsEligible(t *testing.T) {
	p := newReplicationFreeProxyR379(t, "b-enabled", "b-disabled")
	for _, id := range []string{"b-enabled", "b-disabled"} {
		p.UpdateMetrics(id, &types.BackendMetrics{
			GPU:    types.GPUMetrics{MemoryTotal: 8192, MemoryFree: 4096},
			System: types.SystemMetrics{MemoryTotal: 16384, MemoryFree: 8192},
		})
	}
	p.SetBackendDisabled("b-disabled", true, "operator test")
	state := p.GetClusterState()
	if state.PhysicalVRAMTotalGB != 16 || state.EligibleVRAMTotalGB != 8 {
		t.Fatalf("VRAM physical/eligible = %.0f/%.0f, want 16/8",
			state.PhysicalVRAMTotalGB, state.EligibleVRAMTotalGB)
	}
	if state.PhysicalRAMTotalGB != 32 || state.EligibleRAMTotalGB != 16 {
		t.Fatalf("RAM physical/eligible = %.0f/%.0f, want 32/16",
			state.PhysicalRAMTotalGB, state.EligibleRAMTotalGB)
	}
}

func TestR1212_SharedGPUNotDoubleCounted(t *testing.T) {
	p := newReplicationFreeProxyR379(t, "b-enabled", "b-disabled")
	for _, id := range []string{"b-enabled", "b-disabled"} {
		p.UpdateMetrics(id, &types.BackendMetrics{
			GPU: types.GPUMetrics{
				MemoryTotal: 8192, MemoryFree: 4096,
				UUIDs: []string{"GPU-shared-test"},
			},
		})
	}
	p.SetBackendDisabled("b-disabled", true, "operator test")
	state := p.GetClusterState()
	if state.PhysicalVRAMTotalGB != 8 {
		t.Fatalf("shared GPU physical total = %.0f GB, want 8", state.PhysicalVRAMTotalGB)
	}
	if state.EligibleVRAMTotalGB != 8 {
		t.Fatalf("shared GPU eligible total = %.0f GB, want 8 (enabled container still reports it)",
			state.EligibleVRAMTotalGB)
	}
}
