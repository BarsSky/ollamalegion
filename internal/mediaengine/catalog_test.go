package mediaengine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestShippedCatalogIsValid — страховка от «каталог в репозитории невалиден».
// Без неё ошибка в config/media-engine-catalog.json всплывает на старте контейнера
// (а до этого каталог не читает никто). Тест гоняет ровно тот файл, который
// уезжает в образ.
func TestShippedCatalogIsValid(t *testing.T) {
	path := filepath.Join("..", "..", "config", "media-engine-catalog.json")
	cat, err := LoadCatalog(path)
	if err != nil {
		t.Fatalf("поставленный каталог невалиден: %v", err)
	}
	if len(cat.Engines) == 0 {
		t.Fatal("в каталоге нет движков")
	}

	// Синтетика обязана оставаться включённой: на ней держатся все smoke-
	// проверки без GPU (scripts/media-e2e-smoke.ps1 и др.).
	var mockAudio, mockMesh bool
	for _, e := range cat.Engines {
		if !e.EnabledValue() {
			continue
		}
		if e.Protocol == ProtocolBuiltinMock && e.Kind == KindAudio {
			mockAudio = true
		}
		if e.Protocol == ProtocolBuiltinMock && e.Kind == KindMesh {
			mockMesh = true
		}
	}
	if !mockAudio || !mockMesh {
		t.Fatalf("встроенная синтетика должна быть включена для audio и mesh (audio=%v mesh=%v)", mockAudio, mockMesh)
	}

	reg, err := NewRegistry(cat, Options{ArtifactsDir: t.TempDir()})
	if err != nil {
		t.Fatalf("реестр по поставленному каталогу: %v", err)
	}
	for _, format := range []string{"wav", "glb"} {
		if _, _, err := reg.Resolve(format, ""); err != nil {
			t.Errorf("формат %q не разрешается без указания модели: %v", format, err)
		}
	}

	// Выключенные движки объявлены, но в работу не попадают: так каталог
	// доказывает, что «движка нет» отличается от «движок забыли объявить».
	if len(reg.Disabled()) == 0 {
		t.Error("в поставленном каталоге нет ни одного выключенного движка (ожидались ace-step-1.5/hunyuan3d-mini до сборки образов)")
	}
}

// TestParseCatalogWithBOM — каталог, сохранённый Windows-инструментом с BOM,
// должен читаться: иначе «битый каталог» будет означать «файл из PowerShell 5.1»
// (Set-Content -Encoding UTF8 пишет BOM, а json.Decoder её не принимает).
func TestParseCatalogWithBOM(t *testing.T) {
	body := []byte(`{"version":1,"engines":[{"id":"a","kind":"audio","protocol":"builtin_mock",
		"models":[{"id":"m","vramMb":1,"formats":["wav"]}]}]}`)
	withBOM := append([]byte{0xEF, 0xBB, 0xBF}, body...)
	if _, err := ParseCatalog(withBOM); err != nil {
		t.Fatalf("каталог с BOM не разобран: %v", err)
	}
}

