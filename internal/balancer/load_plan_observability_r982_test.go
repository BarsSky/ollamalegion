package balancer

// load_plan_observability_r982_test.go — R982 (2026-12-20): последний план
// загрузки для диагностики WebUI.

import "testing"

func TestR982_LastLoadPlanDiagnostics(t *testing.T) {
	resetLastLoadPlanR982()
	if got := LastLoadPlanDiagnosticsR982(); got != nil {
		t.Fatalf("до записи уже есть план: %+v", got)
	}
	recordLoadPlanR982(LoadPlanDiagnosticsR982{
		Backend: "b1", Model: "m1", Mode: loadPlanPartialCPU,
		PlanID: "p1", GPULayers: 18, NLayers: 40,
		WeightsMB: 30000, SizeBytes: 350000, SplitParts: 2, SplitPartsPresent: 2,
		SplitComplete: true, Context: 8192, Parallel: 2,
		KVExactMB: 1024, KVMarginMB: 512, GPUWeightsMB: 17000, CPUWeightsMB: 13000,
		FreeVRAMMB: 20441, FreeRAMMB: 77190, RPCReady: true, Donors: 1,
		CapacitySource: "plan", CapacityFresh: true, Reason: "partial",
	})
	got := LastLoadPlanDiagnosticsR982()
	if got == nil {
		t.Fatal("план не сохранён")
	}
	if got.At == "" || got.Backend != "b1" || got.Model != "m1" || got.Mode != loadPlanPartialCPU {
		t.Fatalf("снимок потерял поля: %+v", got)
	}
	if got.SplitParts != 2 || !got.SplitComplete || got.Donors != 1 || !got.RPCReady {
		t.Fatalf("снимок потерял split/RPC: %+v", got)
	}
	got.Backend = "mutated"
	if again := LastLoadPlanDiagnosticsR982(); again.Backend != "b1" {
		t.Fatalf("вызывающий изменил сохранённый снимок: %+v", again)
	}
}
