package mediaengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/internal/genapi"
	"ollama-loadbalancer/internal/genjob"
	"ollama-loadbalancer/internal/hfpull"
	"ollama-loadbalancer/internal/i18n"
)

// lifecycleUnsupportedError — текст берётся из каталога i18n в момент Error():
// язык может переключиться уже после инициализации пакета.
type lifecycleUnsupportedError struct{}

func (lifecycleUnsupportedError) Error() string {
	return i18n.T("mediaengine.engine.lifecycle_unsupported")
}

// ErrLifecycleUnsupported — движок не управляет загрузкой/выгрузкой модели
// (синтетика; движок, который грузит модель лениво внутри себя). Это не ошибка
// воркера: ручка /engines/{id}/load отвечает 501 и объясняет, почему.
var ErrLifecycleUnsupported error = lifecycleUnsupportedError{}

// Request — одно задание для движка. Поля — надмножество текущего контракта
// /api/media/jobs: движок вправе понять больше (lyrics, duration), но воркер
// передаёт их прозрачно и ничего не додумывает.
type Request struct {
	JobID       string
	Model       string
	Format      string
	Prompt      string
	Lyrics      string
	DurationSec int
	Steps       int
	Seed        int64
	// OutputDir — каталог, куда движок ОБЯЗАН положить артефакты (воркер
	// отдаёт их по /api/media/artifacts/{job}/{name}). Для движка в другом
	// контейнере тот же каталог виден под другим путём — тогда в каталоге
	// объявляется outputDirEnv (см. docs/features/media-engines.ru.md §4).
	OutputDir string
	// Extra — исходное тело запроса: неизвестные воркеру поля движок может
	// понять сам (textureResolution для 3D, cfgScale для музыки).
	Extra map[string]any
}

// Engine — адаптер движка. Интерфейс намеренно узкий: всё, что не «сгенерируй
// файл», вынесено в отдельные методы, чтобы встроенная синтетика не
// притворялась, что умеет загрузку моделей.
type Engine interface {
	ID() string
	Kind() string
	Protocol() string
	Spec() EngineSpec
	Models() []ModelSpec
	DefaultModel() (ModelSpec, bool)
	Model(id string) (ModelSpec, bool)
	CancelGenerating() bool
	// Health — жива ли связка «воркер ↔ движок». У встроенной синтетики
	// всегда ok; у внешнего движка — его /health.
	Health(ctx context.Context) error
	Load(ctx context.Context, model string) error
	Unload(ctx context.Context, model string) error
	// Generate — блокирующая генерация. Отмена приходит через ctx; движок,
	// объявивший cancelGenerating=false, обязан хотя бы отпустить соединение.
	Generate(ctx context.Context, req Request, onProgress func(percent int, stage string)) ([]genjob.Artifact, error)
}

// InstallState — состояние весов модели на диске воркера. Это ответ гейта
// «можно ли запускать», а не «сколько осталось качать»: прогресс загрузки
// живёт в hfpull и в HTTP-слое воркера.
type InstallState struct {
	Ready bool
	// Reason — почему не готово (человеческий текст).
	Reason string
	// Missing — файлы, которых нет или размер не тот.
	Missing []string
	// Uncovered — шаблоны источника, которым не соответствует ни один файл
	// установки (поставили подмножество): «готово» было бы ложью.
	Uncovered []string
	// Dir — каталог установки (оператору нужно знать, где искать).
	Dir string
	// TotalBytes/InstalledBytes — объёмы источника и того, что уже на диске.
	TotalBytes     int64
	InstalledBytes int64
	// Partials — недокачанные файлы (.part): отвечают на «идёт ли загрузка».
	Partials []string
}

// Options — параметры сборки реестра.
type Options struct {
	// ArtifactsDir — корень артефактов воркера (в него движок пишет файлы).
	ArtifactsDir string
	// MockSteps/MockDelay — синтетический темп встроенного движка.
	MockSteps int
	MockDelay time.Duration
	// HTTPClient — клиент для внешних движков (в тестах — httptest).
	HTTPClient *http.Client
	// Warnf — куда сообщать о пропущенных записях каталога.
	Warnf func(format string, args ...any)
	// ModelStatus — есть ли веса модели на диске. nil — гейта нет (каталог без
	// источников и тесты).
	//
	// ЗАЧЕМ ХУК, А НЕ ПРОВЕРКА ФАЙЛОВ ЗДЕСЬ: реестр движков не знает, где
	// лежат загрузки (это том воркера) и по какой раскладке они разложены (это
	// hfpull). Реестр знает только, что спросить и как отказать.
	ModelStatus func(engineID string, model ModelSpec) InstallState
}

