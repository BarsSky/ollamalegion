//go:build llama_stub

// cluster_snapshot_revision_r909_test.go — R909 stage 5: GET /api/v1/cluster
// выдаёт монотонный snapshotRevision, чтобы клиент мог отбросить поздний
// ответ старого опроса и не перезаписать им более свежие метрики.
package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ollama-loadbalancer/internal/balancer"
	"ollama-loadbalancer/pkg/types"
)

func TestClusterSnapshotRevisionR909(t *testing.T) {
	cfg := &types.LoadBalancerConfig{
		LoadBalancer: types.LoadBalancerSettings{Host: "127.0.0.1", Port: 8080, APIPort: 8081},
	}
	p := balancer.NewProxy(cfg)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = p.Shutdown(ctx)
	})
	s := &Server{proxy: p}

	read := func() types.ClusterState {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/cluster", nil)
		s.clusterHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("clusterHandler HTTP %d: %s", rec.Code, rec.Body.String())
		}
		var state types.ClusterState
		if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
			t.Fatalf("cluster response JSON: %v", err)
		}
		return state
	}

	first := read()
	second := read()
	if first.SnapshotRevision == 0 {
		t.Fatal("snapshotRevision отсутствует в ответе /api/v1/cluster")
	}
	if second.SnapshotRevision <= first.SnapshotRevision {
		t.Fatalf("snapshotRevision не растёт: first=%d second=%d",
			first.SnapshotRevision, second.SnapshotRevision)
	}
}

func TestClusterSnapshotETagR909(t *testing.T) {
	cfg := &types.LoadBalancerConfig{
		LoadBalancer: types.LoadBalancerSettings{Host: "127.0.0.1", Port: 8080, APIPort: 8081},
	}
	p := balancer.NewProxy(cfg)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = p.Shutdown(ctx)
	})
	s := &Server{proxy: p}

	first := httptest.NewRecorder()
	s.clusterHandler(first, httptest.NewRequest(http.MethodGet, "/api/v1/cluster", nil))
	if first.Code != http.StatusOK {
		t.Fatalf("first HTTP %d", first.Code)
	}
	etag := first.Header().Get("ETag")
	if etag == "" {
		t.Fatal("ETag отсутствует в ответе /api/v1/cluster")
	}

	secondReq := httptest.NewRequest(http.MethodGet, "/api/v1/cluster", nil)
	secondReq.Header.Set("If-None-Match", etag)
	second := httptest.NewRecorder()
	s.clusterHandler(second, secondReq)
	if second.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match → HTTP %d, ожидали 304 (ETag=%s, body=%s)",
			second.Code, etag, second.Body.String())
	}
	if second.Body.Len() != 0 {
		t.Fatalf("304 ответ содержит тело: %q", second.Body.String())
	}
}
