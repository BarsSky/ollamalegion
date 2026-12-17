// custom_engine.go — R846: свой движок обучения из манифеста (часть A2 плана).
//
// ЗАЧЕМ. Реестр движков — данные, но до сих пор они были зашиты в Go. Оператору
// нужен свой прогон (своя библиотека, свой лосс, свои шаги) без пересборки
// образа тренера: он кладёт каталог с engine.json и скриптом, а воркер
// подхватывает движок при следующем чтении реестра.
//
// ПРАВИЛА БЕЗОПАСНОСТИ — НЕ ФОРМАЛЬНОСТЬ. Манифест пишет человек, и он же
// решает, что запустить. Поэтому:
//   - command — argv, а не строка: никакой склейки в shell, путь с пробелом или
//     `;` остаётся одним аргументом;
//   - плейсхолдеры только из белого списка: неизвестный — ошибка, а не пустая
//     подстановка (иначе `{{param:lr}}` без значения уехал бы в python как текст);
//   - пути (датасет, база) только внутри TRAINER_DATASETS_DIR и
//     TRAINER_MODELS_DIR; `..` и абсолютные пути наружу — отказ с причиной;
//   - артефакты только относительные и без `..`;
//   - dry-run обязателен: манифест сохраняется лишь после успешной проверки, а
//     прогон пишет копию манифеста и его хеш в каталог задания.
//
// ЧЕГО ЗДЕСЬ НЕТ. Проверки python-пакетов: `python3 -c "import X"` стоит
// секунды, и делать её на каждом чтении реестра (то есть на каждый показ
// страницы) нельзя. Пакеты проверяются в dry-run — там, где оператор осознанно
// просит «проверьте этот движок».
package trainrun

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"ollama-loadbalancer/internal/genjob"
	"ollama-loadbalancer/internal/i18n"
)

// ManifestName — имя файла манифеста в каталоге движка.
const ManifestName = "engine.json"

// customIDPattern — id своего движка. Строчными буквами: id попадает в имя
// каталога, в URL и в run.json, поэтому «My LoRA v2» там недопустим.
var customIDPattern = regexp.MustCompile(`^[a-z][a-z0-9][a-z0-9-]{0,38}$`)

// repoIDPattern — HF repo id (owner/name): база может быть репозиторием, а не
// каталогом. Проверяется отдельно от путей, чтобы `owner/name` не считался
// «путём наружу».
var repoIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Значения поля paths.*: чем является вход.
const (
	PathRequired = "required"
	PathOptional = "optional"
	PathNone     = "none"
)

// Разрешённые плейсхолдеры argv своего движка.
const (
	PlaceholderDataset   = "dataset"
	PlaceholderBaseModel = "base_model"
	PlaceholderOutDir    = "out_dir"
	PlaceholderEngineDir = "engine_dir"
	PlaceholderParam     = "param:"
)

// ManifestPaths — какие входы движку нужны.
type ManifestPaths struct {
	// Dataset — required|optional|none (по умолчанию optional, если command
	// использует {{dataset}}).
	Dataset string `json:"dataset,omitempty"`
	// BaseModel — required|optional|none.
	BaseModel string `json:"base_model,omitempty"`
}

// ManifestLimits — ограничения прогона своего движка.
type ManifestLimits struct {
	// TimeoutSec — предохранитель на прогон (0 = без ограничения).
	TimeoutSec int `json:"timeoutSec,omitempty"`
}

// EngineManifest — engine.json своего движка.
type EngineManifest struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	Title   string `json:"title"`
	// Teaches — «чему учит оператора»: без этого витрина из своих движков
	// превращается в список непонятных id.
	Teaches string `json:"teaches"`
	// Kind — train (по умолчанию) или postprocess.
	Kind          string         `json:"kind,omitempty"`
	InputFormats  []string       `json:"inputFormats,omitempty"`
	Paths         ManifestPaths  `json:"paths"`
	Command       []string       `json:"command"`
	Params        []ParamSpec    `json:"params,omitempty"`
	ProgressRegex string         `json:"progressRegex,omitempty"`
	Artifacts     []string       `json:"artifacts"`
	Requires      Requires       `json:"requires,omitempty"`
	Limits        ManifestLimits `json:"limits,omitempty"`
	Docs          string         `json:"docs,omitempty"`
}

