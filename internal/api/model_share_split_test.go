// model_share_split_test.go — R868: многотомный перенос split GGUF.
//
// ЖИВОЙ ДЕФЕКТ, который ловят тесты: перенос текстовой модели качал ОДИН файл
// (первую часть split-модели), отчёт был зелёным, а на приёмнике лежала модель,
// которую llama.cpp не может загрузить. Здесь проверяется весь контракт:
// манифест состава → части по одной → сверка состава после импорта, а также
// отказы: неполный источник и старый воркер-источник без манифеста.
package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"ollama-loadbalancer/internal/balancer"
	"ollama-loadbalancer/pkg/types"
)

// splitMockPart — часть, которую мок отдаёт на /api/models/export?part=N.
type splitMockPart struct {
	Name string
	Data []byte
}

// splitShareMockWorker — мок воркера R868: манифест, части, приём импорта.
//
// На приёмнике манифест собирается из ФАКТИЧЕСКИ принятых файлов: так сверка
// «сколько доехало» проверяет реальные импорты, а не намерение теста.
type splitShareMockWorker struct {
	srv           *httptest.Server
	headFilename  string
	parts         []splitMockPart
	importOrder   []string
	imported      map[string][]byte
	exportContent []byte
	mu            sync.Mutex
	totalParts    int // для манифеста: сколько частей ДОЛЖНО быть (0 = len(parts))
	manifestHTTP  int // 0 = 200, иначе этот код (старый воркер)
	exportCalls   int
	importCount   int
}

func newSplitShareMockWorker(t *testing.T, parts []splitMockPart) *splitShareMockWorker {
	t.Helper()
	w := &splitShareMockWorker{parts: parts, imported: map[string][]byte{}}
	w.srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/models/export/manifest":
			w.mu.Lock()
			status := w.manifestHTTP
			w.mu.Unlock()
			if status != 0 {
				writeJSONBody(rw, status, map[string]any{"error": "no manifest", "code": "model_not_found"})
				return
			}
			w.writeManifest(rw)
		case r.URL.Path == "/api/models/export":
			w.mu.Lock()
			w.exportCalls++
			parts := append([]splitMockPart{}, w.parts...)
			head := w.headFilename
			content := w.exportContent
			w.mu.Unlock()
			rawPart := r.URL.Query().Get("part")
			if rawPart == "" {
				if content == nil {
					writeJSONBody(rw, http.StatusConflict, map[string]any{"code": "split_model_requires_part"})
					return
				}
				rw.Header().Set("X-Model-Filename", head)
				rw.Header().Set("Content-Length", strconv.Itoa(len(content)))
				if r.Method != http.MethodHead {
					_, _ = rw.Write(content)
				}
				return
			}
			n, err := strconv.Atoi(rawPart)
			if err != nil || n < 1 || n > len(parts) {
				writeJSONBody(rw, http.StatusNotFound, map[string]any{"code": "invalid_part"})
				return
			}
			p := parts[n-1]
			rw.Header().Set("X-Model-Filename", p.Name)
			rw.Header().Set("X-Model-Part", strconv.Itoa(n))
			rw.Header().Set("X-Model-Parts", strconv.Itoa(len(parts)))
			rw.Header().Set("Content-Length", strconv.Itoa(len(p.Data)))
			if r.Method != http.MethodHead {
				_, _ = rw.Write(p.Data)
			}
		case r.URL.Path == "/api/models/import" && r.Method == http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			name := r.URL.Query().Get("filename")
			w.mu.Lock()
			w.imported[name] = body
			w.importOrder = append(w.importOrder, name)
			w.importCount++
			w.mu.Unlock()
			writeJSONBody(rw, http.StatusOK, map[string]any{"filename": name, "sizeBytes": len(body)})
		case r.URL.Path == "/api/models/files":
			w.mu.Lock()
			files := make([]map[string]any, 0, len(w.parts)+len(w.imported))
			for _, p := range w.parts {
				files = append(files, map[string]any{"filename": p.Name, "sizeBytes": len(p.Data)})
			}
			for _, name := range w.importOrder {
				files = append(files, map[string]any{"filename": name, "sizeBytes": len(w.imported[name])})
			}
			w.mu.Unlock()
			writeJSONBody(rw, http.StatusOK, map[string]any{"files": files})
		default:
			writeJSONBody(rw, http.StatusNotFound, map[string]any{"error": "unexpected path: " + r.URL.Path})
		}
	}))
	t.Cleanup(w.srv.Close)
	return w
}

