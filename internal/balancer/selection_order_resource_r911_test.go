// selection_order_resource_r911_test.go — R911: resource-scoring (P4 fallback)
// в режиме leastconn выбирает менее занятый узел, даже если score выше у
// более загруженного; unified сохраняет прежний выбор по score.
package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR911_LeastConnResourceScoring(t *testing.T) {
	p := &Proxy{
		backends: map[string]*BackendState{
			"b-busy": {Backend: &types.Backend{ID: "b-busy", Type: types.BackendTypeLlamaCpp, MaxConcurrentReqs: 10, Status: types.StatusHealthy}},
			"b-idle": {Backend: &types.Backend{ID: "b-idle", Type: types.BackendTypeLlamaCpp, MaxConcurrentReqs: 10, Status: types.StatusHealthy}},
		},
		metricsMgr: NewMetricsManager(),
		config:     &types.LoadBalancerConfig{Balancing: types.BalancingSettings{UseEnhancedScoring: false}},
		queueMgr:   NewQueueManager(nil, 10),
	}
	p.backends["b-busy"].ActiveReqs = 8
	p.backends["b-idle"].ActiveReqs = 1
	p.metricsMgr.mu.Lock()
	p.metricsMgr.metrics["b-busy"] = &types.BackendMetrics{
		ID:     "b-busy",
		GPU:    types.GPUMetrics{UsagePercent: 10, MemoryTotal: 24576, MemoryUsed: 2000, MemoryFree: 22576},
		System: types.SystemMetrics{CPUUsagePercent: 10},
		Ollama: types.OllamaMetrics{MaxConcurrentRequests: 10, ActiveRequests: 8},
	}
	p.metricsMgr.metrics["b-idle"] = &types.BackendMetrics{
		ID:     "b-idle",
		GPU:    types.GPUMetrics{UsagePercent: 90, MemoryTotal: 24576, MemoryUsed: 20000, MemoryFree: 4576},
		System: types.SystemMetrics{CPUUsagePercent: 90},
		Ollama: types.OllamaMetrics{MaxConcurrentRequests: 10, ActiveRequests: 1},
	}
	p.metricsMgr.mu.Unlock()

	t.Setenv("LB_SELECTION_ORDER", "leastconn")
	if got := p.selectByResources(nil); got != "b-idle" {
		t.Fatalf("leastconn resource-scoring выбрал %q, ожидался b-idle (меньшая доля занятых слотов)", got)
	}
	t.Setenv("LB_SELECTION_ORDER", "")
	if got := p.selectByResources(nil); got != "b-busy" {
		t.Fatalf("unified resource-scoring выбрал %q, ожидался b-busy (прежний score)", got)
	}
}