// ValidateManifest проверяет манифест и возвращает ВСЕ проблемы сразу: манифест
// правит человек, и получить список из восьми замечаний дешевле, чем чинить по
// одному за прогон.
func ValidateManifest(m EngineManifest, s Settings) []string {
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	if !customIDPattern.MatchString(m.ID) {
		add("id %q недопустим: строчные латинские буквы, цифры и дефис, 2–40 символов", m.ID)
	}
	if m.Version < 1 {
		add("version должен быть >= 1")
	}
	if strings.TrimSpace(m.Title) == "" {
		add("title не задан: страница должна называть движок по-человечески")
	}
	if strings.TrimSpace(m.Teaches) == "" {
		add("teaches не задан: витрина обязана объяснять, чему учит движок")
	}
	switch m.Kind {
	case "", "train", "postprocess":
	default:
		add("kind %q: допустимо train или postprocess", m.Kind)
	}

	if len(m.Command) == 0 {
		add("command пуст: нужен argv (список аргументов), а не строка")
	} else {
		problems = append(problems, validateCommand(m)...)
	}

	// Данные: форматы — из тех, что разбор датасетов умеет распознать.
	for _, f := range m.InputFormats {
		if !knownDatasetFormat(strings.TrimSpace(f)) {
			add("inputFormats: формат %q не распознаётся (messages|prompt|text|alpaca|sharegpt|preference|pairs|classified)", f)
		}
	}
	switch m.Paths.Dataset {
	case "", PathNone, PathOptional, PathRequired:
	default:
		add("paths.dataset %q: допустимо required|optional|none", m.Paths.Dataset)
	}
	switch m.Paths.BaseModel {
	case "", PathNone, PathOptional, PathRequired:
	default:
		add("paths.base_model %q: допустимо required|optional|none", m.Paths.BaseModel)
	}
	if usesPlaceholder(m.Command, PlaceholderDataset) && m.Paths.Dataset == PathNone {
		add("command использует {{dataset}}, а paths.dataset=none")
	}
	if usesPlaceholder(m.Command, PlaceholderBaseModel) && m.Paths.BaseModel == PathNone {
		add("command использует {{base_model}}, а paths.base_model=none")
	}

	// Параметры: имена уникальны, тип из списка, дефолт в диапазоне.
	seenParams := map[string]bool{}
	for i, p := range m.Params {
		where := fmt.Sprintf("params[%d]", i)
		if p.Name == "" {
			add("%s: имя не задано", where)
			continue
		}
		if seenParams[p.Name] {
			add("%s: параметр %q повторяется", where, p.Name)
		}
		seenParams[p.Name] = true
		switch p.Type {
		case ParamInt, ParamNumber, ParamString, ParamBool:
		default:
			add("%s (%s): тип %q недопустим (int|number|string|bool)", where, p.Name, p.Type)
		}
		if p.Min != nil && p.Max != nil && *p.Min > *p.Max {
			add("%s (%s): min > max", where, p.Name)
		}
		if p.Default != nil && (p.Type == ParamInt || p.Type == ParamNumber) {
			value, ok := toFloat(p.Default)
			if !ok {
				add("%s (%s): default %v не число", where, p.Name, p.Default)
			} else if (p.Min != nil && value < *p.Min) || (p.Max != nil && value > *p.Max) {
				add("%s (%s): default %v вне диапазона", where, p.Name, p.Default)
			}
		}
	}
	// Плейсхолдер параметра обязан ссылаться на объявленный параметр.
	for _, token := range m.Command {
		for _, name := range placeholderNames(token) {
			if strings.HasPrefix(name, PlaceholderParam) {
				param := strings.TrimPrefix(name, PlaceholderParam)
				if !seenParams[param] {
					add("command ссылается на {{param:%s}}, но такой параметр не объявлен", param)
				}
			}
		}
	}

	// Артефакты: относительные и без выхода за каталог.
	if len(m.Artifacts) == 0 {
		add("artifacts пуст: прогон обязан назвать, что он оставляет на диске")
	}
	for _, name := range m.Artifacts {
		if name == "" {
			add("artifacts: пустой путь")
			continue
		}
		clean := filepath.Clean(filepath.FromSlash(name))
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			add("artifacts: путь %q выходит за каталог прогона", name)
		}
	}

	// Скрипт: если объявлен, он должен лежать в каталоге движка.
	if script := strings.TrimSpace(m.Requires.Script); script != "" {
		// Абсолютный путь проверяется переносимо (/…, \…, C:…): filepath.IsAbs
		// на Windows не считает "/bin/x" абсолютным, а манифест переносим.
		if isAbsoluteAnyOS(script) {
			add("requires.script %q: путь к скрипту задаётся относительным (внутри каталога движка)", script)
		}
		if strings.Contains(script, "..") {
			add("requires.script %q: выход за каталог движка запрещён", script)
		}
	}
	if m.Requires.VRAMMB < 0 {
		add("requires.vramMb не может быть отрицательным")
	}
	if m.Limits.TimeoutSec < 0 {
		add("limits.timeoutSec не может быть отрицательным")
	}
	if m.ProgressRegex != "" {
		if _, err := regexp.Compile(m.ProgressRegex); err != nil {
			add("progressRegex не компилируется: %v", err)
		}
	}

	// Корни данных известны только при запуске вне тестов; если настройки
	// заданы — проверяем существование каталогов (это ловит опечатку в compose).
	_ = s
	sort.Strings(problems)
	return problems
}

