package balancer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR901_PinnedAutoReloadRefusal(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{
			"pinned": {ContextLength: 4096, Pinned: true},
			"tpl":    {ContextLength: 4096, Pinned: false},
		},
	}}
	if msg := p.pinnedAutoReloadRefusalR901("pinned", 8192); msg == "" {
		t.Fatal("pinned model auto-reload must be refused")
	}
	if msg := p.pinnedAutoReloadRefusalR901("tpl", 8192); msg != "" {
		t.Fatalf("template must not block auto-reload: %q", msg)
	}
}

// R901: streaming preflight must terminate on 409 instead of falling through to
// wait/reload logic and overwriting the pinned window.
func TestR901_StreamingPreflightConflictIsTerminal(t *testing.T) {
	p := &Proxy{}
	rec := httptest.NewRecorder()
	_, _, handled := p.applyPreflightOutcome(
		rec, context.Background(), "b1", "pinned", "/api/chat", true,
		nil, false, "pinned window mismatch", http.StatusConflict, nil, nil,
	)
	if !handled {
		t.Fatal("409 preflight must be terminal")
	}
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d, want 409", rec.Code)
	}
	if got := rec.Header().Get("X-NCtx-Reload-Decision"); got != "pinned" {
		t.Fatalf("decision header=%q, want pinned", got)
	}
}
