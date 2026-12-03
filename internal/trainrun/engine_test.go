// engine_test.go — R845: контракт движков обучения (реестр, план, dry-run).
//
// ЗАЧЕМ БЕЗ GPU И PYTHON. Всё, что решает «можно ли запустить и что именно
// будет выполнено», — данные и пути: дескриптор, argv-шаблон, формат датасета,
// наличие скрипта в образе. Это проверяется в обычном go test; настоящий прогон
// проверяется отдельно и на стенде с картой.
//
// ЖИВОЙ ДЕФЕКТ, КОТОРЫЙ ЭТО СТЕРЕЖЁТ. Витрина обязана различать «движок есть» и
// «движка нет в образе»: без этого страница предложит движок, а задание упадёт
// через 503/падение python. И argv обязан собираться БЕЗ shell — путь с `;` не
// должен становиться командой.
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

	"ollama-loadbalancer/internal/genapi"
	"ollama-loadbalancer/internal/genjob"
)

// engineFixtureR845 — образ «как есть»: скрипты на месте, датасет, прогон с
// адаптером и run.json.
type engineFixtureR845 struct {
	settings Settings
	root     string
}

func newEngineFixtureR845(t *testing.T) engineFixtureR845 {
	t.Helper()
	// На машине разработчика torch нет: dry-run проверяет python-пакеты, и без
	// подмены «нет пакетов» перекрыло бы проверяемую логику.
	stubPythonR846(t)
	root := t.TempDir()
	scriptDir := filepath.Join(root, "train")
	datasets := filepath.Join(root, "datasets")
	runs := filepath.Join(root, "runs")
	for _, dir := range []string{scriptDir, datasets, runs} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("каталог %s: %v", dir, err)
		}
	}
	// R851: все скрипты витрины — как в образе trainer:torch.
	scripts := map[string]string{
		"sft_qlora.py": "# stub\n", "merge_lora.py": "# stub\n",
		"sft_full.py": "# stub\n", "dpo.py": "# stub\n", "distill.py": "# stub\n",
		"pretrain.py": "# stub\n", "embed.py": "# stub\n", "classify.py": "# stub\n",
	}
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(scriptDir, name), []byte(body), 0o644); err != nil {
			t.Fatalf("скрипт %s: %v", name, err)
		}
	}
	// Датасеты всех форматов: dry-run обязан их распознавать так же, как скрипты.
	datasetsFixture := map[string]string{
		"demo.jsonl":         `{"messages":[{"role":"user","content":"привет"},{"role":"assistant","content":"здравствуйте"}]}`,
		"pair-demo.jsonl":    `{"prompt":"Сколько идёт доставка?","response":"По городу — 2 часа."}`,
		"pref-demo.jsonl":    `{"prompt":"Сколько идёт доставка?","chosen":"По городу — 2 часа.","rejected":"Не знаю."}`,
		"pairs-demo.jsonl":   `{"anchor":"доставка за 2 часа","positive":"курьер приедет через два часа","negative":"оплата картой"}`,
		"labeled-demo.jsonl": `{"text":"Курьер опоздал на час","label":"negative"}`,
		"text-demo.jsonl":    `{"text":"Доставка по городу занимает два часа. Курьер позвонит заранее."}`,
	}
	for name, body := range datasetsFixture {
		if err := os.WriteFile(filepath.Join(datasets, name), []byte(body+"\n"), 0o644); err != nil {
			t.Fatalf("датасет %s: %v", name, err)
		}
	}
	// Прогон с адаптером: с него можно лить адаптер в базу.
	jobDir := filepath.Join(runs, "job-a")
	if err := os.MkdirAll(filepath.Join(jobDir, "adapter"), 0o755); err != nil {
		t.Fatalf("адаптер: %v", err)
	}
	if err := os.WriteFile(filepath.Join(jobDir, "adapter", "adapter_config.json"), []byte("{}"), 0o644); err != nil {
		t.Fatalf("adapter_config: %v", err)
	}
	model := filepath.Join(root, "models", "qwen35-4b")
	if err := os.MkdirAll(model, 0o755); err != nil {
		t.Fatalf("модель: %v", err)
	}
	// run.json пишется через json.Marshal: в Windows-пути есть обратные слэши, и
	// склейка строк дала бы невалидный JSON (а тест проверял бы не тот сценарий).
	runJSON, marshalErr := json.Marshal(map[string]any{"model": model, "steps": 10})
	if marshalErr != nil {
		t.Fatalf("run.json: %v", marshalErr)
	}
	if err := os.WriteFile(filepath.Join(jobDir, "run.json"), runJSON, 0o644); err != nil {
		t.Fatalf("run.json: %v", err)
	}

	s := Settings{
		Python:      "python3",
		Script:      filepath.Join(scriptDir, "sft_qlora.py"),
		DatasetsDir: datasets,
		ModelsDir:   filepath.Join(root, "models"),
		RunsDir:     runs,
		BaseModel:   model,
		Steps:       50,
		SeqLen:      512,
		LR:          2e-4,
		Seed:        42,
		SaveEvery:   500,
	}
	return engineFixtureR845{settings: s, root: root}
}

