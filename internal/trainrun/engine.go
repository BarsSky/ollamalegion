// engine.go — R845: контракт движка обучения.
//
// ЗАЧЕМ КОНТРАКТ, ЕСЛИ ДВИЖОК ОДИН. Пока прогон один (SFT-QLoRA), «движок» —
// это две строки в main.go: имя из env и ветка factory. Как только движков
// больше одного (полный fine-tune, DPO, дистилляция, слияние адаптера), такой
// развилки становится недостаточно: странице нужно ЗНАТЬ, что движок умеет и
// чего ему не хватает, оператору — увидеть argv ДО запуска, а прогону —
// записать, чем именно он считал. Поэтому движок описывается данными
// (EngineDescriptor), а не только кодом:
//
//	descriptor → витрина (что изучает, какие данные, требования)
//	Validate   → отказ ДО постановки (данные, пути, окружение)
//	Plan       → argv + каталог вывода + ожидаемые артефакты (dry-run)
//	Collect    → что действительно появилось на диске
//
// ГРАНИЦА ОТВЕТСТВЕННОСТИ. Контракт не запускает процесс и не пишет прогресс:
// это делает RunPlan (trainrun.go), один на все движки. Иначе каждый новый
// движок приносил бы свою копию «лог + прогресс + артефакты», и расхождения
// между ними выяснялись бы на живом прогоне.
package trainrun

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"ollama-loadbalancer/internal/genapi"
	"ollama-loadbalancer/internal/genjob"
)

// Статусы движка в витрине.
const (
	// EngineReady — движок можно запускать: скрипт в образе, данные проверяемы.
	EngineReady = "ready"
	// EngineMissingScript — движок объявлен, но скрипта в образе нет (образ не
	// тот или файл не доложили). Это НЕ «скоро»: это поломка сборки.
	EngineMissingScript = "missing_script"
	// EnginePlanned — движок объявлен в витрине, но ещё не реализован: страница
	// показывает, чему он будет учить, и честно говорит «недоступен».
	EnginePlanned = "planned"
)

// Типы параметров для схемы (WebUI рисует по ним поля).
const (
	ParamNumber = "number"
	ParamInt    = "int"
	ParamString = "string"
	ParamBool   = "bool"
)

// DatasetSpec — какие данные движок принимает и как выглядит строка.
//
// Формат — из тех, что понимает разбор датасетов (datasets.go): messages,
// prompt, text, alpaca, sharegpt. Список НЕ декоративный: Validate сверяет
// фактический формат файла с этим списком и отказывает ДО запуска — «DPO на
// датасете без chosen/rejected» иначе выяснялся бы падением python через минуту.
type DatasetSpec struct {
	Formats     []string `json:"formats"`
	Example     string   `json:"example,omitempty"`
	MinExamples int      `json:"minExamples,omitempty"`
}

// ParamSpec — гиперпараметр движка. Схема нужна и странице (нарисовать поле),
// и dry-run (проверить значение), поэтому она приходит из дескриптора, а не из
// HTML.
type ParamSpec struct {
	Name    string   `json:"name"`
	Title   string   `json:"title,omitempty"`
	Type    string   `json:"type"`
	Default any      `json:"default,omitempty"`
	Min     *float64 `json:"min,omitempty"`
	Max     *float64 `json:"max,omitempty"`
	Options []string `json:"options,omitempty"`
	Help    string   `json:"help,omitempty"`
}

// Requires — требования к окружению. Проверяются на dry-run, а статус
// («готов/нет скрипта») — из того же поля: одна правда о требовании.
type Requires struct {
	VRAMMB         int      `json:"vramMb,omitempty"`
	GPU            bool     `json:"gpu"`
	PythonPackages []string `json:"pythonPackages,omitempty"`
	Script         string   `json:"script,omitempty"`
	Files          []string `json:"files,omitempty"`
}