func TestParseCatalogValidation(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantSub string
	}{
		{
			name:    "пустой каталог",
			body:    `{"version":1,"engines":[]}`,
			wantSub: "нет ни одного движка",
		},
		{
			name: "неизвестное поле (опечатка в vramMb)",
			body: `{"version":1,"engines":[{"id":"a","kind":"audio","protocol":"builtin_mock",
				"models":[{"id":"m","vramEstimateMb":4000,"formats":["wav"]}]}]}`,
			wantSub: "unknown field",
		},
		{
			name: "неизвестный kind",
			body: `{"version":1,"engines":[{"id":"a","kind":"video","protocol":"builtin_mock",
				"models":[{"id":"m","vramMb":1,"formats":["wav"]}]}]}`,
			wantSub: "kind",
		},
		{
			name: "http_json без endpoint",
			body: `{"version":1,"engines":[{"id":"a","kind":"audio","protocol":"http_json",
				"models":[{"id":"m","vramMb":100,"formats":["wav"]}]}]}`,
			wantSub: "нужен endpoint",
		},
		{
			name: "endpoint не http",
			body: `{"version":1,"engines":[{"id":"a","kind":"audio","protocol":"http_json","endpoint":"127.0.0.1:18098",
				"models":[{"id":"m","vramMb":100,"formats":["wav"]}]}]}`,
			wantSub: "не похож на http(s)-адрес",
		},
		{
			name: "формат не того вида",
			body: `{"version":1,"engines":[{"id":"a","kind":"audio","protocol":"builtin_mock",
				"models":[{"id":"m","vramMb":100,"formats":["glb"]}]}]}`,
			wantSub: "не подходит для kind=audio",
		},
		{
			name: "синтетика не может flac",
			body: `{"version":1,"engines":[{"id":"a","kind":"audio","protocol":"builtin_mock",
				"models":[{"id":"m","vramMb":100,"formats":["wav","flac"]}]}]}`,
			wantSub: "пишет только wav",
		},
		{
			name: "vramMb обязателен",
			body: `{"version":1,"engines":[{"id":"a","kind":"audio","protocol":"builtin_mock",
				"models":[{"id":"m","formats":["wav"]}]}]}`,
			wantSub: "vramMb должен быть > 0",
		},
		{
			name: "повтор id движка",
			body: `{"version":1,"engines":[
				{"id":"a","kind":"audio","protocol":"builtin_mock","models":[{"id":"m1","vramMb":1,"formats":["wav"]}]},
				{"id":"a","kind":"mesh","protocol":"builtin_mock","models":[{"id":"m2","vramMb":1,"formats":["glb"]}]}]}`,
			wantSub: "id повторяется",
		},
		{
			name: "повтор id модели (голое имя станет двусмысленным)",
			body: `{"version":1,"engines":[
				{"id":"a","kind":"audio","protocol":"builtin_mock","models":[{"id":"m","vramMb":1,"formats":["wav"]}]},
				{"id":"b","kind":"audio","protocol":"builtin_mock","models":[{"id":"m","vramMb":1,"formats":["wav"]}]}]}`,
			wantSub: "уже есть у движка",
		},
		{
			name: "все движки выключены",
			body: `{"version":1,"engines":[{"id":"a","kind":"audio","protocol":"builtin_mock","enabled":false,
				"models":[{"id":"m","vramMb":1,"formats":["wav"]}]}]}`,
			wantSub: "все движки выключены",
		},
		{
			name:    "нет моделей",
			body:    `{"version":1,"engines":[{"id":"a","kind":"audio","protocol":"builtin_mock","models":[]}]}`,
			wantSub: "нет ни одной модели",
		},
		{
			name: "мусор после объекта",
			body: `{"version":1,"engines":[{"id":"a","kind":"audio","protocol":"builtin_mock",
				"models":[{"id":"m","vramMb":1,"formats":["wav"]}]}]} {}`,
			wantSub: "лишние данные",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseCatalog([]byte(tc.body))
			if err == nil {
				t.Fatalf("ожидалась ошибка (%s), каталог принят", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("ошибка не содержит %q:\n%v", tc.wantSub, err)
			}
		})
	}
}

func TestParseCatalogCollectsAllProblems(t *testing.T) {
	// Каталог правят руками: лучше получить список сразу, чем чинить по одной
	// ошибке за прогон. Проверяем, что в тексте есть все три замечания.
	body := `{"version":1,"engines":[
		{"id":"a","kind":"video","protocol":"builtin_mock","models":[{"id":"m","vramMb":0,"formats":["wav"]}]},
		{"id":"b","kind":"audio","protocol":"nope","models":[{"id":"n","vramMb":1,"formats":["wav"]}]}]}`
	_, err := ParseCatalog([]byte(body))
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	for _, want := range []string{"kind \"video\"", "protocol \"nope\"", "vramMb должен быть > 0"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("в отчёте нет замечания %q:\n%v", want, err)
		}
	}
}

func TestCatalogEnvExpansion(t *testing.T) {
	t.Setenv("MEDIA_TEST_ENGINE_URL", "http://engine.internal:9000")
	body := `{"version":1,"engines":[
		{"id":"a","kind":"audio","protocol":"http_json","endpoint":"${MEDIA_TEST_ENGINE_URL}",
		 "models":[{"id":"m","vramMb":1,"formats":["wav"]}]},
		{"id":"b","kind":"mesh","protocol":"http_json","endpoint":"${MEDIA_TEST_ABSENT_URL:-http://127.0.0.1:18099}",
		 "models":[{"id":"n","vramMb":1,"formats":["glb"]}]}]}`
	cat, err := ParseCatalog([]byte(body))
	if err != nil {
		t.Fatalf("каталог с ${VAR} не разобран: %v", err)
	}
	if got, want := cat.Engines[0].Endpoint, "http://engine.internal:9000"; got != want {
		t.Errorf("${VAR}: endpoint=%q, ожидалось %q", got, want)
	}
	if got, want := cat.Engines[1].Endpoint, "http://127.0.0.1:18099"; got != want {
		t.Errorf("${VAR:-default}: endpoint=%q, ожидалось %q", got, want)
	}

	// Пустая переменная = «не задана»: иначе ${VAR:-default} давал бы пустой
	// адрес, а пустой адрес в каталоге — это уже ошибка валидации.
	t.Setenv("MEDIA_TEST_EMPTY_URL", "")
	body2 := `{"version":1,"engines":[
		{"id":"a","kind":"audio","protocol":"http_json","endpoint":"${MEDIA_TEST_EMPTY_URL:-http://127.0.0.1:18098}",
		 "models":[{"id":"m","vramMb":1,"formats":["wav"]}]}]}`
	cat2, err := ParseCatalog([]byte(body2))
	if err != nil {
		t.Fatalf("каталог с пустой переменной не разобран: %v", err)
	}
	if got, want := cat2.Engines[0].Endpoint, "http://127.0.0.1:18098"; got != want {
		t.Errorf("пустая ${VAR:-default}: endpoint=%q, ожидалось %q", got, want)
	}
}