func TestR845_RegistryList(t *testing.T) {
	fx := newEngineFixtureR845(t)
	reg := NewRegistry(fx.settings)

	list := reg.List()
	if len(list) < 8 {
		t.Fatalf("движков в витрине %d, ожидалось минимум 8 (sft-qlora, merge-export и планируемые)", len(list))
	}
	byID := map[string]EngineDescriptor{}
	for _, d := range list {
		byID[d.ID] = d
		if d.Title == "" || d.Teaches == "" {
			t.Errorf("%s: пустой title/teaches — витрина превратится в список id", d.ID)
		}
	}
	// Реализованные движки — первыми: страница не должна искать доступное
	// глазами среди планируемых.
	if list[0].ID != DefaultEngineID || list[1].ID != "merge-export" {
		t.Errorf("порядок витрины: %s, %s", list[0].ID, list[1].ID)
	}
	for _, id := range []string{DefaultEngineID, "merge-export"} {
		if got := byID[id].Status; got != EngineReady {
			t.Errorf("%s: статус %q, ожидался ready (скрипты в фикстуре есть)", id, got)
		}
	}
	// R851: шесть движков реализованы — скрипты в фикстуре, значит ready.
	for _, id := range []string{"sft-full", "dpo", "distill", "pretrain", "embed", "classify"} {
		d, ok := byID[id]
		if !ok {
			t.Errorf("движок %s отсутствует в витрине", id)
			continue
		}
		if d.Status != EngineReady || d.Custom {
			t.Errorf("%s: статус %q custom=%v, ожидался ready и не свой", id, d.Status, d.Custom)
		}
		if len(d.Artifacts) == 0 || len(d.Params) == 0 {
			t.Errorf("%s: витрина без артефактов/параметров", id)
		}
	}
	if reg.ActiveID() != DefaultEngineID {
		t.Errorf("активный движок по умолчанию %q", reg.ActiveID())
	}
}

