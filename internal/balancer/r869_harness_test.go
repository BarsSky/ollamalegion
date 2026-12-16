package balancer

// r869_harness_test.go — сценарный стенд балансера: настоящие HTTP-клиенты против
// настоящего `Proxy`, за которым стоят управляемые моки cppworker.
//
// ЗАЧЕМ. Юнит-тесты проверяют отдельные функции, но живой дефект R869 (A10-126:
// модель загружена 131072, клиент просит больше, свободный узел простаивает,
// балансер отвечает 503 и повторяет загрузку) складывается из РЕШЕНИЙ НЕСКОЛЬКИХ
// подсистем сразу: выбор копии под окно (model_copy_window), размещение вместо
// перезагрузки (placement_over_reload), preflight/координатор окна и транспорт.
// Здесь они работают вместе, как в бою, а моки воркеров позволяют задать
// состояние каждого узла (окно, потолок, VRAM, «сжатие» окна, отказ, зависание).
//
// ВАЖНО ПРО ВЕРНОСТЬ МОКА. Мок отвечает ТЕМ ЖЕ проводным форматом, что cppworker:
// snake_case поля в `/api/models` (context_size/context_per_seq/gguf_max_context/
// vram_known/available_vram_mb), `files[].name` в `/api/models/files`,
// 202 + фоновая загрузка на `POST /api/models/load` и `already_loaded` при
// совпадении окна. Без этого стенд проверял бы не балансер, а свою фантазию.
//
// Клиент — настоящий HTTP-запрос через `httptest`-сервер с `Proxy` в основе.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ollama-loadbalancer/internal/memfit"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// r869WorkerOpts — начальное состояние мока воркера.
type r869WorkerOpts struct {
	ID       string
	Model    string
	Loaded   bool
	PerSeq   int // окно на слот у загруженной модели
	Slots    int // parallel
	GGUFMax  int // физический потолок окна, который воркер сообщает
	Feasible int // feasible-потолок (0 = не сообщается)
	// VRAM, которую «видит» агент балансера (не сам воркер): из неё считается
	// свободная память для размещения и для решения «влезает ли большее окно».
	TotalVRAMMB uint64
	UsedVRAMMB  uint64
	// LoadDelay — сколько идёт фоновая загрузка после 202 (реальный воркер грузит
	// модель секунды-минуты; 0 = мгновенно).
	LoadDelay time.Duration
	// ReloadDelay — сколько идёт СИНХРОННАЯ перезагрузка `/api/models/reload`
	// (её использует координатор preflight на OpenAI-поверхности). Нужен, чтобы
	// сценарий «запрос во время перезагрузки» был детерминированным.
	ReloadDelay time.Duration
	// LoadClamp — «GPU не держит больше»: воркер принимает загрузку, но окно выше
	// LoadClamp не поднимается. Мимика A10-126 с 43/64 слоями.
	LoadClamp int
	// NoFileOnDisk — у узла нет файла модели (каталог опрошен, модели нет).
	NoFileOnDisk bool
	// R907: memory-aware режим для сценариев распределения VRAM/RAM/KV.
	// nil — прежнее поведение стенда R869 (без capacity/plan и без RAM).
	Memory *r907MemoryOpts
}

// r869Worker — управляемый мок cppworker.
type r869Worker struct {
	id    string
	model string
	srv   *httptest.Server
	port  int

	mu        sync.Mutex
	loaded    bool
	loading   bool
	perSeq    int
	slots     int
	ggufMax   int
	feasible  int
	vramTotal uint64
	vramUsed  uint64

	loadDelay    time.Duration
	reloadDelay  time.Duration
	loadClamp    int
	loadFailLeft int32
	reloadMode   string // "" | "error" | "clamp" | "hang"
	chatMode     string // "" | "hang" | "garbage"
	noFile       bool
	// R907: memory-aware состояние (nil у прежних сценариев).
	mem            *r907MemoryOpts
	memPlan        *memfit.Verdict
	memWindow      int
	memKVType      string
	memUseMmap     bool
	pendingPlan    *memfit.Verdict
	pendingWindow  int
	pendingKVType  string
	pendingUseMmap bool
	ramTotal       uint64
	ramUsed        uint64
	remoteVRAMUsed uint64
	remoteRAMUsed  uint64
	planSeq        int64

	chats     int32
	loads     int32
	reloads   int32
	unloads   int32
	cancelled int32

	traceMu  sync.Mutex
	traceLog []string
}

