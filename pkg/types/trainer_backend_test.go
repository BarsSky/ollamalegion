// trainer_backend_test.go — R853 (2026-12-04): базовые утверждения типа
// trainer и его порта.
//
// Проверяем ровно те места, где «новый тип» ломался у image_cpp и media_gen:
// молчаливая нормализация в Ollama, резолв движка, порт, API-стиль и состав
// разрешённых типов по режимам.
package types

import "testing"

func TestTrainerBackendType_Basics(t *testing.T) {
	if got := BackendTypeTrainer.Label(); got != "trainer" {
		t.Errorf("Label = %q, want trainer", got)
	}
	if got := BackendTypeTrainer.Emoji(); got == "" || got == "❓" {
		t.Errorf("Emoji = %q, want осмысленный символ", got)
	}
	if got := ResolveEngine(EngineAuto, BackendTypeTrainer); got != EngineTrainer {
		t.Errorf("ResolveEngine(trainer) = %q, want %q", got, EngineTrainer)
	}
	if got := EngineTrainer.ToBackendType(); got != BackendTypeTrainer {
		t.Errorf("EngineTrainer.ToBackendType() = %q, want %q", got, BackendTypeTrainer)
	}
	if got := (&Backend{Type: BackendTypeTrainer}).EffectiveAPIStyle(); got != APIStyleOpenAICompatible {
		t.Errorf("EffectiveAPIStyle(trainer) = %q, want %q", got, APIStyleOpenAICompatible)
	}
}

func TestTrainerBackendType_AllowedInAllModes(t *testing.T) {
	// Если trainer выпадет из allModeBackendTypes, саморегистрация начнёт
	// получать 400 «not allowed in operating mode» — та же ловушка, что была
	// у image_cpp/media_gen.
	for mode := range ModeBackendTypes {
		if !IsModeCompatibleWithBackendType(mode, BackendTypeTrainer) {
			t.Errorf("trainer не разрешён в режиме %q", mode)
		}
	}
	found := false
	for _, bt := range AllBackendTypes() {
		if bt == BackendTypeTrainer {
			found = true
		}
	}
	if !found {
		t.Fatal("trainer отсутствует в AllBackendTypes")
	}
}

func TestEffectiveTrainerPort(t *testing.T) {
	cases := []struct {
		name string
		b    *Backend
		want int
	}{
		{"nil", nil, DefaultTrainerPort},
		{"пусто", &Backend{}, DefaultTrainerPort},
		{"явный", &Backend{TrainerPort: 19097}, 19097},
		// CppWorkerPort НЕ является fallback'ом: 18092 — порт llama.cpp.
		{"cppWorkerPort не влияет", &Backend{CppWorkerPort: 18092}, DefaultTrainerPort},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.b.EffectiveTrainerPort(); got != tc.want {
				t.Errorf("EffectiveTrainerPort() = %d, want %d", got, tc.want)
			}
		})
	}
}