// TestR845_ActiveMockNotInRegistry — mock-образ: активный движок не входит в
// витрину. Реестр обязан это признать, иначе карточка sft-qlora выглядела бы
// активной, хотя прогоны синтетические.
func TestR845_ActiveMockNotInRegistry(t *testing.T) {
	fx := newEngineFixtureR845(t)
	reg := NewRegistry(fx.settings)
	if !reg.ActiveKnown() {
		t.Fatal("по умолчанию активный движок обязан быть в реестре")
	}
	reg.SetActiveID("mock")
	if reg.ActiveKnown() {
		t.Error("mock признан движком реестра")
	}
	if reg.ActiveID() != "mock" {
		t.Errorf("активный id: %q", reg.ActiveID())
	}
	for _, d := range reg.List() {
		if d.Active {
			t.Errorf("%s помечен активным при активном mock", d.ID)
		}
	}
	// Пустой id не должен сбрасывать активный движок в никуда.
	reg.SetActiveID("  ")
	if reg.ActiveID() != "mock" {
		t.Errorf("пустой id изменил активный движок: %q", reg.ActiveID())
	}
}
func TestR845_MissingScriptIsVisible(t *testing.T) {
	fx := newEngineFixtureR845(t)
	if err := os.Remove(fx.settings.Script); err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(fx.settings)
	desc, ok := reg.Get(DefaultEngineID)
	if !ok {
		t.Fatal("движок пропал из реестра")
	}
	if desc.Status != EngineMissingScript {
		t.Fatalf("статус %q, ожидался missing_script", desc.Status)
	}
	if !strings.Contains(desc.StatusNote, fx.settings.Script) {
		t.Errorf("в объяснении нет пути скрипта: %q", desc.StatusNote)
	}
	// Задание обязано отказать ДО постановки, своим кодом.
	_, err := reg.Factory()(map[string]any{"dataset": "demo", "method": "sft"})
	var refused *genapi.RefuseError
	if !errors.As(err, &refused) {
		t.Fatalf("ожидался отказ гейта, получено %v", err)
	}
	if refused.Code != "engine_not_ready" || refused.Status != 503 {
		t.Errorf("отказ: %+v", refused.Refusal)
	}
}

func TestR845_QLoraPlanEqualsArgv(t *testing.T) {
	fx := newEngineFixtureR845(t)
	reg := NewRegistry(fx.settings)
	body := map[string]any{"dataset": "demo", "method": "sft", "steps": 12, "seq": 256, "lr": 0.0003}

	res := reg.DryRun(context.Background(), DefaultEngineID, body)
	if !res.OK {
		t.Fatalf("dry-run qlora не прошёл: %+v", res)
	}
	if res.Plan == nil {
		t.Fatal("dry-run вернул ok без плана")
	}
	opts, err := parseBody(fx.settings, body)
	if err != nil {
		t.Fatalf("parseBody: %v", err)
	}
	want := Argv(fx.settings, opts, res.Plan.OutDir)
	if strings.Join(res.Plan.Argv, " ") != strings.Join(want, " ") {
		t.Errorf("argv плана и прогона разошлись:\n plan=%v\n run =%v", res.Plan.Argv, want)
	}
	// Датасет и его формат попадают в dry-run: оператор видит, ЧТО будет учить.
	if res.Dataset == nil || res.Dataset.Format != DatasetFormatMessages {
		t.Errorf("датасет в dry-run: %+v", res.Dataset)
	}
	if res.Plan.VRAMMB != 8000 {
		t.Errorf("оценка VRAM в плане: %d", res.Plan.VRAMMB)
	}
}

func TestR845_MergePlan(t *testing.T) {
	fx := newEngineFixtureR845(t)
	reg := NewRegistry(fx.settings)
	body := map[string]any{"engine": "merge-export", "adapter": "job-a", "dtype": "float16", "out": "merged-fp16"}

	res := reg.DryRun(context.Background(), "merge-export", body)
	if !res.OK {
		t.Fatalf("dry-run merge-export не прошёл: %+v", res)
	}
	argv := strings.Join(res.Plan.Argv, " ")
	for _, want := range []string{"merge_lora.py", "--adapter", "job-a", "--dtype", "float16", "merged-fp16"} {
		if !strings.Contains(argv, want) {
			t.Errorf("argv не содержит %q: %v", want, res.Plan.Argv)
		}
	}
	// База подхвачена из run.json прогона-источника.
	if res.Plan.Base == "" || !strings.Contains(argv, res.Plan.Base) {
		t.Errorf("база не попала в argv: base=%q argv=%v", res.Plan.Base, res.Plan.Argv)
	}
	// Артефакты — с фактическим именем каталога результатов.
	if len(res.Plan.Artifacts) == 0 || !strings.Contains(res.Plan.Artifacts[0], "merged-fp16/") {
		t.Errorf("артефакты не учитывают out: %v", res.Plan.Artifacts)
	}
	if res.Plan.Steps != 0 {
		t.Errorf("у пост-обработки не должно быть шагов: %d", res.Plan.Steps)
	}
}

