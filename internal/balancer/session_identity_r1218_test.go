package balancer

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestR1218_ResolvedSessionIDIsStable(t *testing.T) {
	p := newReplicationFreeProxyR379(t, "b1")
	body := `{"model":"m","messages":[{"role":"system","content":"sys"},{"role":"user","content":"hello"}]}`
	r := httptest.NewRequest("POST", "/api/chat", strings.NewReader(body))
	// The holder is normally attached at the start of serveHTTP.
	r = withRequestIdentityR1218(r)
	first := p.getSessionIDWithModel(r, "cline", "m")
	if first == "" {
		t.Fatal("empty session ID")
	}
	// This is what the inference handler did before R1218: an internal ID was
	// put into the client-facing request header and then resolved again.
	r.Header.Set("X-Session-ID", first)
	second := p.getSessionIDWithModel(r, "cline", "m")
	if second != first {
		t.Fatalf("session ID changed after internal header: first=%q second=%q", first, second)
	}
}

func TestR1218_OneRequestOneSessionRecord(t *testing.T) {
	p := newReplicationFreeProxyR379(t, "b1")
	if p.sessionMgr == nil {
		t.Fatal("session manager missing")
	}
	p.sessionMgr.Clear()
	body := `{"model":"m","messages":[{"role":"system","content":"sys"},{"role":"user","content":"hello"}]}`
	r := httptest.NewRequest("POST", "/api/chat", strings.NewReader(body))
	r = withRequestIdentityR1218(r)
	first := p.getSessionIDWithModel(r, "cline", "m")
	if first == "" {
		t.Fatal("empty session ID")
	}
	// Handler writes the internal ID to X-Session-ID; proxyRequest resolves
	// again. Both SetWithProtocol calls must hit one canonical session row.
	p.sessionMgr.SetWithProtocol(first, "b1", "m", "cline", "127.0.0.1", "ai-sdk", "ollama")
	r.Header.Set("X-Session-ID", first)
	second := p.getSessionIDWithModel(r, "cline", "m")
	p.sessionMgr.SetWithProtocol(second, "b1", "m", "cline", "127.0.0.1", "ai-sdk", "ollama")
	rows := p.sessionMgr.GetAll()
	if len(rows) != 1 {
		t.Fatalf("one request produced %d session rows: %+v", len(rows), rows)
	}
	if rows[0].ID != first || rows[0].RequestCount != 2 {
		t.Fatalf("canonical session row = %+v", rows[0])
	}
}

func TestR1218_EchoedInternalSessionIDIsStable(t *testing.T) {
	p := newReplicationFreeProxyR379(t, "b1")
	body := `{"model":"m","messages":[{"role":"system","content":"sys"},{"role":"user","content":"hello"}]}`
	firstReq := httptest.NewRequest("POST", "/api/chat", strings.NewReader(body))
	first := p.getSessionIDWithModel(firstReq, "cline", "m")
	if first == "" {
		t.Fatal("empty session ID")
	}
	// A client may echo the response X-Session-ID on the next turn. That is
	// not a new external session identity and must not add a second suffix.
	echoed := httptest.NewRequest("POST", "/api/chat", strings.NewReader(body))
	echoed.Header.Set("X-Session-ID", first)
	if got := p.getSessionIDWithModel(echoed, "cline", "m"); got != first {
		t.Fatalf("echoed internal session ID changed: first=%q got=%q", first, got)
	}
}

func TestR1218_StableClientKeyIgnoresSourcePort(t *testing.T) {
	p := newReplicationFreeProxyR379(t, "b1")
	body := `{"model":"m","messages":[{"role":"user","content":"hello"}]}`
	mk := func(remote string) string {
		r := httptest.NewRequest("POST", "/api/chat", strings.NewReader(body))
		r.RemoteAddr = remote
		r.Header.Set("X-Client-ID", "cline-project-a")
		key, _ := p.stableClientKeyR910(r)
		return key
	}
	a := mk("192.168.151.151:45334")
	b := mk("192.168.151.151:43690")
	if a == "" || a != b {
		t.Fatalf("stable client key depends on ephemeral port: a=%q b=%q", a, b)
	}
}

func TestR1218_ClientIDAndTabSeparateSameMachineCline(t *testing.T) {
	p := newReplicationFreeProxyR379(t, "b1")
	body := `{"model":"m","messages":[{"role":"system","content":"same"},{"role":"user","content":"task"}]}`

	mk := func(clientID, tabID string) string {
		r := httptest.NewRequest("POST", "/api/chat", strings.NewReader(body))
		r.Header.Set("X-Client-ID", clientID)
		if tabID != "" {
			r.Header.Set("X-Tab-ID", tabID)
		}
		r = withRequestIdentityR1218(r)
		return p.getSessionIDWithModel(r, "cline", "m")
	}

	a := mk("cline-project-a", "")
	b := mk("cline-project-b", "")
	if a == "" || b == "" || a == b {
		t.Fatalf("clients on one machine must have distinct explicit IDs: a=%q b=%q", a, b)
	}
	if same := mk("cline-project-a", ""); same != a {
		t.Fatalf("same explicit client changed session ID: %q != %q", same, a)
	}
	if tab := mk("cline-project-a", "tab-2"); tab == a {
		t.Fatalf("different X-Tab-ID must be separate: %q", tab)
	}
}
