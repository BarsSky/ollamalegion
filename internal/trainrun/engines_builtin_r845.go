// engines_builtin_r845.go — встроенная витрина движков: что образ умеет и чему
// это учит оператора.
//
// ПОЧЕМУ ВИТРИНА, А НЕ ОДНА ЗАПИСЬ. Вопрос «какой движок мне нужен» решается не
// названием, а разницей: LoRA против полного fine-tune, SFT против DPO,
// дистилляция против предобучения. Эти различия и живут в поле Teaches — без
// него список из семи id был бы ребусом.
//
// ЧЕСТНОСТЬ СТАТУСА. У движка без скрипта в образе статус `planned`, а в витрине
// написано, ЧТО именно нужно доложить. Это не «скоро»: страница обязана
// показывать, что сегодня доступно, а что нет, — иначе первый же выбор в форме
// приведёт к отказу 503 вместо прогона.
package trainrun

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"ollama-loadbalancer/internal/genjob"
)

// DefaultEngineID — движок по умолчанию: базовая SFT-QLoRA. Это самый
// востребованный сценарий и единственный, проверенный живым прогоном.
const DefaultEngineID = "sft-qlora"

// qloraEngine — адаптер существующего прогона (sft_qlora.py) к контракту.
//
// Поведение НЕ меняется: разбор тела — parseBody, argv — Argv, продолжение с
// чекпоинта — resolveResume. Контракт лишь оборачивает их, чтобы у второго
// движка не появилась своя копия этой логики.
type qloraEngine struct{ s Settings }

func (e qloraEngine) Descriptor() EngineDescriptor {
	return EngineDescriptor{
		ID:      DefaultEngineID,
		Version: 1,
		Title:   "SFT-QLoRA (адаптер 4-bit)",
		Teaches: "Как научить модель своему стилю, не переучивая её целиком: " +
			"LoRA-адаптер в 4-bit — это 1-2% весов, карта нужна на 6-8 ГБ вместо 24+.",
		Kind: "train",
		Dataset: DatasetSpec{
			Formats:     []string{DatasetFormatMessages, DatasetFormatPrompt, DatasetFormatText, DatasetFormatAlpaca, DatasetFormatShareGPT},
			MinExamples: 1,
			Example:     `{"messages":[{"role":"user","content":"Сколько идёт доставка?"},{"role":"assistant","content":"По городу — 2 часа."}]}`,
		},
		Params: []ParamSpec{
			{Name: "steps", Title: "Шаги", Type: ParamInt, Default: 50, Help: "сколько шагов оптимизатора (потолок — limits.maxSteps)"},
			{Name: "seq", Title: "Длина контекста", Type: ParamInt, Default: 512, Help: "seq_len; больше — дороже по VRAM"},
			{Name: "lr", Title: "Learning rate", Type: ParamNumber, Default: 2e-4, Help: "обычно 1e-4…5e-4 для LoRA"},
			{Name: "batch", Title: "Batch", Type: ParamInt, Default: 1, Help: "увеличивается только вместе с VRAM"},
			{Name: "resumeFrom", Title: "Продолжить с задания", Type: ParamString, Help: "id прогона с чекпоинтом (resumable в capabilities)"},
		},
		Command:   []string{"python3", "{{script}}", "--dataset", "{{dataset}}", "--base", "{{base_model}}", "--out", "{{out_dir}}"},
		Artifacts: []string{"adapter_model.safetensors", "adapter_config.json"},
		Docs:      "docs/features/trainer-engines.ru.md#sft-qlora",
		// Script — из настроек образа: по нему реестр считает статус
		// («готов / нет скрипта»), поэтому он обязан быть в дескрипторе, а не
		// только в момент Plan.
		Requires: Requires{VRAMMB: 8000, GPU: true,
			Script:         e.s.Script,
			PythonPackages: []string{"torch", "transformers", "peft", "bitsandbytes"}},
	}
}

func (e qloraEngine) Validate(s Settings, req PlanRequest) error {
	_, err := parseBody(s, req.Body)
	return err
}

