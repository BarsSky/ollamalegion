package unimate

import (
	"os"
	"strings"
	"testing"
)

func TestParseCatalog_SampleConfigIsValid(t *testing.T) {
	t.Setenv("UNIMATE_ENGINE_ENABLED", "false")
	t.Setenv("UNIMATE_MOCK_ENABLED", "true")
	body, err := os.ReadFile("../../config/unimate-catalog.json")
	if err != nil {
		t.Fatalf("чтение config/unimate-catalog.json: %v", err)
	}
	cat, err := ParseCatalog(body)
	if err != nil {
		t.Fatalf("боевой каталог невалиден: %v", err)
	}
	if len(cat.Engines) < 2 {
		t.Fatalf("в каталоге %d движков, ожидались mock + UniMate", len(cat.Engines))
	}
	if !cat.Engines[0].EnabledValue() {
		t.Fatal("mock-unimate должен быть включён по умолчанию (синтетика для проверок)")
	}
	if cat.Engines[1].EnabledValue() {
		t.Fatal("unimate-uniml3d по умолчанию выключен: образ и веса ставятся отдельно")
	}
}

func TestParseCatalog_UnknownFieldFails(t *testing.T) {
	body := []byte(`{"engines":[{"id":"e","kind":"motion","protocol":"builtin_mock",
		"models":[{"id":"m","vramEstimateMb":100,"formats":["glb"]}]}]}`)
	if _, err := ParseCatalog(body); err == nil || !strings.Contains(err.Error(), "vramEstimateMb") {
		t.Fatalf("опечатка в поле каталога не стала ошибкой: %v", err)
	}
}

func TestParseCatalog_CollectsAllProblems(t *testing.T) {
	body := []byte(`{"engines":[
	  {"id":"dup","kind":"audio","protocol":"http_json","enabled":false,
	   "models":[{"id":"same","vramMb":0,"formats":["exe"]}]},
	  {"id":"dup","kind":"motion","protocol":"http_json","enabled":false,
	   "models":[{"id":"same","vramMb":100,"formats":["glb"]}]},
	  {"id":"mock","kind":"motion","protocol":"builtin_mock","enabled":false,"models":[
	     {"id":"m2","vramMb":100,"formats":["mp4"],"source":{"repo":"a/b"}}]}
	]}`)
	_, err := ParseCatalog(body)
	if err == nil {
		t.Fatal("невалидный каталог принят")
	}
	text := err.Error()
	for _, want := range []string{
		"все движки выключены", "id повторяется", "для http_json нужен endpoint",
		"kind \"audio\"", "vramMb должен быть > 0", "формат \"exe\"",
		"уже есть у движка", "пишет только glb/fbx/png", "у синтетики не может быть источника",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("в ошибке нет %q:\n%s", want, text)
		}
	}
}

func TestParseCatalog_EnabledEnvSwitch(t *testing.T) {
	t.Setenv("UNIMATE_TEST_MOTION_ENABLED", "yes")
	body := []byte(`{"engines":[{"id":"mock","kind":"motion","protocol":"builtin_mock",
		"enabled":"${UNIMATE_TEST_MOTION_ENABLED:-false}",
		"models":[{"id":"m","vramMb":100,"formats":["glb"]}]}]}`)
	cat, err := ParseCatalog(body)
	if err != nil {
		t.Fatalf("ParseCatalog: %v", err)
	}
	if !cat.Engines[0].EnabledValue() {
		t.Fatal("enabled=${VAR} не раскрылся")
	}
}

func TestNormalizeRequestFormat(t *testing.T) {
	cases := map[string][]string{
		"":        {"glb"},
		"glb":     {"glb"},
		"glb+fbx": {"glb", "fbx"},
		"fbx+glb": {"glb", "fbx"},
	}
	for in, want := range cases {
		_, got, ok := NormalizeRequestFormat(in)
		if !ok || strings.Join(got, "+") != strings.Join(want, "+") {
			t.Errorf("NormalizeRequestFormat(%q) = %v,%v; want %v", in, got, ok, want)
		}
	}
	if _, _, ok := NormalizeRequestFormat("obj"); ok {
		t.Error("obj принят как формат анимации")
	}
}
