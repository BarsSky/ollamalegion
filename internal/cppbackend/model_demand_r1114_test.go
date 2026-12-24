//go:build llama_stub

package cppbackend

import "testing"

func TestR1114_DemandQuantilesNearestRank(t *testing.T) {
	r := &demandRingR1114{}
	for _, p := range []int{100, 200, 300, 400} {
		r.add(p, 50, p+51)
	}
	s := r.summary()
	if s == nil || s.Samples != 4 {
		t.Fatalf("summary = %+v", s)
	}
	if s.PromptTokens.P50 != 200 || s.PromptTokens.P95 != 400 || s.PromptTokens.P99 != 400 || s.PromptTokens.Max != 400 {
		t.Fatalf("prompt quantiles = %+v", s.PromptTokens)
	}
	if s.Need.P50 != 251 || s.Need.Max != 451 {
		t.Fatalf("need quantiles = %+v", s.Need)
	}
}

func TestR1114_DemandRingKeepsLastSamples(t *testing.T) {
	r := &demandRingR1114{}
	for i := 1; i <= 130; i++ {
		r.add(i, 1, i+2)
	}
	s := r.summary()
	if s == nil || s.Samples != demandRingCapR1114 {
		t.Fatalf("samples = %+v, want %d", s, demandRingCapR1114)
	}
	if s.PromptTokens.Max != 130 || s.PromptTokens.P50 != 66 {
		t.Fatalf("prompt quantiles = %+v, want max=130 p50=66", s.PromptTokens)
	}
	if s.OutputBudget.Max != 1 {
		t.Fatalf("output quantiles = %+v", s.OutputBudget)
	}
}

func TestR1114_FillModelInfoDemand(t *testing.T) {
	inst := &modelInstance{}
	inst.recordDemandR1114(12000, 8192, 20193)
	var info ModelInfo
	fillModelInfoDemandR1114(inst, &info)
	if info.Demand == nil || info.Demand.Samples != 1 || info.Demand.Need.Max != 20193 {
		t.Fatalf("ModelInfo.Demand = %+v", info.Demand)
	}
	empty := &modelInstance{}
	info = ModelInfo{}
	fillModelInfoDemandR1114(empty, &info)
	if info.Demand != nil {
		t.Fatalf("empty demand must be nil, got %+v", info.Demand)
	}
}