// Registry — движки, собранные из каталога, и правила выбора под задание.
type Registry struct {
	source   string
	engines  []Engine
	disabled []EngineSpec
	opts     Options

	// Счётчики прогонов по движкам (stats.go): runs/failed/avg/lastErrorCode.
	// Ленивые — реестр может быть собран без них.
	statsMu sync.Mutex
	stats   map[string]*engineCounters
}

// LoadRegistry собирает реестр из каталога по пути path.
//
// Пустой path — ОСОЗНАННЫЙ режим: встроенная синтетика (wav+glb) без файла
// каталога. Так работают smoke-скрипты и контейнер без смонтированного
// каталога. Несуществующий файл — ошибка: «опечатка в пути» и «каталога нет
// намеренно» должны вести себя по-разному, иначе однажды прод-воркер молча
// поднимется на синтетике вместо ACE-Step.
func LoadRegistry(path string, opts Options) (*Registry, error) {
	if opts.ArtifactsDir == "" {
		opts.ArtifactsDir = "./data/media"
	}
	if opts.MockSteps <= 0 {
		opts.MockSteps = 4
	}
	if opts.MockDelay <= 0 {
		opts.MockDelay = 40 * time.Millisecond
	}
	if opts.Warnf == nil {
		opts.Warnf = func(string, ...any) {}
	}

	if path == "" {
		cat := builtinCatalog()
		reg, err := NewRegistry(cat, opts)
		if err != nil {
			return nil, err
		}
		reg.source = "builtin"
		// Не молчим: «воркер здоров, но генерирует синтетику» — самое дорогое
		// недоразумение этого слоя (docs/features/media-engines.ru.md §8).
		opts.Warnf("%s", i18n.T("mediaengine.engine.builtin_catalog_warning"))
		return reg, nil
	}

	cat, err := LoadCatalog(path)
	if err != nil {
		return nil, err
	}
	reg, err := NewRegistry(cat, opts)
	if err != nil {
		return nil, err
	}
	reg.source = "catalog:" + path
	if n := len(reg.disabled); n > 0 {
		names := make([]string, 0, n)
		for _, spec := range reg.disabled {
			names = append(names, spec.ID)
		}
		// Выключенный движок — не ошибка, но оператор должен видеть, что
		// ACE-Step объявлен и выключен, а не «пропал из каталога».
		opts.Warnf("%s", i18n.T("mediaengine.engine.disabled_engines_warning", strings.Join(names, ", ")))
	}
	return reg, nil
}

// NewRegistry — движки по разобранному каталогу.
func NewRegistry(cat *Catalog, opts Options) (*Registry, error) {
	if cat == nil {
		return nil, errors.New(i18n.T("mediaengine.engine.empty_catalog"))
	}
	if err := cat.Validate(); err != nil {
		return nil, err
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{}
	}
	if opts.ArtifactsDir == "" {
		opts.ArtifactsDir = "./data/media"
	}
	if opts.MockSteps <= 0 {
		opts.MockSteps = 4
	}
	if opts.MockDelay <= 0 {
		opts.MockDelay = 40 * time.Millisecond
	}

	reg := &Registry{opts: opts}
	for _, spec := range cat.Engines {
		if !spec.EnabledValue() {
			reg.disabled = append(reg.disabled, spec)
			continue
		}
		switch spec.Protocol {
		case ProtocolBuiltinMock:
			reg.engines = append(reg.engines, newMockEngine(spec, opts))
		case ProtocolHTTPJSON:
			reg.engines = append(reg.engines, newHTTPEngine(spec, opts))
		default:
			return nil, errors.New(i18n.T("mediaengine.engine.unsupported_protocol", spec.Protocol))
		}
	}
	if len(reg.engines) == 0 {
		return nil, errors.New(i18n.T("mediaengine.engine.no_enabled_engines"))
	}
	return reg, nil
}

