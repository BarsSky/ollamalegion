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

func setupContextOptimizerAPI(t *testing.T) *Server {
	t.Helper()
	old := contextopt.Default()
	contextopt.Init("")
	t.Cleanup(func() { contextopt.SetGlobalForTests(old) })
	sessions := NewSessionStore()
	return &Server{authSessions: sessions}
}

func r914ConfigBody(t *testing.T, edit func(*contextopt.Config)) string {
	t.Helper()
	cfg := contextopt.Defaults()
	if edit != nil {
		edit(&cfg)
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	return string(data)
}

func TestR914_ContextOptimizerGETDefaultsOff(t *testing.T) {
	s := setupContextOptimizerAPI(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/context-optimizer", nil)
	rec := httptest.NewRecorder()
	s.contextOptimizerHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d, body=%s", rec.Code, rec.Body.String())
	}
	var snap contextopt.Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("json: %v\n%s", err, rec.Body.String())
	}
	if snap.Config.Mode != contextopt.ModeOff || snap.Active {
		t.Fatalf("default must be off: %+v", snap)
	}
	if snap.Stage != "C3" {
		t.Fatalf("stage = %q", snap.Stage)
	}
	if len(snap.Defaults.ClientsAllow) != 0 {
		t.Fatalf("defaults should have empty allowlist: %#v", snap.Defaults)
	}
}

func TestR914_ContextOptimizerUpdateAdminAndViewer(t *testing.T) {
	s := setupContextOptimizerAPI(t)
	body := r914ConfigBody(t, func(c *contextopt.Config) {
		c.Mode = contextopt.ModeOn
		c.Window = 131072
		c.MaxPromptTokens = 96000
		c.TriggerPct = 85
		c.TargetPct = 70
		c.ClientsAllow = []string{"cline"}
	})

	// Viewer: запись запрещена даже при корректном теле.
	viewer := NewSessionStore()
	s.authSessions = viewer
	viewerSess := viewer.Create("viewer", "viewer")
	req := httptest.NewRequest(http.MethodPut, "/api/v1/context-optimizer", strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: viewerSess.ID})
	req.Header.Set("X-Authenticated-Token", "session:viewer")
	rec := httptest.NewRecorder()
	s.contextOptimizerHandler(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer PUT = %d, want 403", rec.Code)
	}

	// Break-glass токен: администратор, запись применяется и сохраняется в
	// snapshot; поле actor в аудите не должно содержать сам токен.
	tokenReq := httptest.NewRequest(http.MethodPut, "/api/v1/context-optimizer", strings.NewReader(body))
	tokenReq.Header.Set("X-Authenticated-Token", "r914-secret-token")
	tokenRec := httptest.NewRecorder()
	s.contextOptimizerHandler(tokenRec, tokenReq)
	if tokenRec.Code != http.StatusOK {
		t.Fatalf("admin PUT = %d, body=%s", tokenRec.Code, tokenRec.Body.String())
	}
	var resp struct {
		Status string              `json:"status"`
		Config contextopt.Snapshot `json:"config"`
	}
	if err := json.Unmarshal(tokenRec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("json: %v\n%s", err, tokenRec.Body.String())
	}
	if resp.Status != "updated" || resp.Config.Config.Mode != contextopt.ModeOn {
		t.Fatalf("PUT response = %+v", resp)
	}
	if resp.Config.Config.MaxPromptTokens != 96000 || resp.Config.Config.TriggerPct != 85 {
		t.Fatalf("fields not saved: %+v", resp.Config.Config)
	}
	if len(resp.Config.Audit) != 1 || resp.Config.Audit[0].Actor != "api-token" {
		t.Fatalf("audit = %#v (token must not leak into actor)", resp.Config.Audit)
	}

	// GET после PUT отдаёт именно сохранённую конфигурацию.
	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/context-optimizer", nil)
	getRec := httptest.NewRecorder()
	s.contextOptimizerHandler(getRec, getReq)
	var got contextopt.Snapshot
	if err := json.Unmarshal(getRec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Config.Mode != contextopt.ModeOn || got.Config.MaxPromptTokens != 96000 {
		t.Fatalf("GET after PUT = %+v", got.Config)
	}
}

func TestR914_ContextOptimizerRoutesRequireAuth(t *testing.T) {
	old := contextopt.Default()
	contextopt.Init("")
	t.Cleanup(func() { contextopt.SetGlobalForTests(old) })

	s := authEnabledServer(t)
	// Без токена маршрут не должен отдавать даже конфигурацию.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/context-optimizer", nil)
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET = %d, want 401", rec.Code)
	}

	// Break-glass токен: GET и PUT проходят, middleware выставляет actor.
	token := "r65d-secret-token"
	req = httptest.NewRequest(http.MethodGet, "/api/v1/context-optimizer", nil)
	req.Header.Set("X-API-Token", token)
	rec = httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("token GET = %d, body=%s", rec.Code, rec.Body.String())
	}

	body := r914ConfigBody(t, func(c *contextopt.Config) { c.Mode = contextopt.ModeShadow })
	req = httptest.NewRequest(http.MethodPut, "/api/v1/context-optimizer", strings.NewReader(body))
	req.Header.Set("X-API-Token", token)
	rec = httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("token PUT = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Config contextopt.Snapshot `json:"config"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Config.Config.Mode != contextopt.ModeShadow || len(resp.Config.Audit) != 1 || resp.Config.Audit[0].Actor != "api-token" {
		t.Fatalf("route PUT result = %+v", resp.Config)
	}
}

func TestR914_ContextOptimizerInvalidAndReset(t *testing.T) {
	s := setupContextOptimizerAPI(t)
	bad := r914ConfigBody(t, func(c *contextopt.Config) {
		c.KeepRelevancePct = 100
	})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/context-optimizer", strings.NewReader(bad))
	req.Header.Set("X-Authenticated-Token", "api-token")
	rec := httptest.NewRecorder()
	s.contextOptimizerHandler(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid PUT = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "keepRelevancePct") &&
		!strings.Contains(rec.Body.String(), "keepRelevance") {
		t.Fatalf("error should name the field: %s", rec.Body.String())
	}

	// Валидное включение, затем reset → off.
	valid := r914ConfigBody(t, func(c *contextopt.Config) {
		c.Mode = contextopt.ModeShadow
	})
	req = httptest.NewRequest(http.MethodPut, "/api/v1/context-optimizer", strings.NewReader(valid))
	req.Header.Set("X-Authenticated-Token", "api-token")
	rec = httptest.NewRecorder()
	s.contextOptimizerHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid PUT = %d, body=%s", rec.Code, rec.Body.String())
	}
	resetReq := httptest.NewRequest(http.MethodPost, "/api/v1/context-optimizer/reset", nil)
	resetReq.Header.Set("X-Authenticated-Token", "api-token")
	resetRec := httptest.NewRecorder()
	s.contextOptimizerResetHandler(resetRec, resetReq)
	if resetRec.Code != http.StatusOK {
		t.Fatalf("reset = %d, body=%s", resetRec.Code, resetRec.Body.String())
	}
	var snapshot struct {
		Config contextopt.Snapshot `json:"config"`
	}
	if err := json.Unmarshal(resetRec.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Config.Config.Mode != contextopt.ModeOff {
		t.Fatalf("reset did not turn off: %+v", snapshot.Config.Config)
	}
}