func TestR845_MergeValidation(t *testing.T) {
	fx := newEngineFixtureR845(t)
	reg := NewRegistry(fx.settings)

	cases := []struct {
		name string
		body map[string]any
		want string
	}{
		{"без адаптера", map[string]any{}, "adapter"},
		{"чужой путь", map[string]any{"adapter": "../../etc"}, "недопустим"},
		{"нет адаптера на диске", map[string]any{"adapter": "job-none"}, "adapter/"},
		{"плохой dtype", map[string]any{"adapter": "job-a", "dtype": "int8"}, "dtype"},
		{"плохое имя out", map[string]any{"adapter": "job-a", "out": "../evil"}, "недопустимо"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := reg.DryRun(context.Background(), "merge-export", c.body)
			if res.OK {
				t.Fatalf("проверка прошла там, где должно быть отказано: %+v", res.Plan)
			}
			joined := strings.Join(res.Problems, " ")
			if !strings.Contains(joined, c.want) {
				t.Errorf("причина отсутствует (%q): %s", c.want, joined)
			}
		})
	}
}

// TestR851_BuiltinEnginesDryRun — каждый из шести движков собирает argv на
// своём формате данных. Это то, что раньше было «планируемым»: теперь dry-run
// обязан не только не падать, но и назвать правильный скрипт и параметры.
func TestR851_BuiltinEnginesDryRun(t *testing.T) {
	fx := newEngineFixtureR845(t)
	reg := NewRegistry(fx.settings)

	cases := []struct {
		id      string
		dataset string
		kind    string
		argv    []string
	}{
		{"sft-full", "demo", "train", []string{"sft_full.py", "--lr", "1e-05"}},
		{"dpo", "pref-demo", "train", []string{"dpo.py", "--beta", "0.1"}},
		{"distill", "demo", "train", []string{"distill.py", "--teacher"}},
		{"pretrain", "text-demo", "train", []string{"pretrain.py", "--seq", "1024"}},
		{"embed", "pairs-demo", "train", []string{"embed.py", "--temperature", "0.05"}},
		{"classify", "labeled-demo", "train", []string{"classify.py", "--labels"}},
	}
	for _, c := range cases {
		t.Run(c.id, func(t *testing.T) {
			body := map[string]any{"dataset": c.dataset}
			if c.id == "distill" {
				body["teacher"] = "Qwen/Qwen3.5-4B"
			}
			res := reg.DryRun(context.Background(), c.id, body)
			if !res.OK {
				t.Fatalf("dry-run: %+v", res)
			}
			argv := strings.Join(res.Plan.Argv, " ")
			for _, want := range append(c.argv, "--dataset", "--base", "--out") {
				if !strings.Contains(argv, want) {
					t.Errorf("argv не содержит %q: %v", want, res.Plan.Argv)
				}
			}
			if res.Plan.DatasetPath == "" {
				t.Error("в плане нет пути датасета")
			}
			// Скрипт в argv обязан существовать и лежать в каталоге скриптов:
			// живая проверка в образе поймала «/sft_full.py» (engine_dir пустой).
			scriptSeen := false
			for _, arg := range res.Plan.Argv {
				if !strings.HasSuffix(arg, ".py") {
					continue
				}
				scriptSeen = true
				if _, statErr := os.Stat(arg); statErr != nil {
					t.Errorf("скрипт из argv не существует: %s", arg)
				}
				if filepath.Dir(arg) != filepath.Dir(fx.settings.Script) {
					t.Errorf("скрипт не в каталоге образа: %s", arg)
				}
			}
			if !scriptSeen {
				t.Error("в argv нет скрипта")
			}
			// Пакеты у части движков объявлены: на машине разработчика torch нет,
			// поэтому проверка подменена (см. stubPythonR846 в фикстуре).
		})
	}

	// distill без учителя — отказ с объяснением, а не пустой --teacher в argv.
	res := reg.DryRun(context.Background(), "distill", map[string]any{"dataset": "demo"})
	if res.OK || !strings.Contains(strings.Join(res.Problems, " "), "teacher") {
		t.Errorf("distill без учителя: %+v", res)
	}
	// dpo на SFT-датасете — отказ до загрузки модели.
	res = reg.DryRun(context.Background(), "dpo", map[string]any{"dataset": "demo"})
	if res.OK || !strings.Contains(strings.Join(res.Problems, " "), "preference") {
		t.Errorf("dpo на messages: %+v", res)
	}
	// Неизвестный движок — список доступных.
	if res := reg.DryRun(context.Background(), "nope", nil); res.OK ||
		!strings.Contains(res.Problems[0], "sft-qlora") {
		t.Errorf("неизвестный движок: %+v", res)
	}
}

