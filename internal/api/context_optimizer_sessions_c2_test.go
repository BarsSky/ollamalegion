//go:build llama_stub

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ollama-loadbalancer/internal/contextopt"
)

func TestC2_DiagContextOptimizerSectionHasNoText(t *testing.T) {
	setupContextOptimizerAPI(t)
	store := contextopt.Default()
	cfg := contextopt.Defaults()
	cfg.Mode = contextopt.ModeOn
	cfg.Policy = contextopt.PolicyHybrid
	cfg.Summary = contextopt.SummaryAsync
	if _, err := store.Update(cfg, "test"); err != nil {
		t.Fatal(err)
	}
	store.SessionTouch("user:diag-secret", "headers", "m", "Cline")
	store.SessionMarkSummaryPending("user:diag-secret", "h", contextopt.SummaryMeta{})
	store.SessionSetSummary("user:diag-secret", "h", "SECRET-DIAG-SUMMARY", contextopt.SummaryMeta{})
	raw, err := json.Marshal(contextOptimizerDiagSummaryR915())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SECRET-DIAG-SUMMARY") || strings.Contains(string(raw), "diag-secret") {
		t.Fatalf("diagnostics leaked optimizer text: %s", raw)
	}
	var section map[string]interface{}
	_ = json.Unmarshal(raw, &section)
	if section["stage"] != "C3" || section["sessions"] != float64(1) {
		t.Fatalf("diag section = %s", raw)
	}
}

func TestC2_ContextOptimizerSessionsAPI(t *testing.T) {
	s := setupContextOptimizerAPI(t)
	store := contextopt.Default()
	cfg := contextopt.Defaults()
	cfg.Mode = contextopt.ModeOn
	cfg.Policy = contextopt.PolicyHybrid
	cfg.Summary = contextopt.SummaryAsync
	if _, err := store.Update(cfg, "test"); err != nil {
		t.Fatal(err)
	}
	secretKey := "user:secret-alice"
	secretSummary := "SECRET-SUMMARY-TEXT must not leave the memory store"
	store.SessionTouch(secretKey, "headers", "m", "Cline")
	store.SessionMarkSummaryPending(secretKey, "hash-1", contextopt.SummaryMeta{Executor: "same_backend", Model: "m"})
	store.SessionSetSummary(secretKey, "hash-1", secretSummary, contextopt.SummaryMeta{Executor: "same_backend", Model: "m"})

	// GET: viewer допустим, но текста и сырого ключа нет.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/context-optimizer/sessions", nil)
	s.contextOptimizerSessionsHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET sessions = %d, body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), secretSummary) || strings.Contains(rec.Body.String(), "secret-alice") {
		t.Fatalf("sessions response leaked private data: %s", rec.Body.String())
	}
	var list struct {
		Sessions []contextopt.SessionInfo `json:"sessions"`
		Count    int                      `json:"count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Count != 1 || len(list.Sessions) != 1 || list.Sessions[0].SummaryState != contextopt.SummaryReady {
		t.Fatalf("sessions list = %+v", list)
	}
	id := list.Sessions[0].ID

	// Удаление без admin-маркера — 403.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/context-optimizer/sessions/"+id, nil)
	s.contextOptimizerSessionHandler(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer DELETE = %d, want 403", rec.Code)
	}

	// Admin удаляет одну сессию по хешу.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/context-optimizer/sessions/"+id, nil)
	req.Header.Set("X-Authenticated-Token", "test-admin")
	s.contextOptimizerSessionHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin DELETE = %d, body=%s", rec.Code, rec.Body.String())
	}
	if store.SessionCount() != 0 {
		t.Fatalf("session not deleted: count=%d", store.SessionCount())
	}

	// Повторное удаление — 404; затем проверяем DELETE всех.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/context-optimizer/sessions/"+id, nil)
	req.Header.Set("X-Authenticated-Token", "test-admin")
	s.contextOptimizerSessionHandler(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing DELETE = %d, want 404", rec.Code)
	}
	store.SessionTouch("user:second", "headers", "m", "Cline")
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/context-optimizer/sessions", nil)
	req.Header.Set("X-Authenticated-Token", "test-admin")
	s.contextOptimizerSessionsHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete all = %d, body=%s", rec.Code, rec.Body.String())
	}
	if store.SessionCount() != 0 {
		t.Fatalf("delete all left sessions: %d", store.SessionCount())
	}
}