func (w *splitShareMockWorker) writeManifest(rw http.ResponseWriter) {
	w.mu.Lock()
	defer w.mu.Unlock()
	list := make([]map[string]any, 0)
	var total int64
	if len(w.parts) > 0 {
		for i, p := range w.parts {
			list = append(list, map[string]any{
				"name": p.Name, "index": i + 1, "sizeBytes": len(p.Data),
			})
			total += int64(len(p.Data))
		}
	} else {
		for _, name := range w.importOrder {
			data := w.imported[name]
			list = append(list, map[string]any{
				"name": name, "index": len(list) + 1, "sizeBytes": len(data),
			})
			total += int64(len(data))
		}
	}
	want := w.totalParts
	if want <= 0 {
		want = len(list)
	}
	complete := len(list) == want
	writeJSONBody(rw, http.StatusOK, map[string]any{
		"name":       firstPartName(list),
		"model":      "split-model.gguf",
		"split":      true,
		"complete":   complete,
		"fileCount":  want,
		"totalBytes": total,
		"parts":      list,
	})
}

func firstPartName(parts []map[string]any) string {
	if len(parts) == 0 {
		return "split-model-00001-of-00002.gguf"
	}
	name, _ := parts[0]["name"].(string)
	return name
}

func (w *splitShareMockWorker) port(t *testing.T) int {
	t.Helper()
	var port int
	if _, err := fmt.Sscanf(strings.TrimPrefix(w.srv.URL, "http://127.0.0.1:"), "%d", &port); err != nil {
		t.Fatalf("parse mock port from %s: %v", w.srv.URL, err)
	}
	return port
}

func (w *splitShareMockWorker) received() (map[string][]byte, []string, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[string][]byte, len(w.imported))
	for k, v := range w.imported {
		out[k] = append([]byte{}, v...)
	}
	return out, append([]string{}, w.importOrder...), w.exportCalls
}

// newSplitShareTestServer — балансер с теми же двумя llama_cpp-узлами, что и
// в model_share_test.go, но собранный из произвольных портов моков R868.
func newSplitShareTestServer(t *testing.T, srcPort, dstPort int) *httptest.Server {
	t.Helper()
	config := &types.LoadBalancerConfig{
		LoadBalancer: types.LoadBalancerSettings{Host: "localhost", Port: 8080, APIPort: 8081},
		Backends: []types.Backend{
			{ID: "src", Name: "source", Host: "127.0.0.1", CppWorkerPort: srcPort,
				Type: types.BackendTypeLlamaCpp, Weight: 1, MaxConcurrentReqs: 10, Status: types.StatusHealthy},
			{ID: "dst", Name: "target", Host: "127.0.0.1", CppWorkerPort: dstPort,
				Type: types.BackendTypeLlamaCpp, Weight: 1, MaxConcurrentReqs: 10, Status: types.StatusHealthy},
		},
		Balancing: types.BalancingSettings{HealthCheckInterval: 10,
			MetricsInterval: 5, RequestTimeout: 30, QueueMaxSize: 100},
		API:  types.APISettings{RateLimit: 500, RateBurst: 1000},
		Auth: types.AuthConfig{Enabled: false},
	}
	proxy := balancer.NewProxy(config)
	server := NewServer(proxy, config, balancer.NewHealthChecker(proxy, 10*time.Second, 3))
	ts := httptest.NewServer(server)
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = proxy.Shutdown(context.Background()) })
	return ts
}