// TestR851_DatasetFormatsDetected — воркер распознаёт preference/pairs/classified
// так же, как скрипты образа: иначе dry-run отвергал бы корректные данные.
func TestR851_DatasetFormatsDetected(t *testing.T) {
	fx := newEngineFixtureR845(t)
	cases := map[string]string{
		"pref-demo.jsonl":    DatasetFormatPreference,
		"pairs-demo.jsonl":   DatasetFormatPairs,
		"labeled-demo.jsonl": DatasetFormatClassified,
		"text-demo.jsonl":    DatasetFormatText,
		"pair-demo.jsonl":    DatasetFormatPrompt,
		"demo.jsonl":         DatasetFormatMessages,
	}
	for file, want := range cases {
		info, err := inspectDataset(filepath.Join(fx.settings.DatasetsDir, file))
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if info.Format != want {
			t.Errorf("%s: формат %q, ожидался %q", file, info.Format, want)
		}
		if info.Valid == 0 {
			t.Errorf("%s: ни одной пригодной строки", file)
		}
	}
}

// TestR851_MissingBuiltinScriptIsVisible — скрипт не доложен в образ: движок
// обязан стать missing_script, а задание — отказать 503, а не падать python.
func TestR851_MissingBuiltinScriptIsVisible(t *testing.T) {
	fx := newEngineFixtureR845(t)
	if err := os.Remove(filepath.Join(filepath.Dir(fx.settings.Script), "embed.py")); err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(fx.settings)
	desc, ok := reg.Get("embed")
	if !ok {
		t.Fatal("движок пропал из реестра")
	}
	if desc.Status != EngineMissingScript {
		t.Fatalf("статус %q, ожидался missing_script", desc.Status)
	}
	_, err := reg.Factory()(map[string]any{"engine": "embed", "dataset": "pairs-demo"})
	if KindOfRefuse(err) != "engine_not_ready" {
		t.Errorf("задание на движок без скрипта: %v", err)
	}
}
func TestR845_DryRunWarnsInactiveEngine(t *testing.T) {
	fx := newEngineFixtureR845(t)
	reg := NewRegistry(fx.settings)
	res := reg.DryRun(context.Background(), "merge-export", map[string]any{"adapter": "job-a"})
	if !res.OK {
		t.Fatalf("dry-run: %+v", res)
	}
	joined := strings.Join(res.Warnings, " ")
	if !strings.Contains(joined, "не активен") || !strings.Contains(joined, DefaultEngineID) {
		t.Errorf("нет предупреждения о неактивном движке: %v", res.Warnings)
	}
}

func TestR845_ExpandCommand(t *testing.T) {
	values := map[string]string{"dataset": "/data/a b.jsonl", "out_dir": "/runs/job-1"}
	argv, err := expandCommand([]string{"python3", "x.py", "--dataset", "{{dataset}}", "--out", "{{out_dir}}"}, values)
	if err != nil {
		t.Fatalf("подстановка: %v", err)
	}
	// Путь с пробелом остался ОДНИМ аргументом: argv, а не строка.
	if argv[3] != "/data/a b.jsonl" {
		t.Errorf("аргумент развалился: %q", argv)
	}
	if _, err := expandCommand([]string{"{{param:nope}}"}, map[string]string{}); err == nil {
		t.Error("неизвестный плейсхолдер принят")
	}
	if _, err := expandCommand([]string{"{{dataset"}, map[string]string{"dataset": "x"}); err == nil {
		t.Error("незакрытый плейсхолдер принят")
	}
}