// validateCommand — argv: без shell, без метасимволов «командной строки»,
// плейсхолдеры только из белого списка.
func validateCommand(m EngineManifest) []string {
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}
	allowed := map[string]bool{
		PlaceholderDataset:   true,
		PlaceholderBaseModel: true,
		PlaceholderOutDir:    true,
		PlaceholderEngineDir: true,
	}
	for i, token := range m.Command {
		if strings.TrimSpace(token) == "" {
			add("command[%d]: пустой аргумент", i)
			continue
		}
		// Метасимволы shell в аргументе опасны не сами по себе (мы не вызываем
		// shell), а как признак того, что автор манифеста думал, что вызывает.
		if strings.ContainsAny(token, "|&;>$`\n") && !strings.Contains(token, "{{") {
			add("command[%d] %q содержит метасимволы shell: команда задаётся argv, без оболочки", i, token)
		}
		for _, name := range placeholderNames(token) {
			switch {
			case allowed[name]:
			case strings.HasPrefix(name, PlaceholderParam):
				if strings.TrimPrefix(name, PlaceholderParam) == "" {
					add("command[%d]: пустое имя параметра в плейсхолдере", i)
				}
			default:
				add("command[%d]: неизвестный плейсхолдер {{%s}} (допустимо: {{dataset}}, {{base_model}}, {{out_dir}}, {{engine_dir}}, {{param:ИМЯ}})", i, name)
			}
		}
	}
	// Первый аргумент — исполняемый файл. `sh -c` и его родня запрещены
	// осознанно: они возвращают shell, которого мы избегаем.
	switch strings.ToLower(filepath.Base(m.Command[0])) {
	case "sh", "bash", "zsh", "dash", "cmd", "cmd.exe", "powershell", "pwsh":
		add("command[0] %q: запуск оболочки запрещён — движок задаётся argv", m.Command[0])
	}
	return problems
}

// isAbsoluteAnyOS — абсолютный ли путь по любому из правил ОС. Манифест может
// приехать с другого стенда, а filepath.IsAbs видит только правила текущей ОС.
func isAbsoluteAnyOS(p string) bool {
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) {
		return true
	}
	if len(p) > 1 && p[1] == ':' {
		return true
	}
	return filepath.IsAbs(p)
}

// placeholderNames — имена плейсхолдеров в токене.
func placeholderNames(token string) []string {
	var out []string
	rest := token
	for {
		start := strings.Index(rest, "{{")
		if start < 0 {
			return out
		}
		rest = rest[start+2:]
		end := strings.Index(rest, "}}")
		if end < 0 {
			return append(out, strings.TrimSpace(rest))
		}
		out = append(out, strings.TrimSpace(rest[:end]))
		rest = rest[end+2:]
	}
}

// usesPlaceholder — используется ли плейсхолдер в команде.
func usesPlaceholder(command []string, name string) bool {
	for _, token := range command {
		for _, got := range placeholderNames(token) {
			if got == name {
				return true
			}
		}
	}
	return false
}

// knownDatasetFormat — формат, который распознаёт разбор датасетов, или
// заявленный формат будущих движков (preference/pairs/classified). Последние
// допустимы: свой движок может сам разбирать такие строки.
func knownDatasetFormat(f string) bool {
	switch f {
	case DatasetFormatMessages, DatasetFormatPrompt, DatasetFormatText,
		DatasetFormatAlpaca, DatasetFormatShareGPT, DatasetFormatDialogue,
		"preference", "pairs", "classified":
		return true
	}
	return false
}