// newR869Worker — поднять мок и вернуть его описание.
func newR869Worker(t *testing.T, o r869WorkerOpts) *r869Worker {
	t.Helper()
	if o.ID == "" {
		o.ID = "w"
	}
	if o.Model == "" && o.Memory != nil && o.Memory.Spec.Name != "" {
		o.Model = o.Memory.Spec.Name
	}
	if o.Model == "" {
		o.Model = "m1"
	}
	if o.Slots <= 0 {
		o.Slots = 1
	}
	if o.PerSeq <= 0 {
		o.PerSeq = 8192
	}
	w := &r869Worker{
		id: o.ID, model: o.Model, loaded: o.Loaded, perSeq: o.PerSeq,
		slots: o.Slots, ggufMax: o.GGUFMax, feasible: o.Feasible,
		vramTotal: o.TotalVRAMMB, vramUsed: o.UsedVRAMMB,
		loadDelay: o.LoadDelay, reloadDelay: o.ReloadDelay,
		loadClamp: o.LoadClamp, noFile: o.NoFileOnDisk,
		mem: o.Memory,
	}
	if w.mem != nil {
		w.initMemoryR907()
	}
	w.srv = httptest.NewServer(http.HandlerFunc(w.handle))
	w.port = portFromURLR869(t, w.srv.URL)
	t.Cleanup(w.srv.Close)
	return w
}

func portFromURLR869(t *testing.T, url string) int {
	t.Helper()
	var port int
	if _, err := fmt.Sscanf(strings.TrimPrefix(url, "http://127.0.0.1:"), "%d", &port); err != nil || port == 0 {
		t.Fatalf("port from %q: %v", url, err)
	}
	return port
}

// ——— счётчики и управление поведением ———

func (w *r869Worker) counters() (chats, loads, reloads, unloads int32) {
	return atomic.LoadInt32(&w.chats), atomic.LoadInt32(&w.loads),
		atomic.LoadInt32(&w.reloads), atomic.LoadInt32(&w.unloads)
}

func (w *r869Worker) cancellations() int32 { return atomic.LoadInt32(&w.cancelled) }

func (w *r869Worker) state() (loaded, loading bool, perSeq int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.loaded, w.loading, w.perSeq
}

func (w *r869Worker) setChatMode(m string) {
	w.mu.Lock()
	w.chatMode = m
	w.mu.Unlock()
}

func (w *r869Worker) reloadDelayNow() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reloadDelay
}

func (w *r869Worker) setReloadMode(m string) {
	w.mu.Lock()
	w.reloadMode = m
	w.mu.Unlock()
}

func (w *r869Worker) failNextLoads(n int) { atomic.StoreInt32(&w.loadFailLeft, int32(n)) }

func (w *r869Worker) note(format string, args ...interface{}) {
	w.traceMu.Lock()
	w.traceLog = append(w.traceLog, fmt.Sprintf(format, args...))
	w.traceMu.Unlock()
}

// trace — во что балансер превратил свои решения (вызовы этого воркера).
func (w *r869Worker) trace() []string {
	w.traceMu.Lock()
	defer w.traceMu.Unlock()
	out := make([]string, len(w.traceLog))
	copy(out, w.traceLog)
	return out
}

// ——— проводной формат cppworker ———

func (w *r869Worker) modelJSONLocked(state string) map[string]interface{} {
	perSeq := w.perSeq
	total := perSeq * w.slots
	nLayers := 32
	return map[string]interface{}{
		"name": w.model, "path": "/models/" + w.model + ".gguf", "state": state,
		"context_size": total, "context_per_seq": perSeq,
		"parallel": w.slots, "max_slots": w.slots,
		"n_layers": nLayers, "gpu_layers_actual": nLayers,
		"size_bytes": int64(1) << 30, "size_vram": int64(1) << 30,
		"kv_cache_type": "q8_0", "flash_attn_type": 1, "use_mmap": true,
		"gguf_max_context": w.ggufMax, "feasible_max_context": w.feasible,
		"vram_known": true, "architecture": "qwen3", "quantization": "Q4_K_M",
		// R869: профиль раскладки — чтобы KV-оценка не считала «всё на GPU».
		"head_dim_k": 128, "head_dim_v": 128, "n_embd": 2560,
		"reasoning_enabled": false, "capabilities": map[string]interface{}{"tools": true},
	}
}

func (w *r869Worker) handle(rw http.ResponseWriter, r *http.Request) {
	if w.mem != nil && w.handleMemoryR907(rw, r) {
		return
	}
	switch r.URL.Path {
	case "/health", "/api/health":
		json.NewEncoder(rw).Encode(map[string]string{"status": "ok"})
	case "/api/version":
		json.NewEncoder(rw).Encode(map[string]string{"version": "r869-mock"})
	case "/api/info":
		json.NewEncoder(rw).Encode(map[string]interface{}{
			"version": "r869-mock", "build": "r869-mock", "rpc_proto": "11.0.0",
			"build_commit": "mock", "llama_build": "mock", "llama_build_mismatch": false,
		})
	case "/api/models":
		w.handleModels(rw)
	case "/api/models/files":
		w.handleFiles(rw)
	case "/api/models/load":
		w.handleLoad(rw, r)
	case "/api/models/load/progress":
		w.handleProgress(rw)
	case "/api/models/reload":
		w.handleReload(rw, r)
	case "/api/models/unload":
		w.handleUnload(rw)
	case "/api/chat", "/v1/chat/completions":
		w.handleChat(rw, r)
	case "/api/generate":
		w.handleGenerate(rw, r)
	case "/v1/completions":
		w.handleCompletions(rw, r)
	case "/api/tags", "/v1/models":
		json.NewEncoder(rw).Encode(map[string]interface{}{"models": []interface{}{}})
	default:
		http.NotFound(rw, r)
	}
}