// EngineDescriptor — карточка движка. Она же — JSON витрины.
type EngineDescriptor struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	Title   string `json:"title"`
	// Teaches — «чему учит оператора»: чем этот движок отличается от соседнего.
	// Без этого витрина превратилась бы в список непонятных названий.
	Teaches string `json:"teaches"`
	// Kind — "train" (обучение) или "postprocess" (слияние адаптера, экспорт).
	Kind    string      `json:"kind"`
	Dataset DatasetSpec `json:"dataset"`
	Params  []ParamSpec `json:"params"`
	// Command — argv-шаблон. Только argv: склейка в shell запрещена (путь с
	// пробелом или `;` не должен превращаться в команду).
	Command   []string `json:"command"`
	Artifacts []string `json:"artifacts"`
	Docs      string   `json:"docs,omitempty"`
	Requires  Requires `json:"requires"`
	Custom    bool     `json:"custom"`

	// Статус заполняется реестром при выдаче (зависит от образа, а не от кода).
	Status     string `json:"status"`
	StatusNote string `json:"statusNote,omitempty"`
	// ManifestHash — sha256 манифеста своего движка (пусто у встроенных). По
	// нему оператор видит, какая ВЕРСИЯ своего движка сейчас в реестре.
	ManifestHash string `json:"manifestHash,omitempty"`
	// Active — движок, которым пойдут задания. Флаг живёт в дескрипторе, а не
	// только в корне списка: страница рисует карточки и не должна сверять id с
	// отдельным полем (расхождение двух форм уже было поводом для дефекта).
	Active bool `json:"active"`
}

// EnginePlan — что именно будет запущено. Это же уходит в dry-run.
type EnginePlan struct {
	Engine        string   `json:"engine"`
	Argv          []string `json:"argv"`
	OutDir        string   `json:"outDir,omitempty"`
	Artifacts     []string `json:"artifacts"`
	DatasetPath   string   `json:"datasetPath,omitempty"`
	DatasetFormat string   `json:"datasetFormat,omitempty"`
	Base          string   `json:"base,omitempty"`
	Steps         int      `json:"steps,omitempty"`
	VRAMMB        int      `json:"vramMb,omitempty"`
	// ManifestHash/ManifestJSON — манифест своего движка (R846). Копия кладётся
	// в каталог задания перед запуском: прогон обязан быть воспроизводим даже
	// если манифест потом поправят.
	ManifestHash string `json:"manifestHash,omitempty"`
	ManifestJSON []byte `json:"-"`
}

// PlanRequest — вход для Plan: тело запроса и каталог вывода (в dry-run —
// предварительный путь, без создания).
type PlanRequest struct {
	Body   map[string]any
	OutDir string
}

// Engine — контракт движка.
type Engine interface {
	Descriptor() EngineDescriptor
	// Validate проверяет данные/пути/окружение. Ошибка — 400 до постановки.
	Validate(s Settings, req PlanRequest) error
	// Plan собирает план запуска; Validate внутри не дублируется, Plan может
	// вернуть ошибку, если собрать argv невозможно.
	Plan(s Settings, req PlanRequest) (EnginePlan, error)
	// Collect — артефакты прогона. Реализация по умолчанию — по списку
	// Descriptor().Artifacts.
	Collect(runDir string) ([]genjob.Artifact, error)
}

// Registry — движки, доступные этому образу, и активный движок.
type Registry struct {
	s       Settings
	engines []Engine
	byID    map[string]Engine
	order   []string
	active  string
	// customProblems — почему свой движок не загрузился. Отдаётся в витрину:
	// «движка нет» и «движок сломан» — разные состояния.
	customProblems []string
}

// NewRegistry собирает встроенные движки. Кастомные из TRAINER_ENGINES_DIR
// добавляются отдельно (A2): реестр не должен зависеть от наличия каталога.
func NewRegistry(s Settings) *Registry {
	r := &Registry{s: s, byID: map[string]Engine{}}
	for _, e := range builtinEngines(s) {
		r.add(e)
	}
	// R846: свои движки из TRAINER_ENGINES_DIR. Их проблемы не валят тренер —
	// это опциональные данные оператора, но видны в витрине.
	r.loadCustom()
	r.active = DefaultEngineID
	if _, ok := r.byID[r.active]; !ok && len(r.order) > 0 {
		r.active = r.order[0]
	}
	// Порядок витрины НЕ сортируется: он задан осознанно (сначала простые
	// движки, потом сложные) — алфавит перемешал бы обучение с пост-обработкой.
	return r
}

