// slices_test.go — R807 (2026-11-29): срезы лога прогона и журнала прогресса.
//
// ЗАЧЕМ. На странице «Обучение» был только процент; «как идёт» и «на чём упало»
// выяснялось через docker exec. Теперь воркер отдаёт хвост train.log и
// progress.jsonl, а тест держит границы: срез только по существующему заданию,
// ограниченный хвост, честный 404 когда файла ещё нет или хука нет вовсе.
package genapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ollama-loadbalancer/internal/genjob"
)

func sliceHandler(t *testing.T, runsDir string, withHooks bool) (http.Handler, genjob.Job) {
	t.Helper()
	store := genjob.NewStore(2)
	job, err := store.Create("train", "m", nil)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	cfg := Config{Prefix: "/api/train", Kind: "train", Token: "tok", Store: store}
	if withHooks {
		cfg.JobLog = func(id string) string { return filepath.Join(runsDir, id, "train.log") }
		cfg.JobProgress = func(id string) string { return filepath.Join(runsDir, id, "progress.jsonl") }
	}
	// Заглушка фабрики: срезы не запускают прогон.
	cfg.Factory = func(body map[string]any) (Spec, error) { return Spec{}, nil }
	return NewHandler(cfg), job
}

func doSlice(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-API-Token", "tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// TestR807_JobLogTail — хвост лога отдаётся, ?tail= ограничивает строки.
func TestR807_JobLogTail(t *testing.T) {
	dir := t.TempDir()
	h, job := sliceHandler(t, dir, true)
	jobDir := filepath.Join(dir, job.ID)
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "STAGE loading\nSTAGE training\nPROGRESS step=1/10 loss=1.0\nPROGRESS step=2/10 loss=0.9\n"
	if err := os.WriteFile(filepath.Join(jobDir, "train.log"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	code, body := doSlice(t, h, "/api/train/jobs/"+job.ID+"/log?tail=2")
	if code != http.StatusOK {
		t.Fatalf("status = %d: %s", code, body)
	}
	if strings.Contains(body, "STAGE loading") {
		t.Fatalf("tail=2 отдал больше строк, чем просили: %s", body)
	}
	if !strings.Contains(body, "step=2/10") || !strings.Contains(body, "step=1/10") {
		t.Fatalf("в хвосте нет последних строк прогресса: %s", body)
	}
}

// TestR807_JobProgressSlice — журнал прогресса отдаётся как строки JSON.
func TestR807_JobProgressSlice(t *testing.T) {
	dir := t.TempDir()
	h, job := sliceHandler(t, dir, true)
	jobDir := filepath.Join(dir, job.ID)
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := `{"step":1,"loss":1.0}` + "\n" + `{"step":2,"loss":0.5}` + "\n"
	if err := os.WriteFile(filepath.Join(jobDir, "progress.jsonl"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	code, body := doSlice(t, h, "/api/train/jobs/"+job.ID+"/progress")
	if code != http.StatusOK {
		t.Fatalf("status = %d: %s", code, body)
	}
	if !strings.Contains(body, `\"step\":2`) {
		t.Fatalf("нет последней строки прогресса: %s", body)
	}
}

// TestR807_SliceBoundaries — неизвестное задание, отсутствующий файл и воркер без
// хуков отвечают разными кодами, а не пустым текстом.
func TestR807_SliceBoundaries(t *testing.T) {
	dir := t.TempDir()
	h, job := sliceHandler(t, dir, true)

	if code, _ := doSlice(t, h, "/api/train/jobs/job-missing/log"); code != http.StatusNotFound {
		t.Fatalf("неизвестное задание: status = %d, ожидалось 404", code)
	}
	// Файла ещё нет (задание только создано) — это 404 slice_missing, а не 200 с "".
	if code, body := doSlice(t, h, "/api/train/jobs/"+job.ID+"/log"); code != http.StatusNotFound || !strings.Contains(body, "slice_missing") {
		t.Fatalf("нет файла: status=%d body=%s", code, body)
	}

	noHooks, job2 := sliceHandler(t, dir, false)
	if code, body := doSlice(t, noHooks, "/api/train/jobs/"+job2.ID+"/log"); code != http.StatusNotFound || !strings.Contains(body, "slice_unavailable") {
		t.Fatalf("без хука: status=%d body=%s", code, body)
	}
}
