package unimate

import (
	"testing"
	"time"
)

func testCatalog() *Catalog {
	return &Catalog{
		Version: 1,
		Engines: []EngineSpec{
			{
				ID: "mock-a", Kind: KindMotion, Protocol: ProtocolBuiltinMock,
				Enabled: &Switch{Set: true}, CancelGenerating: true,
				Models: []ModelSpec{
					{ID: "mock-walk", VRAMEstimateMB: 256, Formats: []string{"glb", "fbx", "png"}, Default: true, MaxFrames: 60, FPS: 30, License: "MIT (mock)"},
				},
			},
			{
				ID: "real-a", Kind: KindMotion, Protocol: ProtocolHTTPJSON,
				Endpoint: "http://127.0.0.1:18101", Enabled: &Switch{Set: true},
				CancelGenerating: true, TimeoutSec: 600,
				Models: []ModelSpec{
					{ID: "real-high", VRAMEstimateMB: 7000, Formats: []string{"glb", "fbx", "png"}, Default: true, MaxFrames: 60, FPS: 30, License: "CC BY-NC 4.0"},
					{ID: "real-low", VRAMEstimateMB: 1000, Formats: []string{"glb", "fbx", "png"}},
					{ID: "real-glb-only", VRAMEstimateMB: 100, Formats: []string{"glb"}},
				},
			},
			{
				ID: "off-high", Kind: KindMotion, Protocol: ProtocolHTTPJSON,
				Endpoint: "http://127.0.0.1:18102", Enabled: &Switch{Set: false},
				Models: []ModelSpec{{ID: "off-model", VRAMEstimateMB: 9000, Formats: []string{"glb"}}},
			},
		},
	}
}

func testRegistry(t *testing.T) *Registry {
	t.Helper()
	reg, err := NewRegistry(testCatalog(), Options{
		ArtifactsDir: t.TempDir(), MockSteps: 1, MockDelay: time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	return reg
}

func TestRegistryResolve_FourModelForms(t *testing.T) {
	reg := testRegistry(t)
	cases := []struct {
		name      string
		format    string
		model     string
		wantEng   string
		wantModel string
	}{
		{"empty = default first enabled", "", "", "mock-a", "mock-walk"},
		{"engine/model", "glb", "real-a/real-high", "real-a", "real-high"},
		{"bare model", "glb", "real-low", "real-a", "real-low"},
		{"engine id", "glb", "real-a", "real-a", "real-high"},
		{"glb+fbx uses fbx", "glb+fbx", "real-low", "real-a", "real-low"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, m, err := reg.Resolve(tc.format, tc.model)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if e.ID() != tc.wantEng || m.ID != tc.wantModel {
				t.Fatalf("Resolve = %s/%s, want %s/%s", e.ID(), m.ID, tc.wantEng, tc.wantModel)
			}
		})
	}
}

func TestRegistryResolve_Errors(t *testing.T) {
	reg := testRegistry(t)
	cases := []struct {
		name      string
		format    string
		model     string
		wantCode  string
		wantState int
	}{
		{"unknown model", "glb", "no-such-model", "model_unknown", 400},
		{"unknown engine", "glb", "no-such-engine/x", "model_unknown", 400},
		{"bad format", "obj", "", "bad_format", 400},
		{"unsupported fbx", "glb+fbx", "real-glb-only", "unsupported_format", 400},
		{"disabled engine not selected", "glb", "off-high/off-model", "model_unknown", 400},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := reg.Resolve(tc.format, tc.model)
			re, ok := err.(*ResolveError)
			if !ok {
				t.Fatalf("ошибка %T (%v), ожидался *ResolveError", err, err)
			}
			if re.Code != tc.wantCode || re.Status != tc.wantState {
				t.Fatalf("ResolveError = %d %s, want %d %s", re.Status, re.Code, tc.wantState, tc.wantCode)
			}
		})
	}
}

func TestRegistryCapabilities_VRAMMaxOnlyEnabled(t *testing.T) {
	reg := testRegistry(t)
	if got := reg.MaxVRAMEstimateMB(); got != 7000 {
		t.Fatalf("MaxVRAMEstimateMB = %d, want 7000 (off-high 9000 выключен)", got)
	}
	caps := reg.Capabilities()
	engines, _ := caps["engines"].([]map[string]any)
	if len(engines) != 3 {
		t.Fatalf("capabilities engines = %d, want 3 (2 enabled + 1 disabled)", len(engines))
	}
	foundDisabled := false
	for _, e := range engines {
		if e["id"] == "off-high" {
			foundDisabled = e["status"] == "disabled"
		}
	}
	if !foundDisabled {
		t.Fatal("выключенный движок потерян из capabilities")
	}
	if got := reg.Formats(); len(got) == 0 || got[0] != "glb" {
		t.Fatalf("Formats = %v", got)
	}
}

func TestLoadRegistry_EmptyPathBuiltin(t *testing.T) {
	reg, err := LoadRegistry("", Options{ArtifactsDir: t.TempDir(), MockSteps: 1, MockDelay: time.Millisecond})
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	if reg.Source() != "builtin" {
		t.Fatalf("source = %q, want builtin", reg.Source())
	}
	if len(reg.Engines()) != 1 || reg.Engines()[0].ID() != "mock-unimate" {
		t.Fatalf("встроенная синтетика не собрана: %v", reg.Engines())
	}
}
