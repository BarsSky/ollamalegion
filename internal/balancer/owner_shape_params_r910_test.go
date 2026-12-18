//go:build llama_stub

package balancer

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// ownerShapeServerR910 — минимальный cppworker с runtime config и reload.
type ownerShapeServerR910 struct {
	mu        sync.Mutex
	batch     int
	kv        string
	flash     int
	mmap      bool
	batched   bool
	parallel  int
	perSeq    int
	gpuLayers int
	// gpuCap — если >0, воркер «снижает» запрошенные gpu_layers до этого
	// значения (как адаптивный loader по памяти). 0 = применить как есть.
	gpuCap   int
	advanced *types.LlamaAdvanced
	reloads  int
	lastBody map[string]interface{}
}

func newOwnerShapeServerR910() *ownerShapeServerR910 {
	return &ownerShapeServerR910{
		batch: 512, kv: "q8_0", flash: -1, mmap: true, batched: true, parallel: 2, perSeq: 32768,
		gpuLayers: 8,
		advanced:  &types.LlamaAdvanced{NUbatch: ownerIntPtrR910(512)},
	}
}

func ownerIntPtrR910(v int) *int { return &v }

func (s *ownerShapeServerR910) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/v1/cppworker/config/runtime":
		s.mu.Lock()
		defer s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"loaded_models": []map[string]interface{}{{
				"name": "m", "state": "loaded",
				"batch_size": s.batch, "kv_cache_type": s.kv,
				"flash_attn_type": s.flash, "use_mmap": s.mmap,
				"batched_parallel": s.batched, "parallel": s.parallel,
				"context_per_seq": s.perSeq, "gpu_layers": s.gpuLayers,
			}},
		})
	case "/api/models/reload":
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.mu.Lock()
		if v, ok := body["batchSize"].(float64); ok {
			s.batch = int(v)
		}
		if v, ok := body["kvCacheType"].(string); ok {
			s.kv = v
		}
		if v, ok := body["flashAttn"].(float64); ok {
			s.flash = int(v)
		}
		if v, ok := body["useMmap"].(bool); ok {
			s.mmap = v
		}
		if v, ok := body["enableBatchedParallel"].(bool); ok {
			s.batched = v
		}
		if v, ok := body["gpuLayers"].(float64); ok {
			g := int(v)
			if s.gpuCap > 0 && g > s.gpuCap {
				g = s.gpuCap
			}
			s.gpuLayers = g
		}
		if v, ok := body["advanced"]; ok {
			raw, _ := json.Marshal(v)
			var adv types.LlamaAdvanced
			if json.Unmarshal(raw, &adv) == nil {
				s.advanced = &adv
			}
		}
		s.reloads++
		s.lastBody = body
		response := map[string]interface{}{
			"status": "reloaded",
			"model": map[string]interface{}{
				"name": "m", "contextSize": s.perSeq * s.parallel, "contextPerSeq": s.perSeq,
				"batchSize": s.batch, "kvCacheType": s.kv,
				"flashAttnType": s.flash, "useMmap": s.mmap,
				"parallel": s.parallel, "batchedParallel": s.batched,
				"advanced": s.advanced, "gpuLayers": s.gpuLayers,
			},
		}
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(response)
	default:
		http.NotFound(w, r)
	}
}

func newOwnerShapeProxyR910(t *testing.T, srv *httptest.Server) *Proxy {
	t.Helper()
	p := &Proxy{
		config: &types.LoadBalancerConfig{},
		backends: map[string]*BackendState{
			"b1": {Backend: &types.Backend{
				ID: "b1", Host: "127.0.0.1", CppWorkerPort: extractPort(srv.URL),
				Type: types.BackendTypeLlamaCpp, Engine: types.EngineLlamaCPP,
				Status: types.StatusHealthy, CppWorkerApiToken: "test-token",
			}},
		},
		metricsMgr: NewMetricsManager(),
		sessionMgr: NewSessionManagerWithTTL(15*time.Minute, 5*time.Minute),
	}
	t.Cleanup(p.sessionMgr.Stop)
	p.metricsMgr.llamaMetrics["b1"] = &types.LlamaCppMetrics{
		LoadedModels: []types.LlamaCppModel{{
			Name: "m", State: "loaded", BatchSize: 512, KvCacheType: "q8_0",
			FlashAttnType: -1, UseMmap: true, ContextPerSeq: 32768, Parallel: 2,
			NumGPULayers: 8,
			Advanced:     &types.LlamaAdvanced{NUbatch: ownerIntPtrR910(512)},
		}},
	}
	return p
}

