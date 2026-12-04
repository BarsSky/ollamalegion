// handlers_max_nctx_r857_test.go — R857 (2026-12-04): воркер публикует свой
// жёсткий потолок окна (CPPWORKER_MAX_N_CTX), чтобы балансер не планировал
// рост выше него и не ждал полную перезагрузку ради already_loaded.
//go:build llama_stub

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestR857_InfoExposesMaxNCtx — /api/info: оператор видит потолок без похода в
// env контейнера.
func TestR857_InfoExposesMaxNCtx(t *testing.T) {
	t.Setenv("CPPWORKER_MAX_N_CTX", "32768")
	oldBackend := backend
	defer func() { backend = oldBackend }()
	backend = newTestBackend()

	rec := httptest.NewRecorder()
	handleInfo(rec, httptest.NewRequest(http.MethodGet, "/api/info", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d", rec.Code)
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("ответ не JSON: %v", err)
	}
	got, ok := resp["max_n_ctx"].(float64)
	if !ok {
		t.Fatalf("/api/info не отдаёт max_n_ctx: %s", rec.Body.String())
	}
	if int(got) != 32768 {
		t.Fatalf("max_n_ctx = %v, want 32768", got)
	}
}

// TestR857_ModelsExposesMaxNCtx — /api/models: поллер балансера читает потолок
// из того же ответа, который уже опрашивает, — без отдельного round-trip.
func TestR857_ModelsExposesMaxNCtx(t *testing.T) {
	t.Setenv("CPPWORKER_MAX_N_CTX", "32768")
	oldBackend := backend
	defer func() { backend = oldBackend }()
	backend = newTestBackend()

	rec := httptest.NewRecorder()
	handleListModels(rec, httptest.NewRequest(http.MethodGet, "/api/models", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("ответ не JSON: %v", err)
	}
	got, ok := resp["max_n_ctx"].(float64)
	if !ok {
		t.Fatalf("/api/models не отдаёт max_n_ctx: %s", rec.Body.String())
	}
	if int(got) != 32768 {
		t.Fatalf("max_n_ctx = %v, want 32768", got)
	}
}
