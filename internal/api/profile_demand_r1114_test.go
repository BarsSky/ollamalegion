//go:build llama_stub

package api

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR1114_ProfileDemandExposed(t *testing.T) {
	server, srv := createProxyTestServer(t, "http://127.0.0.1:1")
	defer server.Close()
	const model = "Demand-Model-R1114"
	mm := srv.proxy.GetMetricsManager()
	mm.UpdateLlamaCppMetrics("llama_mock", &types.LlamaCppMetrics{LoadedModels: []types.LlamaCppModel{{
		Name: model, State: "loaded",
		Demand: &types.SlotDemandSummary{
			Samples:      2,
			PromptTokens: types.SlotDemandQuantiles{P50: 1000, P95: 2000, P99: 2000, Max: 2000},
			OutputBudget: types.SlotDemandQuantiles{P50: 100, P95: 200, P99: 200, Max: 200},
			Need:         types.SlotDemandQuantiles{P50: 1101, P95: 2201, P99: 2201, Max: 2201},
		},
	}}})
	profileSamplingRequestR1092(t, server.URL, model, `{"contextLength":8192}`)

	resp, err := http.Get(server.URL + "/api/v1/cppworker/model-profiles/" + model)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var one struct {
		SlotPlanDemand *types.SlotDemandSummary `json:"slotPlanDemand"`
	}
	if err := json.Unmarshal(raw, &one); err != nil {
		t.Fatalf("decode profile GET: %v (%s)", err, raw)
	}
	if one.SlotPlanDemand == nil || one.SlotPlanDemand.Samples != 2 || one.SlotPlanDemand.Need.P95 != 2201 {
		t.Fatalf("profile GET slotPlanDemand = %+v; body=%s", one.SlotPlanDemand, raw)
	}

	resp2, err := http.Get(server.URL + "/api/v1/cppworker/model-profiles")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	raw2, _ := io.ReadAll(resp2.Body)
	var list struct {
		SlotPlanDemand map[string]*types.SlotDemandSummary `json:"slotPlanDemand"`
	}
	if err := json.Unmarshal(raw2, &list); err != nil {
		t.Fatalf("decode profile LIST: %v (%s)", err, raw2)
	}
	if list.SlotPlanDemand[model] == nil || list.SlotPlanDemand[model].Need.Max != 2201 {
		t.Fatalf("profile LIST slotPlanDemand = %+v; body=%s", list.SlotPlanDemand, raw2)
	}
}
