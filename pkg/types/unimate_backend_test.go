package types

import "testing"

func TestUnimateBackendType_Basics(t *testing.T) {
	if got := BackendTypeUnimate.Label(); got != "unimate" {
		t.Errorf("Label = %q, want unimate", got)
	}
	if got := BackendTypeUnimate.Emoji(); got == "" || got == "❓" {
		t.Errorf("Emoji = %q", got)
	}
	if got := ResolveEngine(EngineAuto, BackendTypeUnimate); got != EngineUnimate {
		t.Errorf("ResolveEngine(unimate) = %q, want EngineUnimate", got)
	}
	if got := EngineUnimate.ToBackendType(); got != BackendTypeUnimate {
		t.Errorf("EngineUnimate.ToBackendType() = %q", got)
	}
	if got := (&Backend{Type: BackendTypeUnimate}).EffectiveAPIStyle(); got != APIStyleOpenAICompatible {
		t.Errorf("EffectiveAPIStyle(unimate) = %q, want openai-compatible", got)
	}
}

func TestUnimateBackendType_AllowedInAllModes(t *testing.T) {
	for mode := range ModeBackendTypes {
		if !IsModeCompatibleWithBackendType(mode, BackendTypeUnimate) {
			t.Errorf("unimate не разрешён в режиме %q", mode)
		}
	}
	found := false
	for _, bt := range AllBackendTypes() {
		if bt == BackendTypeUnimate {
			found = true
		}
	}
	if !found {
		t.Fatal("unimate отсутствует в AllBackendTypes")
	}
}

func TestEffectiveUnimatePort(t *testing.T) {
	cases := []struct {
		name string
		b    *Backend
		want int
	}{
		{"nil", nil, DefaultUnimateWorkerPort},
		{"пусто", &Backend{}, DefaultUnimateWorkerPort},
		{"явный", &Backend{UnimatePort: 19100}, 19100},
		{"cppWorkerPort не влияет", &Backend{CppWorkerPort: 18092}, DefaultUnimateWorkerPort},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.b.EffectiveUnimatePort(); got != tc.want {
				t.Errorf("EffectiveUnimatePort() = %d, want %d", got, tc.want)
			}
		})
	}
	if DefaultUnimateWorkerPort != 18100 || DefaultUnimateEnginePort != 18101 {
		t.Fatalf("порты = %d/%d, want 18100/18101", DefaultUnimateWorkerPort, DefaultUnimateEnginePort)
	}
}