func (e qloraEngine) Plan(s Settings, req PlanRequest) (EnginePlan, error) {
	opts, err := parseBody(s, req.Body)
	if err != nil {
		return EnginePlan{}, err
	}
	desc := e.Descriptor()
	if status, note := engineStatus(desc); status != EngineReady {
		return EnginePlan{}, fmt.Errorf("%s", note)
	}
	return EnginePlan{
		Engine:        desc.ID,
		Argv:          Argv(s, opts, req.OutDir),
		OutDir:        req.OutDir,
		Artifacts:     desc.Artifacts,
		DatasetPath:   opts.DatasetPath,
		DatasetFormat: "",
		Base:          opts.Base,
		Steps:         opts.Steps,
	}, nil
}

func (e qloraEngine) Collect(runDir string) ([]genjob.Artifact, error) {
	return collectArtifacts(runDir, e.Descriptor().Artifacts)
}

// mergeEngine — слияние LoRA-адаптера с базой (пост-обработка, CPU).
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ ДВИЖОК. Обученный адаптер сам по себе инференсу не годится:
// воркер грузит GGUF/веса базы. Слияние замыкает цикл «обучили → получили файл,
// который воркер умеет грузить», и это единственный движок витрины, которому не
// нужна карта: его можно проверить на любом стенде.
type mergeEngine struct{ s Settings }

// mergeScript — путь к скрипту слияния. Выводится из каталога TRAINER_SCRIPT,
// чтобы один ENV-набор описывал весь набор скриптов образа; отдельная
// переменная нужна, только если скрипт положили в другое место.
func mergeScript(s Settings) string {
	if custom := strings.TrimSpace(os.Getenv("TRAINER_MERGE_SCRIPT")); custom != "" {
		return custom
	}
	if s.Script == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(s.Script), "merge_lora.py")
}

func (e mergeEngine) Descriptor() EngineDescriptor {
	return EngineDescriptor{
		ID:      "merge-export",
		Version: 1,
		Title:   "Слияние адаптера (LoRA → веса)",
		Teaches: "Как из адаптера получить веса для инференса: слияние LoRA с базой " +
			"— это не обучение, карта не нужна, но именно этот шаг замыкает цикл «обучили → запустили».",
		Kind:    "postprocess",
		Dataset: DatasetSpec{Formats: nil, Example: "", MinExamples: 0},
		Params: []ParamSpec{
			{Name: "adapter", Title: "Задание с адаптером", Type: ParamString,
				Help: "id прогона (adapter/ внутри него) — выбирается из установленных"},
			{Name: "base", Title: "База", Type: ParamString, Help: "каталог базы или HF repo id; пусто — база прогона адаптера"},
			{Name: "dtype", Title: "Точность вывода", Type: ParamString, Default: "bfloat16",
				Options: []string{"bfloat16", "float16", "float32"}},
			{Name: "out", Title: "Имя каталога результатов", Type: ParamString, Default: "merged"},
		},
		Command: []string{
			"python3", "{{script}}",
			"--adapter", "{{param:adapter}}",
			"--base", "{{param:base}}",
			"--out", "{{out_path}}",
			"--run-json", "{{run_json}}",
			"--dtype", "{{param:dtype}}",
		},
		Artifacts: []string{"merged/config.json", "merged/model.safetensors"},
		Docs:      "docs/features/trainer-engines.ru.md#merge-export",
		// Скрипт выводится из каталога TRAINER_SCRIPT: один ENV-набор описывает
		// весь набор скриптов образа. Отдельная переменная — только для
		// нестандартной раскладки.
		Requires: Requires{GPU: false, Script: mergeScript(e.s),
			PythonPackages: []string{"torch", "peft", "transformers"}},
	}
}

func (e mergeEngine) Validate(s Settings, req PlanRequest) error {
	_, err := e.Plan(s, req)
	return err
}

