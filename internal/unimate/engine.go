package unimate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/internal/genjob"
)

// ErrLifecycleUnsupported — движок не управляет загрузкой/выгрузкой модели
// (синтетика или движок, который грузит чекпойнт лениво). Воркер отвечает
// 501 lifecycle_unsupported, а не врёт «загружено».
var ErrLifecycleUnsupported = errors.New("движок не управляет загрузкой модели")

// Request — одно задание генерации для движка.
type Request struct {
	JobID          string
	Model          string
	AssetID        string
	AssetDir       string
	AssetName      string // имя канонического рига (<assetName>.glb), обычно из summary.json
	Prompt         string
	Format         string // glb | glb+fbx
	Seed           int64
	CFGScale       float64
	NumRepetitions int
	OutputDir      string
	Params         map[string]any
}

// PreprocessRequest — разметка рига (rig_preprocess) на стороне движка.
type PreprocessRequest struct {
	JobID      string
	AssetDir   string
	AssetName  string
	InputPath  string
	Annotation map[string]any
	FaceR      string
	FaceL      string
	NoReview   bool
}

// Engine — адаптер движка. Интерфейс узкий: всё, что не «посчитай», вынесено
// отдельно, чтобы синтетика не притворялась, что умеет lifecycle.
type Engine interface {
	ID() string
	Kind() string
	Protocol() string
	Spec() EngineSpec
	Models() []ModelSpec
	DefaultModel() (ModelSpec, bool)
	Model(id string) (ModelSpec, bool)
	CancelGenerating() bool
	Health(ctx context.Context) error
	Load(ctx context.Context, model string) error
	Unload(ctx context.Context, model string) error
	// Preprocess — подготовить риг (cond.npy, канонический GLB, preview.png,
	// summary.json) в каталоге актива. Ошибка возвращается с кодом движка.
	Preprocess(ctx context.Context, req PreprocessRequest) error
	// Generate — блокирующая генерация. Отмена приходит через ctx; движок,
	// объявивший cancelGenerating=false, обязан хотя бы отпустить соединение.
	Generate(ctx context.Context, req Request, onProgress func(percent int, stage string)) ([]genjob.Artifact, error)
}

// InstallState — состояние весов модели на диске воркера (гейт запуска).
type InstallState struct {
	Ready          bool
	Reason         string
	Missing        []string
	Uncovered      []string
	Dir            string
	TotalBytes     int64
	InstalledBytes int64
	Partials       []string
}

// Options — параметры сборки реестра.
type Options struct {
	ArtifactsDir string
	MockSteps    int
	MockDelay    time.Duration
	HTTPClient   *http.Client
	Warnf        func(format string, args ...any)
	// ModelStatus — есть ли веса модели на диске. nil = гейта нет.
	ModelStatus func(engineID string, model ModelSpec) InstallState
}

// ResolveError — ошибка выбора модели/движка с HTTP-статусом для Factory.
type ResolveError struct {
	Status  int
	Code    string
	Message string
	Hint    string
}

func (e *ResolveError) Error() string { return e.Message }

// Registry — движки из каталога и правила выбора.
type Registry struct {
	source   string
	engines  []Engine
	disabled []EngineSpec
	opts     Options

	statsMu sync.Mutex
	stats   map[string]*engineCounters
}

// LoadRegistry собирает реестр из каталога. Пустой path — осознанная
// встроенная синтетика (source=builtin); несуществующий/невалидный каталог —
// ошибка старта: «забыли смонтировать» не должно выглядеть как «работает».
func LoadRegistry(path string, opts Options) (*Registry, error) {
	if opts.ArtifactsDir == "" {
		opts.ArtifactsDir = "./data/unimate"
	}
	if opts.MockSteps <= 0 {
		opts.MockSteps = DefaultMockSteps
	}
	if opts.MockDelay <= 0 {
		opts.MockDelay = 40 * time.Millisecond
	}
	if opts.Warnf == nil {
		opts.Warnf = func(string, ...any) {}
	}
	if path == "" {
		reg, err := NewRegistry(builtinCatalog(), opts)
		if err != nil {
			return nil, err
		}
		reg.source = "builtin"
		opts.Warnf("каталог движков не задан: работаю на встроенной синтетике (source=builtin)")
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
		opts.Warnf("движки объявлены и выключены: %s", strings.Join(names, ", "))
	}
	return reg, nil
}

