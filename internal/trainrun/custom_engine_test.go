// custom_engine_test.go — R846: свой движок обучения из манифеста (часть A2).
//
// ЧТО СТЕРЕЖЁТ. Манифест пишет человек, и он же решает, что запустить. Тест
// держит границы: argv без shell, плейсхолдеры только из белого списка, пути
// данных и базы только внутри своих корней, артефакты без `..`, параметры
// проверяются до запуска. И «драйвер» проверок — dry-run: он показывает argv и
// пакеты ДО прогона, а сохранение манифеста без валидации невозможно.
package trainrun

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// manifestR846 — корректный манифест своего движка.
func manifestR846(id string) EngineManifest {
	lr := 0.0002
	minLR := 0.0
	maxLR := 0.01
	return EngineManifest{
		ID:           id,
		Version:      1,
		Title:        "Мой SFT на своём коде",
		Teaches:      "Свой прогон: показывает, как добавить собственный лосс, не меняя воркер.",
		Kind:         "train",
		InputFormats: []string{DatasetFormatMessages, DatasetFormatPrompt},
		Paths:        ManifestPaths{Dataset: PathRequired, BaseModel: PathRequired},
		Command: []string{
			"python3", "{{engine_dir}}/train.py",
			"--dataset", "{{dataset}}",
			"--base", "{{base_model}}",
			"--out", "{{out_dir}}",
			"--lr", "{{param:lr}}",
		},
		Params: []ParamSpec{
			{Name: "lr", Title: "Learning rate", Type: ParamNumber, Default: lr, Min: &minLR, Max: &maxLR},
		},
		Artifacts: []string{"adapter_model.safetensors", "adapter_config.json"},
		Requires:  Requires{VRAMMB: 7000, GPU: true, Script: "train.py", PythonPackages: []string{"torch"}},
	}
}

// stubPythonR846 — подмена проверки python-пакетов: на машине разработчика
// torch нет, а проверять нужно ПОВЕДЕНИЕ dry-run, а не наличие пакетов.
func stubPythonR846(t *testing.T) {
	t.Helper()
	prev := runPythonCheck
	runPythonCheck = func(string, string) error { return nil }
	t.Cleanup(func() { runPythonCheck = prev })
}

// cloneManifestR846 — глубокая копия: у манифеста срезы и указатели, поэтому
// `m := base` делит данные с оригиналом, и мутация одного кейса ломает соседние.
func cloneManifestR846(t *testing.T, m EngineManifest) EngineManifest {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("clone: %v", err)
	}
	var out EngineManifest
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("clone: %v", err)
	}
	return out
}

// newCustomFixtureR846 — стенд с каталогом своих движков.
func newCustomFixtureR846(t *testing.T) engineFixtureR845 {
	t.Helper()
	stubPythonR846(t)
	fx := newEngineFixtureR845(t)
	fx.settings.ModelsDir = filepath.Join(fx.root, "models")
	fx.settings.EnginesDir = filepath.Join(fx.root, "engines")
	if err := os.MkdirAll(fx.settings.ModelsDir, 0o755); err != nil {
		t.Fatalf("models: %v", err)
	}
	return fx
}

// saveCustomR846 — сохранить движок и положить его скрипт (для status=ready).
func saveCustomR846(t *testing.T, reg *Registry, m EngineManifest) {
	t.Helper()
	// Скрипт кладётся ДО сохранения: манифест со ссылкой на несуществующий файл
	// не сохраняется (иначе в витрине появился бы движок missing_script).
	if m.Requires.Script != "" {
		dir := filepath.Join(reg.Settings().EnginesDir, m.ID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("каталог движка: %v", err)
		}
		path := filepath.Join(dir, filepath.FromSlash(m.Requires.Script))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("каталог скрипта: %v", err)
		}
		if err := os.WriteFile(path, []byte("# stub\n"), 0o644); err != nil {
			t.Fatalf("скрипт движка: %v", err)
		}
	}
	if _, err := reg.SaveCustom(m); err != nil {
		t.Fatalf("SaveCustom(%s): %v", m.ID, err)
	}
	reg.Reload()
}