func (r *Registry) add(e Engine) {
	id := e.Descriptor().ID
	if id == "" {
		return
	}
	if _, dup := r.byID[id]; dup {
		return
	}
	r.byID[id] = e
	r.engines = append(r.engines, e)
	r.order = append(r.order, id)
}

// Settings — настройки, с которыми собран реестр (нужны API данных/железа).
func (r *Registry) Settings() Settings { return r.s }

// ActiveID — движок, которым по умолчанию ставятся задания.
func (r *Registry) ActiveID() string { return r.active }

// SetActive меняет активный движок (TRAINER_ENGINE/флаг). Неизвестный id не
// принимается: опечатка в env не должна молча оставить синтетику.
func (r *Registry) SetActive(id string) bool {
	if _, ok := r.byID[id]; !ok {
		return false
	}
	r.active = id
	return true
}

// SetActiveID задаёт активный движок произвольным id, включая `mock`, которого
// нет среди встроенных движков (в mock-образе прогон синтетический, его
// реализация живёт в genapi, а не в реестре). Нужен, чтобы витрина честно
// говорила «активен mock», а не приписывала активность sft-qlora.
func (r *Registry) SetActiveID(id string) {
	if strings.TrimSpace(id) != "" {
		r.active = strings.TrimSpace(id)
	}
}

// ActiveKnown — представлен ли активный движок в реестре.
func (r *Registry) ActiveKnown() bool {
	_, ok := r.byID[r.active]
	return ok
}

// Engine — движок по id.
func (r *Registry) Engine(id string) (Engine, bool) {
	e, ok := r.byID[strings.TrimSpace(id)]
	return e, ok
}

// List — дескрипторы с вычисленным статусом, в порядке витрины.
func (r *Registry) List() []EngineDescriptor {
	out := make([]EngineDescriptor, 0, len(r.order))
	for _, id := range r.order {
		e := r.byID[id]
		desc := e.Descriptor()
		desc.Status, desc.StatusNote = engineStatus(desc)
		desc.Active = desc.ID == r.active
		out = append(out, desc)
	}
	return out
}

// Get — одна карточка.
func (r *Registry) Get(id string) (EngineDescriptor, bool) {
	e, ok := r.Engine(id)
	if !ok {
		return EngineDescriptor{}, false
	}
	desc := e.Descriptor()
	desc.Status, desc.StatusNote = engineStatus(desc)
	desc.Active = desc.ID == r.active
	return desc, true
}

// engineStatus — статус по факту окружения: скрипт есть/нет.
//
// ПОЧЕМУ ТОЛЬКО СКРИПТ, А НЕ PYTHON-ПАКЕТЫ. Проверка `python3 -c "import torch"`
// стоит секунды, а статус спрашивают на каждый показ страницы. Пакеты
// проверяются в dry-run — там, где оператор осознанно просит «проверьте этот
// движок». Статус же отвечает на другой вопрос: «этот образ вообще тот?».
func engineStatus(desc EngineDescriptor) (string, string) {
	if desc.Requires.Script == "" {
		if desc.Custom {
			// Свой движок без скрипта законен: команда может вызывать бинарь
			// напрямую. Валидность манифеста уже проверена при загрузке.
			return EngineReady, ""
		}
		if desc.StatusNote != "" {
			return EnginePlanned, desc.StatusNote
		}
		return EnginePlanned, "движок объявлен, скрипт ещё не реализован"
	}
	if _, err := os.Stat(desc.Requires.Script); err != nil {
		return EngineMissingScript, fmt.Sprintf("скрипт движка не найден в образе: %s", desc.Requires.Script)
	}
	return EngineReady, ""
}

// DryRun — проверка без запуска: то, что оператор видит перед первым прогоном.
//
// ЗАЧЕМ ОТДЕЛЬНАЯ РУЧКА. Форма «Обучение» собирается из параметров, и ошибку в
// них (seq 100000, база не задана, датасет не того формата) дешевле показать
// текстом, чем ждать failed прогона. Dry-run НИЧЕГО не создаёт и не запускает:
// даже каталог вывода — предварительный путь.
type DryRunResult struct {
	Engine   string       `json:"engine"`
	OK       bool         `json:"ok"`
	Status   string       `json:"status"`
	Problems []string     `json:"problems,omitempty"`
	Warnings []string     `json:"warnings,omitempty"`
	Plan     *EnginePlan  `json:"plan,omitempty"`
	Dataset  *DatasetInfo `json:"dataset,omitempty"`
	Requires Requires     `json:"requires"`
}