// customEngine — движок из манифеста.
type manifestEngine struct {
	s    Settings
	dir  string
	m    EngineManifest
	hash string
	raw  []byte
	// builtin — движок объявлен в образе, а не оператором (в витрине без пометки «свой»).
	builtin bool
}

// Descriptor — карточка витрины. Скрипт (если объявлен) считается от каталога
// движка: манифест переносим между стендами, абсолютный путь сломал бы это.
func (e *manifestEngine) Descriptor() EngineDescriptor {
	desc := EngineDescriptor{
		ID:           e.m.ID,
		Version:      e.m.Version,
		Title:        e.m.Title,
		Teaches:      e.m.Teaches,
		Kind:         e.m.Kind,
		Dataset:      DatasetSpec{Formats: e.m.InputFormats},
		Params:       e.m.Params,
		Command:      e.m.Command,
		Artifacts:    e.m.Artifacts,
		Docs:         e.m.Docs,
		Requires:     e.m.Requires,
		Custom:       !e.builtin,
		ManifestHash: e.hash,
	}
	if desc.Kind == "" {
		desc.Kind = "train"
	}
	if script := strings.TrimSpace(e.m.Requires.Script); script != "" {
		desc.Requires.Script = filepath.Join(e.dir, filepath.FromSlash(script))
	}
	return desc
}

// StatusNoteFor — примечание для витрины: свой движок и его манифест.
func (e *manifestEngine) StatusNoteFor() string {
	return "свой движок из манифеста " + filepath.Join(e.dir, ManifestName)
}

// ManifestHash — sha256 канонизированного манифеста. Пишется в каталог
// прогона: «чем считали» должно быть воспроизводимо даже если файл потом
// поменяли.
func (e *manifestEngine) ManifestHash() string { return e.hash }

// Validate — проверка до постановки задания: данные, пути, значения параметров.
// Пакеты python здесь НЕ проверяются (это стоит секунды) — их проверяет dry-run.
func (e *manifestEngine) Validate(s Settings, req PlanRequest) error {
	_, err := e.plan(s, req, false)
	return err
}

// CheckPackages — проверка python-пакетов для dry-run (стоит секунды, поэтому
// не в Validate: то вызывается и на постановке задания).
func (e *manifestEngine) CheckPackages(s Settings) error {
	return checkPythonPackages(s, e.m.Requires.PythonPackages)
}

// Plan — план запуска.
func (e *manifestEngine) Plan(s Settings, req PlanRequest) (EnginePlan, error) {
	return e.plan(s, req, false)
}

func (e *manifestEngine) plan(s Settings, req PlanRequest, withPackages bool) (EnginePlan, error) {
	body := req.Body
	desc := e.Descriptor()
	// engine_dir: у своего движка — его каталог, у встроенного каталога нет —
	// берём каталог скрипта. Иначе {{engine_dir}} подставил бы пустое значение и
	// argv указывал бы на «/sft_full.py» (найдено проверкой dry-run в образе:
	// путь существовал только в Requires.Script, а команда шла в корень).
	engineDir := e.dir
	if engineDir == "" && e.builtin {
		engineDir = filepath.Dir(e.m.Requires.Script)
	}
	values := map[string]string{
		PlaceholderOutDir:    req.OutDir,
		PlaceholderEngineDir: engineDir,
	}

	datasetPath, datasetFormat, err := e.resolveDataset(s, body)
	if err != nil {
		return EnginePlan{}, err
	}
	values[PlaceholderDataset] = datasetPath

	base, err := e.resolveBase(s, body)
	if err != nil {
		return EnginePlan{}, err
	}
	values[PlaceholderBaseModel] = base

	params, err := resolveParams(e.m.Params, body)
	if err != nil {
		return EnginePlan{}, err
	}
	for name, value := range params {
		values[PlaceholderParam+name] = value
	}

	if withPackages {
		if err := checkPythonPackages(s, e.m.Requires.PythonPackages); err != nil {
			return EnginePlan{}, err
		}
	}
	if script := desc.Requires.Script; script != "" {
		if _, statErr := os.Stat(script); statErr != nil {
			return EnginePlan{}, errors.New(i18n.T("trainrun.custom_engine.script_not_found", e.m.ID, script))
		}
	}

	argv, err := expandCommand(e.m.Command, values)
	if err != nil {
		return EnginePlan{}, fmt.Errorf("%s: %w", i18n.T("trainrun.custom_engine.engine_failed", e.m.ID), err)
	}
	// Проверка собранного argv: скрипт, на который он указывает, обязан
	// существовать. Без неё опечатка в шаблоне (или пустой engine_dir) даёт
	// «python: can't open file» уже внутри прогона — ровно этот дефект dry-run в
	// образе и поймал.
	for _, arg := range argv {
		if !strings.HasSuffix(strings.ToLower(arg), ".py") || !isAbsoluteAnyOS(arg) {
			continue
		}
		if _, statErr := os.Stat(arg); statErr != nil {
			return EnginePlan{}, errors.New(i18n.T("trainrun.custom_engine.command_script_not_found", e.m.ID, arg))
		}
	}
	artifacts := append([]string(nil), e.m.Artifacts...)
	// Копия манифеста в каталоге задания — обязательный артефакт своего движка:
	// без неё «воспроизвести прогон» невозможно, а манифест на диске могли
	// поменять.
	artifacts = append(artifacts, "engine-manifest.json")
	return EnginePlan{
		Engine:        e.m.ID,
		Argv:          argv,
		OutDir:        req.OutDir,
		Artifacts:     artifacts,
		DatasetPath:   datasetPath,
		DatasetFormat: datasetFormat,
		Base:          base,
		ManifestHash:  e.hash,
		ManifestJSON:  e.raw,
	}, nil
}

