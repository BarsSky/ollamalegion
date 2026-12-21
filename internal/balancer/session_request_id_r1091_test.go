//go:build llama_stub

package balancer

import (
	"net/http"
	"testing"
)

// TestR1091_RequestIDDoesNotSplitLoopSession — Cline sends X-Client-ID and the
// balancer adds a new X-Request-ID to every request. The routing session (and
// therefore X-Session-ID for R776) must stay stable across those requests.
func TestR1091_RequestIDDoesNotSplitLoopSession(t *testing.T) {
	p := newSessionTestProxy()
	mk := func(rid string) *http.Request {
		r := sessionTestRequest(taskAlpha)
		r.Header.Set("X-Client-ID", "cline-1")
		r.Header.Set("X-Request-ID", rid)
		return r
	}
	id1 := p.getSessionIDWithModel(mk("req-1"), "Cline/3.2.0", "gemma-4-E4B-it-Q4_K_M")
	id2 := p.getSessionIDWithModel(mk("req-2"), "Cline/3.2.0", "gemma-4-E4B-it-Q4_K_M")
	if id1 == "" || id1 != id2 {
		t.Fatalf("request id split loop session: %q vs %q", id1, id2)
	}
}