// DryRun собирает план для движка id и объясняет, почему он не поедет.
func (r *Registry) DryRun(_ context.Context, id string, body map[string]any) DryRunResult {
	desc, ok := r.Get(id)
	if !ok {
		return DryRunResult{
			Engine:   id,
			Status:   "unknown",
			Problems: []string{fmt.Sprintf("движок %q не объявлен (доступны: %s)", id, strings.Join(r.IDs(), ", "))},
		}
	}
	res := DryRunResult{Engine: desc.ID, Status: desc.Status, Requires: desc.Requires}
	switch desc.Status {
	case EnginePlanned:
		res.Problems = append(res.Problems, desc.StatusNote)
		return res
	case EngineMissingScript:
		res.Problems = append(res.Problems, desc.StatusNote)
		return res
	}
	if desc.ID != r.active && strings.TrimSpace(strOr(body, "engine")) == "" {
		// Проверять чужой движок законно, но если движок НЕ выбран в теле — прогон
		// пойдёт активным: об этом нужно сказать до запуска, а не после. Если
		// тело содержит engine, это уже выбор, и предупреждать не о чем.
		res.Warnings = append(res.Warnings,
			fmt.Sprintf("движок %q не активен: без поля engine задание запустится движком %q", desc.ID, r.active))
	}
	e, _ := r.Engine(desc.ID)
	req := PlanRequest{Body: body, OutDir: filepath.Join(r.s.RunsDir, "job-preview")}
	if err := e.Validate(r.s, req); err != nil {
		res.Problems = append(res.Problems, err.Error())
		return res
	}
	// Dry-run — единственное место, где проверяются python-пакеты: проверка
	// стоит секунды, а витрину спрашивают постоянно.
	if checker, ok := e.(interface{ CheckPackages(Settings) error }); ok {
		if err := checker.CheckPackages(r.s); err != nil {
			res.Problems = append(res.Problems, err.Error())
			return res
		}
	}
	plan, err := e.Plan(r.s, req)
	if err != nil {
		res.Problems = append(res.Problems, err.Error())
		return res
	}
	plan.VRAMMB = desc.Requires.VRAMMB
	res.Plan = &plan
	if plan.DatasetPath != "" {
		if info, inspectErr := inspectDataset(plan.DatasetPath); inspectErr == nil {
			res.Dataset = &info
		}
	}
	res.OK = true
	return res
}

// IDs — идентификаторы движков в порядке витрины.
func (r *Registry) IDs() []string {
	out := make([]string, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, id)
	}
	return out
}

// Factory — фабрика прогонов для genapi на выбранном движке.
//
// Движок берётся из активного id, а не из тела: клиент не должен уметь
// запустить движок, который оператор не выбрал (у кастомного движка это была бы
// дыра в изоляции). Позже выбор движка на задание делается явным полем при
// включении кастомных движков — с той же проверкой по реестру.
func (r *Registry) Factory() genapi.Factory {
	return func(body map[string]any) (genapi.Spec, error) {
		// R847: движок выбирается НА ЗАДАНИЕ, а не только переменной окружения.
		// Пока движков было два и оба запускались перезапуском контейнера, «выбор»
		// был сменой env; с витриной из восьми (и своими движками) это уже
		// нерабочий способ. Явный engine в теле — законный выбор, отсутствие —
		// активный движок (прежнее поведение).
		engineID := r.active
		if explicit := strings.TrimSpace(strOr(body, "engine")); explicit != "" {
			engineID = explicit
		}
		e, ok := r.Engine(engineID)
		if !ok {
			return genapi.Spec{}, fmt.Errorf("движок %q не объявлен (доступны: %s)",
				engineID, strings.Join(r.IDs(), ", "))
		}
		desc := e.Descriptor()
		if status, note := engineStatus(desc); status != EngineReady {
			return genapi.Spec{}, &genapi.RefuseError{Refusal: genapi.Refusal{
				Status:  503,
				Code:    "engine_not_ready",
				Message: fmt.Sprintf("движок %q недоступен: %s", desc.ID, note),
				Hint:    "выберите другой движок (GET /api/train/engines) или доложите скрипт в образ",
				Fields:  map[string]any{"engine": desc.ID, "status": status},
			}}
		}
		spec, err := newEngineSpec(r.s, e, body)
		if err != nil {
			return genapi.Spec{}, err
		}
		return spec, nil
	}
}

