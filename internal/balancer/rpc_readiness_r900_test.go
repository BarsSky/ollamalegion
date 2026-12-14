//go:build llama_stub

package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR900_FilterReadyDonorsRejectsNotListening(t *testing.T) {
	p := &Proxy{
		backends: map[string]*BackendState{
			"a10": {Backend: &types.Backend{ID: "a10", Host: "192.0.2.10", CppWorkerPort: 18092}},
		},
		metricsMgr: NewMetricsManager(),
	}
	p.metricsMgr.llamaMetrics["a10"] = &types.LlamaCppMetrics{
		RPCNode: &types.RPCNodeStatus{Enabled: true, Running: true, Listening: false, Port: 50052},
	}
	ready, notReady := p.filterReadyDonorsR900([]string{"192.0.2.10:50052"}, nil)
	if len(ready) != 0 || len(notReady) != 1 {
		t.Fatalf("ready=%v notReady=%v, хотим исключить не-listening донора", ready, notReady)
	}
}

func TestR900_FilterReadyDonorsKeepsUnknownAndBusy(t *testing.T) {
	p := &Proxy{
		backends: map[string]*BackendState{
			"a10": {Backend: &types.Backend{ID: "a10", Host: "192.0.2.10", CppWorkerPort: 18092}},
		},
		metricsMgr: NewMetricsManager(),
	}
	// unknown: старый воркер/ещё не опрошен — не блокируем
	ready, notReady := p.filterReadyDonorsR900([]string{"192.0.2.10:50052"}, nil)
	if len(ready) != 1 || len(notReady) != 0 {
		t.Fatalf("unknown: ready=%v notReady=%v", ready, notReady)
	}
	p.metricsMgr.llamaMetrics["a10"] = &types.LlamaCppMetrics{
		RPCNode: &types.RPCNodeStatus{Enabled: true, Running: true, Listening: false, Port: 50052},
	}
	ready, notReady = p.filterReadyDonorsR900([]string{"192.0.2.10:50052"},
		map[string]bool{"192.0.2.10:50052": true})
	if len(ready) != 1 || len(notReady) != 0 {
		t.Fatalf("busy: ready=%v notReady=%v (R885 фактический busy важнее пробы)", ready, notReady)
	}
}