func TestModelShare_API_SplitModelPartsTransferred(t *testing.T) {
	src := newSplitShareMockWorker(t, []splitMockPart{
		{Name: "split-model-00001-of-00002.gguf", Data: bytesRepeat("A", 120)},
		{Name: "split-model-00002-of-00002.gguf", Data: bytesRepeat("B", 180)},
	})
	dst := newSplitShareMockWorker(t, nil)
	ts := newSplitShareTestServer(t, src.port(t), dst.port(t))

	code, job := startShare(t, ts, `{"source":"src","model":"split-model","targets":["dst"]}`)
	if code != http.StatusAccepted {
		t.Fatalf("POST share: status=%d body=%v", code, job)
	}
	job = waitShare(t, ts, fmt.Sprint(job["id"]))
	if state, _ := job["state"].(string); state != shareStateDone {
		t.Fatalf("state=%v error=%v, want done", job["state"], job["error"])
	}
	target := firstTarget(t, job)
	if got, _ := target["filesCopied"].(float64); got != 2 {
		t.Errorf("filesCopied=%v, want 2", target["filesCopied"])
	}
	if got, _ := target["totalFiles"].(float64); got != 2 {
		t.Errorf("totalFiles=%v, want 2", target["totalFiles"])
	}
	if got, _ := target["bytes"].(float64); got != 300 {
		t.Errorf("bytes=%v, want 300 (сумма частей)", target["bytes"])
	}

	received, order, _ := dst.received()
	if len(received) != 2 || len(order) != 2 {
		t.Fatalf("принято файлов=%d/%d, want 2/2 (%v)", len(received), len(order), order)
	}
	if string(received["split-model-00001-of-00002.gguf"]) != string(bytesRepeat("A", 120)) {
		t.Errorf("часть 1 на приёмнике отличается")
	}
	if string(received["split-model-00002-of-00002.gguf"]) != string(bytesRepeat("B", 180)) {
		t.Errorf("часть 2 на приёмнике отличается")
	}
	if _, _, srcExports := src.received(); srcExports != 2 {
		t.Errorf("экспортов источника=%d, want 2", srcExports)
	}
}

func TestModelShare_API_SplitIncompleteSourceStops(t *testing.T) {
	src := newSplitShareMockWorker(t, []splitMockPart{
		{Name: "split-model-00001-of-00002.gguf", Data: bytesRepeat("A", 64)},
	})
	src.totalParts = 2 // манифест: ожидалось две части, на диске одна
	dst := newSplitShareMockWorker(t, nil)
	ts := newSplitShareTestServer(t, src.port(t), dst.port(t))

	code, body := startShare(t, ts, `{"source":"src","model":"split-model","targets":["dst"]}`)
	if code != http.StatusAccepted {
		t.Fatalf("POST share: status=%d", code)
	}
	job := waitShare(t, ts, fmt.Sprint(body["id"]))
	if state, _ := job["state"].(string); state != shareStateFailed {
		t.Fatalf("state=%v, want failed (неполный источник)", job["state"])
	}
	if _, _, exports := src.received(); exports != 0 {
		t.Errorf("экспортов=%d, want 0: неполную модель качать нельзя", exports)
	}
}

func TestModelShare_API_SplitOldSourceRefused(t *testing.T) {
	src := newSplitShareMockWorker(t, nil)
	src.manifestHTTP = http.StatusNotFound // старый образ: манифеста нет
	src.headFilename = "split-model-00001-of-00002.gguf"
	src.exportContent = bytesRepeat("A", 32)
	dst := newSplitShareMockWorker(t, nil)
	ts := newSplitShareTestServer(t, src.port(t), dst.port(t))

	code, body := startShare(t, ts, `{"source":"src","model":"split-model","targets":["dst"]}`)
	if code != http.StatusAccepted {
		t.Fatalf("POST share: status=%d", code)
	}
	job := waitShare(t, ts, fmt.Sprint(body["id"]))
	if state, _ := job["state"].(string); state != shareStateFailed {
		t.Fatalf("state=%v, want failed (старый источник)", job["state"])
	}
	msg, _ := job["error"].(string)
	if !strings.Contains(msg, "R868") {
		t.Errorf("причина не называет старый источник: %q", msg)
	}
	received, _, _ := dst.received()
	if len(received) != 0 {
		t.Errorf("на приёмник уехало %d файлов, want 0", len(received))
	}
}

// bytesRepeat — bytes.Repeat без импорта bytes в этом файле (тест читается
// проще, чем обёртка ради одной функции).
func bytesRepeat(s string, n int) []byte {
	out := make([]byte, 0, len(s)*n)
	for i := 0; i < n; i++ {
		out = append(out, s...)
	}
	return out
}
