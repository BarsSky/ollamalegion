//go:build llama_stub

package balancer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

func autoloadChatCtxR910(t *testing.T, key string) context.Context {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	req = withChatScopeR910(req)
	setChatIdentityInContextR910(req.Context(), ChatIdentityR910{ID: key, Key: key, Source: "test"})
	return req.Context()
}

// TestR910_AutoLoadOwnershipBelongsToInitiator — если два чата одновременно
// пришли на холодную модель, владельцем становится тот, кто реально запустил
// загрузку. Ожидающий дедупликацию чат не перезаписывает владельца.
func TestR910_AutoLoadOwnershipBelongsToInitiator(t *testing.T) {
	t.Setenv("LB_AUTO_LOAD_WAIT_SEC", "10")
	const modelName = "owned-dedup"
	var loaded atomic.Bool
	var elapsedMs atomic.Int64
	var loadPosts atomic.Int64
	loadStarted := make(chan struct{})
	var startOnce sync.Once
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseLoad := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseLoad()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models":
			w.Header().Set("Content-Type", "application/json")
			if loaded.Load() {
				_, _ = w.Write([]byte(`{"count":1,"models":[{"name":"` + modelName + `","state":"loaded"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"count":0,"models":[]}`))
		case "/api/models/load/progress":
			w.Header().Set("Content-Type", "application/json")
			if loaded.Load() {
				_, _ = w.Write([]byte(`{"state":"loaded"}`))
				return
			}
			_, _ = w.Write([]byte(`{"state":"loading","elapsedMs":` +
				strconv.FormatInt(elapsedMs.Add(500), 10) + `}`))
		case "/api/models/load", "/api/models/load-with-params":
			loadPosts.Add(1)
			startOnce.Do(func() { close(loadStarted) })
			<-release
			loaded.Store(true)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"loaded"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	host, port := splitHostPort(t, srv.URL)
	mm := NewModelManager(nil)
	p := &Proxy{
		config: &types.LoadBalancerConfig{
			LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{
				modelName: {ContextLength: 4096, NumGPULayers: -1},
			},
		},
		backends:        map[string]*BackendState{},
		metricsMgr:      NewMetricsManager(),
		modelManager:    mm,
		lbAutoLoadAsync: true,
	}
	mm.proxy = p
	p.backends["test-bk"] = &BackendState{
		Backend: &types.Backend{
			ID: "test-bk", Host: host, Status: types.StatusHealthy,
			Type: types.BackendTypeLlamaCpp, CppWorkerPort: port,
		},
	}
	lr := NewLlamaCppRouter(p)

	chatA := autoloadChatCtxR910(t, "chat:owner-a")
	chatB := autoloadChatCtxR910(t, "chat:waiter-b")
	var wg sync.WaitGroup
	var errA, errB error
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, errA = lr.ensureModelLoadedOnBackend("test-bk", modelName,
			warmupOptions{Ctx: chatA})
	}()
	select {
	case <-loadStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("first chat did not start a load")
	}
	go func() {
		defer wg.Done()
		_, errB = lr.ensureModelLoadedOnBackend("test-bk", modelName,
			warmupOptions{Ctx: chatB})
	}()
	// Даём второму чату дойти до дедупликации, затем отпускаем загрузку.
	time.Sleep(300 * time.Millisecond)
	releaseLoad()

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("auto-load ownership test did not finish")
	}
	if errA != nil || errB != nil {
		t.Fatalf("ensure errors: A=%v B=%v", errA, errB)
	}
	if got := loadPosts.Load(); got != 1 {
		t.Fatalf("POST /api/models/load = %d, want 1 (dedup)", got)
	}
	owner, ok := p.ModelOwnershipR910("test-bk", modelName)
	if !ok {
		t.Fatal("successful auto-load did not leave an owner")
	}
	if owner.ChatKey != "chat:owner-a" {
		t.Fatalf("owner = %q, want chat:owner-a (initiator, not dedup waiter)", owner.ChatKey)
	}
}

// TestR910_FailedAutoLoadLeavesNoOwner — провал async-загрузки не должен
// оставлять призрачного владельца копии.
func TestR910_FailedAutoLoadLeavesNoOwner(t *testing.T) {
	t.Setenv("LB_AUTO_LOAD_WAIT_SEC", "5")
	const modelName = "missing-owned"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"count":0,"models":[]}`))
		case "/api/models/load/progress":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"state":"loading","elapsedMs":500}`))
		case "/api/models/load", "/api/models/load-with-params":
			time.Sleep(200 * time.Millisecond)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"failed to open GGUF file models/missing.gguf: No such file or directory"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	host, port := splitHostPort(t, srv.URL)
	mm := NewModelManager(nil)
	p := &Proxy{
		config:          &types.LoadBalancerConfig{LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{}},
		backends:        map[string]*BackendState{},
		metricsMgr:      NewMetricsManager(),
		modelManager:    mm,
		lbAutoLoadAsync: true,
	}
	mm.proxy = p
	p.backends["test-bk"] = &BackendState{
		Backend: &types.Backend{
			ID: "test-bk", Host: host, Status: types.StatusHealthy,
			Type: types.BackendTypeLlamaCpp, CppWorkerPort: port,
		},
	}
	lr := NewLlamaCppRouter(p)
	ctx := autoloadChatCtxR910(t, "chat:failed-owner")
	_, err := lr.ensureModelLoadedOnBackend("test-bk", modelName, warmupOptions{Ctx: ctx})
	if err == nil {
		t.Fatal("expected load failure")
	}
	if owner, ok := p.ModelOwnershipR910("test-bk", modelName); ok {
		t.Fatalf("failed load left ownership behind: %+v", owner)
	}
}