// Source — откуда взят каталог ("builtin" или "catalog:<путь>"). Пишется в
// capabilities: по нему оператор понимает, что образ поднялся на синтетике.
func (r *Registry) Source() string { return r.source }

// Engines — включённые движки в порядке каталога.
func (r *Registry) Engines() []Engine { return r.engines }

// Engine — движок по id.
func (r *Registry) Engine(id string) (Engine, bool) {
	for _, e := range r.engines {
		if e.ID() == id {
			return e, true
		}
	}
	return nil, false
}

// Disabled — выключенные записи каталога (объявлены, но образ не собран или
// карта занята другим). Показываются в capabilities, чтобы «движка нет» не
// выглядело как «движок забыли объявить».
func (r *Registry) Disabled() []EngineSpec { return r.disabled }

// Resolve выбирает движок и модель под задание.
//
// Порядок: формат задаёт вид (audio|mesh); model — либо "engine/model", либо
// голый id модели; пустой model — модель по умолчанию первого подходящего
// движка. Никакой эвристики по тексту промпта: «явный признак запроса» —
// правило проекта (docs/architecture/backend-type-isolation.ru.md).
func (r *Registry) Resolve(format, model string) (Engine, ModelSpec, error) {
	canonical, ok := NormalizeFormat(format)
	if !ok {
		return nil, ModelSpec{}, errors.New(i18n.T("mediaengine.engine.unsupported_format",
			format, strings.Join(allFormats(), "|")))
	}
	kind, _ := KindOfFormat(canonical)

	model = strings.TrimSpace(model)
	if model != "" {
		// "engine/model" — явный движок. Имя движка проверяется на вид: иначе
		// опечатка отправила бы меш в аудио-движок и вернула пустой GLB.
		if engineID, modelID, found := strings.Cut(model, "/"); found {
			if e, ok := r.Engine(engineID); ok {
				if e.Kind() != kind {
					return nil, ModelSpec{}, errors.New(i18n.T(
						"mediaengine.engine.engine_kind_mismatch",
						engineID, e.Kind(), canonical, kind, kind))
				}
				m, ok := e.Model(modelID)
				if !ok {
					return nil, ModelSpec{}, errors.New(i18n.T("mediaengine.engine.engine_model_missing",
						engineID, modelID, strings.Join(modelIDs(e), ", ")))
				}
				if err := checkFormat(e, m, canonical); err != nil {
					return nil, ModelSpec{}, err
				}
				return e, m, nil
			}
		}
		for _, e := range r.engines {
			if e.Kind() != kind {
				continue
			}
			if m, ok := e.Model(model); ok {
				if err := checkFormat(e, m, canonical); err != nil {
					return nil, ModelSpec{}, err
				}
				return e, m, nil
			}
		}
		// Голое имя движка («ace-step-1.5») — законный короткий вид записи:
		// клиент просит движок, а модель берётся его моделью по умолчанию.
		// Это НЕ эвристика: id движка явный и уникальный в каталоге; порядок
		// проверки (сначала модели, потом движки) зафиксирован и описан в
		// docs/features/media-engines.ru.md §3.
		if e, ok := r.Engine(model); ok {
			if e.Kind() != kind {
				return nil, ModelSpec{}, errors.New(i18n.T(
					"mediaengine.engine.engine_kind_mismatch",
					model, e.Kind(), canonical, kind, kind))
			}
			m, ok := e.DefaultModel()
			if !ok {
				return nil, ModelSpec{}, errors.New(i18n.T("mediaengine.engine.engine_no_models", model))
			}
			if err := checkFormat(e, m, canonical); err != nil {
				return nil, ModelSpec{}, err
			}
			return e, m, nil
		}
		return nil, ModelSpec{}, errors.New(i18n.T("mediaengine.engine.unknown_model",
			model, strings.Join(r.engineIDs(kind), ", "), strings.Join(r.knownModels(kind), ", ")))
	}

	for _, e := range r.engines {
		if e.Kind() != kind {
			continue
		}
		m, ok := e.DefaultModel()
		if !ok {
			continue
		}
		if err := checkFormat(e, m, canonical); err != nil {
			continue
		}
		return e, m, nil
	}
	return nil, ModelSpec{}, errors.New(i18n.T("mediaengine.engine.no_engine_for_format",
		kind, canonical, strings.Join(r.knownModels(kind), ", ")))
}

