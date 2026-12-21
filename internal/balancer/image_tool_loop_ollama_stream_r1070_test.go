package balancer

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR1070StreamingFirstTurnForwardsFrames(t *testing.T) {
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"model":"m","message":{"role":"assistant","content":"Hel"},"done":false}`+"\n")
		_, _ = io.WriteString(w, `{"model":"m","message":{"role":"assistant","content":"lo"},"done":false}`+"\n")
		_, _ = io.WriteString(w, `{"model":"m","message":{"role":"assistant","content":""},"done":true,"done_reason":"stop"}`+"\n")
	}))
	defer worker.Close()

	p := newProxyWithCleanup(t, &types.LoadBalancerConfig{})
	lr := &LlamaCppRouter{proxy: p}
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	called := lr.runOllamaStreamingFirstTurnR1070(rec, req, imageToolLoopArgsOllama{
		backendURL: worker.URL,
		backendID:  "test",
		model:      "m",
		bodyBuf:    []byte(`{"model":"m","messages":[],"stream":true}`),
	})
	if !called {
		t.Fatal("streaming first turn was not handled")
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"content":"Hel"`) || !strings.Contains(body, `"content":"lo"`) ||
		!strings.Contains(body, `"done":true`) {
		t.Fatalf("streaming frames lost: %s", body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/x-ndjson" {
		t.Fatalf("content-type=%q", ct)
	}
}

func TestR1070LoopForwardsSessionAndPolicyHeaders(t *testing.T) {
	incoming := httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	incoming.Header.Set("X-Session-ID", "sess-1")
	incoming.Header.Set(types.RuntimePolicyHeader, "policy-1")
	incoming.Header.Set("X-Request-ID", "req-1")
	out := httptest.NewRequest(http.MethodPost, "http://worker/api/chat", nil)
	copyLoopWorkerHeadersR1070(out, incoming)
	for name, want := range map[string]string{
		"X-Session-ID":            "sess-1",
		types.RuntimePolicyHeader: "policy-1",
		"X-Request-ID":            "req-1",
	} {
		if got := out.Header.Get(name); got != want {
			t.Fatalf("%s=%q, want %q", name, got, want)
		}
	}
}