func ownerShapeRequestR910(t *testing.T, chatKey, body, sessionID string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader([]byte(body)))
	r = withChatScopeR910(r)
	setChatIdentityInContextR910(r.Context(), ChatIdentityR910{
		ID: "chat-1", Key: chatKey, Source: "test",
	})
	return r
}

// TestR910_OwnerShapeAppliesDiffAndReloadsOnce — владелец меняет batch/flash/
// mmap/advanced; в reload уходит только отличие, advanced склеивается с текущим,
// parallel/окно не отправляются, а повторный тот же запрос reload не повторяет.
// TestR910_OwnerShapeFromMonitorUsesOwnerContext — Monitor-API передаёт shape
// от имени текущего владельца, не требуя inference-запроса с его chat-скоупом.
// Правила (reload, diff, повтор без изменений) остаются теми же, что у
// inference-пути; второй одинаковый вызов reload не повторяет.
func TestR910_OwnerShapeFromMonitorUsesOwnerContext(t *testing.T) {
	state := newOwnerShapeServerR910()
	srv := httptest.NewServer(state)
	defer srv.Close()
	p := newOwnerShapeProxyR910(t, srv)
	const chatKey = "chat:owner-monitor-shape"
	p.claimModelOwnershipR910("b1", "m", ChatIdentityR910{ID: "chat-1", Key: chatKey, Source: "test"})

	body := []byte(`{"options":{"num_batch":1024,"flash_attn":1,"use_mmap":false}}`)
	// В запросе API нет chatScope/chat identity: adapter обязан подставить
	// владельца сам, иначе hook отклонит изменение как не-owner.
	r := httptest.NewRequest(http.MethodPost, "/api/v1/model-ownership", bytes.NewReader(body))
	w := httptest.NewRecorder()
	if p.ApplyOwnerShapeFromMonitorR910(w, r, "b1", "m", body) {
		t.Fatalf("monitor shape was refused: %d %s", w.Code, w.Body.String())
	}
	state.mu.Lock()
	reloads := state.reloads
	last := state.lastBody
	state.mu.Unlock()
	if reloads != 1 {
		t.Fatalf("reloads = %d, want 1", reloads)
	}
	if last["batchSize"] != float64(1024) || last["flashAttn"] != float64(1) || last["useMmap"] != false {
		t.Fatalf("reload payload missing shape changes: %v", last)
	}

	// Тот же набор полей ещё раз: владельцу уже применено, reload не нужен.
	w = httptest.NewRecorder()
	if p.ApplyOwnerShapeFromMonitorR910(w, r, "b1", "m", body) {
		t.Fatalf("repeat monitor shape was refused: %d %s", w.Code, w.Body.String())
	}
	state.mu.Lock()
	reloads = state.reloads
	state.mu.Unlock()
	if reloads != 1 {
		t.Fatalf("reloads after repeat = %d, want 1", reloads)
	}

	// Без владельца adapter ничего не применяет (API до вызова отвечает 409).
	p.ReleaseModelOwnershipR910("b1", "m")
	w = httptest.NewRecorder()
	if p.ApplyOwnerShapeFromMonitorR910(w, r, "b1", "m", body) {
		t.Fatalf("monitor shape without owner wrote a refusal: %d %s", w.Code, w.Body.String())
	}
	if w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Fatalf("monitor shape without owner touched response: %d %s", w.Code, w.Body.String())
	}
	state.mu.Lock()
	reloads = state.reloads
	state.mu.Unlock()
	if reloads != 1 {
		t.Fatalf("ownerless monitor shape reloaded: %d, want 1", reloads)
	}
}

