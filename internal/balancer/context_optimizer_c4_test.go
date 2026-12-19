//go:build llama_stub

package balancer

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"ollama-loadbalancer/internal/contextopt"
)

func TestC4_StickySessionIsReusedAcrossBackends(t *testing.T) {
	contextopt.ResetRuntimeStats()
	body := r914Body(t, r914LongHistory())
	cfg := c3ConfigForBody(body)
	cfg.Mode = contextopt.ModeOn
	r914SetConfig(t, cfg)
	p := &Proxy{}
	for _, backend := range []string{"b1", "b2"} {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		req.Header.Set("X-Client-Name", "Cline")
		req.Header.Set("X-Session-Id", "c4-sticky-session")
		if _, applied := p.applyContextOptimizerR914(req, backend, "m", body); !applied {
			t.Fatalf("request via %s was not trimmed", backend)
		}
	}
	sessions := contextopt.Default().Sessions()
	if len(sessions) != 1 {
		t.Fatalf("sticky session fragmented across backends: %+v", sessions)
	}
	if sessions[0].Source != "headers" {
		t.Fatalf("session source = %q", sessions[0].Source)
	}
}

func TestC4_DifferentSessionIDsStaySeparate(t *testing.T) {
	contextopt.ResetRuntimeStats()
	body := r914Body(t, r914LongHistory())
	cfg := c3ConfigForBody(body)
	cfg.Mode = contextopt.ModeOn
	r914SetConfig(t, cfg)
	p := &Proxy{}
	for _, id := range []string{"c4-session-a", "c4-session-b"} {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		req.Header.Set("X-Client-Name", "Cline")
		req.Header.Set("X-Session-Id", id)
		p.applyContextOptimizerR914(req, "b1", "m", body)
	}
	sessions := contextopt.Default().Sessions()
	if len(sessions) != 2 {
		t.Fatalf("distinct sessions merged: %+v", sessions)
	}
}