// newEngineSpec — разбор тела в задание прогона. Один на все движки: разница
// только в плане, а не в жизненном цикле задания.
func newEngineSpec(s Settings, e Engine, body map[string]any) (genapi.Spec, error) {
	// outDir зависит от id задания, который известен только в Work, поэтому
	// argv собирается там же. Dry-run собирает argv с предварительным путём.
	if err := e.Validate(s, PlanRequest{Body: body, OutDir: ""}); err != nil {
		return genapi.Spec{}, err
	}
	engineID := e.Descriptor().ID
	body["engine"] = engineID
	return genapi.Spec{
		Kind: "train",
		Work: func(job *genjob.Job) genapi.Work {
			return func(ctx context.Context, p *genjob.Progress) ([]genjob.Artifact, error) {
				outDir := filepath.Join(s.RunsDir, job.ID)
				plan, err := e.Plan(s, PlanRequest{Body: body, OutDir: outDir})
				if err != nil {
					return nil, err
				}
				return RunPlan(ctx, s, plan, job.ID, p, engineRunner)
			}
		},
	}, nil
}

// engineRunner — запуск процесса для заданий. Переменная, а не прямой вызов:
// тест движков проверяет план и артефакты БЕЗ python, а тест, который молча
// пропускается на машине без torch, не стережёт ничего.
var engineRunner Runner = ExecRunner

// RunPlan — единственная точка запуска процесса: каталог, лог, прогресс,
// артефакты. Пришла на смену копии внутри Run, чтобы второй движок не завёл
// второй лог и второй прогресс.
func RunPlan(ctx context.Context, s Settings, plan EnginePlan, jobID string, p *genjob.Progress, runner Runner) ([]genjob.Artifact, error) {
	if len(plan.Argv) == 0 {
		return nil, fmt.Errorf("план движка %q пуст: нет argv (ошибка сборки, а не прогона)", plan.Engine)
	}
	return runPlan(ctx, s, plan, jobID, p, runner)
}

// collectArtifacts — артефакты по списку относительных путей.
//
// run.json обязателен у ЛЮБОГО движка: по нему карточка «completed» доказывает,
// что прогон действительно что-то посчитал. Путь с «..» отвергается: список
// приходит из дескриптора (а позже — из манифеста кастомного движка).
func collectArtifacts(runDir string, rel []string) ([]genjob.Artifact, error) {
	runJSON := filepath.Join(runDir, "run.json")
	if _, err := os.Stat(runJSON); err != nil {
		return nil, fmt.Errorf("прогон не оставил run.json в %s: %w", runDir, err)
	}
	out := make([]genjob.Artifact, 0, len(rel)+1)
	seen := map[string]bool{}
	add := func(name string) {
		if name == "" || seen[name] {
			return
		}
		clean := filepath.Clean(filepath.FromSlash(name))
		if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || filepath.IsAbs(clean) {
			return
		}
		full := filepath.Join(runDir, clean)
		info, err := os.Stat(full)
		if err != nil || info.IsDir() {
			return
		}
		seen[name] = true
		out = append(out, genjob.Artifact{Name: name, Format: formatByExt(name), Size: info.Size(), Path: full})
	}
	add("run.json")
	for _, name := range rel {
		add(name)
	}
	return out, nil
}

// formatByExt — формат артефакта для карточки задания.
func formatByExt(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".json", ".jsonl":
		return "json"
	case ".safetensors":
		return "safetensors"
	case ".bin", ".pt":
		return "binary"
	case ".log", ".txt":
		return "text"
	default:
		return "file"
	}
}