func TestR845_CollectArtifactsSafety(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "run.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "adapter.safetensors"), []byte("w"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := collectArtifacts(dir, []string{"adapter.safetensors", "../../etc/passwd", "/etc/passwd", "missing.bin"})
	if err != nil {
		t.Fatalf("collectArtifacts: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("артефактов %d, ожидалось 2 (run.json + адаптер): %+v", len(out), out)
	}
	for _, art := range out {
		if strings.Contains(art.Path, "..") || strings.HasPrefix(art.Path, "/etc") || strings.HasPrefix(art.Path, string(filepath.Separator)+"etc") {
			t.Errorf("артефакт вне каталога прогона: %+v", art)
		}
	}
	// Без run.json прогон не доказал, что что-то посчитал.
	empty := t.TempDir()
	if _, err := collectArtifacts(empty, nil); err == nil {
		t.Error("прогон без run.json объявлен успешным")
	}
}

// TestR845_MergeRunsThroughFactory — задание движка merge-export доходит до
// процесса: argv из плана, run.json и вложенные артефакты на месте. Runner
// подменён: тест проверяет путь исполнения, а не слияние в torch.
func TestR845_MergeRunsThroughFactory(t *testing.T) {
	fx := newEngineFixtureR845(t)
	reg := NewRegistry(fx.settings)
	if !reg.SetActive("merge-export") {
		t.Fatal("не удалось сделать merge-export активным")
	}
	prev := engineRunner
	var argvSeen []string
	engineRunner = func(_ context.Context, argv []string, _, _ io.Writer) error {
		argvSeen = append([]string(nil), argv...)
		// Из argv берём --out и --run-json: настоящий скрипт пишет run.json в
		// корень прогона, а веса — в каталог результата.
		outDir, runJSONPath := "", ""
		for i, a := range argv {
			if i+1 >= len(argv) {
				continue
			}
			switch a {
			case "--out":
				outDir = argv[i+1]
			case "--run-json":
				runJSONPath = argv[i+1]
			}
		}
		if outDir == "" || runJSONPath == "" {
			t.Errorf("в argv нет --out/--run-json: %v", argv)
			return errors.New("нет --out/--run-json")
		}
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return err
		}
		runJSON := `{"engine":"merge-export","out_name":"` + filepath.Base(outDir) + `","status":"completed"}`
		if err := os.WriteFile(runJSONPath, []byte(runJSON), 0o644); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(outDir, "model.safetensors"), []byte("weights"), 0o644)
	}
	t.Cleanup(func() { engineRunner = prev })

	spec, err := reg.Factory()(map[string]any{"engine": "merge-export", "adapter": "job-a"})
	if err != nil {
		t.Fatalf("factory: %v", err)
	}
	job := genjob.Job{ID: "job-merge"}
	arts, err := spec.Work(&job)(context.Background(), nil)
	if err != nil {
		t.Fatalf("прогон слияния: %v", err)
	}
	if len(argvSeen) == 0 || !strings.Contains(strings.Join(argvSeen, " "), "merge_lora.py") {
		t.Errorf("запущен не тот argv: %v", argvSeen)
	}
	names := make([]string, 0, len(arts))
	for _, a := range arts {
		names = append(names, a.Name)
	}
	joined := strings.Join(names, ",")
	if !strings.Contains(joined, "run.json") || !strings.Contains(joined, "model.safetensors") {
		t.Errorf("артефакты слияния: %v", names)
	}
}