// NewRegistry — движки по разобранному каталогу.
func NewRegistry(cat *Catalog, opts Options) (*Registry, error) {
	if cat == nil {
		return nil, fmt.Errorf("unimate: каталог пуст")
	}
	if err := cat.Validate(); err != nil {
		return nil, err
	}
	if opts.ArtifactsDir == "" {
		opts.ArtifactsDir = "./data/unimate"
	}
	if opts.MockSteps <= 0 {
		opts.MockSteps = DefaultMockSteps
	}
	if opts.MockDelay <= 0 {
		opts.MockDelay = 40 * time.Millisecond
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{}
	}
	if opts.Warnf == nil {
		opts.Warnf = func(string, ...any) {}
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
			return nil, fmt.Errorf("unimate: protocol %q не поддержан", spec.Protocol)
		}
	}
	if len(reg.engines) == 0 {
		return nil, fmt.Errorf("unimate: нет ни одного включённого движка")
	}
	return reg, nil
}

func (r *Registry) Source() string         { return r.source }
func (r *Registry) Engines() []Engine      { return r.engines }
func (r *Registry) Disabled() []EngineSpec { return r.disabled }

// Engine — включённый движок по id.
func (r *Registry) Engine(id string) (Engine, bool) {
	for _, e := range r.engines {
		if e.ID() == id {
			return e, true
		}
	}
	return nil, false
}

// NormalizeRequestFormat приводит формат запроса к поддерживаемой форме.
// Пусто = glb. Поддерживаются glb и glb+fbx (превью PNG — всегда
// дополнительный артефакт, а не отдельный запрос формата).
func NormalizeRequestFormat(format string) (name string, formats []string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "glb":
		return "glb", []string{"glb"}, true
	case "glb+fbx", "fbx+glb", "glb,fbx", "fbx,glb", "glb_fbx", "fbx_glb":
		return "glb+fbx", []string{"glb", "fbx"}, true
	default:
		return "", nil, false
	}
}

func checkModelFormat(e Engine, m ModelSpec, needed []string) error {
	have := map[string]bool{}
	for _, f := range m.Formats {
		have[f] = true
	}
	for _, f := range needed {
		if !have[f] {
			return &ResolveError{
				Status:  http.StatusBadRequest,
				Code:    "unsupported_format",
				Message: fmt.Sprintf("модель %q движка %q не умеет формат %q (умеет: %s)", m.ID, e.ID(), f, strings.Join(m.Formats, ", ")),
				Hint:    "выберите модель с нужным форматом или запросите format=glb",
			}
		}
	}
	return nil
}

// Resolve выбирает движок и модель под запрос. model понимает четыре записи,
// как в media: пусто, engine/model, id модели, id движка. Формат задаёт
// требования к артефактам, а не вид движка (вид всегда motion).
func (r *Registry) Resolve(format, model string) (Engine, ModelSpec, error) {
	_, needed, ok := NormalizeRequestFormat(format)
	if !ok {
		return nil, ModelSpec{}, &ResolveError{
			Status:  http.StatusBadRequest,
			Code:    "bad_format",
			Message: fmt.Sprintf("формат %q не поддержан (ожидалось glb или glb+fbx)", format),
			Hint:    "format=glb - GLB и превью PNG; format=glb+fbx - плюс FBX",
		}
	}
	model = strings.TrimSpace(model)
	noEnabled := &ResolveError{
		Status:  http.StatusServiceUnavailable,
		Code:    "no_engine",
		Message: "нет ни одного включённого unimate-движка",
		Hint:    "включите движок в config/unimate-catalog.json (enabled) и перезапустите unimateworker",
	}
	if len(r.engines) == 0 {
		return nil, ModelSpec{}, noEnabled
	}

	if model != "" {
		if engineID, modelID, found := strings.Cut(model, "/"); found {
			if e, ok := r.Engine(engineID); ok {
				m, ok := e.Model(modelID)
				if !ok {
					return nil, ModelSpec{}, &ResolveError{
						Status:  http.StatusBadRequest,
						Code:    "model_unknown",
						Message: fmt.Sprintf("у движка %q нет модели %q (есть: %s)", engineID, modelID, strings.Join(modelIDs(e), ", ")),
						Hint:    "GET /api/unimate/capabilities перечисляет модели",
					}
				}
				if err := checkModelFormat(e, m, needed); err != nil {
					return nil, ModelSpec{}, err
				}
				return e, m, nil
			}
			return nil, ModelSpec{}, &ResolveError{
				Status:  http.StatusBadRequest,
				Code:    "model_unknown",
				Message: fmt.Sprintf("движок %q не объявлен или выключен (доступны: %s)", engineID, strings.Join(r.engineIDs(), ", ")),
				Hint:    "GET /api/unimate/capabilities перечисляет движки и модели",
			}
		}
		for _, e := range r.engines {
			if m, ok := e.Model(model); ok {
				if err := checkModelFormat(e, m, needed); err != nil {
					return nil, ModelSpec{}, err
				}
				return e, m, nil
			}
		}
		if e, ok := r.Engine(model); ok {
			m, ok := e.DefaultModel()
			if !ok {
				return nil, ModelSpec{}, &ResolveError{
					Status: http.StatusBadRequest, Code: "model_unknown",
					Message: fmt.Sprintf("у движка %q нет ни одной модели", model),
				}
			}
			if err := checkModelFormat(e, m, needed); err != nil {
				return nil, ModelSpec{}, err
			}
			return e, m, nil
		}
		return nil, ModelSpec{}, &ResolveError{
			Status:  http.StatusBadRequest,
			Code:    "model_unknown",
			Message: fmt.Sprintf("модель %q неизвестна (движки: %s; модели: %s)", model, strings.Join(r.engineIDs(), ", "), strings.Join(r.knownModels(), ", ")),
			Hint:    "GET /api/unimate/capabilities перечисляет модели",
		}
	}

	for _, e := range r.engines {
		m, ok := e.DefaultModel()
		if !ok {
			continue
		}
		if checkModelFormat(e, m, needed) == nil {
			return e, m, nil
		}
	}
	return nil, ModelSpec{}, &ResolveError{
		Status:  http.StatusServiceUnavailable,
		Code:    "no_engine_for_format",
		Message: fmt.Sprintf("нет включённого движка, умеющего формат %q", strings.Join(needed, "+")),
		Hint:    "включите модель с этим форматом в каталоге или запросите format=glb",
	}
}