func checkFormat(e Engine, m ModelSpec, canonical string) error {
	for _, f := range m.Formats {
		if f == canonical {
			return nil
		}
	}
	return errors.New(i18n.T("mediaengine.engine.model_format_unsupported",
		m.ID, e.ID(), canonical, strings.Join(m.Formats, ", ")))
}

func modelIDs(e Engine) []string {
	models := e.Models()
	out := make([]string, 0, len(models))
	for _, m := range models {
		out = append(out, m.ID)
	}
	return out
}

func (r *Registry) knownModels(kind string) []string {
	var out []string
	for _, e := range r.engines {
		if e.Kind() != kind {
			continue
		}
		for _, m := range e.Models() {
			out = append(out, e.ID()+"/"+m.ID)
		}
	}
	if len(out) == 0 {
		return []string{i18n.T("mediaengine.engine.none_placeholder")}
	}
	sort.Strings(out)
	return out
}

// engineIDs — id включённых движков вида kind (для сообщения об ошибке).
func (r *Registry) engineIDs(kind string) []string {
	out := make([]string, 0, len(r.engines))
	for _, e := range r.engines {
		if e.Kind() == kind {
			out = append(out, e.ID())
		}
	}
	if len(out) == 0 {
		return []string{i18n.T("mediaengine.engine.none_placeholder")}
	}
	return out
}

func allFormats() []string {
	var out []string
	for _, kind := range []string{KindAudio, KindMesh} {
		out = append(out, kindFormats[kind]...)
	}
	return out
}

// MaxVRAMEstimateMB — самая тяжёлая модель среди включённых движков. Это число
// уходит в limits.vramEstimateMb, откуда его берёт VRAM-гейт балансера
// (internal/balancer/media_gate.go). Оценка «по максимуму» консервативна: гейт
// должен отказать заранее, а не после OOM.
func (r *Registry) MaxVRAMEstimateMB() int {
	max := 0
	for _, e := range r.engines {
		for _, m := range e.Models() {
			if m.VRAMEstimateMB > max {
				max = m.VRAMEstimateMB
			}
		}
	}
	return max
}

// Capabilities — описание движков для GET /api/media/capabilities. Форма
// намеренно повторяет image-каталог: «движок», его модели, объём VRAM и
// форматы, чтобы страница и гейт читали одни и те же числа.
//
// ВАЖНО: модели включённых и выключенных движков отдаются ОДНОЙ формой
// (renderModel). Иначе у выключенного движка в JSON оказалось бы поле `vramMb`
// из каталога, у включённого — `vramEstimateMb`, и клиент, читающий второе,
// молча получил бы ноль. Ровно этот класс расхождений уже был поводом для
// дефекта «литерал типа в политике» (план §5.4, ловушка 9).
func (r *Registry) Capabilities() map[string]any {
	engines := make([]map[string]any, 0, len(r.engines)+len(r.disabled))
	for _, e := range r.engines {
		def, hasDef := e.DefaultModel()
		models := make([]map[string]any, 0, len(e.Models()))
		for _, m := range e.Models() {
			models = append(models, renderModel(m, hasDef && def.ID == m.ID))
		}
		item := map[string]any{
			"id":               e.ID(),
			"kind":             e.Kind(),
			"protocol":         e.Protocol(),
			"status":           "ready",
			"cancelGenerating": e.CancelGenerating(),
			"models":           models,
		}
		if spec := e.Spec(); spec.TimeoutSec > 0 {
			item["timeoutSec"] = spec.TimeoutSec
		}
		engines = append(engines, item)
	}
	for _, spec := range r.disabled {
		def, hasDef := defaultModel(spec.Models)
		models := make([]map[string]any, 0, len(spec.Models))
		for _, m := range spec.Models {
			models = append(models, renderModel(m, hasDef && def.ID == m.ID))
		}
		engines = append(engines, map[string]any{
			"id":               spec.ID,
			"kind":             spec.Kind,
			"protocol":         spec.Protocol,
			"status":           "disabled",
			"cancelGenerating": spec.CancelGenerating,
			"models":           models,
		})
	}
	formats := map[string]any{}
	for kind, list := range kindFormats {
		formats[kind] = list
	}
	return map[string]any{
		"source":  r.source,
		"engines": engines,
		"formats": formats,
	}
}

