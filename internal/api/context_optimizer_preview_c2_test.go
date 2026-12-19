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

func previewTestBody(t *testing.T) map[string]interface{} {
	t.Helper()
	return map[string]interface{}{
		"model": "m",
		"messages": []map[string]interface{}{
			{"role": "system", "content": "sys"},
			{"role": "user", "content": strings.Repeat("old-user ", 300)},
			{"role": "assistant", "content": strings.Repeat("old-assistant ", 300)},
			{"role": "user", "content": "middle user"},
			{"role": "assistant", "content": "middle answer"},
			{"role": "user", "content": "latest user"},
		},
	}
}

func previewTestConfig(t *testing.T) *contextopt.Store {
	t.Helper()
	store := contextopt.Default()
	cfg := contextopt.Defaults()
	cfg.Mode = contextopt.ModeOn
	cfg.Policy = contextopt.PolicyHybrid
	cfg.Summary = contextopt.SummaryAsync
	cfg.Window = 4096
	cfg.MaxPromptTokens = 1000
	cfg.TargetPct = 50
	cfg.KeepRelevancePct = 80
	cfg.ReserveTokens = 0
	if _, err := store.Update(cfg, "test"); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestC2_PreviewAdminOnlyAndDryRun(t *testing.T) {
	s := setupContextOptimizerAPI(t)
	store := previewTestConfig(t)
	contextopt.ResetRuntimeStats()
	body, _ := json.Marshal(map[string]interface{}{
		"body": previewTestBody(t), "window": 4096, "client": "Cline",
	})

	// viewer/без admin-маркера — 403.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/context-optimizer/preview", strings.NewReader(string(body)))
	s.contextOptimizerPreviewHandler(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer preview = %d, body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/context-optimizer/preview", strings.NewReader(string(body)))
	req.Header.Set("X-Authenticated-Token", "test-admin")
	s.contextOptimizerPreviewHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin preview = %d, body=%s", rec.Code, rec.Body.String())
	}
	var out contextopt.PreviewResult
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.PreviewOnly || !out.Plan.Changed || len(out.DroppedMessages) == 0 || !out.WouldApply {
		t.Fatalf("preview result = %+v", out)
	}
	if out.Summary.Enabled != true || out.Summary.State != "none" {
		t.Fatalf("summary preview = %+v", out.Summary)
	}
	if store.SessionCount() != 0 {
		t.Fatalf("preview created a session: %d", store.SessionCount())
	}
	if rt := contextopt.RuntimeSnapshot(); rt.Calls != 0 || rt.Applied != 0 || rt.SummaryCalls != 0 {
		t.Fatalf("preview touched runtime: %+v", rt)
	}
}

func TestC2_PreviewSummaryTextOnlyAdminAndFromCache(t *testing.T) {
	s := setupContextOptimizerAPI(t)
	store := previewTestConfig(t)
	// Получаем хеш выброшенного префикса из dry-run.
	body, _ := json.Marshal(map[string]interface{}{"body": previewTestBody(t), "window": 4096})
	adminReq := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/context-optimizer/preview", strings.NewReader(string(body)))
		r.Header.Set("X-Authenticated-Token", "test-admin")
		return r
	}
	rec := httptest.NewRecorder()
	s.contextOptimizerPreviewHandler(rec, adminReq())
	if rec.Code != http.StatusOK {
		t.Fatalf("first preview = %d", rec.Code)
	}
	var first contextopt.PreviewResult
	if err := json.Unmarshal(rec.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	hash := contextopt.HashMessages(first.DroppedMessages)
	key := "user:preview-alice"
	if _, ok := store.SessionTouch(key, "headers", "m", "Cline"); !ok {
		t.Fatal("session touch failed")
	}
	const secret = "PREVIEW-SECRET-SUMMARY"
	if !store.SessionMarkSummaryPending(key, hash, contextopt.SummaryMeta{}) ||
		!store.SessionSetSummary(key, hash, secret, contextopt.SummaryMeta{}) {
		t.Fatal("summary cache setup failed")
	}
	// Preview с sessionId получает текст только как admin.
	reqBody, _ := json.Marshal(map[string]interface{}{
		"body": previewTestBody(t), "window": 4096, "sessionId": contextopt.SessionPublicID(key),
	})
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/context-optimizer/preview", strings.NewReader(string(reqBody)))
	req.Header.Set("X-Authenticated-Token", "test-admin")
	s.contextOptimizerPreviewHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin cached preview = %d, body=%s", rec.Code, rec.Body.String())
	}
	var out contextopt.PreviewResult
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Summary.State != "ready" || out.Summary.Text != secret {
		t.Fatalf("admin preview summary = %+v", out.Summary)
	}
	// Тот же текст не должен быть доступен в обычном API сессий.
	sessRec := httptest.NewRecorder()
	sessReq := httptest.NewRequest(http.MethodGet, "/api/v1/context-optimizer/sessions", nil)
	s.contextOptimizerSessionsHandler(sessRec, sessReq)
	if strings.Contains(sessRec.Body.String(), secret) {
		t.Fatalf("session API leaked summary text: %s", sessRec.Body.String())
	}
	// viewer не может вызвать preview.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/context-optimizer/preview", strings.NewReader(string(reqBody)))
	s.contextOptimizerPreviewHandler(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer cached preview = %d, want 403", rec.Code)
	}
}

func TestC2_PreviewRequestBodyRequired(t *testing.T) {
	s := setupContextOptimizerAPI(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/context-optimizer/preview", strings.NewReader(`{"window":4096}`))
	req.Header.Set("X-Authenticated-Token", "test-admin")
	s.contextOptimizerPreviewHandler(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty preview body = %d, body=%s", rec.Code, rec.Body.String())
	}
}