func TestR846_ManifestValidationCatchesAll(t *testing.T) {
	fx := newCustomFixtureR846(t)
	base := manifestR846("my-engine")
	if problems := ValidateManifest(base, fx.settings); len(problems) > 0 {
		t.Fatalf("корректный манифест отвергнут: %v", problems)
	}

	cases := []struct {
		name   string
		mutate func(*EngineManifest)
		want   string
	}{
		{"плохой id", func(m *EngineManifest) { m.ID = "My Engine" }, "id"},
		{"пустой title", func(m *EngineManifest) { m.Title = " " }, "title"},
		{"пустой teaches", func(m *EngineManifest) { m.Teaches = "" }, "teaches"},
		{"версия 0", func(m *EngineManifest) { m.Version = 0 }, "version"},
		{"пустая команда", func(m *EngineManifest) { m.Command = nil }, "command"},
		{"shell", func(m *EngineManifest) { m.Command[0] = "sh" }, "оболочки"},
		{"метасимволы", func(m *EngineManifest) { m.Command = append(m.Command, "rm -rf; echo") }, "метасимволы"},
		{"неизвестный плейсхолдер", func(m *EngineManifest) { m.Command = append(m.Command, "{{secret}}") }, "неизвестный плейсхолдер"},
		{"параметр не объявлен", func(m *EngineManifest) { m.Params = nil }, "param:lr"},
		{"датасет none при плейсхолдере", func(m *EngineManifest) { m.Paths.Dataset = PathNone }, "paths.dataset=none"},
		{"артефакт наружу", func(m *EngineManifest) { m.Artifacts = []string{"../weights.bin"} }, "выходит за каталог"},
		{"пустые артефакты", func(m *EngineManifest) { m.Artifacts = nil }, "artifacts пуст"},
		{"плохой формат", func(m *EngineManifest) { m.InputFormats = []string{"csv"} }, "не распознаётся"},
		{"повтор параметра", func(m *EngineManifest) {
			m.Params = append(m.Params, m.Params[0])
		}, "повторяется"},
		{"тип параметра", func(m *EngineManifest) { m.Params[0].Type = "color" }, "тип"},
		{"default вне диапазона", func(m *EngineManifest) { m.Params[0].Default = 5.0 }, "вне диапазона"},
		{"min > max", func(m *EngineManifest) {
			lo, hi := 2.0, 1.0
			m.Params[0].Min, m.Params[0].Max = &lo, &hi
		}, "min > max"},
		{"плохой regex", func(m *EngineManifest) { m.ProgressRegex = "(" }, "progressRegex"},
		{"абсолютный скрипт", func(m *EngineManifest) { m.Requires.Script = "/bin/evil.py" }, "относительным"},
		{"скрипт наружу", func(m *EngineManifest) { m.Requires.Script = "../evil.py" }, "выход за каталог"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := cloneManifestR846(t, base)
			c.mutate(&m)
			problems := ValidateManifest(m, fx.settings)
			if len(problems) == 0 {
				t.Fatalf("невалидный манифест принят")
			}
			if !strings.Contains(strings.Join(problems, " "), c.want) {
				t.Errorf("причина не названа (%q): %v", c.want, problems)
			}
		})
	}
}

func TestR846_SaveLoadAndStatus(t *testing.T) {
	fx := newCustomFixtureR846(t)
	reg := NewRegistry(fx.settings)
	m := manifestR846("my-engine")
	saveCustomR846(t, reg, m)

	desc, ok := reg.Get("my-engine")
	if !ok {
		t.Fatalf("движок не появился в реестре (problems=%v)", reg.CustomProblems())
	}
	if !desc.Custom || desc.Status != EngineReady {
		t.Errorf("карточка своего движка: custom=%v status=%q", desc.Custom, desc.Status)
	}
	if desc.ManifestHash == "" {
		t.Error("в карточке нет хеша манифеста: оператор не отличит версии")
	}
	path := filepath.Join(fx.settings.EnginesDir, "my-engine", ManifestName)
	if _, err := os.Stat(path); err != nil {
		t.Errorf("манифест не сохранён: %v", err)
	}

	// Перечитывание с диска (как после рестарта) даёт тот же движок.
	reg2 := NewRegistry(fx.settings)
	loaded, ok := reg2.Get("my-engine")
	if !ok || loaded.ManifestHash != desc.ManifestHash {
		t.Errorf("загрузка с диска: %+v (problems=%v)", loaded, reg2.CustomProblems())
	}

	// Удаление убирает и карточку, и каталог.
	if err := reg.DeleteCustom("my-engine"); err != nil {
		t.Fatalf("DeleteCustom: %v", err)
	}
	if _, ok := reg.Get("my-engine"); ok {
		t.Error("движок остался в реестре после удаления")
	}
	if _, err := os.Stat(filepath.Join(fx.settings.EnginesDir, "my-engine")); !os.IsNotExist(err) {
		t.Errorf("каталог движка остался: %v", err)
	}
}

