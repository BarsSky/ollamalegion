// model_operations_history_r1221_test.go — R1221.
//
// Terminal history complements activeOps: after a load/unload request finishes,
// operators and diagnostics must still see success/error, requested parameters
// and duration. This is observational state; it must not affect routing.

package balancer

import (
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

func intPtrR1221(v int) *int { return &v }

func TestR1221_ModelOperationHistoryRecordsTerminalState(t *testing.T) {
	mm := NewModelManager(nil)
	started := time.Now().UTC().Add(-1500 * time.Millisecond)
	req := ModelOpRequest{
		Operation:   "load",
		ModelName:   "qwen4",
		ContextSize: intPtrR1221(80000),
		Parallel:    intPtrR1221(2),
		LoadOrigin:  "manual",
	}
	mm.recordModelOperationResultR1221(req, "b1", started, &ModelOpResult{
		Success:   true,
		Operation: "load",
		ModelName: "qwen4",
		BackendID: "b1",
		Message:   "loaded",
	})

	got := mm.GetRecentModelOperationsR1221(10)
	if len(got) != 1 {
		t.Fatalf("history = %d, want 1", len(got))
	}
	op := got[0]
	if op.ID == "" || op.Status != "completed" || !op.Success || op.Error != "" {
		t.Fatalf("terminal record = %+v", op)
	}
	if op.Operation != "load" || op.ModelName != "qwen4" || op.BackendID != "b1" {
		t.Fatalf("operation identity lost: %+v", op)
	}
	if op.DurationMs < 1000 {
		t.Fatalf("duration = %d ms, want ~1500", op.DurationMs)
	}
	if op.Requested["contextSize"] != 80000 || op.Requested["parallel"] != 2 {
		t.Fatalf("requested parameters lost: %+v", op.Requested)
	}
	if op.LoadOrigin != "manual" {
		t.Fatalf("load origin = %q", op.LoadOrigin)
	}
}

func TestR1221_ModelOperationHistoryRecordsErrorAndStillLoading(t *testing.T) {
	mm := NewModelManager(nil)
	req := ModelOpRequest{Operation: "load", ModelName: "qwen4"}
	mm.recordModelOperationResultR1221(req, "b1", time.Now(), &ModelOpResult{
		Success: false,
		Error:   "operator load: nCpuMoe feature is disabled",
	})
	mm.recordModelOperationResultR1221(req, "b1", time.Now(), &ModelOpResult{
		Success:      false,
		StillLoading: true,
		PollAfterSec: 30,
	})

	got := mm.GetRecentModelOperationsR1221(10)
	if len(got) != 2 {
		t.Fatalf("history = %d, want 2", len(got))
	}
	// Newest first: still_loading is second.
	if got[0].Status != "still_loading" || !got[0].StillLoading || got[0].PollAfterSec != 30 {
		t.Fatalf("still-loading record = %+v", got[0])
	}
	if got[1].Status != "error" || got[1].Error == "" {
		t.Fatalf("error record = %+v", got[1])
	}
}

func TestR1229_ActiveOperationCarriesWorkerLoadingProgress(t *testing.T) {
	p := &Proxy{metricsMgr: &MetricsManager{llamaMetrics: map[string]*types.LlamaCppMetrics{}}}
	started := time.Now().Add(-2 * time.Second).UTC().Format(time.RFC3339Nano)
	p.metricsMgr.llamaMetrics["b1"] = &types.LlamaCppMetrics{
		LoadingModels: []types.LlamaCppModel{{
			Name:             "qwen4",
			State:            "loading",
			LoadingStartedAt: &started,
		}},
	}
	mm := NewModelManager(p)
	ok, _ := mm.tryAcquireOp("load", "qwen4", "b1", map[string]interface{}{"contextSize": 80000})
	if !ok {
		t.Fatal("tryAcquireOp failed")
	}
	active := mm.GetActiveOps()
	if len(active) != 1 {
		t.Fatalf("active ops = %+v", active)
	}
	progress, _ := active[0]["progress"].(map[string]interface{})
	if progress == nil || progress["state"] != "loading" {
		t.Fatalf("progress = %+v, want state=loading", progress)
	}
	if _, ok := progress["elapsedMs"]; !ok {
		t.Fatalf("progress missing elapsedMs: %+v", progress)
	}
}

func TestR1230_TerminalHistoryKeepsLastWorkerProgress(t *testing.T) {
	p := &Proxy{metricsMgr: &MetricsManager{llamaMetrics: map[string]*types.LlamaCppMetrics{}}}
	started := time.Now().Add(-3 * time.Second).UTC().Format(time.RFC3339Nano)
	p.metricsMgr.llamaMetrics["b1"] = &types.LlamaCppMetrics{
		LoadingModels: []types.LlamaCppModel{{
			Name:             "qwen4",
			State:            "error",
			LoadingStartedAt: &started,
			LoadingError:     "operator load: nCpuMoe feature is disabled",
		}},
	}
	mm := NewModelManager(p)
	req := ModelOpRequest{Operation: "load", ModelName: "qwen4"}
	mm.recordModelOperationResultR1221(req, "b1", time.Now().Add(-4*time.Second), &ModelOpResult{
		Success: false,
		Error:   "operator load: nCpuMoe feature is disabled",
	})
	got := mm.GetRecentModelOperationsR1221(1)
	if len(got) != 1 {
		t.Fatalf("history = %+v", got)
	}
	if got[0].Progress == nil || got[0].Progress["state"] != "error" {
		t.Fatalf("terminal progress = %+v", got[0].Progress)
	}
	if got[0].Progress["error"] != "operator load: nCpuMoe feature is disabled" {
		t.Fatalf("terminal progress error = %+v", got[0].Progress)
	}
}

func TestR1227_ApplyHistoryCarriesApplyID(t *testing.T) {
	mm := NewModelManager(nil)
	mm.RecordOperationOutcomeR1224(
		"apply-profile", "qwen4", "b1", time.Now(), true, "", "", "",
		map[string]interface{}{"contextSize": 80000},
		map[string]interface{}{"contextSize": 80000},
		"apply-12345",
	)
	got := mm.GetRecentModelOperationsR1221(1)
	if len(got) != 1 || got[0].ApplyID != "apply-12345" {
		t.Fatalf("apply history = %+v, want applyId apply-12345", got)
	}
}

func TestR1225_ActiveAndTerminalOperationShareIDAndRequested(t *testing.T) {
	mm := NewModelManager(nil)
	requested := map[string]interface{}{"contextSize": 80000, "parallel": 2}
	ok, id := mm.tryAcquireOp("load", "qwen4", "b1", requested)
	if !ok || id == "" {
		t.Fatalf("tryAcquireOp: ok=%v id=%q", ok, id)
	}
	active := mm.GetActiveOps()
	if len(active) != 1 {
		t.Fatalf("active ops = %+v, want one", active)
	}
	if active[0]["id"] != id || active[0]["status"] != "running" {
		t.Fatalf("active metadata = %+v, want id=%q running", active[0], id)
	}
	gotReq, _ := active[0]["requested"].(map[string]interface{})
	if gotReq["contextSize"] != 80000 || gotReq["parallel"] != 2 {
		t.Fatalf("active requested = %+v", gotReq)
	}

	req := ModelOpRequest{Operation: "load", ModelName: "qwen4", ContextSize: intPtrR1221(80000), Parallel: intPtrR1221(2)}
	mm.recordModelOperationResultWithIDR1221(req, "b1", time.Now(), &ModelOpResult{Success: true}, id)
	mm.releaseOp("load", "qwen4", "b1")
	history := mm.GetRecentModelOperationsR1221(1)
	if len(history) != 1 || history[0].ID != id {
		t.Fatalf("terminal history = %+v, want same id %q", history, id)
	}
}

func TestR1224_RecordOperationOutcomeKeepsErrorCodeAndApplied(t *testing.T) {
	mm := NewModelManager(nil)
	started := time.Now().UTC().Add(-50 * time.Millisecond)
	mm.RecordOperationOutcomeR1224(
		"apply-profile",
		"qwen4",
		"b1",
		started,
		false,
		"operator load: nCpuMoe feature is disabled",
		"operator load: nCpuMoe feature is disabled",
		"operator_gate_disabled",
		map[string]interface{}{"contextSize": 80000},
		map[string]interface{}{"contextSize": 80000, "parallel": 2},
	)

	got := mm.GetRecentModelOperationsR1221(5)
	if len(got) != 1 {
		t.Fatalf("history = %d, want 1", len(got))
	}
	rec := got[0]
	if rec.Operation != "apply-profile" || rec.Status != "error" || rec.ErrorCode != "operator_gate_disabled" {
		t.Fatalf("apply record = %+v", rec)
	}
	if rec.Requested["contextSize"] != 80000 || rec.Applied["parallel"] != 2 {
		t.Fatalf("requested/applied lost: requested=%+v applied=%+v", rec.Requested, rec.Applied)
	}
	if rec.Success {
		t.Fatal("failed apply marked success")
	}
}

func TestR1221_ModelOperationHistoryIsBoundedAndNewestFirst(t *testing.T) {
	mm := NewModelManager(nil)
	req := ModelOpRequest{Operation: "load", ModelName: "qwen4"}
	for i := 0; i < modelOperationHistoryCapR1221+5; i++ {
		mm.recordModelOperationResultR1221(req, "b1", time.Now(), &ModelOpResult{Success: true})
	}
	all := mm.GetRecentModelOperationsR1221(0)
	if len(all) != modelOperationHistoryCapR1221 {
		t.Fatalf("history length = %d, want cap %d", len(all), modelOperationHistoryCapR1221)
	}
	if all[0].ID == "" || all[0].ID == all[len(all)-1].ID {
		t.Fatalf("history IDs not distinct: %+v", all)
	}
	last := mm.GetRecentModelOperationsR1221(2)
	if len(last) != 2 {
		t.Fatalf("limited history = %d, want 2", len(last))
	}
	if last[0].ID != all[0].ID {
		t.Fatalf("limited newest should match full newest: %+v vs %+v", last[0], all[0])
	}
}
