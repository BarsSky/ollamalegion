package main

import (
	"net/http/httptest"
	"testing"

	"ollama-loadbalancer/internal/slotplan"
)

// TestR1113_SetupCancelTrackingCarriesSlotMeta — идентичность запроса должна
// попадать в контекст до Acquire слота, иначе Status не сможет показать, какая
// сессия занимает конкретный слот.
func TestR1113_SetupCancelTrackingCarriesSlotMeta(t *testing.T) {
	saved := backend
	backend = nil
	defer func() { backend = saved }()

	req := httptest.NewRequest("POST", "/api/chat", nil)
	req.Header.Set("X-Request-Id", "req-abc")
	req.Header.Set("X-Session-ID", "sess-123")
	req.Header.Set("X-Chat-ID", "chat-1")
	req.Header.Set("User-Agent", "node-agent/1.0")
	r, id, cleanup := setupCancelTracking(req, "m", "backend", "chat")
	defer cleanup()
	if id != "req-abc" {
		t.Fatalf("request id = %q", id)
	}
	meta := slotplan.RequestMetaFromContext(r.Context())
	if meta.RequestID != "req-abc" || meta.SessionID != "sess-123" ||
		meta.ChatID != "chat-1" || meta.Client != "node-agent/1.0" {
		t.Fatalf("slot meta = %+v", meta)
	}
}
