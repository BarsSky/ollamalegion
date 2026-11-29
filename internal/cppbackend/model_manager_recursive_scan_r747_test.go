package cppbackend

import (
	"os"
	"path/filepath"
	"testing"
)

// R-Catalog (2026-11-28): модель в ПОДКАТАЛОГЕ обязана попадать в инвентарь.
//
// Живой дефект: скан читал только верхний уровень, поэтому обученная модель,
// положенная в models/qwen25-1.5b-food/, отсутствовала в /api/models/files —
// в WebUI она отображалась как загруженная, но с «Размер: -» и «Квантование: -»
// (эти поля приходят из инвентаря). Оператор лечил это копией файла в корень,
// то есть лишними гигабайтами на диске.
func TestScanModelsRecursiveR747(t *testing.T) {
	dir := t.TempDir()

	// Корневая модель — как раньше.
	if err := os.WriteFile(filepath.Join(dir, "root-model.gguf"), []byte("root"), 0644); err != nil {
		t.Fatalf("root model: %v", err)
	}
	// Модель в подкаталоге — ровно живой случай (обученная модель в своей папке).
	sub := filepath.Join(dir, "qwen25-1.5b-food")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sub, "food-1.5b-v2-f16.gguf"), []byte("trained"), 0644); err != nil {
		t.Fatalf("sub model: %v", err)
	}
	// Служебные каталоги: их GGUF не должен попадать в текстовый инвентарь.
	for _, skipped := range []string{"image", "media", "hf"} {
		p := filepath.Join(dir, skipped)
		if err := os.MkdirAll(p, 0755); err != nil {
			t.Fatalf("mkdir %s: %v", skipped, err)
		}
		if err := os.WriteFile(filepath.Join(p, skipped+"-model.gguf"), []byte("x"), 0644); err != nil {
			t.Fatalf("write %s: %v", skipped, err)
		}
	}

	mm := NewModelManager(dir, Config{})
	files, err := mm.ScanModels()
	if err != nil {
		t.Fatalf("ScanModels: %v", err)
	}

	names := map[string]string{} // filename → путь
	for _, f := range files {
		names[f.Filename] = f.Path
	}

	if _, ok := names["root-model.gguf"]; !ok {
		t.Errorf("корневая модель потерялась: %v", names)
	}
	path, ok := names["food-1.5b-v2-f16.gguf"]
	if !ok {
		t.Fatalf("модель в подкаталоге не попала в инвентарь: %v", names)
	}
	if want := filepath.Join(sub, "food-1.5b-v2-f16.gguf"); path != want {
		t.Errorf("путь модели = %q, ждали %q", path, want)
	}
	for _, skipped := range []string{"image", "media", "hf"} {
		if _, ok := names[skipped+"-model.gguf"]; ok {
			t.Errorf("GGUF из служебного каталога %s/ попал в текстовый инвентарь", skipped)
		}
	}
}