// renderModel — одна форма модели в JSON capabilities.
func renderModel(m ModelSpec, isDefault bool) map[string]any {
	item := map[string]any{
		"id":             m.ID,
		"formats":        m.Formats,
		"vramEstimateMb": m.VRAMEstimateMB,
	}
	if m.MaxDurationSec > 0 {
		item["maxDurationSec"] = m.MaxDurationSec
	}
	if m.Steps > 0 {
		item["steps"] = m.Steps
	}
	// Источник весов отдаётся и в capabilities: страница «Медиа → Источники»
	// рисует модель и её репозиторий из одной формы, не сверяя каталог второй
	// раз (расхождение двух форм уже было дефектом в image-каталоге).
	if m.Source != nil {
		revision := m.Source.Revision
		if revision == "" {
			revision = hfpull.DefaultRevision
		}
		src := map[string]any{
			"repo":     m.Source.Repo,
			"revision": revision,
			"key":      m.Source.Key(),
		}
		if len(m.Source.Files) > 0 {
			src["files"] = m.Source.Files
		}
		item["source"] = src
	}
	if isDefault {
		item["default"] = true
	}
	return item
}

// Factory — разбор тела запроса в задание воркера.
//
// В теле разрешены оба вида model: "engine/model" и голая модель. Разрешённая
// связка пишется обратно в тело (job.Params), чтобы карточка задания показывала,
// ЧЕМ реально генерировали: «модель не задана, взялась по умолчанию» — типичная
// причина вопросов «почему получилось не то».
func (r *Registry) Factory() genapi.Factory {
	return func(body map[string]any) (genapi.Spec, error) {
		format := stringField(body, "format")
		engine, model, err := r.Resolve(format, stringField(body, "model"))
		if err != nil {
			return genapi.Spec{}, err
		}
		// Гейт «веса на диске» — ПОСЛЕ выбора модели (до этого неизвестно, чьи
		// веса проверять) и ДО постановки задания: 202 на модель, которой нет на
		// диске, — обещание работы, которую движок не начнёт.
		if model.Source != nil && r.opts.ModelStatus != nil {
			if st := r.opts.ModelStatus(engine.ID(), model); !st.Ready {
				return genapi.Spec{}, &genapi.RefuseError{Refusal: genapi.Refusal{
					Status:  http.StatusServiceUnavailable,
					Code:    "model_not_installed",
					Message: i18n.T("mediaengine.engine.model_not_installed", engine.ID(), model.ID, st.Reason),
					Hint: i18n.T("mediaengine.engine.download_hint",
						engine.ID(), model.ID),
					Fields: installStateFields(st),
				}}
			}
		}
		body["model"] = engine.ID() + "/" + model.ID
		body["engine"] = engine.ID()

		steps := intField(body, "steps", model.Steps)
		if steps <= 0 {
			steps = r.opts.MockSteps
		}
		req := Request{
			Model:       model.ID,
			Format:      canonicalFormat(format),
			Prompt:      stringField(body, "prompt"),
			Lyrics:      stringField(body, "lyrics"),
			DurationSec: intField(body, "durationSec", intField(body, "duration_sec", intField(body, "duration", 0))),
			Steps:       steps,
			Seed:        int64(intField(body, "seed", 0)),
			Extra:       body,
		}

		return genapi.Spec{
			Kind: "media",
			Work: func(job *genjob.Job) genapi.Work {
				return func(ctx context.Context, p *genjob.Progress) ([]genjob.Artifact, error) {
					dir := filepath.Join(r.opts.ArtifactsDir, job.ID)
					if err := os.MkdirAll(dir, 0o755); err != nil {
						return nil, fmt.Errorf("%s: %w", i18n.T("mediaengine.engine.artifacts_dir_failed"), err)
					}
					req.JobID = job.ID
					req.OutputDir = dir
					// Ошибку движка не переписываем: адаптеры сами называют
					// движок и код отказа, а двойной префикс «движок X: движок
					// X: ...» в карточке задания только мешает дебагу.
					started := time.Now()
					arts, err := engine.Generate(ctx, req, p.Set)
					// Учёт прогона — ровно здесь: единственное место, через
					// которое проходит КАЖДЫЙ прогон любого движка.
					r.recordRun(engine.ID(), time.Since(started), err)
					return arts, err
				}
			},
		}, nil
	}
}

