package cppbackend

// hf_move_atomic_r876_test.go — R876 (2026-12-11): модель публикуется атомарно.
//
// ЖИВОЙ ДЕФЕКТ: R66.3 копировал temp → /app/models/<name>.gguf напрямую, и пока
// 7.7 ГБ копировались минутами, сканер считал файл «resized», балансер запускал
// авто-загрузку, а llama.cpp читал заголовок с тензорами, которых в файле ещё
// не было: tensor 'blk.39…' data is not within the file bounds.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestR876_MoveTempToFinalPublishesAtomically(t *testing.T) {
	dir := t.TempDir()
	tmpPath := filepath.Join(dir, "Ternary-Bonsai.gguf.download")
	finalPath := filepath.Join(dir, "Ternary-Bonsai.gguf")
	const payload = "GGUF-payload-876"
	if err := os.WriteFile(tmpPath, []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}

	d := &HuggingFaceDownloader{}
	if err := d.moveTempToFinal(tmpPath, finalPath, nil); err != nil {
		t.Fatalf("moveTempToFinal: %v", err)
	}

	got, err := os.ReadFile(finalPath)
	if err != nil {
		t.Fatalf("финального файла нет: %v", err)
	}
	if string(got) != payload {
		t.Fatalf("content = %q, want %q", got, payload)
	}
	// Промежуточный .incoming не должен оставаться: иначе он попадёт в orphan-отчёт.
	if _, err := os.Stat(finalPath + ".incoming"); !os.IsNotExist(err) {
		t.Fatalf(".incoming остался после публикации: %v", err)
	}
	// Temp убран.
	if _, err := os.Stat(tmpPath); !os.IsNotExist(err) {
		t.Fatalf("temp остался после публикации: %v", err)
	}
}
