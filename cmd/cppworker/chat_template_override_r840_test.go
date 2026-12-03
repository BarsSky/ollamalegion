// chat_template_override_r840_test.go — R840 (2026-12-03): подменный chat-шаблон
// для A/B «выравнивание пустого блока <think> в истории».
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Нет переменной — шаблон из GGUF (пустая строка), прежнее поведение.
func TestR840_NoEnvNoOverride(t *testing.T) {
	t.Setenv("CPPWORKER_CHAT_TEMPLATE_OVERRIDE_FILE", "")
	if got := chatTemplateOverrideR840(); got != "" {
		t.Fatalf("без env вернулся шаблон: %q", got[:minIntR840(len(got), 40)])
	}
}

// Файл задан — возвращается его содержимое; после изменения файла кэш обновляется.
func TestR840_FileReadAndReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tpl.jinja")
	if err := os.WriteFile(path, []byte("FIRST"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CPPWORKER_CHAT_TEMPLATE_OVERRIDE_FILE", path)
	if got := chatTemplateOverrideR840(); got != "FIRST" {
		t.Fatalf("got %q, ожидалось FIRST", got)
	}
	// Меняем файл и mtime — кэш должен перечитаться (A/B без рестарта).
	if err := os.WriteFile(path, []byte("SECOND"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := chatTemplateOverrideR840(); got != "SECOND" {
		t.Fatalf("кэш не перечитан: %q", got)
	}
}

// Файла нет — пустая строка (шаблон из GGUF), без паники.
func TestR840_MissingFileFallsBack(t *testing.T) {
	t.Setenv("CPPWORKER_CHAT_TEMPLATE_OVERRIDE_FILE", filepath.Join(t.TempDir(), "absent.jinja"))
	if got := chatTemplateOverrideR840(); got != "" {
		t.Fatalf("при отсутствующем файле вернулся шаблон: %q", got)
	}
}

// Пустой файл — тоже фолбэк.
func TestR840_EmptyFileFallsBack(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "empty.jinja")
	if err := os.WriteFile(path, []byte("   \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CPPWORKER_CHAT_TEMPLATE_OVERRIDE_FILE", path)
	if got := chatTemplateOverrideR840(); got != "" {
		t.Fatalf("пустой файл не должен подменять шаблон: %q", got)
	}
}

// Проводка: все точки нативного рендера берут шаблон из одного источника.
func TestR840_Wiring(t *testing.T) {
	for _, file := range []string{
		"handlers_chat_prompt.go",
		"tools_stream_reasoning.go",
		"template_tools.go",
		"generate_chat_template.go",
	} {
		src := mustReadSourceR831(t, file)
		if !strings.Contains(src, "chatTemplateOverrideR840()") {
			t.Fatalf("%s: нативный рендер не использует подменный шаблон", file)
		}
		// Литерал "" в этих вызовах означал бы «всегда шаблон из GGUF».
		if strings.Contains(src, `safeApplyChatTemplateWithThinking(modelName, "",`) {
			t.Fatalf("%s: остался вызов с пустым override", file)
		}
	}
}

func minIntR840(a, b int) int {
	if a < b {
		return a
	}
	return b
}