func TestR846_BrokenManifestIsVisibleNotFatal(t *testing.T) {
	fx := newCustomFixtureR846(t)
	dir := filepath.Join(fx.settings.EnginesDir, "broken")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestName), []byte(`{"id":"broken"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(fx.settings) // не должно паниковать/валиться
	if _, ok := reg.Get("broken"); ok {
		t.Error("битый манифест превратился в движок")
	}
	problems := strings.Join(reg.CustomProblems(), " ")
	if !strings.Contains(problems, "broken") || !strings.Contains(problems, "title") {
		t.Errorf("проблемы не названы: %v", reg.CustomProblems())
	}
	// Встроенные движки при этом работают.
	if _, ok := reg.Get(DefaultEngineID); !ok {
		t.Error("битый свой движок сломал встроенные")
	}
}

func TestR846_CustomCannotShadowBuiltin(t *testing.T) {
	fx := newCustomFixtureR846(t)
	reg := NewRegistry(fx.settings)
	m := manifestR846(DefaultEngineID)
	saveCustomR846(t, reg, m)
	desc, _ := reg.Get(DefaultEngineID)
	if desc.Custom {
		t.Fatal("свой движок подменил встроенный sft-qlora")
	}
	problems := strings.Join(reg.CustomProblems(), " ")
	if !strings.Contains(problems, "совпадает со встроенным") {
		t.Errorf("пропуск подмены не объяснён: %v", reg.CustomProblems())
	}
}

func TestR846_CustomPlan(t *testing.T) {
	fx := newCustomFixtureR846(t)
	reg := NewRegistry(fx.settings)
	saveCustomR846(t, reg, manifestR846("my-engine"))

	body := map[string]any{"dataset": "demo", "lr": 0.0005}
	res := reg.DryRun(context.Background(), "my-engine", body)
	if !res.OK {
		t.Fatalf("dry-run своего движка: %+v", res)
	}
	argv := strings.Join(res.Plan.Argv, " ")
	for _, want := range []string{
		"train.py", "--dataset", "demo.jsonl", "--base", filepath.Join(fx.settings.ModelsDir, "qwen35-4b"),
		"--lr", "0.0005", "--out", filepath.Join(fx.settings.RunsDir, "job-preview"),
	} {
		if !strings.Contains(argv, want) {
			t.Errorf("argv не содержит %q: %v", want, res.Plan.Argv)
		}
	}
	if res.Plan.ManifestHash == "" {
		t.Error("в плане нет хеша манифеста")
	}
	found := false
	for _, a := range res.Plan.Artifacts {
		if a == "engine-manifest.json" {
			found = true
		}
	}
	if !found {
		t.Errorf("копия манифеста не попала в артефакты: %v", res.Plan.Artifacts)
	}
	if res.Dataset == nil || res.Dataset.Format != DatasetFormatMessages {
		t.Errorf("датасет в dry-run: %+v", res.Dataset)
	}
}

func TestR846_PathSafety(t *testing.T) {
	fx := newCustomFixtureR846(t)
	reg := NewRegistry(fx.settings)
	saveCustomR846(t, reg, manifestR846("my-engine"))

	// Датасет вне каталога датасетов.
	res := reg.DryRun(context.Background(), "my-engine", map[string]any{"dataset": "../secret.jsonl"})
	if res.OK || !strings.Contains(strings.Join(res.Problems, " "), "вне каталога") {
		t.Errorf("датасет наружу принят: %+v", res)
	}
	// База вне каталога моделей.
	res = reg.DryRun(context.Background(), "my-engine", map[string]any{"dataset": "demo", "base": "../../etc"})
	if res.OK || !strings.Contains(strings.Join(res.Problems, " "), "вне каталога") {
		t.Errorf("база наружу принята: %+v", res)
	}
	// База — HF repo id: это не путь, и он допустим.
	res = reg.DryRun(context.Background(), "my-engine", map[string]any{"dataset": "demo", "base": "Qwen/Qwen3.5-4B"})
	if !res.OK {
		t.Errorf("repo id базы отвергнут: %+v", res)
	}
	// Несуществующий каталог — отказ с путём.
	res = reg.DryRun(context.Background(), "my-engine", map[string]any{"dataset": "demo", "base": "нет-такой"})
	if res.OK || !strings.Contains(strings.Join(res.Problems, " "), "не найден") {
		t.Errorf("несуществующая база: %+v", res)
	}
}

func TestR846_DatasetFormatMismatch(t *testing.T) {
	fx := newCustomFixtureR846(t)
	reg := NewRegistry(fx.settings)
	m := manifestR846("messages-only")
	m.InputFormats = []string{DatasetFormatMessages}
	saveCustomR846(t, reg, m)

	// Кладём датасет другого формата.
	other := `{"prompt":"вопрос","response":"ответ"}` + "\n"
	if err := os.WriteFile(filepath.Join(fx.settings.DatasetsDir, "pair.jsonl"), []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	res := reg.DryRun(context.Background(), "messages-only", map[string]any{"dataset": "pair"})
	if res.OK {
		t.Fatalf("движок принял чужой формат: %+v", res)
	}
	joined := strings.Join(res.Problems, " ")
	if !strings.Contains(joined, "prompt") || !strings.Contains(joined, "messages") {
		t.Errorf("причина не называет форматы: %v", res.Problems)
	}
}

func TestR846_DryRunChecksPackages(t *testing.T) {
	fx := newCustomFixtureR846(t)
	reg := NewRegistry(fx.settings)
	saveCustomR846(t, reg, manifestR846("my-engine"))

	prev := runPythonCheck
	t.Cleanup(func() { runPythonCheck = prev })
	var seen string
	runPythonCheck = func(python, code string) error {
		seen = code
		return errors.New("ModuleNotFoundError: torch")
	}
	res := reg.DryRun(context.Background(), "my-engine", map[string]any{"dataset": "demo"})
	if res.OK || !strings.Contains(strings.Join(res.Problems, " "), "torch") {
		t.Errorf("dry-run не проверил пакеты: %+v", res)
	}
	if !strings.Contains(seen, "torch") {
		t.Errorf("в проверку не попал объявленный пакет: %q", seen)
	}

	runPythonCheck = func(string, string) error { return nil }
	res = reg.DryRun(context.Background(), "my-engine", map[string]any{"dataset": "demo"})
	if !res.OK {
		t.Errorf("dry-run с пакетами не прошёл: %+v", res)
	}
}

func TestR846_RunWritesManifestCopy(t *testing.T) {
	fx := newCustomFixtureR846(t)
	reg := NewRegistry(fx.settings)
	saveCustomR846(t, reg, manifestR846("my-engine"))
	if !reg.SetActive("my-engine") {
		t.Fatal("не удалось сделать свой движок активным")
	}

	prev := engineRunner
	engineRunner = func(_ context.Context, argv []string, _, _ io.Writer) error {
		return nil
	}
	t.Cleanup(func() { engineRunner = prev })

	spec, err := reg.Factory()(map[string]any{"dataset": "demo", "out": "x"})
	if err != nil {
		t.Fatalf("factory: %v", err)
	}
	_ = spec
	// Собираем задание вручную: RunPlan пишет копию манифеста до процесса.
	plan, err := reg.MustEngine(t, "my-engine").Plan(fx.settings, PlanRequest{
		Body:   map[string]any{"dataset": "demo"},
		OutDir: filepath.Join(fx.settings.RunsDir, "job-custom"),
	})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if _, err := RunPlan(context.Background(), fx.settings, plan, "job-custom", nil, engineRunner); err == nil {
		// runner не создал run.json — ожидаемо ошибка «не оставил run.json»;
		// важна лишь копия манифеста, её проверяем ниже.
		t.Log("RunPlan вернул ошибку без run.json (ожидаемо)")
	}
	copyPath := filepath.Join(fx.settings.RunsDir, "job-custom", "engine-manifest.json")
	raw, err := os.ReadFile(copyPath)
	if err != nil {
		t.Fatalf("копия манифеста не записана: %v", err)
	}
	var copyManifest EngineManifest
	if err := json.Unmarshal(raw, &copyManifest); err != nil {
		t.Fatalf("копия манифеста не JSON: %v", err)
	}
	if copyManifest.ID != "my-engine" {
		t.Errorf("в копии другой движок: %q", copyManifest.ID)
	}
}

// MustEngine — движок или падение теста (только для тестов).
func (r *Registry) MustEngine(t *testing.T, id string) Engine {
	t.Helper()
	e, ok := r.Engine(id)
	if !ok {
		t.Fatalf("движок %q отсутствует", id)
	}
	return e
}
