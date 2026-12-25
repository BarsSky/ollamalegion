package balancer

// model_missing_failover_r1121_test.go — R1121 (2026-12-25): «модели нет на этом
// узле» — это не окончательный ответ, если файл модели есть на другом узле.
//
// ЖИВАЯ НЕДОРАБОТКА (архив 2026-12-25, запрос к Nemotron):
//   - выбор привёл на HOST-RTX-1, где файла модели нет (каталог этого узла мог
//     быть ещё не опрошен, поэтому R757 не сработал до загрузки);
//   - гейт автозагрузки получил `model not found in ./models` и отдал клиенту
//     терминальный 404, хотя nodes_with_file=[cppworker-gpu, WIN-I9].
//
// ПРАВИЛО. Если worker ответил «модели нет», а каталог другого узла подтверждает
// файл модели, балансер обязан сразу перейти на такой узел и повторить
// загрузку/запрос. 404 допустим только когда файла нет ни на одном узле или
// все узлы с файлом недоступны. Ошибка «модели нет» НЕ делает узел unhealthy:
// здоровье узла и наличие файла — разные факты.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

const (
	r1121Model       = "r1121-model"
	r1121BadBackend  = "bad-no-file"
	r1121GoodBackend = "good-file"
)

// r1121Worker — минимальный cppworker: умеет отдавать состояние модели,
// принимать load и отвечать на inference. hasFile=false воспроизводит узел, где
// загрузка честно возвращает 404 «model not found in ./models».
type r1121Worker struct {
	srv     *httptest.Server
	hasFile bool
	loaded  atomic.Bool
}

func newR1121Worker(t *testing.T, hasFile bool) *r1121Worker {
	t.Helper()
	w := &r1121Worker{hasFile: hasFile}
	w.srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/version", "/health", "/api/info", "/api/gpu":
			_, _ = rw.Write([]byte(`{"version":"test","status":"ok"}`))
		case "/api/models", "/api/tags":
			if w.loaded.Load() {
				_, _ = rw.Write([]byte(`{"count":1,"models":[{"name":"` + r1121Model + `","state":"loaded","context_size":32768,"context_per_seq":32768}]}`))
			} else {
				_, _ = rw.Write([]byte(`{"count":0,"models":[]}`))
			}
		case "/api/models/files":
			if w.hasFile {
				_, _ = rw.Write([]byte(`{"files":[{"name":"` + r1121Model + `.gguf","size":1024}]}`))
			} else {
				_, _ = rw.Write([]byte(`{"files":[]}`))
			}
		case "/api/models/load", "/api/models/load-with-params":
			if !w.hasFile {
				rw.WriteHeader(http.StatusNotFound)
				_, _ = rw.Write([]byte(`{"error":"model \"` + r1121Model + `\" not found in ./models"}`))
				return
			}
			w.loaded.Store(true)
			_, _ = rw.Write([]byte(`{"status":"loaded","name":"` + r1121Model + `"}`))
		case "/api/models/load/progress":
			if w.hasFile && w.loaded.Load() {
				_, _ = rw.Write([]byte(`{"state":"loaded","name":"` + r1121Model + `"}`))
			} else if !w.hasFile {
				_, _ = rw.Write([]byte(`{"state":"failed","error":"model \"` + r1121Model + `\" not found in ./models"}`))
			} else {
				_, _ = rw.Write([]byte(`{"state":"loading","name":"` + r1121Model + `"}`))
			}
		case "/api/chat":
			if !w.loaded.Load() {
				rw.WriteHeader(http.StatusNotFound)
				_, _ = rw.Write([]byte(`{"error":"model not loaded"}`))
				return
			}
			_, _ = rw.Write([]byte(`{"model":"` + r1121Model + `","message":{"role":"assistant","content":"ok-r1121"},"done":true}`))
		case "/api/generate":
			if !w.loaded.Load() {
				rw.WriteHeader(http.StatusNotFound)
				_, _ = rw.Write([]byte(`{"error":"model not loaded"}`))
				return
			}
			_, _ = rw.Write([]byte(`{"model":"` + r1121Model + `","response":"ok-r1121","done":true}`))
		default:
			rw.WriteHeader(http.StatusNotFound)
			_, _ = rw.Write([]byte(`{"error":"not found"}`))
		}
	}))
	t.Cleanup(w.srv.Close)
	return w
}