func (r *Registry) engineIDs() []string {
	out := make([]string, 0, len(r.engines))
	for _, e := range r.engines {
		out = append(out, e.ID())
	}
	if len(out) == 0 {
		return []string{"(нет)"}
	}
	return out
}

func (r *Registry) knownModels() []string {
	var out []string
	for _, e := range r.engines {
		for _, m := range e.Models() {
			out = append(out, e.ID()+"/"+m.ID)
		}
	}
	if len(out) == 0 {
		return []string{"(нет)"}
	}
	sort.Strings(out)
	return out
}

func modelIDs(e Engine) []string {
	models := e.Models()
	out := make([]string, 0, len(models))
	for _, m := range models {
		out = append(out, m.ID)
	}
	return out
}

// MaxVRAMEstimateMB — максимум по включённым моделям (поле limits.vramEstimateMb,
// которое читает VRAM-гейт балансера). Не переименовывать.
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

// Formats — объединение форматов всех объявленных моделей.
func (r *Registry) Formats() []string {
	seen := map[string]bool{}
	for _, e := range r.engines {
		for _, m := range e.Models() {
			for _, f := range m.Formats {
				seen[f] = true
			}
		}
	}
	for _, spec := range r.disabled {
		for _, m := range spec.Models {
			for _, f := range m.Formats {
				seen[f] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for _, f := range allowedFormats {
		if seen[f] {
			out = append(out, f)
		}
	}
	return out
}

// Capabilities — описание движков/моделей для GET /api/unimate/capabilities.
func (r *Registry) Capabilities() map[string]any {
	engines := make([]map[string]any, 0, len(r.engines)+len(r.disabled))
	for _, e := range r.engines {
		def, hasDef := e.DefaultModel()
		models := make([]map[string]any, 0, len(e.Models()))
		for _, m := range e.Models() {
			models = append(models, r.renderModel(e.ID(), m, hasDef && def.ID == m.ID))
		}
		item := map[string]any{
			"id":               e.ID(),
			"kind":             e.Kind(),
			"protocol":         e.Protocol(),
			"status":           "ready",
			"cancelGenerating": e.CancelGenerating(),
			"lifecycle":        e.Spec().Lifecycle,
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
			models = append(models, r.renderModel(spec.ID, m, hasDef && def.ID == m.ID))
		}
		item := map[string]any{
			"id":               spec.ID,
			"kind":             spec.Kind,
			"protocol":         spec.Protocol,
			"status":           "disabled",
			"cancelGenerating": spec.CancelGenerating,
			"lifecycle":        spec.Lifecycle,
			"models":           models,
		}
		if spec.TimeoutSec > 0 {
			item["timeoutSec"] = spec.TimeoutSec
		}
		engines = append(engines, item)
	}
	formats := r.Formats()
	if formats == nil {
		formats = []string{}
	}
	return map[string]any{
		"source":  r.source,
		"engines": engines,
		"formats": map[string]any{KindMotion: formats},
	}
}

func (r *Registry) renderModel(engineID string, m ModelSpec, isDefault bool) map[string]any {
	item := map[string]any{
		"id":             m.ID,
		"formats":        m.Formats,
		"vramEstimateMb": m.VRAMEstimateMB,
	}
	if f := m.EffectiveFrames(); f > 0 {
		item["maxFrames"] = f
		// Алиас: страница и часть контракта §9 читают frames.
		item["frames"] = f
	}
	if m.FPS > 0 {
		item["fps"] = m.FPS
	}
	if m.License != "" {
		item["license"] = m.License
	}
	if isDefault {
		item["default"] = true
	}
	if m.Source != nil {
		rev := m.Source.Revision
		if rev == "" {
			rev = "main"
		}
		item["source"] = map[string]any{
			"repo": m.Source.Repo, "revision": rev, "key": m.Source.Key(),
		}
	}
	item["install"] = r.installView(m, engineID)
	return item
}

func (r *Registry) installView(m ModelSpec, engineID string) map[string]any {
	if m.Source == nil || r.opts.ModelStatus == nil {
		// Модель без source (веса в образе/синтетика) всегда готова: гейту нечего
		// проверять на диске.
		return map[string]any{"ready": true}
	}
	st := r.opts.ModelStatus(engineID, m)
	out := map[string]any{
		"ready":          st.Ready,
		"reason":         st.Reason,
		"dir":            st.Dir,
		"missing":        st.Missing,
		"uncovered":      st.Uncovered,
		"totalBytes":     st.TotalBytes,
		"installedBytes": st.InstalledBytes,
	}
	if len(st.Partials) > 0 {
		out["partials"] = st.Partials
	}
	return out
}

// ModelsView — ответ GET /api/unimate/models: все модели, включая выключенные
// движки, с состоянием весов. Форма намеренно плоская: странице нужен один
// запрос «что доступно и готово ли».
func (r *Registry) ModelsView() map[string]any {
	models := make([]map[string]any, 0)
	for _, e := range r.engines {
		for _, m := range e.Models() {
			item := r.renderModel(e.ID(), m, false)
			item["engine"] = e.ID()
			item["engineStatus"] = "ready"
			item["kind"] = e.Kind()
			item["protocol"] = e.Protocol()
			item["ref"] = e.ID() + "/" + m.ID
			models = append(models, item)
		}
	}
	for _, spec := range r.disabled {
		for _, m := range spec.Models {
			item := r.renderModel(spec.ID, m, false)
			item["engine"] = spec.ID
			item["engineStatus"] = "disabled"
			item["kind"] = spec.Kind
			item["protocol"] = spec.Protocol
			item["ref"] = spec.ID + "/" + m.ID
			models = append(models, item)
		}
	}
	return map[string]any{"models": models, "total": len(models)}
}

// FindModel — движок и модель по "engine/model" или голому id среди включённых
// движков.
func (r *Registry) FindModel(ref string) (Engine, ModelSpec, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, ModelSpec{}, false
	}
	if eid, mid, found := strings.Cut(ref, "/"); found {
		if e, ok := r.Engine(eid); ok {
			if m, ok := e.Model(mid); ok {
				return e, m, true
			}
		}
		return nil, ModelSpec{}, false
	}
	for _, e := range r.engines {
		if m, ok := e.Model(ref); ok {
			return e, m, true
		}
	}
	return nil, ModelSpec{}, false
}

func builtinCatalog() *Catalog {
	return &Catalog{
		Version: 1,
		Engines: []EngineSpec{
			{
				ID:               "mock-unimate",
				Kind:             KindMotion,
				Protocol:         ProtocolBuiltinMock,
				Enabled:          &Switch{Set: true},
				CancelGenerating: true,
				Models: []ModelSpec{
					{ID: "mock-walk", VRAMEstimateMB: 256, Formats: []string{"glb", "fbx", "png"}, Default: true, MaxFrames: 60, FPS: 30, License: "MIT (mock)"},
				},
			},
		},
	}
}

func defaultModel(models []ModelSpec) (ModelSpec, bool) {
	for _, m := range models {
		if m.Default {
			return m, true
		}
	}
	if len(models) == 0 {
		return ModelSpec{}, false
	}
	return models[0], true
}

func findModel(models []ModelSpec, id string) (ModelSpec, bool) {
	for _, m := range models {
		if m.ID == id {
			return m, true
		}
	}
	return ModelSpec{}, false
}
