package mediaengine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ollama-loadbalancer/internal/genjob"
)

// TestResolveBuiltin — правила выбора движка. Это тот слой, где ошибка стоит
// дороже всего: неверный выбор отправит меш в аудио-движок и вернёт клиенту
// пустой файл с кодом 202.
func TestResolveBuiltin(t *testing.T) {
	reg := mustRegistry(t, "")

	cases := []struct {
		name      string
		format    string
		model     string
		wantEng   string
		wantModel string
		wantErr   string
	}{
		{name: "по умолчанию — аудио", format: "", wantEng: "mock-audio", wantModel: "mock-tone"},
		{name: "glb — сетка", format: "glb", wantEng: "mock-mesh", wantModel: "mock-cube"},
		{name: "синоним mesh", format: "mesh", wantEng: "mock-mesh", wantModel: "mock-cube"},
		{name: "engine/model", format: "wav", model: "mock-audio/mock-tone", wantEng: "mock-audio", wantModel: "mock-tone"},
		{name: "голая модель", format: "wav", model: "mock-tone", wantEng: "mock-audio", wantModel: "mock-tone"},
		{name: "голый id движка = его модель по умолчанию", format: "wav", model: "mock-audio", wantEng: "mock-audio", wantModel: "mock-tone"},
		{name: "движок другого вида", format: "glb", model: "mock-audio", wantErr: "audio, а формат"},
		{name: "модель другого вида", format: "glb", model: "mock-tone", wantErr: "неизвестна"},
		{name: "неизвестная модель", format: "wav", model: "sdxl", wantErr: "неизвестна"},
		{name: "неизвестный формат", format: "midi", wantErr: "не поддержан"},
		{name: "формат не по виду", format: "flac", wantErr: "нет движка audio"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, model, err := reg.Resolve(tc.format, tc.model)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("ожидалась ошибка %q, получено %s/%s", tc.wantErr, engine, model.ID)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("ошибка не содержит %q: %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("неожиданная ошибка: %v", err)
			}
			if engine.ID() != tc.wantEng || model.ID != tc.wantModel {
				t.Fatalf("выбрано %s/%s, ожидалось %s/%s", engine.ID(), model.ID, tc.wantEng, tc.wantModel)
			}
		})
	}
}

// TestFactoryRunsJob — завод задания доводит его до артефакта через движок.
// Проверяется весь путь: разбор тела → выбор движка → работа → запись в очередь.
func TestFactoryRunsJob(t *testing.T) {
	dir := t.TempDir()
	reg := mustRegistry(t, dir)
	factory := reg.Factory()

	body := map[string]any{"format": "wav", "steps": 3}
	spec, err := factory(body)
	if err != nil {
		t.Fatalf("фабрика: %v", err)
	}
	// Разрешённая связка пишется в тело: карточка задания должна показывать,
	// чем реально генерировали (иначе «взялось по умолчанию» не увидеть).
	if got, want := body["model"], "mock-audio/mock-tone"; got != want {
		t.Errorf("body[model]=%v, ожидалось %q", got, want)
	}
	if got, want := body["engine"], "mock-audio"; got != want {
		t.Errorf("body[engine]=%v, ожидалось %q", got, want)
	}

	store := genjob.NewStore(2)
	job, err := store.Create(spec.Kind, "mock-audio/mock-tone", body)
	if err != nil {
		t.Fatalf("постановка задания: %v", err)
	}
	store.Run(context.Background(), job.ID, spec.Work(&job))

	done, ok := store.Get(job.ID)
	if !ok {
		t.Fatal("задание исчезло из хранилища")
	}
	if done.State != genjob.StateCompleted {
		t.Fatalf("состояние %q (%s), ожидалось completed", done.State, done.Error)
	}
	if len(done.Artifacts) != 1 {
		t.Fatalf("артефактов %d, ожидался 1", len(done.Artifacts))
	}
	art := done.Artifacts[0]
	if art.Name != "output.wav" {
		t.Errorf("имя артефакта %q, ожидалось output.wav", art.Name)
	}
	if art.Size < 1000 {
		t.Errorf("размер артефакта %d — это не WAV", art.Size)
	}
	if want := filepath.Join(dir, job.ID, "output.wav"); art.Path != want {
		t.Errorf("путь артефакта %q, ожидался %q", art.Path, want)
	}
	if _, err := os.Stat(art.Path); err != nil {
		t.Errorf("файл артефакта: %v", err)
	}
}

// TestFactoryRejectsBadModel — опечатка в модели должна дойти до клиента
// текстом, а не превратиться в «сгенерировали чем-то другим».
func TestFactoryRejectsBadModel(t *testing.T) {
	reg := mustRegistry(t, t.TempDir())
	_, err := reg.Factory()(map[string]any{"format": "wav", "model": "acestep-v15-turbo"})
	if err == nil {
		t.Fatal("ожидалась ошибка про неизвестную модель (движок выключен в каталоге)")
	}
	if !strings.Contains(err.Error(), "неизвестна") {
		t.Errorf("ошибка не объясняет причину: %v", err)
	}
}

