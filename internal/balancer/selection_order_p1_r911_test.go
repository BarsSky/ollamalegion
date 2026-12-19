// selection_order_p1_r911_test.go — R911: leastconn действует и на P1
// (загруженные): первым выбирается менее занятый кандидат с запасом слота.
package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR911_LeastConnLoadedSelection(t *testing.T) {
	t.Setenv("LB_SELECTION_ORDER", "leastconn")
	p := &Proxy{
		backends:   map[string]*BackendState{},
		metricsMgr: NewMetricsManager(),
		config: &types.LoadBalancerConfig{Balancing: types.BalancingSettings{
			Prewarm: types.PrewarmConfig{TriggerLoadThreshold: 0.80},
		}},
	}
	actives := map[string]int{"b-busy": 5, "b-free": 1, "b-mid": 4}
	for id, active := range actives {
		p.backends[id] = &BackendState{
			Backend: &types.Backend{ID: id, Type: types.BackendTypeLlamaCpp, MaxConcurrentReqs: 10, Status: types.StatusHealthy},
		}
		p.backends[id].ActiveReqs = active
	}
	p.metricsMgr.mu.Lock()
	for id := range actives {
		p.metricsMgr.metrics[id] = &types.BackendMetrics{
			ID:     id,
			Status: types.StatusHealthy,
			GPU:    types.GPUMetrics{UsagePercent: 10, MemoryTotal: 24576, MemoryFree: 22576},
			System: types.SystemMetrics{CPUUsagePercent: 10},
			Ollama: types.OllamaMetrics{
				MaxConcurrentRequests: 10,
				RunningModels:         []types.RunningModel{{Name: "llama3.1:8b"}},
			},
		}
	}
	p.metricsMgr.mu.Unlock()

	if got := p.selectBackend("llama3.1:8b", types.BackendTypeLlamaCpp); got != "b-free" {
		t.Fatalf("leastconn P1 выбрал %q, ожидался b-free (1 активный запрос)", got)
	}
}