func TestR910_OwnerShapeAppliesDiffAndReloadsOnce(t *testing.T) {
	state := newOwnerShapeServerR910()
	srv := httptest.NewServer(state)
	defer srv.Close()
	p := newOwnerShapeProxyR910(t, srv)
	const chatKey = "chat:owner-shape"
	p.claimModelOwnershipR910("b1", "m", ChatIdentityR910{ID: "chat-1", Key: chatKey, Source: "test"})

	body := `{"model":"m","messages":[],"options":{"num_batch":1024,"flash_attn":1,"use_mmap":false,"n_ubatch":256},"parallel":3,"num_ctx":65536}`
	r1 := ownerShapeRequestR910(t, chatKey, body, "s-owner")
	w1 := httptest.NewRecorder()
	if p.applyOwnerShapeParamsR910(w1, r1, "b1", "m", "s-owner", []byte(body)) {
		t.Fatalf("owner shape change was refused: %d %s", w1.Code, w1.Body.String())
	}
	state.mu.Lock()
	reloads := state.reloads
	last := state.lastBody
	state.mu.Unlock()
	if reloads != 1 {
		t.Fatalf("reloads = %d, want 1", reloads)
	}
	if last["batchSize"] != float64(1024) || last["flashAttn"] != float64(1) || last["useMmap"] != false {
		t.Fatalf("reload payload missing shape changes: %v", last)
	}
	if _, ok := last["parallel"]; ok {
		t.Fatalf("client parallel must not be forwarded: %v", last)
	}
	if _, ok := last["contextSize"]; ok {
		t.Fatalf("window must not be controlled by owner shape path: %v", last)
	}
	if last["enableBatchedParallel"] != true {
		t.Fatalf("batched parallel was not preserved: %v", last)
	}
	adv, _ := last["advanced"].(map[string]interface{})
	if adv["n_ubatch"] != float64(256) {
		t.Fatalf("advanced patch not applied: %#v", adv)
	}
	if adv["n_threads_batch"] != nil {
		// current advanced had no n_threads_batch, so the merge must not invent one
		t.Fatalf("advanced merge invented a field: %#v", adv)
	}
	rec, _ := p.ModelOwnershipR910("b1", "m")
	if !strings.Contains(strings.Join(rec.ShapeParams, ","), "batchSize") || rec.ShapeChangedAt.IsZero() {
		t.Fatalf("ownership shape diagnostics not updated: %+v", rec)
	}
	if loaded, ok := p.loadedLlamaCppModelR910("b1", "m"); !ok || loaded.BatchSize != 1024 || loaded.Advanced == nil {
		t.Fatalf("cached model not updated after reload: %+v (ok=%v)", loaded, ok)
	}

	// Тот же запрос сразу после reload: runtime config уже новый, повторного
	// reload быть не должно.
	r2 := ownerShapeRequestR910(t, chatKey, body, "s-owner")
	w2 := httptest.NewRecorder()
	if p.applyOwnerShapeParamsR910(w2, r2, "b1", "m", "s-owner", []byte(body)) {
		t.Fatalf("second identical request refused: %d %s", w2.Code, w2.Body.String())
	}
	state.mu.Lock()
	reloads = state.reloads
	state.mu.Unlock()
	if reloads != 1 {
		t.Fatalf("identical request reloaded again: reloads=%d", reloads)
	}
}