func (w *r869Worker) handleModels(rw http.ResponseWriter) {
	w.mu.Lock()
	var models []map[string]interface{}
	state := ""
	switch {
	case w.loading:
		state = "loading"
	case w.loaded:
		state = "loaded"
	}
	if state != "" {
		models = append(models, w.modelJSONLocked(state))
	}
	ggufMax, feasible := w.ggufMax, w.feasible
	w.mu.Unlock()
	json.NewEncoder(rw).Encode(map[string]interface{}{
		"count": len(models), "models": models,
		"max_n_ctx": 262144, "max_vram_n_ctx": ggufMax, "vram_known": true,
		"gguf_max_context": ggufMax, "feasible_max_context": feasible,
		"model_max_context": ggufMax, "available_vram_mb": 0, "total_vram_mb": 0,
	})
}

func (w *r869Worker) handleFiles(rw http.ResponseWriter) {
	if w.noFile {
		json.NewEncoder(rw).Encode(map[string]interface{}{"files": []interface{}{}, "count": 0})
		return
	}
	json.NewEncoder(rw).Encode(map[string]interface{}{
		"files": []map[string]interface{}{{"name": w.model + ".gguf", "path": "/models/" + w.model + ".gguf"}},
		"count": 1,
	})
}

// handleLoad — верный контракт cppworker: то же окно → already_loaded (200),
// другое окно → выгрузка+перезагрузка (202 и фоновая работа), ошибка → 500.
func (w *r869Worker) handleLoad(rw http.ResponseWriter, r *http.Request) {
	atomic.AddInt32(&w.loads, 1)
	if atomic.LoadInt32(&w.loadFailLeft) > 0 {
		atomic.AddInt32(&w.loadFailLeft, -1)
		http.Error(rw, `{"error":"CUDA out of memory (mock)"}`, http.StatusInternalServerError)
		return
	}
	want := loadWantedPerSeqR869(r, w.slotsNow())
	w.note("load per_seq=%d", want)

	w.mu.Lock()
	sameWindow := w.loaded && !w.loading && want > 0 && want == w.perSeq
	if sameWindow {
		doc := w.modelJSONLocked("loaded")
		w.mu.Unlock()
		writeJSONStatusR869(rw, http.StatusOK, map[string]interface{}{"status": "already_loaded", "model": doc})
		return
	}
	wasLoaded := w.loaded
	w.loading = true
	w.loaded = false
	delay, clamp := w.loadDelay, w.loadClamp
	w.mu.Unlock()

	if wasLoaded {
		atomic.AddInt32(&w.unloads, 1)
	}
	if delay <= 0 {
		w.finishLoad(want, clamp)
		writeJSONStatusR869(rw, http.StatusOK, map[string]interface{}{"status": "loaded", "model": w.modelDocNow()})
		return
	}
	go func() {
		time.Sleep(delay)
		w.finishLoad(want, clamp)
	}()
	writeJSONStatusR869(rw, http.StatusAccepted, map[string]interface{}{"status": "loading", "model": w.model})
}

func (w *r869Worker) finishLoad(want, clamp int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if want > 0 {
		if clamp > 0 && want > clamp {
			want = clamp
		}
		w.perSeq = want
	}
	w.loaded = true
	w.loading = false
}

func (w *r869Worker) modelDocNow() map[string]interface{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.modelJSONLocked("loaded")
}

func (w *r869Worker) handleProgress(rw http.ResponseWriter) {
	w.mu.Lock()
	loaded, loading, perSeq, slots := w.loaded, w.loading, w.perSeq, w.slots
	w.mu.Unlock()
	state := "loading"
	if loaded {
		state = "loaded"
	} else if !loading {
		state = "unloaded"
	}
	json.NewEncoder(rw).Encode(map[string]interface{}{
		"state": state, "context_size": perSeq * slots, "context_per_seq": perSeq,
	})
}

