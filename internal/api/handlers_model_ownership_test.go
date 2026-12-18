package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ollama-loadbalancer/internal/balancer"
	"ollama-loadbalancer/pkg/types"
)

func postModelOwnershipR910(t *testing.T, srv *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/model-ownership", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	// Через mux, а не напрямую в handler: тест должен ловить и потерю маршрута,
	// и неправильную обвязку AuthMiddleware/rate limiter.
	srv.mux.ServeHTTP(rec, req)
	return rec
}

// TestR910ActiveOwnershipChatLookup — назначение принимает только активную
// сессию той же копии backend+model; чужой backend/model/chatKey не подходит.
func TestR910ActiveOwnershipChatLookup(t *testing.T) {
	sessions := []types.Session{
		{BackendID: "b1", Model: "m1", ChatID: "chat-1", ChatKey: "chat:key-1", ChatSource: "body"},
		{BackendID: "b2", Model: "m1", ChatID: "chat-2", ChatKey: "chat:key-2", ChatSource: "conversation"},
	}

	chat, ok := activeOwnershipChatR910(sessions, "b1", "m1", "chat:key-1")
	if !ok {
		t.Fatal("active session for exact backend+model was not found")
	}
	if chat.ID != "chat-1" || chat.Key != "chat:key-1" || chat.Source != "body" {
		t.Fatalf("chat = %+v", chat)
	}
	if _, ok := activeOwnershipChatR910(sessions, "b2", "m1", "chat:key-1"); ok {
		t.Fatal("chat was accepted for a different backend")
	}
	if _, ok := activeOwnershipChatR910(sessions, "b1", "m2", "chat:key-1"); ok {
		t.Fatal("chat was accepted for a different model")
	}
	if _, ok := activeOwnershipChatR910(sessions, "b1", "m1", "chat:key-2"); ok {
		t.Fatal("chat was accepted for a different chatKey")
	}
	if _, ok := activeOwnershipChatR910(nil, "b1", "m1", "chat:key-1"); ok {
		t.Fatal("empty session list accepted a chat")
	}
}

// TestR910ModelOwnershipAPIAssignRelease — полный сценарий ручки: активный чат
// назначается владельцем копии, затем владелец освобождается; снимки сессии
// сразу отражают isModelOwner/modelOwner*.
func TestR910ModelOwnershipAPIAssignRelease(t *testing.T) {
	testServer, srv := createProxyTestServer(t, "http://127.0.0.1:1")
	defer testServer.Close()

	const (
		backendID = "llama_mock"
		modelName = "owned-model"
		chatKey   = "chat:manual-owner"
	)
	srv.proxy.SetSessionForTest(
		"s-manual-owner", backendID, modelName, "Cline", "127.0.0.1", "test",
		balancer.ChatIdentityR910{ID: "chat-1", Key: chatKey, Source: "body"},
	)

	rec := postModelOwnershipR910(t, srv,
		`{"action":"assign","backendId":"`+backendID+`","model":"`+modelName+`","chatKey":"`+chatKey+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("assign code = %d, body=%s", rec.Code, rec.Body.String())
	}
	snaps := srv.proxy.GetSessionSnapshotsR910()
	if len(snaps) != 1 || !snaps[0].IsModelOwner {
		t.Fatalf("session after assign: %+v", snaps)
	}
	if snaps[0].ModelOwnerChatKey != chatKey {
		t.Fatalf("owner key = %q, want %q", snaps[0].ModelOwnerChatKey, chatKey)
	}

	rec = postModelOwnershipR910(t, srv,
		`{"action":"release","backendId":"`+backendID+`","model":"`+modelName+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("release code = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"released": true`) {
		t.Fatalf("release body = %s, want released:true", rec.Body.String())
	}
	snaps = srv.proxy.GetSessionSnapshotsR910()
	if len(snaps) != 1 || snaps[0].IsModelOwner || snaps[0].ModelOwnerChatKey != "" {
		t.Fatalf("session after release: %+v", snaps)
	}

	// Идемпотентное повторное освобождение — 200 и released:false.
	rec = postModelOwnershipR910(t, srv,
		`{"action":"release","backendId":"`+backendID+`","model":"`+modelName+`"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"released": false`) {
		t.Fatalf("second release = %d %s", rec.Code, rec.Body.String())
	}
}

// TestR910ModelOwnershipAPIValidation — ошибки входа не должны менять владение.
func TestR910ModelOwnershipAPIValidation(t *testing.T) {
	testServer, srv := createProxyTestServer(t, "http://127.0.0.1:1")
	defer testServer.Close()

	rec := httptest.NewRecorder()
	srv.handleModelOwnership(rec, httptest.NewRequest(http.MethodGet, "/api/v1/model-ownership", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET code = %d, want 405", rec.Code)
	}

	for _, body := range []string{
		`{}`,
		`{"action":"assign","backendId":"llama_mock","model":"m"}`,
		`{"action":"bogus","backendId":"llama_mock","model":"m"}`,
		`{"action":"assign","backendId":"","model":"m","chatKey":"chat:key"}`,
	} {
		rec = postModelOwnershipR910(t, srv, body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s: code = %d, want 400 (%s)", body, rec.Code, rec.Body.String())
		}
	}

	rec = postModelOwnershipR910(t, srv,
		`{"action":"assign","backendId":"llama_mock","model":"m","chatKey":"chat:missing"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "chat_not_active") {
		t.Fatalf("inactive chat assign = %d %s, want 409 chat_not_active", rec.Code, rec.Body.String())
	}
	if _, ok := srv.proxy.ModelOwnershipR910("llama_mock", "m"); ok {
		t.Fatal("failed assignment left an ownership record")
	}

	// shape без options — 400; shape без владельца — 409 no_owner (владельца
	// сначала назначают через assign/manual, затем меняют параметры).
	rec = postModelOwnershipR910(t, srv,
		`{"action":"shape","backendId":"llama_mock","model":"m"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "missing options") {
		t.Fatalf("shape without options = %d %s, want 400 missing options", rec.Code, rec.Body.String())
	}
	rec = postModelOwnershipR910(t, srv,
		`{"action":"shape","backendId":"llama_mock","model":"m","options":{"num_batch":1024}}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "no_owner") {
		t.Fatalf("shape without owner = %d %s, want 409 no_owner", rec.Code, rec.Body.String())
	}
}
