// persist_test.go — R805 (2026-11-29): история заданий переживает перезапуск.
//
// ЖИВОЙ ФАКТ. После зависания машины Docker перезапустился, и страница
// «Обучение» в WebUI показала пустой список: задание отдавало 404, хотя адаптер,
// train.log и progress.jsonl лежали на томе. Оператор не мог ни увидеть, что было,
// ни забрать артефакт.
package genjob

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestR805_HistorySurvivesRestart — завершённое задание и его артефакты видны в
// новом хранилище на том же файле.
func TestR805_HistorySurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "jobs.json")

	first := NewStore(1)
	if err := first.AttachPersistence(path); err != nil {
		t.Fatalf("AttachPersistence: %v", err)
	}
	job, err := first.Create("train", "food-1.5b-v4", map[string]any{"steps": 2})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	first.Run(context.Background(), job.ID, func(_ context.Context, p *Progress) ([]Artifact, error) {
		p.Set(50, "training")
		return []Artifact{{Name: "run.json", Format: "json", Size: 42, Path: filepath.Join(dir, "run.json")}}, nil
	})

	if _, err := os.Stat(path); err != nil {
		t.Fatalf("файл истории не создан: %v", err)
	}

	second := NewStore(1)
	if err := second.AttachPersistence(path); err != nil {
		t.Fatalf("AttachPersistence (2): %v", err)
	}
	jobs := second.List()
	if len(jobs) != 1 {
		t.Fatalf("заданий после рестарта = %d, ожидалось 1", len(jobs))
	}
	got := jobs[0]
	if got.ID != job.ID || got.State != StateCompleted {
		t.Fatalf("задание не восстановлено: id=%q state=%q", got.ID, got.State)
	}
	if got.Progress != 100 {
		t.Errorf("прогресс = %d, ожидалось 100", got.Progress)
	}
	if len(got.Artifacts) != 1 || got.Artifacts[0].Name != "run.json" {
		t.Fatalf("артефакты потеряны: %+v", got.Artifacts)
	}
	// Путь артефакта нужен обработчику выдачи файла, но наружу не публикуется.
	if got.Artifacts[0].Path == "" {
		t.Fatal("путь артефакта не восстановлен — ссылка в WebUI отдала бы 404")
	}
}

// TestR805_InterruptedJobBecomesFailed — задание, которое осталось активным на
// момент падения, помечается failed (иначе вечно running и не даёт принять новое).
func TestR805_InterruptedJobBecomesFailed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "jobs.json")

	first := NewStore(1)
	if err := first.AttachPersistence(path); err != nil {
		t.Fatalf("AttachPersistence: %v", err)
	}
	job, err := first.Create("train", "m", nil)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Задание осталось queued: так выглядит падение ДО старта прогона.
	second := NewStore(1)
	if err := second.AttachPersistence(path); err != nil {
		t.Fatalf("AttachPersistence (2): %v", err)
	}
	got, ok := second.Get(job.ID)
	if !ok {
		t.Fatalf("задание %q исчезло после рестарта", job.ID)
	}
	if got.State != StateFailed {
		t.Fatalf("state = %q, ожидалось failed", got.State)
	}
	if !strings.Contains(got.Error, "R805") {
		t.Errorf("причина не названа: %q", got.Error)
	}
	if second.Active() != 0 {
		t.Errorf("активных заданий = %d, ожидалось 0 — слот должен освободиться", second.Active())
	}
}

// TestR805_MissingFileIsNotAnError — первый запуск: файла нет, это норма, и он
// появляется после любого изменения состояния.
func TestR805_MissingFileIsNotAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "jobs.json")
	s := NewStore(1)
	if err := s.AttachPersistence(path); err != nil {
		t.Fatalf("AttachPersistence на отсутствующем файле: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("файл истории не создан при первом запуске: %v", err)
	}
}