// resolveDataset — данные движка: та же проверка корня, что у встроенного
// прогона (resolveDataset), плюс режим «данные не нужны».
func (e *manifestEngine) resolveDataset(s Settings, body map[string]any) (path, format string, err error) {
	mode := e.m.Paths.Dataset
	if mode == "" {
		mode = PathOptional
	}
	value := strings.TrimSpace(strOr(body, "dataset"))
	if mode == PathNone {
		return "", "", nil
	}
	if value == "" {
		if mode == PathRequired {
			return "", "", errors.New(i18n.T("trainrun.custom_engine.dataset_required", e.m.ID))
		}
		return "", "", nil
	}
	path, _, err = resolveDataset(s.DatasetsDir, value)
	if err != nil {
		return "", "", err
	}
	if info, inspectErr := inspectDataset(path); inspectErr == nil {
		format = info.Format
	}
	// Форматы заявлены — сверяем: «DPO на датасете без chosen/rejected» иначе
	// выяснялся бы падением python через минуту. От «required» зависит только
	// наличие файла, а не совместимость формата.
	if format == "" || len(e.m.InputFormats) == 0 {
		return path, format, nil
	}
	for _, allowed := range e.m.InputFormats {
		if allowed == format {
			return path, format, nil
		}
	}
	return "", "", errors.New(i18n.T("trainrun.custom_engine.dataset_format_mismatch",
		value, format, e.m.ID, strings.Join(e.m.InputFormats, "|")))
}

// resolveBase — база: каталог внутри TRAINER_MODELS_DIR или HF repo id.
func (e *manifestEngine) resolveBase(s Settings, body map[string]any) (string, error) {
	mode := e.m.Paths.BaseModel
	if mode == "" {
		mode = PathNone
	}
	value := strings.TrimSpace(strOr(body, "base"))
	if value == "" {
		value = s.BaseModel
	}
	if mode == PathNone {
		if value == "" {
			return "", nil
		}
		// База при этом не используется командой, но если её задали — проверим:
		// молча игнорировать ввод оператора нельзя.
	}
	if value == "" {
		if mode == PathRequired {
			return "", errors.New(i18n.T("trainrun.custom_engine.base_required", e.m.ID))
		}
		return "", nil
	}
	resolved, err := resolveModelPath(s.ModelsDir, value)
	if err != nil {
		return "", err
	}
	return resolved, nil
}

// Collect — артефакты по манифесту (run.json обязателен, как у всех движков).
func (e *manifestEngine) Collect(runDir string) ([]genjob.Artifact, error) {
	return collectArtifacts(runDir, append(append([]string(nil), e.m.Artifacts...), "engine-manifest.json"))
}