// TestR910_OwnerShapeRefusesWhileOtherSessionActive — чужой недавний session
// блокирует изменение; собственный текущий session — нет.
func TestR910_OwnerShapeRefusesWhileOtherSessionActive(t *testing.T) {
	state := newOwnerShapeServerR910()
	srv := httptest.NewServer(state)
	defer srv.Close()
	p := newOwnerShapeProxyR910(t, srv)
	const chatKey = "chat:owner-shape"
	p.claimModelOwnershipR910("b1", "m", ChatIdentityR910{ID: "chat-1", Key: chatKey, Source: "test"})
	p.sessionMgr.SetWithProtocol("s-other", "b1", "m", "other", "127.0.0.1", "ua", "openai")

	body := `{"model":"m","messages":[],"options":{"num_batch":1024}}`
	r := ownerShapeRequestR910(t, chatKey, body, "s-owner")
	w := httptest.NewRecorder()
	if !p.applyOwnerShapeParamsR910(w, r, "b1", "m", "s-owner", []byte(body)) {
		t.Fatal("shape change was not refused while another session is active")
	}
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "owner_shape_busy") {
		t.Fatalf("structured refusal missing: %s", w.Body.String())
	}
	state.mu.Lock()
	reloads := state.reloads
	state.mu.Unlock()
	if reloads != 0 {
		t.Fatalf("reload happened despite busy sessions: %d", reloads)
	}

	// Текущая сессия того же запроса не должна блокировать саму себя.
	p.sessionMgr.Delete("s-other")
	p.sessionMgr.SetWithProtocol("s-owner", "b1", "m", "owner", "127.0.0.1", "ua", "openai")
	r2 := ownerShapeRequestR910(t, chatKey, body, "s-owner")
	w2 := httptest.NewRecorder()
	if p.applyOwnerShapeParamsR910(w2, r2, "b1", "m", "s-owner", []byte(body)) {
		t.Fatalf("current session blocked itself: %d %s", w2.Code, w2.Body.String())
	}
}

// TestR910_OwnerShapeIgnoredForNonOwner — параметр от чужого чата не меняет
// модель и не мешает его основному запросу.
func TestR910_OwnerShapeIgnoredForNonOwner(t *testing.T) {
	state := newOwnerShapeServerR910()
	srv := httptest.NewServer(state)
	defer srv.Close()
	p := newOwnerShapeProxyR910(t, srv)
	p.claimModelOwnershipR910("b1", "m", ChatIdentityR910{ID: "owner", Key: "chat:owner", Source: "test"})
	body := `{"model":"m","messages":[],"options":{"num_batch":1024}}`
	r := ownerShapeRequestR910(t, "chat:other", body, "s-other")
	w := httptest.NewRecorder()
	if p.applyOwnerShapeParamsR910(w, r, "b1", "m", "s-other", []byte(body)) {
		t.Fatalf("non-owner shape request was blocked: %d %s", w.Code, w.Body.String())
	}
	state.mu.Lock()
	reloads := state.reloads
	state.mu.Unlock()
	if reloads != 0 {
		t.Fatalf("non-owner caused reload: %d", reloads)
	}
}

// TestR910_OwnerShapeNoOpWhenEqual — равные значения не перезагружают модель.
func TestR910_OwnerShapeNoOpWhenEqual(t *testing.T) {
	state := newOwnerShapeServerR910()
	srv := httptest.NewServer(state)
	defer srv.Close()
	p := newOwnerShapeProxyR910(t, srv)
	const chatKey = "chat:owner-equal"
	p.claimModelOwnershipR910("b1", "m", ChatIdentityR910{ID: "chat-1", Key: chatKey, Source: "test"})
	body := `{"model":"m","messages":[],"options":{"num_batch":512,"flash_attn":-1,"use_mmap":true,"n_ubatch":512}}`
	r := ownerShapeRequestR910(t, chatKey, body, "s-owner")
	w := httptest.NewRecorder()
	if p.applyOwnerShapeParamsR910(w, r, "b1", "m", "s-owner", []byte(body)) {
		t.Fatalf("equal shape request was refused: %d %s", w.Code, w.Body.String())
	}
	state.mu.Lock()
	reloads := state.reloads
	state.mu.Unlock()
	if reloads != 0 {
		t.Fatalf("equal shape params reloaded: %d", reloads)
	}
}

