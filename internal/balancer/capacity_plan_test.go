package balancer

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func newR902TestProxy(t *testing.T, srv *httptest.Server) *Proxy {
	t.Helper()
	host, port := hostPortOf(t, srv.URL)
	return &Proxy{backends: map[string]*BackendState{
		"b1": {Backend: &types.Backend{
			ID: "b1", Name: "b1", Host: host, CppWorkerPort: port,
			Type: types.BackendTypeLlamaCpp, Engine: types.EngineLlamaCPP,
		}},
	}}
}

func TestR902_CapacitySnapshotUsesFreshPlan(t *testing.T) {
	var modelsCalls, planCalls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case capacityPlanPathR902:
			atomic.AddInt32(&planCalls, 1)
			if r.Method != http.MethodPost {
				http.Error(w, "POST only", http.StatusMethodNotAllowed)
				return
			}
			var req map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["lease"] != true {
				t.Errorf("R900 capacity plan must request lease=true, got %v", req["lease"])
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"plan_id": "plan-1", "fresh": true, "capacity_source": "fresh-rpc",
				"available_vram_mb": 111, "available_ram_mb": 222,
				"total_vram_mb": 1000, "total_ram_mb": 2000,
				"vram_layout_free_mb": 111, "vram_remote_free_mb": 100,
				"vram_remote_nodes": 1, "rpc_enabled": true,
				"rpc_servers_active": []string{"192.0.2.10:50052"},
				"rpc_ready":          true, "models": []interface{}{},
			})
		case "/api/models":
			atomic.AddInt32(&modelsCalls, 1)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"available_vram_mb": 11, "available_ram_mb": 22,
				"rpc_enabled": true, "rpc_servers_active": []string{"192.0.2.10:50052"},
				"vram_layout_free_mb": 11,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p := newR902TestProxy(t, srv)

	snap, ok := p.capacitySnapshotR900("b1", "model")
	if !ok {
		t.Fatal("capacity snapshot not built from fresh plan")
	}
	if snap.PlanID != "plan-1" || !snap.PlanBacked || snap.Source != "plan:fresh-rpc" {
		t.Fatalf("snapshot plan metadata = %+v", snap)
	}
	if snap.AvailableVRAMMB != 111 || snap.AvailableRAMMB != 222 || !snap.RPCReady {
		t.Fatalf("snapshot capacity = %+v", snap.workerCapacity)
	}
	if atomic.LoadInt32(&planCalls) != 1 {
		t.Fatalf("capacity/plan calls = %d, want 1", planCalls)
	}
	if atomic.LoadInt32(&modelsCalls) != 0 {
		t.Fatalf("R900 read cached /api/models %d times, want 0", modelsCalls)
	}
}

func TestR902_OldWorkerRPCPlanIsSkipped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"available_vram_mb": 7000, "available_ram_mb": 20000,
				"rpc_enabled": true, "rpc_servers_active": []string{"192.0.2.10:50052"},
				"vram_layout_free_mb": 7000,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p := newR902TestProxy(t, srv)
	if _, ok := p.capacitySnapshotR900("b1", "model"); ok {
		t.Fatal("old worker with RPC must not be planned from cached /api/models")
	}
}

func TestR902_LoadFitUsesFreshPlan(t *testing.T) {
	var modelsCalls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case capacityPlanPathR902:
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"plan_id": "", "fresh": true, "capacity_source": "fresh-rpc",
				"available_vram_mb": 500, "available_ram_mb": 2000,
				"total_vram_mb": 8000, "total_ram_mb": 20000,
				"vram_layout_free_mb": 500, "rpc_enabled": false,
				"models": []interface{}{},
			})
		case "/api/models":
			atomic.AddInt32(&modelsCalls, 1)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"available_vram_mb": 100000, "available_ram_mb": 100000,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p := newR902TestProxy(t, srv)
	defer setModelSizeBytesForTest(func(string) int64 { return 16 << 30 })()
	refuse, reason := p.loadFitRefusal("b1", "Qwen3.8", "", 0, "")
	if !refuse || !strings.Contains(reason, loadFitRefusalCode) {
		t.Fatalf("fresh plan refusal = %v (%q), want refusal", refuse, reason)
	}
	if atomic.LoadInt32(&modelsCalls) != 0 {
		t.Fatalf("loadFit read stale /api/models %d times", modelsCalls)
	}
}

func TestR902_LoadFitDoesNotRejectOnLastKnown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == capacityPlanPathR902 {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"fresh": false, "capacity_source": "last-known",
				"available_vram_mb": 100, "available_ram_mb": 100,
				"rpc_enabled": true, "rpc_servers_active": []string{"192.0.2.10:50052"},
				"vram_layout_free_mb": 100, "models": []interface{}{},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	p := newR902TestProxy(t, srv)
	defer setModelSizeBytesForTest(func(string) int64 { return 16 << 30 })()
	if refuse, reason := p.loadFitRefusal("b1", "big", "", 0, ""); refuse {
		t.Fatalf("last-known capacity must not produce a terminal fit refusal: %s", reason)
	}
}