// handleReload — ручной /api/models/reload: синхронный, с управляемым поведением.
func (w *r869Worker) handleReload(rw http.ResponseWriter, r *http.Request) {
	atomic.AddInt32(&w.reloads, 1)
	want := loadWantedPerSeqR869(r, w.slotsNow())
	w.mu.Lock()
	mode := w.reloadMode
	w.mu.Unlock()
	w.note("reload per_seq=%d mode=%s", want, mode)
	// Синхронная перезагрузка координатора: окно меняется в конце, поэтому сон
	// ДО него — это ровно то время, когда запрос «пришёл во время перезагрузки».
	if d := w.reloadDelayNow(); d > 0 {
		time.Sleep(d)
	}
	switch mode {
	case "hang":
		select {
		case <-r.Context().Done():
		case <-time.After(30 * time.Second):
		}
		http.Error(rw, "reload hang (mock)", http.StatusServiceUnavailable)
		return
	case "error":
		http.Error(rw, `{"error":"reload failed (mock)"}`, http.StatusInternalServerError)
		return
	case "clamp":
		w.mu.Lock()
		w.perSeq = 12032
		w.loaded = true
		doc := w.modelJSONLocked("loaded")
		w.mu.Unlock()
		writeJSONStatusR869(rw, http.StatusOK, map[string]interface{}{"status": "reloaded", "model": doc})
		return
	}
	w.mu.Lock()
	if want > 0 {
		if w.loadClamp > 0 && want > w.loadClamp {
			want = w.loadClamp
		}
		w.perSeq = want
	}
	w.loaded = true
	doc := w.modelJSONLocked("loaded")
	applied := w.perSeq * w.slots
	w.mu.Unlock()
	// Верный контракт воркера: в ответе — ФАКТИЧЕСКОЕ окно (он вправе поднять
	// меньше запрошенного: гейт памяти). Без этих полей балансер записывает в кэш
	// ПЛАН, а не факт — и следующий запрос строит решения на несуществующем окне.
	writeJSONStatusR869(rw, http.StatusOK, map[string]interface{}{
		"status": "reloaded", "model": doc,
		"context_size": applied, "n_ctx": applied,
	})
}

func (w *r869Worker) handleUnload(rw http.ResponseWriter) {
	atomic.AddInt32(&w.unloads, 1)
	w.note("unload")
	w.mu.Lock()
	w.loaded = false
	w.mu.Unlock()
	json.NewEncoder(rw).Encode(map[string]interface{}{"status": "unloaded"})
}

