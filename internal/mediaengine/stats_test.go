package mediaengine

// stats_test.go — R-Media (2026-11-27): счётчики прогонов по движкам.
//
// ПРОВЕРЯЕТСЯ СКВОЗЬ Factory: счётчик обязан расти от РЕАЛЬНОГО прогона задания, а
// не от вызова вспомогательной функции. Иначе «забыли учесть» выглядело бы как
// «движок не падает», и метрика была бы зелёной при полностью сломанном движке.
//
// Второе утверждение — разделение кодов: отмена по контексту (canceled) и таймаут
// НЕ смешиваются с отказом движка (cuda_oom). В одной колонке «отказы» они
// показали бы виноватым движок, которого никто не ронял.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ollama-loadbalancer/internal/genjob"
)

// okEngineServer — фейковый http_json-движок: успех пишет файл нужного формата,
// отказ отдаётся событием error с кодом (как у настоящих адаптеров).
func okEngineServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return
		}
		if r.URL.Path != "/generate" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Format    string `json:"format"`
			OutputDir string `json:"outputDir"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("движок не разобрал тело: %v", err)
			return
		}
		name := "output." + req.Format
		if err := os.MkdirAll(req.OutputDir, 0o755); err != nil {
			t.Errorf("движок: каталог: %v", err)
			return
		}
		body := append([]byte("RIFF"), make([]byte, 120)...)
		if err := os.WriteFile(filepath.Join(req.OutputDir, name), body, 0o644); err != nil {
			t.Errorf("движок: файл: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(`{"event":"done","artifacts":[{"name":"` + name + `","format":"` + req.Format + `"}]}` + "\n"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// failEngineServer — движок, который всегда отвечает отказом с кодом.
func failEngineServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/generate" {
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(`{"event":"error","code":"cuda_oom","message":"CUDA out of memory"}` + "\n"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// registryWithEngine — реестр из временного каталога с одним http_json-движком.
func registryWithEngine(t *testing.T, endpoint string) *Registry {
	t.Helper()
	dir := t.TempDir()
	cat := `{"version":1,"engines":[{"id":"probe","kind":"audio","protocol":"http_json",` +
		`"endpoint":"` + endpoint + `","timeoutSec":30,` +
		`"models":[{"id":"probe-model","vramMb":1000,"formats":["wav"],"default":true}]}]}`
	path := filepath.Join(dir, "catalog.json")
	if err := os.WriteFile(path, []byte(cat), 0o644); err != nil {
		t.Fatalf("каталог: %v", err)
	}
	reg, err := LoadRegistry(path, Options{ArtifactsDir: dir, MockSteps: 1, MockDelay: time.Millisecond})
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	return reg
}

// runJob — провести одно задание через Factory (как это делает genapi).
func runJob(t *testing.T, reg *Registry, id string) error {
	t.Helper()
	spec, err := reg.Factory()(map[string]any{"format": "wav", "steps": 1})
	if err != nil {
		t.Fatalf("factory: %v", err)
	}
	job := &genjob.Job{ID: id, Kind: "media"}
	_, err = spec.Work(job)(context.Background(), &genjob.Progress{})
	return err
}

func TestRunStats_CountsRunsAndFailures(t *testing.T) {
	reg := registryWithEngine(t, okEngineServer(t).URL)

	if err := runJob(t, reg, "job-stats-ok"); err != nil {
		t.Fatalf("успешный прогон: %v", err)
	}
	stats := reg.RunStats("probe")
	if stats.Runs != 1 {
		t.Fatalf("Runs = %d, want 1", stats.Runs)
	}
	if stats.Failed != 0 {
		t.Fatalf("Failed = %d, want 0 (прогон успешный)", stats.Failed)
	}
	if stats.AvgMs < 0 || stats.LastMs < 0 {
		t.Fatalf("время отрицательное: %+v", stats)
	}
	if stats.LastAt == "" {
		t.Fatal("LastAt пуст: оператор не увидит, когда движок последний раз работал")
	}
}

func TestRunStats_FailureCodeAndCounters(t *testing.T) {
	reg := registryWithEngine(t, failEngineServer(t).URL)

	if err := runJob(t, reg, "job-stats-fail"); err == nil {
		t.Fatal("ожидалась ошибка движка")
	}
	stats := reg.RunStats("probe")
	if stats.Runs != 1 || stats.Failed != 1 {
		t.Fatalf("Runs/Failed = %d/%d, want 1/1", stats.Runs, stats.Failed)
	}
	if stats.LastCode != "cuda_oom" {
		t.Fatalf("LastCode = %q, want cuda_oom (код обязан доехать до метрики)", stats.LastCode)
	}
}

func TestRunStats_UnknownEngineIsZero(t *testing.T) {
	reg := registryWithEngine(t, "http://127.0.0.1:1")
	stats := reg.RunStats("нет-такого")
	if stats.Runs != 0 || stats.Failed != 0 || stats.LastAt != "" {
		t.Fatalf("неизвестный движок: %+v", stats)
	}
	var nilReg *Registry
	if got := nilReg.RunStats("x"); got.Runs != 0 {
		t.Fatalf("nil-реестр: %+v", got)
	}
}

func TestCodeOf(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"свой код", newEngineError("e", "cuda_oom", "нет памяти"), "cuda_oom"},
		{"без кода", newEngineError("e", "", "просто текст"), "error"},
		{"отмена", context.Canceled, "canceled"},
		{"таймаут", context.DeadlineExceeded, "timeout"},
		{"обёрнутая отмена", wrappedCancel{}, "canceled"},
	}
	for _, c := range cases {
		if got := CodeOf(c.err); got != c.want {
			t.Errorf("%s: CodeOf = %q, want %q", c.name, got, c.want)
		}
	}
}

// wrappedCancel — ошибка, оборачивающая context.Canceled (errors.Is должен работать).
type wrappedCancel struct{}

func (wrappedCancel) Error() string { return "обёрнутая отмена" }
func (wrappedCancel) Unwrap() error { return context.Canceled }