func TestCapabilitiesShape(t *testing.T) {
	reg := mustRegistry(t, t.TempDir())
	caps := reg.Capabilities()
	if caps["source"] != "builtin" {
		t.Errorf("source=%v, ожидалось builtin", caps["source"])
	}
	engines, ok := caps["engines"].([]map[string]any)
	if !ok || len(engines) != 2 {
		t.Fatalf("engines=%v, ожидались 2 движка", caps["engines"])
	}
	for _, e := range engines {
		if e["status"] != "ready" {
			t.Errorf("движок %v со статусом %v, ожидалось ready", e["id"], e["status"])
		}
		if _, ok := e["models"].([]map[string]any); !ok {
			t.Errorf("у движка %v нет списка моделей", e["id"])
		}
	}
	if got := reg.MaxVRAMEstimateMB(); got != 512 {
		t.Errorf("MaxVRAMEstimateMB=%d, ожидалось 512 (максимум по встроенной синтетике)", got)
	}
}

// TestDisabledEngineAppearsInCapabilities — «движка нет» и «движок объявлен, но
// выключен» — разные состояния: оператор должен видеть разницу в capabilities.
func TestDisabledEngineAppearsInCapabilities(t *testing.T) {
	body := `{"version":1,"engines":[
		{"id":"ok","kind":"audio","protocol":"builtin_mock","models":[{"id":"m","vramMb":100,"formats":["wav"]}]},
		{"id":"off","kind":"mesh","protocol":"http_json","endpoint":"http://127.0.0.1:9","enabled":false,
		 "models":[{"id":"n","vramMb":900,"formats":["glb"]}]}]}`
	cat, err := ParseCatalog([]byte(body))
	if err != nil {
		t.Fatalf("каталог: %v", err)
	}
	reg, err := NewRegistry(cat, Options{ArtifactsDir: t.TempDir()})
	if err != nil {
		t.Fatalf("реестр: %v", err)
	}
	caps := reg.Capabilities()
	engines := caps["engines"].([]map[string]any)
	if len(engines) != 2 {
		t.Fatalf("движков в capabilities %d, ожидалось 2 (включённый + выключенный)", len(engines))
	}
	var sawDisabled bool
	for _, e := range engines {
		if e["id"] == "off" {
			sawDisabled = true
			if e["status"] != "disabled" {
				t.Errorf("статус выключенного движка %v, ожидалось disabled", e["status"])
			}
			// Форма модели одна для включённых и выключенных: клиент читает
			// vramEstimateMb и не должен получать ноль из-за имени поля.
			models, _ := e["models"].([]map[string]any)
			if len(models) != 1 {
				t.Fatalf("модели выключенного движка: %v", e["models"])
			}
			if _, ok := models[0]["vramEstimateMb"]; !ok {
				t.Errorf("у модели выключенного движка нет поля vramEstimateMb: %v", models[0])
			}
		}
	}
	if !sawDisabled {
		t.Error("выключенный движок не попал в capabilities")
	}
	// Выключенный движок не должен влиять на оценку VRAM для гейта.
	if got := reg.MaxVRAMEstimateMB(); got != 100 {
		t.Errorf("MaxVRAMEstimateMB=%d, ожидалось 100 (выключенные не считаются)", got)
	}
	if _, _, err := reg.Resolve("glb", ""); err == nil {
		t.Error("формат glb разрешился, хотя единственный mesh-движок выключен")
	}
}

func mustRegistry(t *testing.T, artifactsDir string) *Registry {
	t.Helper()
	if artifactsDir == "" {
		artifactsDir = t.TempDir()
	}
	reg, err := LoadRegistry("", Options{
		ArtifactsDir: artifactsDir,
		MockSteps:    2,
		MockDelay:    time.Millisecond,
	})
	if err != nil {
		t.Fatalf("реестр: %v", err)
	}
	return reg
}

// TestMockCancel — отмена синтетики честная: задание переходит в canceled, а не
// «доживает» до артефакта.
func TestMockCancel(t *testing.T) {
	reg := mustRegistry(t, t.TempDir())
	engine, model, err := reg.Resolve("wav", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	dir := t.TempDir()
	_, err = engine.Generate(ctx, Request{JobID: "job-1", Model: model.ID, Format: "wav", Steps: 1000, OutputDir: dir},
		func(int, string) {})
	if err == nil {
		t.Fatal("отменённая генерация вернула успех")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("после отмены в каталоге задания остались файлы: %v", entries)
	}
}

func TestMockRejectsUnknownFormat(t *testing.T) {
	reg := mustRegistry(t, t.TempDir())
	engine, model, err := reg.Resolve("wav", "")
	if err != nil {
		t.Fatal(err)
	}
	// Обходим Resolve: движку можно передать и то, чего нет в каталоге —
	// синтетика обязана сказать «не умею», а не написать пустой файл.
	if _, err := engine.Generate(context.Background(),
		Request{Model: model.ID, Format: "flac", Steps: 1, OutputDir: t.TempDir()},
		func(int, string) {}); err == nil {
		t.Fatal("синтетика согласилась на flac")
	}
}

func TestMockLifecycleUnsupported(t *testing.T) {
	reg := mustRegistry(t, t.TempDir())
	engine, _, err := reg.Resolve("wav", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Load(context.Background(), "mock-tone"); err != ErrLifecycleUnsupported {
		t.Errorf("Load=%v, ожидалось ErrLifecycleUnsupported (ручка ответит 501, а не соврёт «загружено»)", err)
	}
	if err := engine.Unload(context.Background(), "mock-tone"); err != ErrLifecycleUnsupported {
		t.Errorf("Unload=%v, ожидалось ErrLifecycleUnsupported", err)
	}
}
