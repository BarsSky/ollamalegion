// resume_r806_test.go — R806 (2026-11-29): продолжение прогона с чекпоинта.
//
// ЗАЧЕМ. Авария R803 стоила двух с половиной часов: прогон дошёл до 94% и умер
// вместе с машиной, адаптера не осталось. После R803 чекпоинт сохраняется, но
// уметь его только СЛИТЬ в базу — половина решения: расписание (LR-косинус) при
// продолжении должно идти от глобального шага, иначе прогон «начнёт» с высокой
// скоростью обучения заново и испортит уже обученный адаптер.
//
// Здесь проверяем разбор resumeFrom: путь проверяется до старта, шаг берётся из
// checkpoint.json (или из progress.jsonl, если чекпоинт потерялся), а неверные
// запросы отдают 400-причину, а не failed через час.
package trainrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// prepareResumeJob — каталог задания с адаптером, как его оставляет save_adapter.
func prepareResumeJob(t *testing.T, runsDir, jobID string, step int, withCheckpoint bool) {
	t.Helper()
	dir := filepath.Join(runsDir, jobID)
	if err := os.MkdirAll(filepath.Join(dir, "adapter"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "adapter", "adapter_config.json"), []byte(`{"r":16}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if withCheckpoint {
		raw := []byte(`{"step": ` + itoa(step) + `, "saved_at": "2026-11-29T14:52:27Z"}`)
		if err := os.WriteFile(filepath.Join(dir, "checkpoint.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// progress.jsonl пишется по каждому шагу и переживает аварию.
	lines := `{"step":1,"total":100,"percent":1}` + "\n" + `{"step":` + itoa(step) + `,"total":100,"percent":` + itoa(step) + `}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "progress.jsonl"), []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// TestR806_ResumeFromCheckpoint — resumeFrom разворачивается в путь адаптера и
// глобальный шаг; в argv уходят оба аргумента.
func TestR806_ResumeFromCheckpoint(t *testing.T) {
	s := testSettings(t)
	prepareResumeJob(t, s.RunsDir, "job-prev", 7141, true)

	opts, err := parseBody(s, map[string]any{
		"dataset":    "demo",
		"steps":      float64(7592),
		"resumeFrom": "job-prev",
	})
	if err != nil {
		t.Fatalf("parseBody: %v", err)
	}
	if opts.StartStep != 7141 {
		t.Fatalf("StartStep = %d, ожидалось 7141", opts.StartStep)
	}
	wantAdapter := filepath.Join(s.RunsDir, "job-prev", "adapter")
	if opts.ResumeAdapter != wantAdapter {
		t.Fatalf("ResumeAdapter = %q, ожидалось %q", opts.ResumeAdapter, wantAdapter)
	}
	joined := strings.Join(Argv(s, opts, "/app/data/train/job-x"), " ")
	for _, want := range []string{"--resume-adapter " + wantAdapter, "--start-step 7141"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("в argv нет %q: %s", want, joined)
		}
	}
}

// TestR806_ResumeFallsBackToProgressLog — checkpoint.json потерялся, но журнал
// прогресса остался: шаг всё равно известен.
func TestR806_ResumeFallsBackToProgressLog(t *testing.T) {
	s := testSettings(t)
	prepareResumeJob(t, s.RunsDir, "job-nochk", 1200, false)

	opts, err := parseBody(s, map[string]any{"dataset": "demo", "steps": float64(2000), "resumeFrom": "job-nochk"})
	if err != nil {
		t.Fatalf("parseBody: %v", err)
	}
	if opts.StartStep != 1200 {
		t.Fatalf("StartStep = %d, ожидалось 1200 (из progress.jsonl)", opts.StartStep)
	}
}

// TestR806_ResumeWithoutAdapterIsClearError — продолжать нечем: 400 с путём.
func TestR806_ResumeWithoutAdapterIsClearError(t *testing.T) {
	s := testSettings(t)
	_, err := parseBody(s, map[string]any{"dataset": "demo", "steps": float64(100), "resumeFrom": "job-missing"})
	if err == nil {
		t.Fatal("ожидалась ошибка: задания с адаптером нет")
	}
	if !strings.Contains(err.Error(), "adapter") {
		t.Fatalf("ошибка не называет причину: %v", err)
	}
}

// TestR806_ResumeRejectsPathAndFinishedRun — путь вместо id и «уже всё пройдено»
// отклоняются до старта.
func TestR806_ResumeRejectsPathAndFinishedRun(t *testing.T) {
	s := testSettings(t)
	prepareResumeJob(t, s.RunsDir, "job-done", 500, true)

	if _, err := parseBody(s, map[string]any{"dataset": "demo", "steps": float64(100), "resumeFrom": "../etc"}); err == nil {
		t.Fatal("путь вместо id задания принят — это выход за каталог прогонов")
	}
	if _, err := parseBody(s, map[string]any{"dataset": "demo", "steps": float64(500), "resumeFrom": "job-done"}); err == nil {
		t.Fatal("продолжение при startStep >= steps принято: продолжать нечего")
	}
}

// TestR806_NoResumeIsPlainRun — без resumeFrom прогон обычный (флаги пустые).
func TestR806_NoResumeIsPlainRun(t *testing.T) {
	s := testSettings(t)
	opts, err := parseBody(s, map[string]any{"dataset": "demo", "steps": float64(10)})
	if err != nil {
		t.Fatalf("parseBody: %v", err)
	}
	if opts.ResumeAdapter != "" || opts.StartStep != 0 {
		t.Fatalf("resume протёк в обычный прогон: adapter=%q step=%d", opts.ResumeAdapter, opts.StartStep)
	}
}