func canonicalFormat(format string) string {
	if f, ok := NormalizeFormat(format); ok {
		return f
	}
	return format
}

// maxMissingInRefusal — сколько отсутствующих файлов перечислять в отказе.
// Полный список (у большого репозитория это сотни строк) не помогает клиенту:
// действие всё равно одно — скачать источник.
const maxMissingInRefusal = 10

// installStateFields — поля отказа «весов нет»: что не так и где смотреть.
func installStateFields(st InstallState) map[string]any {
	fields := map[string]any{
		"dir":            st.Dir,
		"installedBytes": st.InstalledBytes,
		"totalBytes":     st.TotalBytes,
	}
	if len(st.Missing) > 0 {
		missing := st.Missing
		if len(missing) > maxMissingInRefusal {
			missing = missing[:maxMissingInRefusal]
			fields["missingTruncated"] = len(st.Missing) - maxMissingInRefusal
		}
		fields["missing"] = missing
	}
	if len(st.Partials) > 0 {
		fields["partials"] = st.Partials
	}
	if len(st.Uncovered) > 0 {
		fields["uncovered"] = st.Uncovered
	}
	return fields
}

// FindModel — движок и модель по ссылке "engine/model" или голому id модели.
// Нужен поверхностям, которые не выбирают формат: источники весов, статус
// установки, ручная загрузка модели.
func (r *Registry) FindModel(ref string) (Engine, ModelSpec, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, ModelSpec{}, false
	}
	if engineID, modelID, found := strings.Cut(ref, "/"); found {
		e, ok := r.Engine(engineID)
		if !ok {
			return nil, ModelSpec{}, false
		}
		m, ok := e.Model(modelID)
		if !ok {
			return nil, ModelSpec{}, false
		}
		return e, m, true
	}
	for _, e := range r.engines {
		if m, ok := e.Model(ref); ok {
			return e, m, true
		}
	}
	return nil, ModelSpec{}, false
}

// ModelRef — каноническая ссылка «движок/модель».
func ModelRef(engineID, modelID string) string { return engineID + "/" + modelID }

// builtinCatalog — синтетика без файла каталога: два движка, по одному на вид.
// Два, а не один, потому что вид — это свойство движка, а не формата: запись
// «mock умеет всё» скрыла бы, что настоящему движку нужен свой.
func builtinCatalog() *Catalog {
	return &Catalog{
		Version: 1,
		Engines: []EngineSpec{
			{
				ID:               "mock-audio",
				Kind:             KindAudio,
				Protocol:         ProtocolBuiltinMock,
				CancelGenerating: true,
				Models: []ModelSpec{
					{ID: "mock-tone", VRAMEstimateMB: 512, Formats: []string{"wav"}, Default: true},
				},
			},
			{
				ID:               "mock-mesh",
				Kind:             KindMesh,
				Protocol:         ProtocolBuiltinMock,
				CancelGenerating: true,
				Models: []ModelSpec{
					{ID: "mock-cube", VRAMEstimateMB: 512, Formats: []string{"glb"}, Default: true},
				},
			},
		},
	}
}

func stringField(body map[string]any, key string) string {
	s, _ := body[key].(string)
	return strings.TrimSpace(s)
}

func intField(body map[string]any, key string, def int) int {
	switch v := body[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case json.Number:
		// Штатный тип: http-декодер genapi включает UseNumber, чтобы большие
		// seed не теряли точность в float64.
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	case string:
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &n); err == nil {
			return n
		}
	}
	return def
}
