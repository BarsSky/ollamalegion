//go:build llama_stub

// config_downloads_r863_test.go — R863: загрузки не пишутся в слой контейнера.
//
// Живой дефект (Windows, Docker Desktop): filesDir загрузок по умолчанию был
// "./downloads" внутри контейнера. Файл модели на 16 ГБ оставался в vhdx после
// удаления, и освободить место можно было только сжатием виртуального диска.
// Модели при этом лежали на bind-томе — то есть место «не возвращалось» именно
// из-за временных загрузок в слое.
package cppbackend

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestR863_ResolveDownloadsDir — приоритет путей.
func TestR863_ResolveDownloadsDir(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{"не задан → на том же томе, что модели", Config{ModelsDir: "/app/models"}, filepath.Join("/app/models", ".downloads")},
		{"исторический дефолт считается «не задан»", Config{ModelsDir: "/app/models", DownloadsDir: "./downloads"}, filepath.Join("/app/models", ".downloads")},
		{"явный абсолютный путь уважается", Config{ModelsDir: "/app/models", DownloadsDir: "/fast-disk/dl"}, "/fast-disk/dl"},
		{"пустой modelsDir — прежнее поведение", Config{}, "./downloads"},
	}
	for _, tc := range cases {
		if got := tc.cfg.ResolveDownloadsDir(); got != tc.want {
			t.Errorf("%s: ResolveDownloadsDir() = %q, ожидалось %q", tc.name, got, tc.want)
		}
	}
}

// TestR863_ScanSkipsDownloads — каталог загрузок не попадает в инвентарь.
//
// Иначе незавершённая загрузка (.download) и её каталог выглядят как модели:
// оператор видел «модель без файла», а скан читал многогигабайтные куски.
func TestR863_ScanSkipsDownloads(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".downloads", "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(dir, ".downloads", "partial.gguf"),
		filepath.Join(dir, ".downloads", "partial.gguf.download"),
		filepath.Join(dir, ".downloads", "nested", "deep.gguf"),
		filepath.Join(dir, "real.gguf"),
	} {
		if err := os.WriteFile(p, []byte("dummy"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mm := NewModelManager(dir, Config{ModelsDir: dir})
	models, err := mm.ScanModels()
	if err != nil {
		t.Fatalf("ScanModels: %v", err)
	}
	for _, m := range models {
		if strings.Contains(filepath.ToSlash(m.Path), "/.downloads/") {
			t.Fatalf("каталог загрузок попал в инвентарь: %+v", m)
		}
	}
}
