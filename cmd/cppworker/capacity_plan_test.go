package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestR902_CapacityPlanHttp(t *testing.T) {
	oldBackend := backend
	defer func() { backend = oldBackend }()
	backend = newTestBackend()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/cppworker/capacity/plan",
		strings.NewReader(`{"model":"model-a","lease":true}`))
	rec := httptest.NewRecorder()
	handleCapacityPlanR902(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("capacity/plan status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw: %v", err)
	}
	for _, key := range []string{"ram_effective_avail_mb", "ram_usable_mb", "ram_source", "ram_swap_known"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("capacity plan missing %s: %s", key, rec.Body.String())
		}
	}
	var doc struct {
		PlanID string `json:"plan_id"`
		Fresh  bool   `json:"fresh"`
		Source string `json:"capacity_source"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.PlanID == "" || !doc.Fresh || doc.Source == "" {
		t.Fatalf("plan response incomplete: %+v body=%s", doc, rec.Body.String())
	}

	// Без lease=true ручка не должна выдавать одноразовый plan_id.
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/cppworker/capacity/plan",
		strings.NewReader(`{"model":"model-a","lease":false}`))
	rec2 := httptest.NewRecorder()
	handleCapacityPlanR902(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("lease=false status = %d", rec2.Code)
	}
	var doc2 struct {
		PlanID string `json:"plan_id"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &doc2)
	if doc2.PlanID != "" {
		t.Fatalf("lease=false returned plan_id %q", doc2.PlanID)
	}
}

func TestR902_InvalidLoadPlanRejectedBeforeLoad(t *testing.T) {
	oldBackend := backend
	defer func() { backend = oldBackend }()
	backend = newTestBackend()

	rec := httptest.NewRecorder()
	if validateLoadCapacityPlanR902(rec, "not-a-plan", "model-a") {
		t.Fatal("invalid plan accepted")
	}
	if rec.Code != http.StatusConflict {
		t.Fatalf("invalid plan status = %d", rec.Code)
	}
}

func TestR902_LoadWithoutPlanInvalidatesActivePlan(t *testing.T) {
	oldBackend := backend
	defer func() { backend = oldBackend }()
	backend = newTestBackend()

	ev, err := backend.BuildCapacityPlanR902("model-a", true)
	if err != nil {
		t.Fatalf("BuildCapacityPlanR902: %v", err)
	}
	rec := httptest.NewRecorder()
	if !validateLoadCapacityPlanR902(rec, "", "model-a") {
		t.Fatalf("load without plan rejected: %s", rec.Body.String())
	}
	rec2 := httptest.NewRecorder()
	if validateLoadCapacityPlanR902(rec2, ev.PlanID, "model-a") {
		t.Fatal("plan survived a manual load start")
	}
}

func TestR902_ModelsExposeSnapshotProvenance(t *testing.T) {
	oldBackend := backend
	defer func() { backend = oldBackend }()
	backend = newTestBackend()

	req := httptest.NewRequest(http.MethodGet, "/api/models", nil)
	rec := httptest.NewRecorder()
	handleListModels(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("models status = %d", rec.Code)
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, field := range []string{
		"remote_snapshot_age_sec", "remote_snapshot_stale", "remote_snapshot_source",
		"remote_snapshot_seq", "rpc_registry_stale", "rpc_registry_expected_devices",
		"rpc_registry_actual_devices", "device_classification",
		"ram_remote_last_known_free_mb", "ram_remote_last_known_total_mb",
		"ram_remote_last_known_nodes", "ram_remote_last_known_age_sec",
	} {
		if _, ok := doc[field]; !ok {
			t.Errorf("/api/models has no %q", field)
		}
	}
}
