package main

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/zap"

	"ollama-loadbalancer/pkg/types"
)

// R901: a pin change must reach the next load without waiting five minutes for
// the periodic profile fetch.
func TestR901_PinnedProfileRefreshesStaleCache(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":{"m":{"contextLength":8192,"pinned":false}},"total":1}`))
	}))
	defer srv.Close()

	ps := &profileSyncerT{
		cache: map[string]types.LlamaCppModelProfile{
			"m": {ContextLength: 32768, Pinned: true},
		},
		lastFetchAt: time.Now().Add(-time.Minute),
		balancerURL: srv.URL,
		client:      srv.Client(),
		logger:      zap.NewNop().Sugar(),
	}
	if got := ps.applyPinnedProfileOnLoad("m"); got != nil {
		t.Fatalf("stale pinned profile was applied after unpin on balancer: %+v", got)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("refresh hits = %d, want 1", got)
	}
}
