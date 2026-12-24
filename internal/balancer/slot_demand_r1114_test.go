package balancer

import (
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

func TestR1114_SlotDemandSnapshots(t *testing.T) {
	p := &Proxy{metricsMgr: NewMetricsManager()}
	p.metricsMgr.mu.Lock()
	p.metricsMgr.llamaMetrics["b1"] = &types.LlamaCppMetrics{LoadedModels: []types.LlamaCppModel{{
		Name: "Qwen4-35B-A3B-UD-Q4_K_M",
		Demand: &types.SlotDemandSummary{
			Samples: 12, LastAt: time.Now(),
			PromptTokens: types.SlotDemandQuantiles{P50: 38000, P95: 50000, P99: 52000, Max: 52496},
			OutputBudget: types.SlotDemandQuantiles{P50: 16384, P95: 16384, P99: 16384, Max: 16384},
			Need:         types.SlotDemandQuantiles{P50: 54385, P95: 66385, P99: 68385, Max: 68881},
		},
	}}}
	p.metricsMgr.llamaMetrics["b2"] = &types.LlamaCppMetrics{LoadedModels: []types.LlamaCppModel{{
		Name:   "Qwen4-35B-A3B-UD-Q4_K_M.gguf",
		Demand: &types.SlotDemandSummary{Samples: 3, LastAt: time.Now()},
	}}}
	p.metricsMgr.mu.Unlock()

	d := p.SlotDemandForModelR1114("Qwen4-35B-A3B-UD-Q4_K_M.gguf")
	if d == nil || d.Samples != 12 || d.Need.P95 != 66385 {
		t.Fatalf("demand = %+v", d)
	}
	snaps := p.SlotDemandSnapshotsR1114()
	if len(snaps) != 1 || snaps["Qwen4-35B-A3B-UD-Q4_K_M"] == nil {
		t.Fatalf("snapshots = %+v", snaps)
	}
	if p.SlotDemandForModelR1114("unknown") != nil {
		t.Fatal("unknown model must have nil demand")
	}
}
