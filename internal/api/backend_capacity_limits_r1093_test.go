package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ollama-loadbalancer/internal/runtimeoverrides"
)

func capacityLimitsPOSTR1093(t *testing.T, s *Server, id, body string) map[string]interface{} {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/backends/"+id+"/limits", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.updateBackendLimits(rec, req, id)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT limits status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("PUT limits response JSON: %v", err)
	}
	return out
}

// TestR1093CapacityLimitSurvivesRestartAndReapply — an operator limit must not
// reset to the node's n_parallel=1 after an image update / backend
// re-registration. The sidecar is restored at startup and reapplied when the
// backend record is rebuilt.
func TestR1093CapacityLimitSurvivesRestartAndReapply(t *testing.T) {
	_, s, p := createTestServer(t)
	s.overridesStore = runtimeoverrides.New(t.TempDir())
	id := "backend1"
	p.SetBackendModelSlotsByModel(id, map[string]int{"A": 1, "B": 1})

	out := capacityLimitsPOSTR1093(t, s, id, `{"maxModels":0,"maxConcurrentRequests":2}`)
	if persisted, _ := out["persisted"].(bool); !persisted {
		t.Fatalf("limit was not persisted: %v", out)
	}
	snap, ok := p.GetBackendSnapshot(id)
	if !ok || snap.RuntimeMaxConcurrentRequests != 2 || !snap.RuntimeCapacityOperatorSet {
		t.Fatalf("after PUT: runtime=%d operatorSet=%v", snap.RuntimeMaxConcurrentRequests, snap.RuntimeCapacityOperatorSet)
	}

	// Simulate heartbeat/registration replacing the runtime decision with auto
	// (and, in the old code, node n_parallel=1). The persisted record must win
	// on the next reapply tick, without any model reload.
	if err := p.UpdateBackendLimits(id, 0, 0); err != nil {
		t.Fatalf("reset runtime: %v", err)
	}
	if got := s.reapplyBackendCapacityLimitsOnce(); got != 1 {
		t.Fatalf("reapply restored=%d, want 1", got)
	}
	snap, _ = p.GetBackendSnapshot(id)
	if snap.RuntimeMaxConcurrentRequests != 2 || !snap.RuntimeCapacityOperatorSet || snap.RuntimeCapacityFromNode {
		t.Fatalf("after reapply: runtime=%d operatorSet=%v fromNode=%v",
			snap.RuntimeMaxConcurrentRequests, snap.RuntimeCapacityOperatorSet, snap.RuntimeCapacityFromNode)
	}
	if eff, src := snap.ResolveCapacity(); eff != 2 || src != "model_slots" {
		t.Fatalf("after reapply capacity=(%d,%q), want (2, model_slots): R1100 model slots are the fact", eff, src)
	}

	// A fresh server (image update) reads the sidecar back from disk.
	_, s2, p2 := createTestServer(t)
	s2.overridesStore = runtimeoverrides.New(t.TempDir())
	// Copy the sidecar content into the fresh store to model a persistent
	// balancer_data volume across image replacement.
	records, ok, err := s.overridesStore.(BackendCapacityLimitStore).LoadBackendCapacityLimits()
	if err != nil || !ok {
		t.Fatalf("load sidecar: ok=%v err=%v", ok, err)
	}
	if err := s2.overridesStore.(BackendCapacityLimitStore).SaveBackendCapacityLimits(records); err != nil {
		t.Fatalf("copy sidecar: %v", err)
	}
	p2.SetBackendModelSlotsByModel(id, map[string]int{"A": 1, "B": 1})
	s2.restoreBackendCapacityLimits()
	snap2, _ := p2.GetBackendSnapshot(id)
	if snap2.RuntimeMaxConcurrentRequests != 2 || !snap2.RuntimeCapacityOperatorSet {
		t.Fatalf("after restart: runtime=%d operatorSet=%v", snap2.RuntimeMaxConcurrentRequests, snap2.RuntimeCapacityOperatorSet)
	}
}

// TestR1093NodeOwnedRuntimeIsNotShownAsOperatorLimit — a heartbeat claim must
// not appear in the editable "Balancer limit" field; otherwise the operator
// would save n_parallel=1 and throttle two loaded models back to one.
func TestR1093NodeOwnedRuntimeIsNotShownAsOperatorLimit(t *testing.T) {
	_, s, p := createTestServer(t)
	id := "backend1"
	p.AdoptCapacityFromNode(id, 1)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/backends", nil)
	rec := httptest.NewRecorder()
	s.listBackends(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET backends status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Backends []map[string]interface{} `json:"backends"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode backends: %v", err)
	}
	for _, b := range out.Backends {
		if b["id"] != id {
			continue
		}
		if got, _ := b["runtimeMaxConcurrentRequests"].(float64); got != 0 {
			t.Fatalf("node-owned runtime shown as editable operator limit: %v", got)
		}
		if got, _ := b["nodeClaimedCapacity"].(float64); got != 1 {
			t.Fatalf("nodeClaimedCapacity=%v, want 1 for diagnostics", b["nodeClaimedCapacity"])
		}
		return
	}
	t.Fatalf("backend %s not found in response", id)
}

// TestR1093AutoLimitSurvivesNodeHeartbeat — 0 is an explicit "auto by model
// slots" decision. A heartbeat with n_parallel=1 must not turn it into 1.
func TestR1093AutoLimitSurvivesNodeHeartbeat(t *testing.T) {
	_, s, p := createTestServer(t)
	s.overridesStore = runtimeoverrides.New(t.TempDir())
	id := "backend1"
	p.SetBackendModelSlotsByModel(id, map[string]int{"A": 1, "B": 1})

	capacityLimitsPOSTR1093(t, s, id, `{"maxModels":0,"maxConcurrentRequests":0}`)
	snap, ok := p.GetBackendSnapshot(id)
	if !ok || snap.RuntimeMaxConcurrentRequests != 0 || !snap.RuntimeCapacityOperatorSet {
		t.Fatalf("after PUT auto: runtime=%d operatorSet=%v", snap.RuntimeMaxConcurrentRequests, snap.RuntimeCapacityOperatorSet)
	}
	p.AdoptCapacityFromNode(id, 1)
	snap, _ = p.GetBackendSnapshot(id)
	if snap.RuntimeMaxConcurrentRequests != 0 || !snap.RuntimeCapacityOperatorSet {
		t.Fatalf("heartbeat overwrote auto: runtime=%d operatorSet=%v", snap.RuntimeMaxConcurrentRequests, snap.RuntimeCapacityOperatorSet)
	}
	if eff, src := snap.ResolveCapacity(); eff != 2 || src != "model_slots" {
		t.Fatalf("auto capacity=(%d,%q), want (2, model_slots)", eff, src)
	}
}