func (e mergeEngine) Plan(s Settings, req PlanRequest) (EnginePlan, error) {
	desc := e.Descriptor()
	desc.Requires.Script = mergeScript(s)
	if status, note := engineStatus(desc); status != EngineReady {
		return EnginePlan{}, fmt.Errorf("%s", note)
	}
	body := req.Body
	adapterID := strings.TrimSpace(strOr(body, "adapter"))
	if adapterID == "" {
		return EnginePlan{}, fmt.Errorf("не задано задание с адаптером: укажите поле adapter (id прогона, у которого есть adapter/)")
	}
	adapterDir, err := resolveAdapterDir(s, adapterID)
	if err != nil {
		return EnginePlan{}, err
	}
	base := strings.TrimSpace(strOr(body, "base"))
	if base == "" {
		base = readRunModel(filepath.Join(s.RunsDir, adapterID))
	}
	if base == "" {
		return EnginePlan{}, fmt.Errorf("не задана база: укажите base (каталог базы или HF repo id) — из run.json задания её взять не удалось")
	}
	dtype := strings.ToLower(strings.TrimSpace(strOr(body, "dtype")))
	switch dtype {
	case "":
		dtype = "bfloat16"
	case "bfloat16", "float16", "float32":
	default:
		return EnginePlan{}, fmt.Errorf("dtype %q не поддержан: bfloat16|float16|float32", dtype)
	}
	outName := strings.TrimSpace(strOr(body, "out"))
	if outName == "" {
		outName = "merged"
	}
	if strings.ContainsAny(outName, `/\`) || outName == "." || outName == ".." {
		return EnginePlan{}, fmt.Errorf("имя каталога результатов %q недопустимо: только простое имя", outName)
	}

	values := map[string]string{
		"script":        desc.Requires.Script,
		"dataset":       "",
		"base_model":    base,
		"out_dir":       req.OutDir,
		"out_path":      filepath.Join(req.OutDir, outName),
		"run_json":      filepath.Join(req.OutDir, "run.json"),
		"adapter":       adapterDir,
		"out":           outName,
		"param:adapter": adapterDir,
		"param:base":    base,
		"param:dtype":   dtype,
		"param:out":     outName,
	}
	argv, err := expandCommand(desc.Command, values)
	if err != nil {
		return EnginePlan{}, err
	}
	// Артефакты — с ФАКТИЧЕСКИМ именем каталога результатов: коллектор не гадает,
	// а берёт пути из плана (run.json добавит collectArtifacts).
	artifacts := make([]string, 0, len(desc.Artifacts))
	for _, name := range desc.Artifacts {
		artifacts = append(artifacts, strings.Replace(name, "merged/", outName+"/", 1))
	}
	return EnginePlan{
		Engine:    desc.ID,
		Argv:      argv,
		OutDir:    req.OutDir,
		Artifacts: artifacts,
		Base:      base,
	}, nil
}

func (e mergeEngine) Collect(runDir string) ([]genjob.Artifact, error) {
	// Запасной путь (без плана): имя каталога результатов — из run.json, иначе
	// стандартное. Основной путь собирает артефакты по plan.Artifacts.
	outName := "merged"
	if name := readRunField(runDir, "out_name"); name != "" {
		outName = name
	}
	desc := e.Descriptor()
	rel := make([]string, 0, len(desc.Artifacts))
	for _, name := range desc.Artifacts {
		rel = append(rel, strings.Replace(name, "merged/", outName+"/", 1))
	}
	return collectArtifacts(runDir, rel)
}

// builtinEngines — витрина в порядке «сначала простое».
//
// Реализованные движки (sft-qlora, merge-export) идут первыми. Остальные шесть
// (R851) описаны манифестами и работают тем же кодом, что свои движки
// (manifestEngine): argv, параметры, пути и артефакты — данные, а не шесть
// копий кода. Скрипты лежат рядом с TRAINER_SCRIPT в образе; появится скрипт в
// образе — движок станет ready без правки реестра.
func builtinEngines(s Settings) []Engine {
	engines := []Engine{qloraEngine{s: s}, mergeEngine{s: s}}
	for _, m := range builtinManifestsR851(s) {
		engines = append(engines, &manifestEngine{s: s, m: m, builtin: true})
	}
	return engines
}

// builtinManifestsR851 — шесть движков витрины: данные и argv.
//
// Скрипты выводятся из каталога TRAINER_SCRIPT: один ENV-набор описывает весь
// набор скриптов образа (как у merge-export). Общие аргументы (dataset/base/out)
// одинаковы у всех, поэтому собраны одной функцией — расхождение в них было бы
// дефектом «движок не принимает --base».
func builtinManifestsR851(s Settings) []EngineManifest {
	scriptDir := filepath.Dir(s.Script)
	script := func(name string) string { return filepath.Join(scriptDir, name) }
	args := func(extra ...string) []string {
		base := []string{"--dataset", "{{dataset}}", "--base", "{{base_model}}", "--out", "{{out_dir}}"}
		return append(base, extra...)
	}

	return []EngineManifest{
		{
			ID: "sft-full", Version: 1, Title: "SFT полным fine-tune",
			Teaches: "Чем полный fine-tune отличается от LoRA: обновляются ВСЕ веса — больше качества на своём домене, но в 3-4 раза больше VRAM и времени.",
			Kind:    "train",
			InputFormats: []string{DatasetFormatMessages, DatasetFormatPrompt, DatasetFormatText,
				DatasetFormatAlpaca, DatasetFormatShareGPT},
			Paths: ManifestPaths{Dataset: PathRequired, BaseModel: PathRequired},
			Command: append([]string{"python3", "{{engine_dir}}/sft_full.py"}, args(
				"--steps", "{{param:steps}}", "--seq", "{{param:seq}}",
				"--lr", "{{param:lr}}", "--batch", "{{param:batch}}")...),
			Params: []ParamSpec{
				{Name: "steps", Title: "Шаги", Type: ParamInt, Default: 50},
				{Name: "seq", Title: "Длина контекста", Type: ParamInt, Default: 512},
				{Name: "lr", Title: "Learning rate", Type: ParamNumber, Default: 1e-5},
				{Name: "batch", Title: "Batch", Type: ParamInt, Default: 1},
			},
			Artifacts: []string{"config.json", "model.safetensors"},
			Requires:  Requires{VRAMMB: 24000, GPU: true, Script: script("sft_full.py")},
			Docs:      "docs/features/trainer-engines.ru.md#sft-full",
		},
		{
			ID: "dpo", Version: 1, Title: "DPO (предпочтения)",
			Teaches:      "Выравнивание без RL-инфраструктуры: модель учится предпочитать выбранный ответ отвергнутому — пара chosen/rejected вместо одной правильной реплики.",
			Kind:         "train",
			InputFormats: []string{DatasetFormatPreference},
			Paths:        ManifestPaths{Dataset: PathRequired, BaseModel: PathRequired},
			Command: append([]string{"python3", "{{engine_dir}}/dpo.py"}, args(
				"--steps", "{{param:steps}}", "--seq", "{{param:seq}}",
				"--lr", "{{param:lr}}", "--beta", "{{param:beta}}")...),
			Params: []ParamSpec{
				{Name: "steps", Title: "Шаги", Type: ParamInt, Default: 50},
				{Name: "seq", Title: "Длина контекста", Type: ParamInt, Default: 512},
				{Name: "lr", Title: "Learning rate", Type: ParamNumber, Default: 5e-5},
				{Name: "beta", Title: "Beta (привязка к опорной модели)", Type: ParamNumber,
					Default: 0.1, Help: "меньше — дальше от базы, больше — консервативнее"},
			},
			Artifacts: []string{"adapter_model.safetensors", "adapter_config.json"},
			Requires: Requires{VRAMMB: 9000, GPU: true, Script: script("dpo.py"),
				PythonPackages: []string{"torch", "peft", "transformers"}},
			Docs: "docs/features/trainer-engines.ru.md#dpo",
		},
		{
			ID: "distill", Version: 1, Title: "Дистилляция (учитель → ученик)",
			Teaches: "Как перенести поведение большой модели в маленькую: ученик учится на распределении вероятностей учителя, а не только на правильных ответах.",
			Kind:    "train",
			InputFormats: []string{DatasetFormatMessages, DatasetFormatPrompt,
				DatasetFormatText, DatasetFormatAlpaca, DatasetFormatShareGPT},
			Paths: ManifestPaths{Dataset: PathRequired, BaseModel: PathRequired},
			Command: append([]string{"python3", "{{engine_dir}}/distill.py"}, args(
				"--teacher", "{{param:teacher}}",
				"--steps", "{{param:steps}}", "--seq", "{{param:seq}}",
				"--lr", "{{param:lr}}", "--temperature", "{{param:temperature}}")...),
			Params: []ParamSpec{
				{Name: "teacher", Title: "Модель-учитель", Type: ParamString,
					Help: "каталог внутри TRAINER_MODELS_DIR или HF repo id"},
				{Name: "steps", Title: "Шаги", Type: ParamInt, Default: 50},
				{Name: "seq", Title: "Длина контекста", Type: ParamInt, Default: 512},
				{Name: "lr", Title: "Learning rate", Type: ParamNumber, Default: 2e-4},
				{Name: "temperature", Title: "Температура", Type: ParamNumber, Default: 2.0},
			},
			Artifacts: []string{"adapter_model.safetensors", "adapter_config.json"},
			Requires: Requires{VRAMMB: 16000, GPU: true, Script: script("distill.py"),
				PythonPackages: []string{"torch", "peft", "transformers"}},
			Docs: "docs/features/trainer-engines.ru.md#distill",
		},
		{
			ID: "pretrain", Version: 1, Title: "Продолжение предобучения (CPT)",
			Teaches:      "Чем pretrain отличается от SFT: модель учится продолжать сырой текст, а не отвечать в диалоге — так добавляют домен, не ломая инструкции. Здесь CPT делается LoRA-адаптером: полный CPT крупной базы требует десятков ГБ VRAM и часов.",
			Kind:         "train",
			InputFormats: []string{DatasetFormatText},
			Paths:        ManifestPaths{Dataset: PathRequired, BaseModel: PathRequired},
			Command: append([]string{"python3", "{{engine_dir}}/pretrain.py"}, args(
				"--steps", "{{param:steps}}", "--seq", "{{param:seq}}",
				"--lr", "{{param:lr}}")...),
			Params: []ParamSpec{
				{Name: "steps", Title: "Шаги", Type: ParamInt, Default: 100},
				{Name: "seq", Title: "Длина контекста", Type: ParamInt, Default: 1024},
				{Name: "lr", Title: "Learning rate", Type: ParamNumber, Default: 2e-4},
			},
			Artifacts: []string{"adapter_model.safetensors", "adapter_config.json"},
			Requires: Requires{VRAMMB: 12000, GPU: true, Script: script("pretrain.py"),
				PythonPackages: []string{"torch", "peft", "transformers"}},
			Docs: "docs/features/trainer-engines.ru.md#pretrain",
		},
		{
			ID: "embed", Version: 1, Title: "Эмбеддинги (пары)",
			Teaches:      "Контрастивное обучение: модель учится класть близкие по смыслу тексты рядом — это поиск и кластеризация, а не генерация.",
			Kind:         "train",
			InputFormats: []string{DatasetFormatPairs},
			Paths:        ManifestPaths{Dataset: PathRequired, BaseModel: PathRequired},
			Command: append([]string{"python3", "{{engine_dir}}/embed.py"}, args(
				"--steps", "{{param:steps}}", "--seq", "{{param:seq}}",
				"--lr", "{{param:lr}}", "--temperature", "{{param:temperature}}")...),
			Params: []ParamSpec{
				{Name: "steps", Title: "Шаги", Type: ParamInt, Default: 100},
				{Name: "seq", Title: "Длина контекста", Type: ParamInt, Default: 256},
				{Name: "lr", Title: "Learning rate", Type: ParamNumber, Default: 2e-5},
				{Name: "temperature", Title: "Температура InfoNCE", Type: ParamNumber, Default: 0.05},
			},
			Artifacts: []string{"config.json", "model.safetensors"},
			Requires:  Requires{VRAMMB: 6000, GPU: true, Script: script("embed.py")},
			Docs:      "docs/features/trainer-engines.ru.md#embed",
		},
		{
			ID: "classify", Version: 1, Title: "Классификация (голова)",
			Teaches:      "Лёгкий supervised: поверх модели ставится классификационная голова — дешевле генерации, но применимо только к закрытому набору меток.",
			Kind:         "train",
			InputFormats: []string{DatasetFormatClassified},
			Paths:        ManifestPaths{Dataset: PathRequired, BaseModel: PathRequired},
			Command: append([]string{"python3", "{{engine_dir}}/classify.py"}, args(
				"--steps", "{{param:steps}}", "--seq", "{{param:seq}}",
				"--lr", "{{param:lr}}", "--labels", "{{param:labels}}")...),
			Params: []ParamSpec{
				{Name: "steps", Title: "Шаги", Type: ParamInt, Default: 100},
				{Name: "seq", Title: "Длина контекста", Type: ParamInt, Default: 256},
				{Name: "lr", Title: "Learning rate", Type: ParamNumber, Default: 2e-5},
				{Name: "labels", Title: "Метки", Type: ParamString, Default: "",
					Help: "через запятую; пусто — из данных по алфавиту"},
			},
			Artifacts: []string{"config.json", "model.safetensors"},
			Requires:  Requires{VRAMMB: 6000, GPU: true, Script: script("classify.py")},
			Docs:      "docs/features/trainer-engines.ru.md#classify",
		},
	}
}

// expandCommand подставляет плейсхолдеры в argv-шаблон.
//
// ТОЛЬКО ARGV. Команда не склеивается в строку и не отдаётся shell: путь с
// пробелом или `;` остаётся одним аргументом. Неизвестный плейсхолдер — ошибка:
// молча оставить `{{param:x}}` в argv значило бы передать python мусор вместо
// значения и получить непонятный сбой.
func expandCommand(command []string, values map[string]string) ([]string, error) {
	out := make([]string, 0, len(command))
	for _, token := range command {
		expanded, err := expandToken(token, values)
		if err != nil {
			return nil, err
		}
		out = append(out, expanded)
	}
	return out, nil
}

func expandToken(token string, values map[string]string) (string, error) {
	var b strings.Builder
	rest := token
	for {
		start := strings.Index(rest, "{{")
		if start < 0 {
			b.WriteString(rest)
			return b.String(), nil
		}
		b.WriteString(rest[:start])
		end := strings.Index(rest[start:], "}}")
		if end < 0 {
			return "", fmt.Errorf("плейсхолдер не закрыт в %q", token)
		}
		name := strings.TrimSpace(rest[start+2 : start+end])
		value, ok := values[name]
		if !ok {
			return "", fmt.Errorf("неизвестный плейсхолдер {{%s}} в команде движка", name)
		}
		b.WriteString(value)
		rest = rest[start+end+2:]
	}
}

// resolveAdapterDir — каталог adapter/ внутри прогона. Проверка пути как у
// датасетов: id задания не должен управлять файловой системой.
func resolveAdapterDir(s Settings, id string) (string, error) {
	clean := strings.TrimSpace(id)
	if clean == "" || strings.ContainsAny(clean, `/\`) || clean == "." || clean == ".." {
		return "", fmt.Errorf("id задания %q недопустим: только имя задания", id)
	}
	dir := filepath.Join(s.RunsDir, clean, "adapter")
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return "", fmt.Errorf("у задания %q нет adapter/ (папка не найдена): слияние возможно только после прогона с адаптером", clean)
	}
	return dir, nil
}

// readRunModel — база, записанная прогоном, из которого взяли адаптер.
func readRunModel(runDir string) string { return readRunField(runDir, "model") }

// readRunField — строковое поле из run.json прогона.
//
// ПОЧЕМУ НЕ СТРУКТУРА. run.json пишут разные движки (и позже — кастомные), у них
// разные наборы полей; жёсткая схема заставила бы держать общий тип ради двух
// строк. Читаем как map и берём строку.
func readRunField(runDir, field string) string {
	raw, err := os.ReadFile(filepath.Join(runDir, "run.json"))
	if err != nil {
		return ""
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return ""
	}
	if v, ok := fields[field].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}
