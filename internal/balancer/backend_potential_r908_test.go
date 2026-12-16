package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// R908: состояние кластера обязано нести производную оценку потенциала.
// Проверяем именно путь GetClusterState: WebUI дашборд и /api/v1/backends
// читают её, а не сырой push агента.
func TestR908_ClusterStateCarriesPotential(t *testing.T) {
	p := newProxyWithCleanup(t, createTestConfig())

	p.UpdateMetrics("backend-1", &types.BackendMetrics{
		ID:       "backend-1",
		HasAgent: true,
		GPU: types.GPUMetrics{
			MemoryTotal:        24 * 1024,
			GPUClock:           1695,
			MemClock:           6250,
			MemoryBusWidthBits: 384,
			Model:              "NVIDIA A10",
			Count:              1,
		},
		System: types.SystemMetrics{
			MemoryTotal: 64 * 1024,
			CPU:         types.CPUMetrics{ThreadCount: 32, CoreCount: 16},
		},
	})

	b := clusterBackend(t, p, "backend-1")
	if b.Potential == nil {
		t.Fatal("cluster state не содержит potential: WebUI не сможет показать уровень")
	}
	pot := b.Potential
	if !pot.Known || pot.Level != "A" {
		t.Fatalf("potential known=%v level=%q score=%.1f, want known A", pot.Known, pot.Level, pot.Score)
	}
	if pot.Version != "v1-provisional" || !pot.Provisional {
		t.Fatalf("version/provisional = %q/%v, want v1-provisional/true", pot.Version, pot.Provisional)
	}
	if pot.Inputs.MemoryBandwidthGBs < 599 || pot.Inputs.MemoryBandwidthGBs > 601 {
		t.Fatalf("memory bandwidth = %.2f GB/s, want 600", pot.Inputs.MemoryBandwidthGBs)
	}
}
