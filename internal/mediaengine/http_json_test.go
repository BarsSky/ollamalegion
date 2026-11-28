package mediaengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ollama-loadbalancer/internal/genartifact"
)

// newTestHTTPEngine — движок по адресу тестового сервера.
func newTestHTTPEngine(t *testing.T, endpoint string, spec EngineSpec) *httpEngine {
	t.Helper()
	spec.ID = "test-engine"
	spec.Kind = KindAudio
	spec.Protocol = ProtocolHTTPJSON
	spec.Endpoint = endpoint
	if len(spec.Models) == 0 {
		spec.Models = []ModelSpec{{ID: "m", VRAMEstimateMB: 100, Formats: []string{"wav"}, Default: true}}
	}
	return newHTTPEngine(spec, Options{HTTPClient: &http.Client{}})
}

// TestHTTPGenerateHappyPath — поток прогресса и артефакт: главный сценарий, на
// котором держится вся фаза B1. Артефакт ищется НА ДИСКЕ, а не берётся из ответа.
func TestHTTPGenerateHappyPath(t *testing.T) {
	dir := t.TempDir()
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/generate" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("X-API-Token"); got != "secret" {
			t.Errorf("движок не получил токен: %q", got)
		}
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		outputDir, _ := gotBody["outputDir"].(string)
		if err := os.MkdirAll(outputDir, 0o755); err != nil {
			t.Errorf("каталог вывода: %v", err)
		}
		if _, err := genartifact.WriteWAV(outputDir, "output.wav"); err != nil {
			t.Errorf("запись артефакта: %v", err)
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprintln(w, `{"event":"progress","percent":30,"stage":"diffusion"}`)
		fmt.Fprintln(w, `{"event":"progress","percent":80,"stage":"vae"}`)
		fmt.Fprintln(w, `{"event":"done","artifacts":[{"name":"output.wav","format":"wav","bytes":1}]}`)
	}))
	defer srv.Close()

	t.Setenv("MEDIA_TEST_ENGINE_TOKEN", "secret")
	engine := newTestHTTPEngine(t, srv.URL, EngineSpec{TokenEnv: "MEDIA_TEST_ENGINE_TOKEN"})

	var progress []int
	arts, err := engine.Generate(context.Background(), Request{
		JobID: "job-1", Model: "m", Format: "wav", Steps: 2, OutputDir: dir,
		// Extra — «сырое» тело запроса: движок вправе понять свои поля сам.
		Extra: map[string]any{"format": "wav", "cfgScale": 7},
	}, func(percent int, _ string) { progress = append(progress, percent) })
	if err != nil {
		t.Fatalf("генерация: %v", err)
	}
	if len(progress) != 2 || progress[0] != 30 || progress[1] != 80 {
		t.Errorf("прогресс %v, ожидалось [30 80]", progress)
	}
	if len(arts) != 1 {
		t.Fatalf("артефактов %d, ожидался 1", len(arts))
	}
	// Размер берётся с диска: ответ движка (bytes: 1) не должен ему доверять.
	if arts[0].Size < 1000 {
		t.Errorf("размер %d — размер не с диска", arts[0].Size)
	}
	if arts[0].Path != filepath.Join(dir, "output.wav") {
		t.Errorf("путь %q", arts[0].Path)
	}
	if gotBody["jobId"] != "job-1" || gotBody["format"] != "wav" {
		t.Errorf("тело запроса движку: %v", gotBody)
	}
	if _, ok := gotBody["params"].(map[string]any); !ok {
		t.Errorf("исходное тело не передано движку (params): %v", gotBody)
	}
}

// TestHTTPGenerateSingleJSONObject — движку не обязательно уметь NDJSON:
// достаточно одного JSON-объекта. Это снижает порог входа для ACE-Step-адаптера
// (FastAPI/Gradio отвечают объектом), и воркер не должен требовать потока.
func TestHTTPGenerateSingleJSONObject(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		outputDir, _ := body["outputDir"].(string)
		_, _ = genartifact.WriteGLB(outputDir, "output.glb")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"artifacts":[{"name":"output.glb","format":"glb"}]}`)
	}))
	defer srv.Close()

	engine := newTestHTTPEngine(t, srv.URL, EngineSpec{})
	arts, err := engine.Generate(context.Background(), Request{
		JobID: "job-2", Model: "m", Format: "glb", OutputDir: dir,
	}, func(int, string) {})
	if err != nil {
		t.Fatalf("генерация: %v", err)
	}
	if len(arts) != 1 || arts[0].Format != "glb" {
		t.Fatalf("артефакты %+v", arts)
	}
}

func TestHTTPGenerateErrorEvent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"event":"progress","percent":10}`)
		fmt.Fprintln(w, `{"event":"error","code":"cuda_oom","message":"CUDA out of memory"}`)
	}))
	defer srv.Close()

	engine := newTestHTTPEngine(t, srv.URL, EngineSpec{})
	_, err := engine.Generate(context.Background(), Request{JobID: "j", Model: "m", Format: "wav", OutputDir: t.TempDir()},
		func(int, string) {})
	if err == nil {
		t.Fatal("ошибка движка не дошла до воркера")
	}
	if !strings.Contains(err.Error(), "cuda_oom") || !strings.Contains(err.Error(), "out of memory") {
		t.Errorf("ошибка потеряла код/текст движка: %v", err)
	}
}

