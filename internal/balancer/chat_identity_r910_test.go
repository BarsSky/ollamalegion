package balancer

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// TestR910_ChatKeyStableAcrossSessionAndPerUser — чат — это пользователь+чат,
// а не внутренний sessionID. Разные пользователи с одинаковым chat_id не
// должны делить владельца.
func TestR910_ChatKeyStableAcrossSessionAndPerUser(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{}}
	mk := func(user, chat string) ChatIdentityR910 {
		body := []byte(`{"user":"` + user + `","chat_id":"` + chat + `","messages":[]}`)
		r := httptest.NewRequest(http.MethodPost, "/api/chat", bytes.NewReader(body))
		r.Header.Set("X-User-Id", user)
		return p.chatIdentityR910(r, "openwebui", "sess-"+user+"-"+chat)
	}
	a := mk("alice", "chat-1")
	b := mk("alice", "chat-1")
	if a.Key != b.Key || a.Key == "" {
		t.Fatalf("same user+chat must have same key: %q vs %q", a.Key, b.Key)
	}
	if a.ID != "chat-1" || a.Source != "body" {
		t.Fatalf("chat id/source = %q/%q, want chat-1/body", a.ID, a.Source)
	}
	c := mk("bob", "chat-1")
	if c.Key == a.Key {
		t.Fatalf("different users must not share chat key: %q", c.Key)
	}
	// Другой внутренний sessionID (например, после сжатия/пересоздания) не
	// должен менять ключ чата.
	d := mk("alice", "chat-1")
	if d.Key != a.Key {
		t.Fatalf("chat key changed with session id: %q vs %q", d.Key, a.Key)
	}
}

// TestR910_ChatKeyFromConversationAndStoredMapping — без явного chat_id
// используется начало разговора; SessionManager сохраняет выданный ключ за
// sessionID, чтобы R252-продолжение после сжатия не теряло владельца.
func TestR910_ChatKeyFromConversationAndStoredMapping(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{}}
	r := func(system, user string) *http.Request {
		body := []byte(`{"model":"m","messages":[{"role":"system","content":"` + system + `"},{"role":"user","content":"` + user + `"}]}`)
		return httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	}
	first := p.chatIdentityR910(r("system prompt for task", "do the thing"), "cline", "conv:candidate1::m")
	if first.Key == "" || first.Source != "conversation" {
		t.Fatalf("conversation identity = %+v, want key/source conversation", first)
	}

	sm := NewSessionManagerWithTTL(time.Minute, time.Minute)
	t.Cleanup(sm.Stop)
	p.sessionMgr = sm
	if got := p.attachChatIdentityR910(r("system prompt for task", "do the thing"), "cline", "same-session"); got.Key == "" {
		t.Fatal("attachChatIdentityR910 returned empty key")
	}
	stored, ok := p.sessionChatIdentityOf("same-session")
	if !ok || stored.Key == "" {
		t.Fatal("chat identity was not stored for session")
	}
	// Имитируем смену начала разговора (сжатие): другой fingerprint, но тот
	// же sessionID после R252. Сохранённый ChatKey обязан переиспользоваться.
	after := p.attachChatIdentityR910(r("compact summary", "tail of old task"), "cline", "same-session")
	if after.Key != stored.Key {
		t.Fatalf("stored chat key not reused after conversation change: %q vs %q", after.Key, stored.Key)
	}
	// Новая сессия получает собственную идентичность.
	other := p.attachChatIdentityR910(r("another system", "another task"), "cline", "other-session")
	if other.Key == stored.Key {
		t.Fatalf("different conversations unexpectedly share key %q", other.Key)
	}

	// Сессия получает chat-поля при создании.
	sm.SetWithProtocol("same-session", "b1", "m", "cline", "127.0.0.1", "ua", "openai")
	if sess, ok := sm.GetSnapshot("same-session"); !ok || sess.ChatKey != stored.Key || sess.ChatID == "" {
		t.Fatalf("session chat fields not attached: %+v (ok=%v)", sess, ok)
	}
}