// r1121Proxy — два llama.cpp-узла: bad без файла и good с файлом. Каталог bad
// намеренно НЕ опрошен: именно это состояние воспроизводит исходный архив, где
// R757 до загрузки не мог доказать отсутствие файла.
func r1121Proxy(t *testing.T) (*Proxy, *r1121Worker, *r1121Worker) {
	t.Helper()
	t.Setenv("LB_MODEL_CATALOG_REFRESH_SEC", "0")
	t.Setenv("LB_AUTO_LOAD_WAIT_SEC", "5")
	t.Setenv("LB_PREFLIGHT_EXACT_TOKENS", "0")

	bad := newR1121Worker(t, false)
	good := newR1121Worker(t, true)
	badHost, badPort := hostPort(bad.srv.URL)
	goodHost, goodPort := hostPort(good.srv.URL)

	cfg := &types.LoadBalancerConfig{
		LoadBalancer:          types.LoadBalancerSettings{Host: "0.0.0.0", Port: 18080, APIPort: 18081},
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{},
		Backends: []types.Backend{
			{ID: r1121BadBackend, Host: badHost, CppWorkerPort: badPort,
				Status: types.StatusHealthy, Type: types.BackendTypeLlamaCpp, MaxConcurrentReqs: 2},
			{ID: r1121GoodBackend, Host: goodHost, CppWorkerPort: goodPort,
				Status: types.StatusHealthy, Type: types.BackendTypeLlamaCpp, MaxConcurrentReqs: 2},
		},
		Balancing: types.BalancingSettings{
			ModelAffinity: true, SessionStickiness: true, OperatingMode: "standard",
			RequestTimeout: 20, FirstByteTimeout: 20, StreamingIdleTimeout: 20,
			QueueMaxSize: 100, SessionTTL: 900,
		},
		Resources: types.ResourceLimits{
			GPU:    types.GPULimits{MaxUsagePercent: 95, MaxVRAMUsagePercent: 95},
			CPU:    types.CPULimits{MaxUsagePercent: 95},
			Disk:   types.DiskLimits{MinFreeMB: 0},
			Memory: types.MemoryLimits{MaxUsagePercent: 95},
		},
	}
	p := newProxyWithCleanup(t, cfg)
	p.lbAutoLoadAsync = true
	p.lbAutoLoadWait = 5 * time.Second
	// Каталог: файл подтверждён только на good; bad — «неизвестно».
	catalogStoreR552(p, r1121GoodBackend, []string{r1121Model + ".gguf"}, "")
	return p, bad, good
}

// TestR1121_EnsureLoadMovesToFileNode — handler-путь: worker ответил «модели
// нет», а на соседнем узле файл есть — загружаем там, а не отдаём ошибку.
func TestR1121_EnsureLoadMovesToFileNode(t *testing.T) {
	p, bad, good := r1121Proxy(t)

	got, err := p.llamaCppRouter.ensureModelLoadedWithFailover(r1121BadBackend, r1121Model, warmupOptions{})
	if err != nil {
		t.Fatalf("failover после «model not found» не сработал: %v", err)
	}
	if got != r1121GoodBackend {
		t.Fatalf("выбран бэкенд %q, ожидался узел с файлом %q", got, r1121GoodBackend)
	}
	if !good.loaded.Load() {
		t.Fatal("на узле с файлом загрузка не была инициирована")
	}
	_ = bad
}

// r1121PinnedChat — generic /api/chat с сессией, привязанной к bad-no-file.
// Каталог bad не опрошен, поэтому R757 до загрузки не срабатывает.
func r1121PinnedChat(t *testing.T, p *Proxy) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"model":"` + r1121Model + `","messages":[{"role":"user","content":"hi"}],"stream":false}`

	probe := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(body))
	probe.Header.Set("Content-Type", "application/json")
	probe.Header.Set("X-Session-ID", "r1121-dev-subagent")
	probe.Header.Set("User-Agent", "r1121-test")
	clientName := p.getClientName(probe)
	sid := p.getSessionIDWithModel(probe, clientName, r1121Model)
	p.sessionMgr.SetWithProtocol(sid, r1121BadBackend, r1121Model, clientName, "10.0.0.9", "r1121-test", RequestProtocol("/api/chat"))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Session-ID", "r1121-dev-subagent")
	req.Header.Set("User-Agent", "r1121-test")
	req.RemoteAddr = "10.0.0.9:12345"
	p.ServeHTTP(rec, req)
	return rec
}

// TestR1121_GenericChatMovesToFileNode — generic /api/chat: сессия привязана к
// узлу без файла, его каталог ещё не опрошен (R757 до загрузки не срабатывает).
// После 404 от worker'а запрос обязан уехать на узел с файлом и вернуть 200.
func TestR1121_GenericChatMovesToFileNode(t *testing.T) {
	p, _, good := r1121Proxy(t)
	rec := r1121PinnedChat(t, p)

	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d, ожидался 200 после переезда на узел с файлом; body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("ответ не JSON: %v; body=%s", err, rec.Body.String())
	}
	if msg, _ := resp["message"].(map[string]interface{}); msg == nil || msg["content"] != "ok-r1121" {
		t.Fatalf("ответ пришёл не с узла с файлом: %v", resp)
	}
	if !good.loaded.Load() {
		t.Fatal("узел с файлом не был загружен")
	}
	if st, ok := p.GetBackendSnapshot(r1121BadBackend); !ok || st.Status != types.StatusHealthy {
		t.Fatal("«модели нет на узле» пометило здоровый узел как unhealthy (R341/R1121)")
	}
}

// TestR1121_FileNodeBusyIsRetryable503 — файл есть на другом узле, но у него
// нет свободного слота. Это не «модели нет»: нельзя отдавать терминальный 404,
// клиент должен получить 503 с Retry-After и списком узлов с файлом.
func TestR1121_FileNodeBusyIsRetryable503(t *testing.T) {
	p, _, good := r1121Proxy(t)
	// Занимаем оба слота файлового узла до прихода запроса.
	st := p.backends[r1121GoodBackend]
	st.mu.Lock()
	st.ActiveReqs = 2
	st.mu.Unlock()
	_ = good

	rec := r1121PinnedChat(t, p)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("HTTP %d, ожидался retryable 503 при занятом файловом узле; body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Retry-After"); got != "5" {
		t.Fatalf("Retry-After=%q, ожидалось 5", got)
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("ответ не JSON: %v", err)
	}
	if resp["code"] != "model_file_node_unavailable" {
		t.Fatalf("code=%v, ожидался model_file_node_unavailable; body=%s", resp["code"], rec.Body.String())
	}
}
