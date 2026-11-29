// resumable_r807_test.go — R807 (2026-11-29): какие задания предлагать для
// «Продолжить с».
//
// Критерий обязан совпадать с тем, что проверит resolveResume: иначе страница
// покажет задание в списке, а постановка вернёт 400 «продолжать нечем».
package trainrun

import (
	"os"
	"path/filepath"
	"testing"
)

// TestR807_ResumableListRequiresCheckpointAndAdapter — в список попадают только
// задания, у которых есть И чекпоинт с шагом, И адаптер.
func TestR807_ResumableListRequiresCheckpointAndAdapter(t *testing.T) {
	runs := t.TempDir()
	// годное задание
	prepareResumeJob(t, runs, "job-good", 7141, true)
	// без адаптера
	if err := os.MkdirAll(filepath.Join(runs, "job-noadapter"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runs, "job-noadapter", "checkpoint.json"), []byte(`{"step":10}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// без шага (нет ни checkpoint.json, ни progress.jsonl)
	if err := os.MkdirAll(filepath.Join(runs, "job-nostep", "adapter"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runs, "job-nostep", "adapter", "adapter_config.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}

	list := ResumableRuns(runs, 20)
	if len(list) != 1 {
		t.Fatalf("в списке %d заданий, ожидалось 1: %+v", len(list), list)
	}
	if list[0]["id"] != "job-good" {
		t.Fatalf("в списке %q, ожидалось job-good", list[0]["id"])
	}
	if list[0]["step"] != 7141 {
		t.Fatalf("шаг = %v, ожидалось 7141", list[0]["step"])
	}
}

// TestR807_ResumableListIsBounded — список ограничен, свежие (больший шаг) первыми.
func TestR807_ResumableListIsBounded(t *testing.T) {
	runs := t.TempDir()
	for _, step := range []int{100, 9000, 500} {
		prepareResumeJob(t, runs, "job-"+itoa(step), step, true)
	}
	list := ResumableRuns(runs, 2)
	if len(list) != 2 {
		t.Fatalf("в списке %d, ожидалось 2 (limit)", len(list))
	}
	if list[0]["step"] != 9000 {
		t.Fatalf("первым ожидался шаг 9000, получено %v", list[0]["step"])
	}
}

// TestR807_ResumableListOnMissingDir — нет каталога прогонов: пустой список, не паника.
func TestR807_ResumableListOnMissingDir(t *testing.T) {
	if got := ResumableRuns(filepath.Join(t.TempDir(), "nope"), 5); len(got) != 0 {
		t.Fatalf("ожидался пустой список, получено %+v", got)
	}
}
