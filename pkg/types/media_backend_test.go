// media_backend_test.go — R-Media (2026-11-25): базовые утверждения типа
// media_gen и его порта.
//
// Проверяем ровно те места, где «новый тип» ломался у image_cpp:
// молчаливая нормализация в Ollama, резолв движка, порт и API-стиль.
package types

import "testing"

func TestMediaBackendType_Basics(t *testing.T) {
	if got := BackendTypeMedia.Label(); got != "media" {
		t.Errorf("Label = %q, want media", got)
	}
	if got := BackendTypeMedia.Emoji(); got == "" || got == "❓" {
		t.Errorf("Emoji = %q, want осмысленный символ", got)
	}
	if got := ResolveEngine(EngineAuto, BackendTypeMedia); got != EngineMedia {
		t.Errorf("ResolveEngine(media_gen) = %q, want %q", got, EngineMedia)
	}
	if got := EngineMedia.ToBackendType(); got != BackendTypeMedia {
		t.Errorf("EngineMedia.ToBackendType() = %q, want %q", got, BackendTypeMedia)
	}
	if got := (&Backend{Type: BackendTypeMedia}).EffectiveAPIStyle(); got != APIStyleOpenAICompatible {
		t.Errorf("EffectiveAPIStyle(media_gen) = %q, want %q", got, APIStyleOpenAICompatible)
	}
}

func TestMediaBackendType_AllowedInAllModes(t *testing.T) {
	// R112: режим не ограничивает тип. Если media_gen выпадет из
	// allModeBackendTypes, регистрация начнёт получать 400 «not allowed in
	// operating mode» — ровно та ловушка, ради которой набор один.
	for mode := range ModeBackendTypes {
		if !IsModeCompatibleWithBackendType(mode, BackendTypeMedia) {
			t.Errorf("media_gen не разрешён в режиме %q", mode)
		}
	}
	found := false
	for _, bt := range AllBackendTypes() {
		if bt == BackendTypeMedia {
			found = true
		}
	}
	if !found {
		t.Fatal("media_gen отсутствует в AllBackendTypes")
	}
}

func TestEffectiveMediaPort(t *testing.T) {
	cases := []struct {
		name string
		b    *Backend
		want int
	}{
		{"nil", nil, DefaultMediaWorkerPort},
		{"пусто", &Backend{}, DefaultMediaWorkerPort},
		{"явный", &Backend{MediaPort: 19096}, 19096},
		// CppWorkerPort НЕ является fallback'ом: 18092 — порт llama.cpp.
		{"cppWorkerPort не влияет", &Backend{CppWorkerPort: 18092}, DefaultMediaWorkerPort},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.b.EffectiveMediaPort(); got != tc.want {
				t.Errorf("EffectiveMediaPort() = %d, want %d", got, tc.want)
			}
		})
	}
}