func (w *r869Worker) handleChat(rw http.ResponseWriter, r *http.Request) {
	// Тело читаем сразу, как настоящий воркер: иначе net/http не замечает обрыв
	// клиента до конца обработчика (непрочитанное тело держит фоновое чтение), и
	// мок «не видит» отмену upstream — сценарий показывал бы дефект там, где его нет.
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	atomic.AddInt32(&w.chats, 1)
	w.mu.Lock()
	mode, loaded, perSeq := w.chatMode, w.loaded, w.perSeq
	w.mu.Unlock()
	// Две поверхности — два разных проводных формата запроса/ответа, как у
	// настоящего воркера: /api/chat — Ollama (options.num_ctx, NDJSON), а
	// /v1/chat/completions — OpenAI (top-level num_ctx/max_tokens, SSE или JSON).
	openAI := strings.HasPrefix(r.URL.Path, "/v1/")
	// Имя модели не переписываем: воркер поднимает ОДНУ модель, а запись поля из
	// обработчика гонялась с читателями ответа (ловил -race). Для сценариев важно
	// только stream.
	_, reqStream := openAIRequestBodyR869(raw, r.URL.Path)
	surface := "ollama"
	if openAI {
		surface = "openai"
	}
	w.note("%s chat per_seq=%d mode=%s stream=%v", surface, perSeq, mode, reqStream)
	if !loaded {
		http.Error(rw, `{"error":"model is not loaded","code":404}`, http.StatusNotFound)
		return
	}
	// Верный контракт воркера: промпт, не влезающий в окно слота, отвергается
	// машинной ошибкой (code=2), а не обслуживается «как-нибудь». Без этой
	// проверки стенд не отличает «балансер обслужил» от «воркер всё стерпел».
	if need := approxPromptTokensR869(raw, r.URL.Path); need > 0 && perSeq > 0 && need > perSeq {
		w.note("%s reject prompt_tokens=%d > per_seq=%d", surface, need, perSeq)
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(rw, `{"error":"requested n_ctx=%d exceeds model's effective n_ctx=%d","code":2,"required_n_ctx":%d,"loaded_n_ctx":%d}`,
			perSeq, perSeq, need, perSeq)
		return
	}
	if mode == "hang" {
		select {
		case <-r.Context().Done():
			atomic.AddInt32(&w.cancelled, 1)
		case <-time.After(5 * time.Second):
		}
		http.Error(rw, "hang timeout (mock)", http.StatusServiceUnavailable)
		return
	}
	if mode == "garbage" {
		rw.Header().Set("Content-Type", "application/x-ndjson")
		rw.WriteHeader(http.StatusOK)
		fmt.Fprint(rw, "not json at all\n")
		if f, ok := rw.(http.Flusher); ok {
			f.Flush()
		}
		return
	}
	if openAI {
		w.writeOpenAIAnswerR869(rw, reqStream)
		return
	}
	if !reqStream {
		// Ollama-поверхность с stream=false: воркер отвечает ОДНИМ JSON-объектом,
		// а не NDJSON-потоком. Формат важен: балансер отдаёт его клиенту как есть.
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusOK)
		json.NewEncoder(rw).Encode(map[string]interface{}{
			"model": w.model, "created_at": time.Now().UTC().Format(time.RFC3339),
			"done": true, "done_reason": "stop", "context_size": perSeq,
			"message": map[string]interface{}{"role": "assistant", "content": "answer from " + w.id},
		})
		return
	}
	rw.Header().Set("Content-Type", "application/x-ndjson")
	rw.WriteHeader(http.StatusOK)
	flusher, _ := rw.(http.Flusher)
	write := func(v map[string]interface{}) {
		line, _ := json.Marshal(v)
		fmt.Fprintf(rw, "%s\n", line)
		if flusher != nil {
			flusher.Flush()
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	write(map[string]interface{}{
		"model": w.model, "created_at": now, "done": false,
		"message": map[string]interface{}{"role": "assistant", "content": "answer from " + w.id},
	})
	write(map[string]interface{}{
		"model": w.model, "created_at": now, "done": true, "done_reason": "stop",
		"context_size": perSeq,
		"message":      map[string]interface{}{"role": "assistant", "content": ""},
	})
}

// writeOpenAIAnswerR869 — ответ воркера для OpenAI-поверхности балансера.
//
// Формат тот же, что отдаёт cppworker: SSE с `data: {...}` и терминальным
// `data: [DONE]` для stream=true, обычный JSON chat.completion для stream=false.
// Балансер переводит этот ответ на язык КЛИЕНТА — но только если входной формат
// верный; иначе сценарий проверял бы переводчик мусора.
func (w *r869Worker) writeOpenAIAnswerR869(rw http.ResponseWriter, stream bool) {
	if !stream {
		rw.Header().Set("Content-Type", "application/json")
		json.NewEncoder(rw).Encode(map[string]interface{}{
			"id": "chatcmpl-r869", "object": "chat.completion", "created": time.Now().Unix(),
			"model": w.model,
			"choices": []map[string]interface{}{{
				"index": 0, "finish_reason": "stop",
				"message": map[string]interface{}{"role": "assistant", "content": "answer from " + w.id},
			}},
			"usage": map[string]interface{}{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
		return
	}
	rw.Header().Set("Content-Type", "text/event-stream")
	rw.WriteHeader(http.StatusOK)
	flusher, _ := rw.(http.Flusher)
	send := func(v map[string]interface{}) {
		line, _ := json.Marshal(v)
		fmt.Fprintf(rw, "data: %s\n\n", line)
		if flusher != nil {
			flusher.Flush()
		}
	}
	base := map[string]interface{}{
		"id": "chatcmpl-r869", "object": "chat.completion.chunk",
		"created": time.Now().Unix(), "model": w.model,
	}
	first := map[string]interface{}{}
	for k, v := range base {
		first[k] = v
	}
	first["choices"] = []map[string]interface{}{{
		"index": 0, "delta": map[string]interface{}{"role": "assistant", "content": "answer from " + w.id},
	}}
	send(first)
	last := map[string]interface{}{}
	for k, v := range base {
		last[k] = v
	}
	last["choices"] = []map[string]interface{}{{"index": 0, "delta": map[string]interface{}{}, "finish_reason": "stop"}}
	send(last)
	fmt.Fprint(rw, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

// openAIRequestBodyR869 — модель и stream из тела запроса (оба формата).
func openAIRequestBodyR869(body []byte, path string) (model string, stream bool) {
	if len(body) == 0 {
		return "", false
	}
	var v struct {
		Model  string `json:"model"`
		Stream *bool  `json:"stream"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return "", false
	}
	stream = strings.HasPrefix(path, "/v1/") // OpenAI-клиент по умолчанию не стримит, но тело скажет точнее
	if v.Stream != nil {
		stream = *v.Stream
	}
	return v.Model, stream
}

// approxPromptTokensR869 — грубая оценка промпта в токенах (как у воркера:
// символы/4). Нужна только чтобы мок отвергал то, что отверг бы живой воркер.
func approxPromptTokensR869(body []byte, path string) int {
	if len(body) == 0 {
		return 0
	}
	var v struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return 0
	}
	chars := len(v.Prompt)
	for _, m := range v.Messages {
		chars += len(m.Content)
	}
	// Тело содержит служебные поля: считаем только содержимое и переводим в
	// токены той же оценкой, что балансер (символы/4 × 1.9 завышение = /4 × 2).
	return chars / 2
}

// handleGenerate — третья поверхность Ollama: тело с `prompt`, ответ с `response`
// (одно поле на кадр) и `context_size` в терминальном. Логика окна та же.
func (w *r869Worker) handleGenerate(rw http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	atomic.AddInt32(&w.chats, 1)
	w.mu.Lock()
	loaded, perSeq, slots := w.loaded, w.perSeq, w.slots
	w.mu.Unlock()
	req := map[string]interface{}{}
	_ = json.Unmarshal(raw, &req)
	stream := true
	if v, ok := req["stream"].(bool); ok {
		stream = v
	}

	w.note("ollama generate per_seq=%d stream=%v", perSeq, stream)
	if !loaded {
		http.Error(rw, `{"error":"model is not loaded","code":404}`, http.StatusNotFound)
		return
	}
	if need := approxPromptTokensR869(raw, r.URL.Path); need > 0 && perSeq > 0 && need > perSeq {
		w.note("ollama generate reject prompt_tokens=%d > per_seq=%d", need, perSeq)
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(rw, `{"error":"requested n_ctx=%d exceeds model's effective n_ctx=%d","code":2,"required_n_ctx":%d,"loaded_n_ctx":%d}`,
			perSeq, perSeq, need, perSeq)
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if !stream {
		rw.Header().Set("Content-Type", "application/json")
		json.NewEncoder(rw).Encode(map[string]interface{}{
			"model": w.model, "created_at": now, "response": "answer from " + w.id,
			"done": true, "done_reason": "stop", "context_size": perSeq * slots,
		})
		return
	}
	rw.Header().Set("Content-Type", "application/x-ndjson")
	rw.WriteHeader(http.StatusOK)
	flusher, _ := rw.(http.Flusher)
	write := func(v map[string]interface{}) {
		line, _ := json.Marshal(v)
		fmt.Fprintf(rw, "%s\n", line)
		if flusher != nil {
			flusher.Flush()
		}
	}
	write(map[string]interface{}{"model": w.model, "created_at": now, "response": "answer from " + w.id, "done": false})
	write(map[string]interface{}{"model": w.model, "created_at": now, "response": "", "done": true,
		"done_reason": "stop", "context_size": perSeq * slots})
}

// handleCompletions — legacy text completion (`/v1/completions`): другой
// эндпоинт балансера (handleOpenAICompletion), другой формат ответа (`text`, а
// не `message`). Формат тот же, что у cppworker: SSE или один JSON.
func (w *r869Worker) handleCompletions(rw http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	atomic.AddInt32(&w.chats, 1)
	w.mu.Lock()
	loaded, perSeq := w.loaded, w.perSeq
	w.mu.Unlock()
	_, stream := openAIRequestBodyR869(raw, r.URL.Path)
	w.note("openai completions per_seq=%d stream=%v", perSeq, stream)
	if !loaded {
		http.Error(rw, `{"error":"model is not loaded","code":404}`, http.StatusNotFound)
		return
	}
	if need := approxPromptTokensR869(raw, r.URL.Path); need > 0 && perSeq > 0 && need > perSeq {
		w.note("openai completions reject prompt_tokens=%d > per_seq=%d", need, perSeq)
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(rw, `{"error":"requested n_ctx=%d exceeds model's effective n_ctx=%d","code":2,"required_n_ctx":%d,"loaded_n_ctx":%d}`,
			perSeq, perSeq, need, perSeq)
		return
	}
	if !stream {
		rw.Header().Set("Content-Type", "application/json")
		json.NewEncoder(rw).Encode(map[string]interface{}{
			"id": "cmpl-r869", "object": "text_completion", "created": time.Now().Unix(), "model": w.model,
			"choices": []map[string]interface{}{{
				"index": 0, "text": "answer from " + w.id, "finish_reason": "stop",
			}},
			"usage": map[string]interface{}{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
		return
	}
	rw.Header().Set("Content-Type", "text/event-stream")
	rw.WriteHeader(http.StatusOK)
	flusher, _ := rw.(http.Flusher)
	send := func(v map[string]interface{}) {
		line, _ := json.Marshal(v)
		fmt.Fprintf(rw, "data: %s\n\n", line)
		if flusher != nil {
			flusher.Flush()
		}
	}
	send(map[string]interface{}{
		"id": "cmpl-r869", "object": "text_completion", "created": time.Now().Unix(), "model": w.model,
		"choices": []map[string]interface{}{{"index": 0, "text": "answer from " + w.id}},
	})
	send(map[string]interface{}{
		"id": "cmpl-r869", "object": "text_completion", "created": time.Now().Unix(), "model": w.model,
		"choices": []map[string]interface{}{{"index": 0, "text": "", "finish_reason": "stop"}},
	})
	fmt.Fprint(rw, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

// slotsNow — число слотов модели (параллельность).
func (w *r869Worker) slotsNow() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.slots <= 0 {
		return 1
	}
	return w.slots
}

// loadWantedPerSeqR869 — окно НА СЛОТ из тела загрузки/перезагрузки.
//
// ЕДИНИЦЫ. `contextPerSeq` — окно на клиента; `contextSize`/`n_ctx` у воркера —
// СУММАРНОЕ окно модели (так его шлёт и балансер: см. asyncReloadLoadBody/R466).
// Смешать их значит поднять модель с окном в `slots` раз больше запрошенного и
// навсегда потерять предмет проверки.
func loadWantedPerSeqR869(r *http.Request, slots int) int {
	if slots <= 0 {
		slots = 1
	}
	body, _ := io.ReadAll(r.Body)
	if len(body) == 0 {
		return 0
	}
	var v struct {
		ContextPerSeq *int `json:"contextPerSeq"`
		ContextSize   *int `json:"contextSize"`
		NCtx          *int `json:"n_ctx"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return 0
	}
	switch {
	case v.ContextPerSeq != nil && *v.ContextPerSeq > 0:
		return *v.ContextPerSeq
	case v.ContextSize != nil && *v.ContextSize > 0:
		return *v.ContextSize / slots
	case v.NCtx != nil && *v.NCtx > 0:
		return *v.NCtx / slots
	}
	return 0
}

func writeJSONStatusR869(rw http.ResponseWriter, status int, v interface{}) {
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(status)
	_ = json.NewEncoder(rw).Encode(v)
}

// ——— стенд ———

type r869Harness struct {
	t       *testing.T
	ts      *httptest.Server
	px      *Proxy
	workers []*r869Worker
}

// newR869Harness — Proxy с указанными воркерами + seed телеметрии агентов.
//
// Телеметрия агента (GPU/VRAM/загруженные модели) в бою приходит POST'ом агента в
// `/api/v1/agents/...`, а не из `/api/models`; без неё кэш копий пуст и работают
// только «живые опросы». Стенд повторяет прод: агент уже отчитался.
func newR869Harness(t *testing.T, workers []*r869Worker, mutate ...func(*types.LoadBalancerConfig)) *r869Harness {
	t.Helper()
	// Стенд пиннит окружение, от которого зависят решения: ожидание авто-загрузки,
	// ожидание перезагрузки окна и ожидание слота в admission-очереди. Внешняя
	// среда (CI/шелл/контейнер) может выставить их в 0 («не ждать»), и тогда
	// сценарий проверял бы отказ вместо обслуживания: с LB_ADMISSION_WAIT_SEC=0
	// третий одновременный клиент получал «all backends busy» мгновенно, хотя
	// слот освобождается через миллисекунды.
	t.Setenv("LB_AUTO_LOAD_WAIT_SEC", "60")
	t.Setenv("LB_NCTX_RELOAD_WAIT_SEC", "60")
	t.Setenv("LB_ADMISSION_WAIT_SEC", "60")
	t.Setenv("LB_BACKEND_WAIT_SEC", "60")
	if getenvR869("R869_LOG") != "" {
		logger.Init("debug")
	}
	cfg := &types.LoadBalancerConfig{
		LoadBalancer: types.LoadBalancerSettings{
			Host: "127.0.0.1", Port: 0, APIPort: 0,
			StatePath: t.TempDir() + "/state.json",
		},
		Balancing: types.BalancingSettings{
			ModelAffinity:     true,
			SessionStickiness: true,
			RequestTimeout:    10,
			QueueMaxSize:      100,
			NCtxReload: types.NCtxReloadSettings{
				AutoReloadNCtx:       true,
				AutoReloadMaxNCtx:    262144,
				PreflightEnabled:     true,
				PreflightAsyncReload: true,
			},
		},
		API: types.APISettings{RateLimit: 1000, RateBurst: 1000},
	}
	for _, w := range workers {
		cfg.Backends = append(cfg.Backends, types.Backend{
			ID: w.id, Name: w.id, Host: "127.0.0.1", CppWorkerPort: w.port,
			Type: types.BackendTypeLlamaCpp, Weight: 1, MaxConcurrentReqs: 2,
			Status: types.StatusHealthy,
		})
	}
	for _, fn := range mutate {
		fn(cfg)
	}
	px := NewProxy(cfg)
	ts := httptest.NewServer(px)
	// preflight-диалог после reload дообслуживает запрос через СВОЮ поверхность
	// (self-proxy). Без этого адреса он уходит на LB_PORT (по умолчанию 18080) —
	// то есть в чужой процесс, и клиент получает «upstream answered HTTP 404»
	// после УСПЕШНОЙ перезагрузки. Стенд обязан указывать на себя.
	t.Setenv("LB_SELF_BASE_URL", ts.URL)
	h := &r869Harness{t: t, ts: ts, px: px, workers: workers}
	t.Cleanup(func() {
		ts.Close()
		_ = px.Shutdown(context.Background())
	})
	for _, w := range workers {
		h.seedAgentMetrics(w)
		// Каталог файлов на диске: без него «разместить на свободном узле» не
		// может отличить узел с файлом от узла без файла (в бою его обновляет
		// фоновый опрос, здесь — сразу, чтобы сценарий был детерминированным).
		px.refreshBackendModelCatalog(w.id)
	}
	return h
}

// seedAgentMetrics — то, что в бою присылает агент узла: GPU/VRAM, число слотов,
// список загруженных моделей (кэш выбора копии читает ИМЕННО его).
func (h *r869Harness) seedAgentMetrics(w *r869Worker) {
	if w.mem != nil {
		h.seedMemoryMetricsR907(w)
		return
	}
	w.mu.Lock()
	total, used := w.vramTotal, w.vramUsed
	w.mu.Unlock()
	if total == 0 {
		total = 24576
	}
	if used > total {
		used = total
	}
	loaded, _, perSeq := w.state()
	var loadedModels []types.LlamaCppModel
	if loaded {
		loadedModels = append(loadedModels, types.LlamaCppModel{
			Name: w.model, ContextLength: perSeq, ContextPerSeq: perSeq, Parallel: 1, MaxSlots: 1,
		})
	}
	h.px.metricsMgr.mu.Lock()
	h.px.metricsMgr.metrics[w.id] = &types.BackendMetrics{
		ID:  w.id,
		GPU: types.GPUMetrics{MemoryTotal: total, MemoryUsed: used, MemoryFree: total - used},
		Ollama: types.OllamaMetrics{
			MaxConcurrentRequests: 2,
		},
		LlamaCpp: types.LlamaCppMetrics{LoadedModels: loadedModels},
	}
	h.px.metricsMgr.mu.Unlock()
}

// waitSettled — дождаться, пока поллер отдаст `/api/models` каждого воркера.
//
// Без ожидания первый запрос иногда стартует до первого опроса, кэш копий пуст и
// сценарий проверяет не то поведение, которое задумано.
func (h *r869Harness) waitSettled() {
	h.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ok := true
		for _, w := range h.workers {
			if _, known := h.px.loadedPerSeqNCtxKnownR480(w.id, w.model); !known {
				ok = false
				break
			}
			if _, known := h.px.metricsMgr.SnapshotLlamaCppMetrics(w.id); !known {
				ok = false
				break
			}
		}
		if ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Logf("waitSettled: телеметрия неполная, продолжаем (сценарий может быть медленнее)")
}

type r869Resp struct {
	status int
	body   string
	lines  []string
	header http.Header
}

// chat — запрос клиента `/api/chat` через балансер.
func (h *r869Harness) chat(body string, headers map[string]string, timeout time.Duration) r869Resp {
	h.t.Helper()
	req, err := http.NewRequest(http.MethodPost, h.ts.URL+"/api/chat", strings.NewReader(body))
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return r869Resp{status: 0, body: "client error: " + err.Error()}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var lines []string
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	return r869Resp{status: resp.StatusCode, body: string(raw), lines: lines, header: resp.Header}
}

// r869ChatBody — тело запроса с окном num_ctx и (необязательным) большим промптом.
func r869ChatBody(model string, numCtx, fillerChars int) string {
	return r869ChatBodyStream(model, numCtx, fillerChars, true)
}

// r869ChatBodyStream — то же с явным stream (для не-стримингового пути Ollama).
func r869ChatBodyStream(model string, numCtx, fillerChars int, stream bool) string {
	content := "hello"
	if fillerChars > 0 {
		content = strings.Repeat("word ", fillerChars/5)
	}
	b, _ := json.Marshal(map[string]interface{}{
		"model":    model,
		"messages": []map[string]interface{}{{"role": "user", "content": content}},
		"stream":   stream,
		"options":  map[string]interface{}{"num_ctx": numCtx, "num_predict": 64},
	})
	return string(b)
}

// postOpenAI — POST на OpenAI-поверхность по указанному пути.
func (h *r869Harness) postOpenAI(path, body string, headers map[string]string, timeout time.Duration) r869Resp {
	h.t.Helper()
	req, err := http.NewRequest(http.MethodPost, h.ts.URL+path, strings.NewReader(body))
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return r869Resp{status: 0, body: "client error: " + err.Error()}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var lines []string
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	return r869Resp{status: resp.StatusCode, body: string(raw), lines: lines, header: resp.Header}
}

// chatOpenAI — запрос клиента `/v1/chat/completions` через балансер.
//
// OpenAI-поверхность — ДРУГОЙ код балансера: свой обработчик
// (handleOpenAIChatCompletions), свой выбор бэкенда
// (selectLlamaCppBackendForModelWithNCtx), свой preflight
// (runInferencePreflight) и свой транспорт (перевод Ollama↔OpenAI). Стенд обязан
// проходить и по ней: клиенты Cline/Roo/openai-python приходят именно сюда.
func (h *r869Harness) chatOpenAI(body string, headers map[string]string, timeout time.Duration) r869Resp {
	return h.postOpenAI("/v1/chat/completions", body, headers, timeout)
}

// r869GenerateBody — тело Ollama /api/generate: окно в options.num_ctx.
func r869GenerateBody(model string, numCtx, fillerChars int, stream bool) string {
	prompt := "hello"
	if fillerChars > 0 {
		prompt = strings.Repeat("word ", fillerChars/5)
	}
	b, _ := json.Marshal(map[string]interface{}{
		"model":   model,
		"prompt":  prompt,
		"stream":  stream,
		"options": map[string]interface{}{"num_ctx": numCtx, "num_predict": 64},
	})
	return string(b)
}

// generate — запрос клиента `/api/generate` через балансер.
func (h *r869Harness) generate(body string, headers map[string]string, timeout time.Duration) r869Resp {
	return h.postOpenAI("/api/generate", body, headers, timeout)
}

// r869OpenAIBody — тело OpenAI-запроса: окно передаётся top-level num_ctx.
func r869OpenAIBody(model string, numCtx, fillerChars int, stream bool) string {
	content := "hello"
	if fillerChars > 0 {
		content = strings.Repeat("word ", fillerChars/5)
	}
	b, _ := json.Marshal(map[string]interface{}{
		"model":       model,
		"messages":    []map[string]interface{}{{"role": "user", "content": content}},
		"stream":      stream,
		"num_ctx":     numCtx,
		"max_tokens":  64,
		"temperature": 0.1,
	})
	return string(b)
}

func getenvR869(name string) string { return os.Getenv(name) }