func TestR902_OldWorkerRPCLoadFitIsNotRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/models" {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"available_vram_mb": 100, "available_ram_mb": 100,
				"rpc_enabled": true, "rpc_servers_active": []string{"192.0.2.10:50052"},
				"vram_layout_free_mb": 100,
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	p := newR902TestProxy(t, srv)
	defer setModelSizeBytesForTest(func(string) int64 { return 16 << 30 })()
	if refuse, reason := p.loadFitRefusal("b1", "big", "", 0, ""); refuse {
		t.Fatalf("old RPC worker must not be refused from cached numbers: %s", reason)
	}
}

func TestR902_PlanIDIsSentInLoadBody(t *testing.T) {
	body := buildLlamaCppLoadBody(ModelOpRequest{ModelName: "m", PlanID: "plan-xyz"}, nil, nil, false)
	if got := body["plan_id"]; got != "plan-xyz" {
		t.Fatalf("plan_id in load body = %v", got)
	}
}

func TestR902_LoadBodyCarriesPlanIDThroughExecution(t *testing.T) {
	var got map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models/load", "/api/models/load-with-params":
			_ = json.NewDecoder(r.Body).Decode(&got)
			w.Header().Set("Location", "/api/models/load/progress?model=m")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"status": "loading", "estimatedLoadTimeMs": 100,
				"model": map[string]interface{}{"name": "m", "state": "loading"},
			})
		case "/api/models":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"models": []map[string]interface{}{{"name": "m", "state": "loaded"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	host, port := hostPortOf(t, srv.URL)
	mm := NewModelManager(nil)
	res := mm.executeLlamaCppLoad(host, port, "b1", ModelOpRequest{
		Operation: "load", ModelName: "m", PlanID: "plan-through",
	})
	if res == nil || !res.Success {
		t.Fatalf("load failed: %+v", res)
	}
	if got["plan_id"] != "plan-through" {
		t.Fatalf("plan_id reached worker as %v, want plan-through (body=%v)", got["plan_id"], got)
	}
}

func TestR902_LoadRetryDoesNotReuseConsumedPlan(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models/load", "/api/models/load-with-params":
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			bodies = append(bodies, body)
			n := len(bodies)
			mu.Unlock()
			if n == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"error": "model is loading", "loading": true,
				})
				return
			}
			w.Header().Set("Location", "/api/models/load/progress?model=m")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"status": "loading", "estimatedLoadTimeMs": 100,
			})
		case "/api/models":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"models": []map[string]interface{}{{"name": "m", "state": "loaded"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	host, port := hostPortOf(t, srv.URL)
	mm := NewModelManager(nil)
	res := mm.executeLlamaCppLoad(host, port, "b1", ModelOpRequest{
		Operation: "load", ModelName: "m", PlanID: "p-retry",
	})
	if res == nil || !res.Success {
		t.Fatalf("retry load failed: %+v", res)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) < 2 {
		t.Fatalf("load attempts = %d, want >=2", len(bodies))
	}
	if bodies[0]["plan_id"] != "p-retry" {
		t.Fatalf("first attempt plan_id = %v", bodies[0]["plan_id"])
	}
	if _, ok := bodies[1]["plan_id"]; ok {
		t.Fatalf("retry reused consumed plan_id: %v", bodies[1]["plan_id"])
	}
}

func TestR902_ReclaimUsesPlanWithLastKnownAllowed(t *testing.T) {
	var planCalls, unloadCalls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case capacityPlanPathR902:
			atomic.AddInt32(&planCalls, 1)
			var req map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["allow_last_known"] != true {
				t.Errorf("reclaim must allow last-known, req=%v", req)
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"plan_id": "", "fresh": false, "capacity_source": "last-known",
				"available_vram_mb": 100, "available_ram_mb": 100,
				"vram_layout_free_mb": 100, "rpc_enabled": true,
				"rpc_servers_active": []string{"192.0.2.10:50052"},
				"models": []map[string]interface{}{{
					"name": "victim", "state": "loaded",
					"size_vram": 8 << 30, "vram_usage": 8 << 30, "active_queries": 0,
				}},
			})
		case "/api/models/unload":
			atomic.AddInt32(&unloadCalls, 1)
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "unloaded"})
		case "/api/models":
			t.Errorf("reclaim read cached /api/models")
			http.Error(w, "unexpected", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p := newR902TestProxy(t, srv)
	defer setModelSizeBytesForTest(func(string) int64 { return 10 << 30 })()
	b := p.GetBackend("b1")
	if b == nil {
		t.Fatal("test backend missing")
	}
	p.reclaimIdleModelsForLoadR901("b1", "target", b)
	if atomic.LoadInt32(&planCalls) == 0 || atomic.LoadInt32(&unloadCalls) != 1 {
		t.Fatalf("reclaim plan calls=%d unload calls=%d, want >0/1", planCalls, unloadCalls)
	}
}