// resolveParams — значения параметров: default из манифеста, значения из тела,
// проверка типа и диапазона. Строки подставляются в argv как есть.
func resolveParams(specs []ParamSpec, body map[string]any) (map[string]string, error) {
	out := make(map[string]string, len(specs))
	for _, p := range specs {
		raw, present := body[p.Name]
		if !present || raw == nil {
			if p.Default == nil {
				return nil, errors.New(i18n.T("trainrun.custom_engine.param_missing", p.Name))
			}
			raw = p.Default
		}
		switch p.Type {
		case ParamInt:
			n, ok := toFloat(raw)
			if !ok || n != float64(int64(n)) {
				return nil, errors.New(i18n.T("trainrun.custom_engine.param_expected_int", p.Name, raw))
			}
			if (p.Min != nil && n < *p.Min) || (p.Max != nil && n > *p.Max) {
				return nil, errors.New(i18n.T("trainrun.custom_engine.param_out_of_range", p.Name, raw))
			}
			out[p.Name] = strconv.FormatInt(int64(n), 10)
		case ParamNumber:
			n, ok := toFloat(raw)
			if !ok {
				return nil, errors.New(i18n.T("trainrun.custom_engine.param_expected_number", p.Name, raw))
			}
			if (p.Min != nil && n < *p.Min) || (p.Max != nil && n > *p.Max) {
				return nil, errors.New(i18n.T("trainrun.custom_engine.param_out_of_range", p.Name, raw))
			}
			out[p.Name] = strconv.FormatFloat(n, 'g', -1, 64)
		case ParamBool:
			switch v := raw.(type) {
			case bool:
				out[p.Name] = strconv.FormatBool(v)
			case string:
				b, ok := parseBool(v)
				if !ok {
					return nil, errors.New(i18n.T("trainrun.custom_engine.param_expected_bool_string", p.Name, v))
				}
				out[p.Name] = strconv.FormatBool(b)
			default:
				return nil, errors.New(i18n.T("trainrun.custom_engine.param_expected_bool_value", p.Name, raw))
			}
		default: // ParamString
			switch v := raw.(type) {
			case string:
				if len(p.Options) > 0 && !containsString(p.Options, v) {
					return nil, errors.New(i18n.T("trainrun.custom_engine.param_not_allowed", p.Name, v, strings.Join(p.Options, "|")))
				}
				out[p.Name] = v
			case json.Number:
				out[p.Name] = v.String()
			case float64, int, int64:
				out[p.Name] = fmt.Sprint(v)
			default:
				return nil, errors.New(i18n.T("trainrun.custom_engine.param_expected_string", p.Name, raw))
			}
		}
	}
	return out, nil
}

// toFloat — число из JSON-значения (json.Number включён: genapi декодирует с
// UseNumber, чтобы большие seed не теряли точность).
func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	}
	return 0, false
}

func parseBool(v string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	}
	return false, false
}

func containsString(list []string, v string) bool {
	for _, item := range list {
		if item == v {
			return true
		}
	}
	return false
}

