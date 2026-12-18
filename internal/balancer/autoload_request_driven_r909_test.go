package balancer

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// TestR909AutoLoadUsesRequestFieldsOverPinnedProfile — сквозной путь
// /v1/chat/completions → auto-load: явные load-поля запроса должны попасть в
// тело /api/models/load, даже если у модели есть pinned-профиль с другими
// значениями. Профиль при этом остаётся fallback'ом для незаданных полей.
func TestR909AutoLoadUsesRequestFieldsOverPinnedProfile(t *testing.T) {
	var loaded atomic.Bool
	var mu sync.Mutex
	var loadBodies []map[string]interface{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models":
			w.Header().Set("Content-Type", "application/json")
			if loaded.Load() {
				fmt.Fprint(w, `{"count":1,"models":[{"name":"qwen-r909","path":"qwen-r909.gguf","state":"loaded","contextSize":32768,"contextPerSeq":16384,"maxSlots":2,"parallel":2}]}`)
			} else {
				fmt.Fprint(w, `{"count":0,"models":[]}`)
			}
		case "/api/models/load", "/api/models/load-with-params":
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			loadBodies = append(loadBodies, body)
			mu.Unlock()
			loaded.Store(true)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"success":true,"message":"loaded"}`)
		case "/api/models/load/progress":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"state":"loaded"}`)
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"status":"ok"}`)
		}
	}))
	defer upstream.Close()

	p, router, _ := makeTestLlamaProxy(t, upstream.URL)
	p.lbAutoLoadAsync = false
	p.ReplaceModelProfiles(map[string]types.LlamaCppModelProfile{
		"qwen-r909": {
			Pinned:          true,
			ContextLength:   32768,
			ContextPerSeq:   16384,
			BatchSize:       2048,
			Parallel:        2,
			KVCacheType:     "q8_0",
			NumGPULayers:    10,
			UseMmap:         boolPtrR909(false),
			FlashAttn:       boolPtrR909(false),
			IgnoreDefaults:  false,
			PlacementPolicy: types.PlacementPolicyRequireFullVRAM,
		},
	})

	body := `{
		"model":"qwen-r909",
		"stream":true,
		"messages":[{"role":"user","content":"hi"}],
		"num_ctx":8192,
		"num_batch":512,
		"num_gpu":20,
		"parallel":3,
		"kv_cache_type":"f16",
		"flash_attn":1,
		"use_mmap":true,
		"advanced":{"n_ubatch":256}
	}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	// R910: чат и пользователь явными заголовками; holder нужен, потому что
	// тест вызывает router.Route напрямую, минуя ServeHTTP.
	req.Header.Set("X-User-Id", "diag-user")
	req.Header.Set("X-Chat-Id", "diag-chat")
	req = withChatScopeR910(req)
	rec := httptest.NewRecorder()
	if !router.Route(rec, req) {
		t.Fatalf("router did not handle request: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("request status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if len(loadBodies) == 0 {
		t.Fatal("cppworker did not receive /api/models/load")
	}
	load := loadBodies[0]
	assertLoadIntR909(t, load, "batchSize", 512)
	// R910: запрос клиента не поднимает параллельные слоты — один клиент, один слот.
	assertLoadIntR909(t, load, "parallel", 1)
	if got, ok := load["enableBatchedParallel"].(bool); !ok || got {
		t.Fatalf("enableBatchedParallel = %v, want explicit false for single-slot auto-load", load["enableBatchedParallel"])
	}
	assertLoadIntR909(t, load, "gpuLayers", 20)
	assertLoadIntR909(t, load, "flashAttn", 1)
	assertLoadIntR909(t, load, "contextPerSeq", 8192)
	if got, _ := load["kvCacheType"].(string); got != "f16" {
		t.Fatalf("kvCacheType = %v, want request f16 (not profile q8_0)", load["kvCacheType"])
	}
	if got, ok := load["useMmap"].(bool); !ok || !got {
		t.Fatalf("useMmap = %v, want request true (not profile false)", load["useMmap"])
	}
	if got, _ := load["placementPolicy"].(string); got != types.PlacementPolicyRequireFullVRAM {
		t.Fatalf("placementPolicy = %v, want profile fallback %q", load["placementPolicy"], types.PlacementPolicyRequireFullVRAM)
	}
	adv, ok := load["advanced"].(map[string]interface{})
	if !ok || adv["n_ubatch"] != float64(256) {
		t.Fatalf("advanced.n_ubatch = %v, want request 256", load["advanced"])
	}

	prov := p.LoadProvenance("llama_test", "qwen-r909")
	if prov == nil {
		t.Fatal("load provenance not recorded")
	}
	if got := prov["batchSize"].Source; got != LoadSourceRequest {
		t.Fatalf("batchSize provenance = %q, want request", got)
	}
	if got := prov["contextPerSeq"].Source; got != LoadSourceRequest {
		t.Fatalf("contextPerSeq provenance = %q, want request", got)
	}
	if got := prov["parallel"].Source; got != LoadSourceAutoloadPolicy {
		t.Fatalf("parallel provenance = %q, want %q (client auto-load policy)", got, LoadSourceAutoloadPolicy)
	}
	if got := prov["kvCacheType"].Source; got != LoadSourceRequest {
		t.Fatalf("kvCacheType provenance = %q, want request", got)
	}
	if got := prov["placementPolicy"].Source; got != LoadSourceProfile {
		t.Fatalf("placementPolicy provenance = %q, want profile fallback", got)
	}
	if prov["useMmap"].Value != true {
		t.Fatalf("useMmap effective = %v, want request true", prov["useMmap"].Value)
	}
	// R910: чат, инициировавший загрузку, стал владельцем копии.
	owner, ok := p.ModelOwnershipR910("llama_test", "qwen-r909")
	if !ok {
		t.Fatal("auto-loaded model has no owner")
	}
	if owner.ChatID != "diag-chat" || owner.ChatKey == "" {
		t.Fatalf("owner chat identity = %+v, want diag-chat with non-empty key", owner)
	}
}

// TestR910AutoLoadPinsBuiltinLoadFields — сквозной путь клиентской автозагрузки
// без запроса/профиля: финальное тело /api/models/load должно содержать
// скомпилированные дефолты, а provenance — источник builtin. Это проверяет, что
// helper действительно доезжает до воркера, а не только заполняет spec.
func TestR910AutoLoadPinsBuiltinLoadFields(t *testing.T) {
	var loaded atomic.Bool
	var mu sync.Mutex
	var loadBodies []map[string]interface{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models":
			w.Header().Set("Content-Type", "application/json")
			if loaded.Load() {
				fmt.Fprint(w, `{"count":1,"models":[{"name":"qwen-builtin","path":"qwen-builtin.gguf","state":"loaded","contextSize":32768,"contextPerSeq":32768,"maxSlots":1,"parallel":1}]}`)
			} else {
				fmt.Fprint(w, `{"count":0,"models":[]}`)
			}
		case "/api/models/load", "/api/models/load-with-params":
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			loadBodies = append(loadBodies, body)
			mu.Unlock()
			loaded.Store(true)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"success":true,"message":"loaded"}`)
		case "/api/models/load/progress":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"state":"loaded"}`)
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"status":"ok"}`)
		}
	}))
	defer upstream.Close()

	p, router, _ := makeTestLlamaProxy(t, upstream.URL)
	p.lbAutoLoadAsync = false
	body := `{
		"model":"qwen-builtin",
		"stream":true,
		"messages":[{"role":"user","content":"hi"}]
	}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-Id", "diag-user")
	req.Header.Set("X-Chat-Id", "diag-chat")
	req = withChatScopeR910(req)
	rec := httptest.NewRecorder()
	if !router.Route(rec, req) {
		t.Fatalf("router did not handle request: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("request status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if len(loadBodies) == 0 {
		t.Fatal("cppworker did not receive /api/models/load")
	}
	load := loadBodies[0]
	assertLoadIntR909(t, load, "batchSize", requestAutoBatchBuiltinR910)
	assertLoadIntR909(t, load, "gpuLayers", requestAutoGPULayersBuiltinR910)
	assertLoadIntR909(t, load, "flashAttn", requestAutoFlashAttnBuiltinR910)
	assertLoadIntR909(t, load, "contextPerSeq", requestAutoWindowBuiltinR910)
	assertLoadIntR909(t, load, "parallel", 1)
	if got, ok := load["useMmap"].(bool); !ok || got != requestAutoUseMmapBuiltinR910 {
		t.Fatalf("useMmap = %v, want builtin %v", load["useMmap"], requestAutoUseMmapBuiltinR910)
	}
	if got, gotOK := load["kvCacheType"].(string); !gotOK || got != requestAutoKVCacheBuiltinR910 {
		t.Fatalf("kvCacheType = %v, want builtin %s", load["kvCacheType"], requestAutoKVCacheBuiltinR910)
	}
	if got, ok := load["enableBatchedParallel"].(bool); !ok || got {
		t.Fatalf("enableBatchedParallel = %v, want explicit false", load["enableBatchedParallel"])
	}

	prov := p.LoadProvenance("llama_test", "qwen-builtin")
	if prov == nil {
		t.Fatal("load provenance not recorded")
	}
	for _, key := range []string{"batchSize", "gpuLayers", "flashAttn", "useMmap", "kvCacheType", "contextPerSeq"} {
		if got := prov[key].Source; got != LoadSourceBuiltin {
			t.Fatalf("%s provenance = %q, want builtin (body=%v)", key, got, load)
		}
	}
}

func assertLoadIntR909(t *testing.T, load map[string]interface{}, key string, want int) {
	t.Helper()
	got, ok := load[key]
	if !ok {
		t.Fatalf("load body missing %s; body=%v", key, load)
	}
	f, ok := got.(float64)
	if !ok || int(f) != want {
		t.Fatalf("%s = %v, want %d", key, got, want)
	}
}