// TestHTTPGenerateTruncated — поток закрылся без done: это НЕ успех и НЕ
// «частичный результат» (иначе клиент скачал бы обрезанный WAV).
func TestHTTPGenerateTruncated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"event":"progress","percent":50}`)
	}))
	defer srv.Close()

	engine := newTestHTTPEngine(t, srv.URL, EngineSpec{})
	_, err := engine.Generate(context.Background(), Request{JobID: "j", Model: "m", Format: "wav", OutputDir: t.TempDir()},
		func(int, string) {})
	if err == nil || !strings.Contains(err.Error(), "без события done") {
		t.Fatalf("ожидалась ошибка про оборванный поток, получено: %v", err)
	}
}

// TestHTTPGenerateMissingArtifact — движок сказал done, а файла нет. Воркер
// обязан это заметить: иначе в карточке задания будет артефакт-призрак.
func TestHTTPGenerateMissingArtifact(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"event":"done","artifacts":[{"name":"output.wav","format":"wav"}]}`)
	}))
	defer srv.Close()

	engine := newTestHTTPEngine(t, srv.URL, EngineSpec{})
	_, err := engine.Generate(context.Background(), Request{JobID: "j", Model: "m", Format: "wav", OutputDir: t.TempDir()},
		func(int, string) {})
	if err == nil || !strings.Contains(err.Error(), "не создал артефакт") {
		t.Fatalf("ожидалась ошибка про отсутствующий артефакт, получено: %v", err)
	}
}