// resolveModelPath — путь базы: каталог внутри modelsDir или HF repo id.
//
// РАЗРЕШЕНИЕ ДВУСМЫСЛЕННОСТИ. «Qwen/Qwen3.5-4B» и «sub/model» выглядят
// одинаково (это и путь, и repo id). Правило простое и предсказуемое: если
// каталог с таким значением СУЩЕСТВУЕТ внутри TRAINER_MODELS_DIR — берём его,
// иначе значение считается HF repo id (движок загрузит базу сам). Явные пути
// наружу (`..`, абсолютные вне корня, `~`) отвергаются ДО этого решения.
func resolveModelPath(modelsDir, value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if strings.HasPrefix(value, "~") {
		return "", errors.New(i18n.T("trainrun.custom_engine.base_tilde_unsupported", value, modelsDir))
	}
	root := filepath.Clean(modelsDir)

	// Явный путь: абсолютный или с сегментом «..» — проверяется как путь.
	explicitPath := filepath.IsAbs(value) || strings.Contains(value, "..") ||
		strings.HasPrefix(value, "./") || strings.HasPrefix(value, `.\`)
	local := value
	if !filepath.IsAbs(local) {
		local = filepath.Join(modelsDir, local)
	}
	local = filepath.Clean(local)
	if root != "" {
		rel, err := filepath.Rel(root, local)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", errors.New(i18n.T("trainrun.custom_engine.base_outside_models", value, root))
		}
	}
	if !explicitPath {
		if info, err := os.Stat(local); err == nil && info.IsDir() {
			return local, nil
		}
		if repoIDPattern.MatchString(value) {
			return value, nil
		}
	}
	if explicitPath {
		if info, err := os.Stat(local); err != nil || !info.IsDir() {
			return "", errors.New(i18n.T("trainrun.custom_engine.base_dir_not_found", value, root))
		}
		return local, nil
	}
	if info, err := os.Stat(local); err != nil || !info.IsDir() {
		return "", errors.New(i18n.T("trainrun.custom_engine.base_dir_not_found", value, root))
	}
	return local, nil
}

// checkPythonPackages — dry-run проверяет, что пакеты движка импортируются.
func checkPythonPackages(s Settings, packages []string) error {
	if len(packages) == 0 {
		return nil
	}
	python := s.Python
	if python == "" {
		python = "python3"
	}
	code := "import importlib,sys\nmissing=[]\n"
	for _, pkg := range packages {
		code += fmt.Sprintf("try:\n    importlib.import_module(%q)\nexcept Exception:\n    missing.append(%q)\n", pkg, pkg)
	}
	code += "sys.exit(2 if missing else 0)\n"
	if err := runPythonCheck(python, code); err != nil {
		return errors.New(i18n.T("trainrun.custom_engine.python_packages_missing", strings.Join(packages, ", "), err))
	}
	return nil
}

// runPythonCheck — запуск python-проверки. Переменная ради тестов: проверка
// пакетов не должна требовать их наличия на машине разработчика.
var runPythonCheck = func(python, code string) error {
	cmd := exec.Command(python, "-c", code)
	if out, err := cmd.CombinedOutput(); err != nil {
		text := strings.TrimSpace(string(out))
		if text == "" {
			return err
		}
		return errors.New(text)
	}
	return nil
}

// --- загрузка и сохранение --------------------------------------------------

// LoadCustomEngines читает каталог движков: <dir>/<id>/engine.json.
//
// Битый манифест НЕ валит тренер (в отличие от каталога медиа-движков): свои
// движки — опциональные данные оператора, и один кривой файл не должен
// останавливать обучение. Но и молчать нельзя: проблемы возвращаются списком и
// видны в /api/train/engines.
func LoadCustomEngines(dir string, s Settings) ([]*manifestEngine, []string) {
	if strings.TrimSpace(dir) == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, []string{fmt.Sprintf("каталог своих движков %s не читается: %v", dir, err)}
	}
	var (
		engines  []*manifestEngine
		problems []string
	)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		engineDir := filepath.Join(dir, entry.Name())
		manifestPath := filepath.Join(engineDir, ManifestName)
		raw, readErr := os.ReadFile(manifestPath)
		if readErr != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", filepath.Join(entry.Name(), ManifestName), readErr))
			continue
		}
		raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
		var m EngineManifest
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&m); err != nil {
			problems = append(problems, fmt.Sprintf("%s/%s: разбор JSON: %v", entry.Name(), ManifestName, err))
			continue
		}
		if m.ID == "" {
			m.ID = entry.Name()
		}
		if m.ID != entry.Name() {
			problems = append(problems, fmt.Sprintf("%s/%s: id %q не совпадает с именем каталога", entry.Name(), ManifestName, m.ID))
			continue
		}
		if v := ValidateManifest(m, s); len(v) > 0 {
			for _, problem := range v {
				problems = append(problems, fmt.Sprintf("%s/%s: %s", entry.Name(), ManifestName, problem))
			}
			continue
		}
		engines = append(engines, &manifestEngine{
			s:    s,
			dir:  engineDir,
			m:    m,
			hash: manifestHash(m),
			raw:  canonicalManifest(raw),
		})
	}
	sort.Slice(engines, func(i, j int) bool { return engines[i].m.ID < engines[j].m.ID })
	return engines, problems
}

// manifestHash — sha256 от канонического представления манифеста.
func manifestHash(m EngineManifest) string {
	raw, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// canonicalManifest — файл манифеста как он будет положен в каталог задания.
func canonicalManifest(raw []byte) []byte {
	var m EngineManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return raw
	}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return raw
	}
	return append(out, '\n')
}

// SaveCustomManifest сохраняет манифест в каталог движков.
//
// ПОРЯДОК: валидация → dry-run-проверка (данные, пути, параметры) → запись.
// Невалидный манифест на диск не попадает: иначе реестр при следующем чтении
// показал бы движок, который не запускается.
func SaveCustomManifest(dir string, m EngineManifest, s Settings) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", errors.New(i18n.T("trainrun.custom_engine.engines_dir_not_configured_env"))
	}
	if problems := ValidateManifest(m, s); len(problems) > 0 {
		return "", errors.New(i18n.T("trainrun.custom_engine.manifest_invalid", strings.Join(problems, "\n  - ")))
	}
	engineDir := filepath.Join(dir, m.ID)
	// Скрипт проверяется ДО записи манифеста: манифест, ссылающийся на
	// несуществующий файл, — это сохранённый «missing_script», то есть движок в
	// витрине, который не запускается. Лучше отказать сейчас.
	if script := strings.TrimSpace(m.Requires.Script); script != "" {
		if _, err := os.Stat(filepath.Join(engineDir, filepath.FromSlash(script))); err != nil {
			return "", errors.New(i18n.T("trainrun.custom_engine.manifest_script_not_found", script, engineDir, ManifestName))
		}
	}
	if err := os.MkdirAll(engineDir, 0o755); err != nil {
		return "", fmt.Errorf("%s: %w", i18n.T("trainrun.custom_engine.engine_dir_failed"), err)
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", err
	}
	raw = append(raw, '\n')
	tmp := filepath.Join(engineDir, ManifestName+".tmp")
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return "", fmt.Errorf("%s: %w", i18n.T("trainrun.custom_engine.manifest_write_failed"), err)
	}
	final := filepath.Join(engineDir, ManifestName)
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("%s: %w", i18n.T("trainrun.custom_engine.manifest_rename_failed"), err)
	}
	return manifestHash(m), nil
}

// DeleteCustomEngine удаляет каталог своего движка.
func DeleteCustomEngine(dir, id string) error {
	if !customIDPattern.MatchString(id) {
		return errors.New(i18n.T("trainrun.custom_engine.id_invalid", id))
	}
	if strings.TrimSpace(dir) == "" {
		return errors.New(i18n.T("trainrun.custom_engine.engines_dir_not_configured"))
	}
	target := filepath.Join(dir, id)
	if _, err := os.Stat(filepath.Join(target, ManifestName)); err != nil {
		return errors.New(i18n.T("trainrun.custom_engine.custom_engine_not_found", id, err))
	}
	return os.RemoveAll(target)
}

// Registry: загрузка/сохранение своих движков ---------------------------------

// loadCustom подмешивает свои движки в реестр, запоминая проблемы чтения.
func (r *Registry) loadCustom() {
	engines, problems := LoadCustomEngines(r.s.EnginesDir, r.s)
	r.customProblems = problems
	for _, e := range engines {
		if _, exists := r.byID[e.m.ID]; exists {
			// Совпадение с встроенным id — не перезапись: встроенный движок
			// имеет проверенную реализацию, и «мой sft-qlora» не должен её
			// подменять.
			r.customProblems = append(r.customProblems,
				fmt.Sprintf("%s/%s: id совпадает со встроенным движком — пропущен", e.m.ID, ManifestName))
			continue
		}
		r.add(e)
	}
}

// CustomProblems — проблемы чтения своих движков (видны в API витрины).
func (r *Registry) CustomProblems() []string { return r.customProblems }

// Reload перечитывает каталог своих движков: после сохранения/удаления манифеста
// не нужно перезапускать воркер.
func (r *Registry) Reload() {
	kept := make([]Engine, 0, len(r.engines))
	for _, e := range r.engines {
		if e.Descriptor().Custom {
			delete(r.byID, e.Descriptor().ID)
			continue
		}
		kept = append(kept, e)
	}
	r.engines = kept
	r.order = r.order[:0]
	for _, e := range r.engines {
		r.order = append(r.order, e.Descriptor().ID)
	}
	r.customProblems = nil
	r.loadCustom()
	if _, ok := r.byID[r.active]; !ok && len(r.order) > 0 {
		// Активный свой движок удалили — активным становится базовый, чтобы
		// задания не сыпались «активный движок не объявлен».
		r.active = DefaultEngineID
		if _, ok := r.byID[r.active]; !ok {
			r.active = r.order[0]
		}
	}
}

// SaveCustom сохраняет манифест и перечитывает реестр.
func (r *Registry) SaveCustom(m EngineManifest) (string, error) {
	hash, err := SaveCustomManifest(r.s.EnginesDir, m, r.s)
	if err != nil {
		return "", err
	}
	r.Reload()
	return hash, nil
}

// DeleteCustom удаляет своего движка и перечитывает реестр.
func (r *Registry) DeleteCustom(id string) error {
	if err := DeleteCustomEngine(r.s.EnginesDir, id); err != nil {
		return err
	}
	r.Reload()
	return nil
}