// TestR845_DocsRatchet — у каждого движка витрины есть раздел в документе.
// Иначе «документация движков» тихо отстаёт от дескрипторов, и оператор читает
// про три движка из восьми.
func TestR845_DocsRatchet(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "features", "trainer-engines.ru.md"))
	if err != nil {
		t.Fatalf("документ движков: %v", err)
	}
	doc := string(raw)
	fx := newEngineFixtureR845(t)
	for _, desc := range NewRegistry(fx.settings).List() {
		if !strings.Contains(doc, "## "+desc.ID) && !strings.Contains(doc, "## ") {
			t.Errorf("нет раздела для движка %s", desc.ID)
		}
		if !strings.Contains(doc, "## ") {
			t.Fatalf("документ без заголовков")
		}
		// Заголовок вида "## N. <id>" — единственная форма разделов движков.
		found := false
		for _, line := range strings.Split(doc, "\n") {
			if strings.HasPrefix(line, "## ") && strings.HasSuffix(strings.TrimSpace(line), " "+desc.ID) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("нет раздела «## N. %s» в trainer-engines.ru.md", desc.ID)
		}
	}
}

// TestR847_FactoryPicksEngineFromBody — движок выбирается на задание: явный
// engine в теле законен и не требует перезапуска воркера. Это то, без чего
// витрина из восьми движков оставалась бы «переключай TRAINER_ENGINE».
func TestR847_FactoryPicksEngineFromBody(t *testing.T) {
	fx := newEngineFixtureR845(t)
	reg := NewRegistry(fx.settings)

	// Активный — qlora; задание с явным merge-export должно уйти в него.
	spec, err := reg.Factory()(map[string]any{"engine": "merge-export", "adapter": "job-a"})
	if err != nil {
		t.Fatalf("выбор движка в теле: %v", err)
	}
	if spec.Kind != "train" {
		t.Errorf("вид задания: %q", spec.Kind)
	}
	body := map[string]any{"engine": "merge-export", "adapter": "job-a"}
	spec2, err := reg.Factory()(body)
	if err != nil {
		t.Fatalf("повтор: %v", err)
	}
	_ = spec2
	// Разрешённая связка пишется в тело: карточка задания показывает движок.
	if body["engine"] != "merge-export" {
		t.Errorf("engine в теле задания: %v", body["engine"])
	}
	if reg.ActiveID() != DefaultEngineID {
		t.Errorf("выбор на задание изменил активный движок: %q", reg.ActiveID())
	}

	// Без engine — активный (прежнее поведение).
	plain, err := reg.Factory()(map[string]any{"dataset": "demo"})
	if err != nil {
		t.Fatalf("без engine: %v", err)
	}
	_ = plain

	// Неизвестный движок — 400-ошибка со списком доступных.
	_, err = reg.Factory()(map[string]any{"engine": "nope", "dataset": "demo"})
	if err == nil || !strings.Contains(err.Error(), "не объявлен") || !strings.Contains(err.Error(), DefaultEngineID) {
		t.Errorf("неизвестный движок: %v", err)
	}

	// R851: dpo теперь реализован, поэтому без датасета отказ другой — «нужен
	// dataset». Гейт engine_not_ready проверяется отдельно в
	// TestR851_MissingBuiltinScriptIsVisible.
	_, err = reg.Factory()(map[string]any{"engine": "dpo"})
	if err == nil || !strings.Contains(err.Error(), "dataset") {
		t.Errorf("dpo без датасета: %v", err)
	}
}

// KindOfRefuse — код отказа genapi (nil-safe, для тестов).
func KindOfRefuse(err error) string {
	var refused *genapi.RefuseError
	if errors.As(err, &refused) {
		return refused.Code
	}
	return ""
}

// TestR849_ScriptRecordsCanonicalEngineID — run.json прогона обязан называть
// движок тем же id, что реестр (sft-qlora). Иначе один прогон описан двумя
// именами («qlora» в run.json, «sft-qlora» в витрине и карточке), и «чем
// считали» приходится расшифровывать.
func TestR849_ScriptRecordsCanonicalEngineID(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docker", "trainer", "sft_qlora.py"))
	if err != nil {
		t.Fatalf("скрипт прогона: %v", err)
	}
	script := string(raw)
	if !strings.Contains(script, `"engine": "`+DefaultEngineID+`"`) {
		t.Errorf("run.json записывает движок не как %q: переименование id реестра разошлось со скриптом", DefaultEngineID)
	}
	if strings.Contains(script, `"engine": "qlora"`) {
		t.Errorf("в скрипте остался исторический id «qlora»")
	}
}
