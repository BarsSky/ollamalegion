package balancer

import (
	"encoding/json"
	"testing"
)

// TestR910_BlockingParamsFromRejections — отказ ёмкости называет не только
// числа, но и параметр с предпочтительным значением: окно готовой копии и
// требуемую свободную VRAM.
func TestR910_BlockingParamsFromRejections(t *testing.T) {
	list := []backendRejectionR460{
		{
			BackendID: "b1", Reason: rejectWindowTooSmallR460,
			Numbers: &gateNumbersR700{WindowNeed: 65536, WindowHave: 32768},
		},
		{
			BackendID: "b2", Reason: rejectVRAMInsufficientR460,
			Numbers: &gateNumbersR700{NeedMB: 20000, FreeMB: 4096},
		},
		{BackendID: "b3", Reason: rejectSlotsBusyR460},
	}
	got := blockingParamsFromRejectionsR910(list)
	if len(got) != 3 {
		t.Fatalf("blocking list = %+v, want 3 entries", got)
	}
	if got[0].Param != "num_ctx" || got[0].Requested != 65536 || got[0].Available != 32768 || got[0].Preferred != 32768 {
		t.Fatalf("window blocking = %+v", got[0])
	}
	if got[1].Param != "vram_free_mb" || got[1].Preferred != uint64(20000) || got[1].Available != uint64(4096) {
		t.Fatalf("vram blocking = %+v", got[1])
	}
	// У b3 нет numbers: должна быть хотя бы одна строка с preferred-действием.
	foundGeneric := false
	for _, b := range got {
		if b.BackendID == "b3" && b.Param == "backend_capacity" && b.Preferred != nil {
			foundGeneric = true
		}
	}
	if !foundGeneric {
		t.Fatalf("generic blocking for b3 missing: %+v", got)
	}
}

// TestR910_PreflightRejectNamesBlockingParam — тело 413 несёт blocking[] с
// num_ctx/requested/available/preferred, а не только текст.
func TestR910_PreflightRejectNamesBlockingParam(t *testing.T) {
	state := &NCtxBackendState{
		BackendID: "b1", CurrentNCtx: 32768, ModelMaxContext: 65536,
	}
	res := makePreflightRejectWithSuggestion(state, 98304, "window_too_small", "")
	if res == nil || res.RejectBody == "" {
		t.Fatal("reject result has no body")
	}
	var body struct {
		Blocking []blockingParamR910 `json:"blocking"`
	}
	if err := json.Unmarshal([]byte(res.RejectBody), &body); err != nil {
		t.Fatalf("reject body is not JSON: %v", err)
	}
	if len(body.Blocking) != 1 {
		t.Fatalf("blocking = %+v, want one entry", body.Blocking)
	}
	b := body.Blocking[0]
	if b.Param != "num_ctx" || b.Requested != float64(98304) || b.Available != float64(32768) || b.BackendID != "b1" {
		t.Fatalf("blocking entry = %+v", b)
	}
	if b.Preferred == nil {
		t.Fatalf("preferred value missing: %+v", b)
	}
}
