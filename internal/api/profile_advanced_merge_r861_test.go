//go:build llama_stub

// profile_advanced_merge_r861_test.go — R861 (2026-12-07).
//
// Мерж профиля для расширенных параметров llama.cpp. Класс дефекта, который
// здесь закрыт, уже случался с contextPerSeq/enableReasoning (R119, R83/v62):
// поле принимается с HTTP 200, но в сохранённый профиль не попадает — UI
// показывает настройку, а загрузка идёт без неё.
package api

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func r861IntPtr(v int) *int       { return &v }
func r861StrPtr(v string) *string { return &v }

// TestR861_MergeProfileUpdate_KeepsAdvancedWhenNotSent — PATCH-like: тело без
// advanced не обнуляет сохранённые настройки.
func TestR861_MergeProfileUpdate_KeepsAdvancedWhenNotSent(t *testing.T) {
	existing := types.LlamaCppModelProfile{
		ContextLength: 32768,
		Advanced:      &types.LlamaAdvanced{NUbatch: r861IntPtr(256)},
	}
	out := mergeProfileUpdate(existing, types.LlamaCppModelProfile{ContextLength: 65536}, profilePresence{})
	if out.ContextLength != 65536 {
		t.Fatalf("contextLength = %d, want 65536", out.ContextLength)
	}
	if out.Advanced == nil || out.Advanced.NUbatch == nil || *out.Advanced.NUbatch != 256 {
		t.Fatalf("advanced потерян при частичном обновлении: %#v", out.Advanced)
	}
}

// TestR861_MergeProfileUpdate_ReplacesAdvanced — присланный объект заменяет
// прежний целиком (снять одну настройку можно только так).
func TestR861_MergeProfileUpdate_ReplacesAdvanced(t *testing.T) {
	existing := types.LlamaCppModelProfile{
		Advanced: &types.LlamaAdvanced{NUbatch: r861IntPtr(256), LoadMode: r861StrPtr("mmap")},
	}
	update := types.LlamaCppModelProfile{
		Advanced: &types.LlamaAdvanced{NUbatch: r861IntPtr(512)},
	}
	out := mergeProfileUpdate(existing, update, profilePresence{})
	if out.Advanced == nil || out.Advanced.NUbatch == nil || *out.Advanced.NUbatch != 512 {
		t.Fatalf("n_ubatch не обновился: %#v", out.Advanced)
	}
	if out.Advanced.LoadMode != nil {
		t.Fatalf("load_mode должен был исчезнуть при замене, got %q", *out.Advanced.LoadMode)
	}
	// Профиль-источник не мутирован.
	if *existing.Advanced.NUbatch != 256 {
		t.Fatalf("существующий профиль мутирован: %d", *existing.Advanced.NUbatch)
	}
}

// TestR861_MergeProfileUpdate_ExplicitEmptyClears — {} = снять все расширенные
// настройки (вернуть дефолты cppworker). Явное действие оператора.
func TestR861_MergeProfileUpdate_ExplicitEmptyClears(t *testing.T) {
	existing := types.LlamaCppModelProfile{
		Advanced: &types.LlamaAdvanced{NUbatch: r861IntPtr(256)},
	}
	out := mergeProfileUpdate(existing, types.LlamaCppModelProfile{Advanced: &types.LlamaAdvanced{}}, profilePresence{})
	if out.Advanced != nil {
		t.Fatalf("{} должен снимать advanced, got %#v", out.Advanced)
	}
}