// TestR910_OwnerShapeGPULayersDoesNotLoopWhenWorkerReduces — владелец просит
// 12 GPU-слоёв, воркер по памяти оставляет 10. Повтор того же запроса не
// должен запускать reload снова и снова; новое значение всё ещё применяется.
func TestR910_OwnerShapeGPULayersDoesNotLoopWhenWorkerReduces(t *testing.T) {
	state := newOwnerShapeServerR910()
	state.gpuLayers = 8
	state.gpuCap = 10
	srv := httptest.NewServer(state)
	defer srv.Close()
	p := newOwnerShapeProxyR910(t, srv)
	const chatKey = "chat:owner-gpu"
	p.claimModelOwnershipR910("b1", "m", ChatIdentityR910{ID: "chat-1", Key: chatKey, Source: "test"})

	body := `{"model":"m","messages":[],"options":{"num_gpu":12}}`
	r1 := ownerShapeRequestR910(t, chatKey, body, "s-owner")
	w1 := httptest.NewRecorder()
	if p.applyOwnerShapeParamsR910(w1, r1, "b1", "m", "s-owner", []byte(body)) {
		t.Fatalf("gpu_layers change refused: %d %s", w1.Code, w1.Body.String())
	}
	state.mu.Lock()
	reloads := state.reloads
	actual := state.gpuLayers
	last := state.lastBody
	state.mu.Unlock()
	if reloads != 1 || actual != 10 || last["gpuLayers"] != float64(12) {
		t.Fatalf("first gpu_layers reload: reloads=%d actual=%d body=%v", reloads, actual, last)
	}
	rec, _ := p.ModelOwnershipR910("b1", "m")
	if rec.ShapeGpuLayers == nil || *rec.ShapeGpuLayers != 12 {
		t.Fatalf("requested gpu_layers not remembered: %+v", rec)
	}
	if rec.ShapeGpuLayersEffective == nil || *rec.ShapeGpuLayersEffective != 10 {
		t.Fatalf("effective gpu_layers not remembered: %+v", rec)
	}

	// Воркер оставил 10, владелец снова просит 12 — reload запрещён.
	r2 := ownerShapeRequestR910(t, chatKey, body, "s-owner")
	w2 := httptest.NewRecorder()
	if p.applyOwnerShapeParamsR910(w2, r2, "b1", "m", "s-owner", []byte(body)) {
		t.Fatalf("repeated gpu_layers request refused: %d %s", w2.Code, w2.Body.String())
	}
	state.mu.Lock()
	reloads = state.reloads
	state.mu.Unlock()
	if reloads != 1 {
		t.Fatalf("repeated gpu_layers request caused reload loop: reloads=%d", reloads)
	}
	if got := w2.Header().Get("X-LB-Owner-Shape"); got != "gpu_layers_requested_12_effective_10" {
		t.Fatalf("X-LB-Owner-Shape = %q", got)
	}

	// Модель перезагрузил кто-то другой (фактическое значение стало 6) —
	// владелец снова может вернуть свои 12 слоёв: это не тот же дефект воркера.
	state.mu.Lock()
	state.gpuLayers = 6
	state.mu.Unlock()
	r3 := ownerShapeRequestR910(t, chatKey, body, "s-owner")
	w3 := httptest.NewRecorder()
	if p.applyOwnerShapeParamsR910(w3, r3, "b1", "m", "s-owner", []byte(body)) {
		t.Fatalf("gpu_layers retry after external reload refused: %d %s", w3.Code, w3.Body.String())
	}
	state.mu.Lock()
	reloads = state.reloads
	actual = state.gpuLayers
	state.mu.Unlock()
	if reloads != 2 || actual != 10 {
		t.Fatalf("retry after external reload did not reload: reloads=%d actual=%d", reloads, actual)
	}
}

// TestR910_OwnerShapeMergeAdvanced — merge сохраняет текущие поля и
// переопределяет только присланные.
func TestR910_OwnerShapeMergeAdvanced(t *testing.T) {
	cur := &types.LlamaAdvanced{NUbatch: ownerIntPtrR910(512), NThreadsBatch: ownerIntPtrR910(8)}
	merged := mergeAdvancedR910(cur, &types.LlamaAdvanced{NUbatch: ownerIntPtrR910(256)})
	if merged.NUbatch == nil || *merged.NUbatch != 256 || merged.NThreadsBatch == nil || *merged.NThreadsBatch != 8 {
		t.Fatalf("merge lost fields: %+v", merged)
	}
	// Исходный объект не мутирован.
	if *cur.NUbatch != 512 {
		t.Fatalf("merge mutated current advanced: %+v", cur)
	}
}