func TestHTTPGenerateRejectsTraversalName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"event":"done","artifacts":[{"name":"../../etc/passwd","format":"wav"}]}`)
	}))
	defer srv.Close()

	engine := newTestHTTPEngine(t, srv.URL, EngineSpec{})
	_, err := engine.Generate(context.Background(), Request{JobID: "j", Model: "m", Format: "wav", OutputDir: t.TempDir()},
		func(int, string) {})
	if err == nil || !strings.Contains(err.Error(), "недопустимое имя") {
		t.Fatalf("ожидалась ошибка про имя артефакта, получено: %v", err)
	}
}

// TestHTTPGenerateCancel — отмена: задание получает ошибку контекста (state
// canceled, а не failed), а движку уходит вежливая просьба /cancel.
func TestHTTPGenerateCancel(t *testing.T) {
	var (
		mu      sync.Mutex
		cancels int
	)
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/generate":
			w.Header().Set("Content-Type", "application/x-ndjson")
			fmt.Fprintln(w, `{"event":"progress","percent":5}`)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(started)
			<-r.Context().Done() // движок «считает», пока клиент не разорвёт
		case "/cancel":
			mu.Lock()
			cancels++
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	engine := newTestHTTPEngine(t, srv.URL, EngineSpec{CancelGenerating: true})
	ctx, cancel := context.WithCancel(context.Background())
	progressed := make(chan struct{}, 1)
	go func() {
		<-started
		<-progressed
		cancel()
	}()
	errCh := make(chan error, 1)
	go func() {
		_, err := engine.Generate(ctx, Request{JobID: "job-cancel", Model: "m", Format: "wav", OutputDir: t.TempDir()},
			func(int, string) {
				select {
				case progressed <- struct{}{}:
				default:
				}
			})
		errCh <- err
	}()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ошибка %v, ожидалась context.Canceled (иначе задание станет failed)", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("генерация не прервалась по отмене контекста")
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := cancels
		mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			if n == 0 {
				t.Error("движку не ушёл /cancel (вежливая отмена не доставлена)")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestHTTPGenerateTimeout — у движка свой потолок прогона (timeoutSec). Истёк —
// это failed с внятным текстом, а не canceled: клиент должен понять, что дело в
// настройке времени, а не в его отмене.
func TestHTTPGenerateTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cancel" {
			w.WriteHeader(http.StatusOK)
			return
		}
		select {
		case <-time.After(3 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()

	engine := newTestHTTPEngine(t, srv.URL, EngineSpec{TimeoutSec: 1})
	start := time.Now()
	_, err := engine.Generate(context.Background(), Request{JobID: "j", Model: "m", Format: "wav", OutputDir: t.TempDir()},
		func(int, string) {})
	if err == nil || !strings.Contains(err.Error(), "timeoutSec") {
		t.Fatalf("ожидалась ошибка про timeoutSec, получено: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Errorf("таймаут сработал через %v — потолок прогона не применён", elapsed)
	}
}

// TestHTTPOutputDirMapping — движок в другом контейнере видит общий том под
// своим путём (outputDirEnv). В запрос должен уйти ЕГО путь, а не наш.
func TestHTTPOutputDirMapping(t *testing.T) {
	gotCh := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		dir, _ := body["outputDir"].(string)
		gotCh <- dir
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprintln(w, `{"event":"done","artifacts":[]}`)
	}))
	defer srv.Close()

	t.Setenv("MEDIA_TEST_OUTPUT_ROOT", "/engine/out")
	engine := newTestHTTPEngine(t, srv.URL, EngineSpec{OutputDirEnv: "MEDIA_TEST_OUTPUT_ROOT"})
	// Ошибка «done без артефактов» здесь ожидаема: проверяется поле запроса.
	_, _ = engine.Generate(context.Background(), Request{JobID: "job-7", Model: "m", Format: "wav", OutputDir: "/worker/out"},
		func(int, string) {})

	select {
	case got := <-gotCh:
		if want := "/engine/out/job-7"; got != want {
			t.Errorf("outputDir=%q, ожидалось %q (движок в Linux-контейнере, обратный слэш недопустим)", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("движок не получил запрос")
	}
}

func TestHTTPHealth(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/probe" {
			t.Errorf("health-проба пошла не туда: %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ok.Close()
	engine := newTestHTTPEngine(t, ok.URL, EngineSpec{HealthPath: "/probe"})
	if err := engine.Health(context.Background()); err != nil {
		t.Errorf("здоровый движок: %v", err)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer bad.Close()
	engine2 := newTestHTTPEngine(t, bad.URL, EngineSpec{})
	if err := engine2.Health(context.Background()); err == nil {
		t.Error("500 от движка не считается нездоровьем")
	}
}

// TestHTTPLoadUnload — 501 значит «движок не управляет жизненным циклом»: это
// ErrLifecycleUnsupported (ручка воркера ответит 501), а не ошибка обмена.
func TestHTTPLoadUnload(t *testing.T) {
	var (
		mu     sync.Mutex
		status = http.StatusOK
	)
	setStatus := func(code int) {
		mu.Lock()
		status = code
		mu.Unlock()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		code := status
		mu.Unlock()
		w.WriteHeader(code)
	}))
	defer srv.Close()
	engine := newTestHTTPEngine(t, srv.URL, EngineSpec{})

	if err := engine.Load(context.Background(), "m"); err != nil {
		t.Errorf("Load при 200: %v", err)
	}
	setStatus(http.StatusNotImplemented)
	if err := engine.Load(context.Background(), "m"); !errors.Is(err, ErrLifecycleUnsupported) {
		t.Errorf("Load при 501: %v, ожидалось ErrLifecycleUnsupported", err)
	}
	setStatus(http.StatusInternalServerError)
	if err := engine.Unload(context.Background(), "m"); err == nil || errors.Is(err, ErrLifecycleUnsupported) {
		t.Errorf("Unload при 500: %v, ожидалась настоящая ошибка", err)
	}
}

// TestHTTPGenerateBadStatus — не-200 от движка: текст ошибки должен попасть в
// задание (без него дебаг «почему failed» превращается в гадание).
func TestHTTPGenerateBadStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"detail":"model not loaded"}`)
	}))
	defer srv.Close()
	engine := newTestHTTPEngine(t, srv.URL, EngineSpec{})
	_, err := engine.Generate(context.Background(), Request{JobID: "j", Model: "m", Format: "wav", OutputDir: t.TempDir()},
		func(int, string) {})
	if err == nil || !strings.Contains(err.Error(), "model not loaded") {
		t.Fatalf("ожидалась ошибка с текстом движка, получено: %v", err)
	}
}