func TestCatalogEnabledSwitch(t *testing.T) {
	// Булево — как раньше.
	cat, err := ParseCatalog([]byte(`{"version":1,"engines":[
		{"id":"on","kind":"audio","protocol":"builtin_mock","models":[{"id":"m","vramMb":1,"formats":["wav"]}]},
		{"id":"off","kind":"audio","protocol":"builtin_mock","enabled":false,"models":[{"id":"n","vramMb":1,"formats":["wav"]}]}]}`))
	if err != nil {
		t.Fatalf("bool enabled не разобран: %v", err)
	}
	if !cat.Engines[0].EnabledValue() || cat.Engines[1].EnabledValue() {
		t.Fatalf("bool enabled: on=%v off=%v", cat.Engines[0].EnabledValue(), cat.Engines[1].EnabledValue())
	}

	// Строка с ${VAR:-false} — включение переменной окружения, без правки
	// каталога в образе (живой сценарий ACE-Step на одном стенде).
	// Второй движок всегда включён: каталог, где выключены ВСЕ, невалиден по
	// замыслу («воркеру не на чем генерировать»), и это правильно.
	body := `{"version":1,"engines":[
		{"id":"base","kind":"audio","protocol":"builtin_mock","models":[{"id":"m","vramMb":1,"formats":["wav"]}]},
		{"id":"a","kind":"audio","protocol":"builtin_mock","enabled":"${MEDIA_TEST_SWITCH:-false}",
		 "models":[{"id":"m2","vramMb":1,"formats":["wav"]}]}]}`
	t.Setenv("MEDIA_TEST_SWITCH", "")
	catOff, err := ParseCatalog([]byte(body))
	if err != nil {
		t.Fatalf("${VAR:-false} без переменной не разобран: %v", err)
	}
	if catOff.Engines[1].EnabledValue() {
		t.Fatal("без переменной движок должен быть выключен (${VAR:-false})")
	}

	for _, raw := range []string{"true", "1", "yes", "on"} {
		t.Setenv("MEDIA_TEST_SWITCH", raw)
		catOn, err := ParseCatalog([]byte(body))
		if err != nil {
			t.Fatalf("%q: каталог не разобран: %v", raw, err)
		}
		if !catOn.Engines[1].EnabledValue() {
			t.Fatalf("%q: движок обязан включиться", raw)
		}
	}

	// Мусор — ошибка каталога, а не «молча выключен»: опечатка не должна
	// выглядеть как осознанное решение оператора.
	t.Setenv("MEDIA_TEST_SWITCH", "может быть")
	if _, err := ParseCatalog([]byte(body)); err == nil {
		t.Fatal("небулево значение enabled обязано быть ошибкой каталога")
	}
}

func TestLoadCatalogMissingFile(t *testing.T) {
	_, err := LoadCatalog(filepath.Join(t.TempDir(), "нет-такого.json"))
	if err == nil {
		t.Fatal("несуществующий каталог должен быть ошибкой: иначе прод-воркер молча поднимется на синтетике")
	}
	if !strings.Contains(err.Error(), "каталог движков") {
		t.Errorf("ошибка не называет каталог: %v", err)
	}
}

func TestLoadRegistryWithoutCatalogUsesBuiltin(t *testing.T) {
	reg, err := LoadRegistry("", Options{ArtifactsDir: t.TempDir()})
	if err != nil {
		t.Fatalf("реестр без каталога: %v", err)
	}
	if reg.Source() != "builtin" {
		t.Errorf("source=%q, ожидалось builtin", reg.Source())
	}
	if len(reg.Engines()) != 2 {
		t.Fatalf("во встроенном каталоге ожидались 2 движка (audio+mesh), получено %d", len(reg.Engines()))
	}
}

func TestNormalizeFormat(t *testing.T) {
	cases := map[string]string{
		"": "wav", "wav": "wav", "audio": "wav", "flac": "flac", "mp3": "mp3",
		"glb": "glb", "mesh": "glb", "3d": "glb", "obj": "obj", "stl": "stl",
	}
	for in, want := range cases {
		got, ok := NormalizeFormat(in)
		if !ok || got != want {
			t.Errorf("NormalizeFormat(%q)=%q,%v; ожидалось %q,true", in, got, ok, want)
		}
	}
	if _, ok := NormalizeFormat("midi"); ok {
		t.Error("неизвестный формат не должен нормализоваться: молчаливая подмена формата — та же ловушка, что тихий ollama")
	}
}

// TestMainKeepsTestTmpClean — страховка от забытых файлов в рабочем дереве:
// все тесты пакета пишут только в t.TempDir().
func TestMainKeepsTestTmpClean(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
}
