package api

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// R908: GET /api/v1/backends обязан отдавать potential рядом с gpu/system.
// Страница «Бэкенды» и внешние клиенты читают этот список, а не только
// /api/v1/cluster.
func TestR908_BackendsListCarriesPotential(t *testing.T) {
	s, cleanup := setupTestServerWithBackends(t, []types.Backend{{
		ID: "p1", Name: "A10 node", Host: "127.0.0.1", CppWorkerPort: 18092,
		Type: types.BackendTypeLlamaCpp, Status: types.StatusHealthy,
	}})
	defer cleanup()

	s.proxy.UpdateMetrics("p1", &types.BackendMetrics{
		ID:       "p1",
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

	entry := backendEntryR101(t, s, "p1")
	pot, ok := entry["potential"].(map[string]interface{})
	if !ok {
		t.Fatalf("potential отсутствует или не объект: %#v", entry["potential"])
	}
	if pot["level"] != "A" {
		t.Fatalf("potential.level = %v, want A (score %v)", pot["level"], pot["score"])
	}
	if pot["known"] != true {
		t.Fatalf("potential.known = %v, want true", pot["known"])
	}
	if pot["version"] != "v1-provisional" {
		t.Fatalf("potential.version = %v, want v1-provisional", pot["version"])
	}
}
