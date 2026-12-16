// Package unimate — слой сервиса анимации UniMate: каталог движков и
// чекпойнтов, адаптеры (встроенная синтетика и http_json), риги-активы с
// разметкой, проверка контракта GLB и оркестрация заданий.
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ СЛОЙ (R903, 2026-12-16). UniMate — это torch/CUDA, bpy,
// 8–10 ГБ зависимостей и чекпойнты CC BY-NC 4.0. Воркер unimateworker —
// лёгкий Go-бинарник без cgo/GPU; он знает только протокол движка, а какой
// движок/чекпойнт где запущен, описано в config/unimate-catalog.json.
//
// ЧЕГО ЗДЕСЬ НЕТ. Очередь, прогресс, отмена и артефакты заданий живут в
// genapi/genjob (как у media/trainer). Этот пакет добавляет риги-активы и
// выбор движка/модели под задание.
package unimate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"

	"ollama-loadbalancer/internal/hfpull"
)

// KindMotion — единственный вид сервиса: 3D-анимация.
const KindMotion = "motion"

// Протоколы движка.
const (
	ProtocolBuiltinMock = "builtin_mock"
	ProtocolHTTPJSON    = "http_json"
)

// Лимиты сервиса (значения по умолчанию; часть переопределяется env воркера).
const (
	DefaultMaxActiveJobs     = 4
	DefaultMaxPromptChars    = 300
	DefaultMaxAssetMB        = 150
	DefaultMaxRepetitions    = 4
	DefaultMaxJointCount     = 70
	DefaultAssetCountLimit   = 32
	DefaultMockSteps         = 4
	DefaultUnimateEnginePort = 18101
)

var allowedFormats = []string{"glb", "fbx", "obj", "png", "mp4"}

// mockFormats — что реально пишет встроенная синтетика. Объявить mock-модели
// mp4/obj значило бы пообещать формат, на котором синтетика упадёт.
var mockFormats = map[string]bool{"glb": true, "fbx": true, "png": true}

// unmarshalStrict разбирает JSON, запрещая неизвестные поля. Каталог правят
// руками; опечатка `vramEstimateMb` вместо `vramMb` иначе молча дала бы ноль
// и отключила VRAM-гейт.
func unmarshalStrict(body []byte, v any) error {
	body = bytes.TrimPrefix(body, []byte{0xEF, 0xBB, 0xBF}) // BOM от Windows-редакторов
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("разбор JSON: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("разбор JSON: лишние данные после объекта")
	}
	return nil
}

// Catalog — корень config/unimate-catalog.json.
type Catalog struct {
	Version   int          `json:"version"`
	UpdatedAt string       `json:"updatedAt,omitempty"`
	Notices   []string     `json:"notices,omitempty"`
	Engines   []EngineSpec `json:"engines"`
}

// EngineSpec — один движок в каталоге.
type EngineSpec struct {
	ID               string  `json:"id"`
	Kind             string  `json:"kind"`
	Protocol         string  `json:"protocol"`
	Endpoint         string  `json:"endpoint,omitempty"`
	TokenEnv         string  `json:"tokenEnv,omitempty"`
	OutputDirEnv     string  `json:"outputDirEnv,omitempty"`
	Enabled          *Switch `json:"enabled,omitempty"`
	CancelGenerating bool    `json:"cancelGenerating"`
	// Lifecycle — объявляет ли движок управление загрузкой/выгрузкой модели
	// (/load, /unload). false (default) = движок грузит чекпойнт лениво;
	// ручка воркера честно ответит 501 lifecycle_unsupported, если вызвать.
	Lifecycle  bool        `json:"lifecycle,omitempty"`
	TimeoutSec int         `json:"timeoutSec,omitempty"`
	HealthPath string      `json:"healthPath,omitempty"`
	Models     []ModelSpec `json:"models"`
}

// ModelSpec — модель/чекпойнт движка.
type ModelSpec struct {
	ID             string   `json:"id"`
	VRAMEstimateMB int      `json:"vramMb"`
	Formats        []string `json:"formats"`
	Default        bool     `json:"default,omitempty"`
	// MaxFrames — потолок кадров клипа (60 у UniMate). Frames — алиас,
	// встречающийся в примерах ТЗ; EffectiveFrames берёт MaxFrames, иначе Frames.
	MaxFrames int          `json:"maxFrames,omitempty"`
	Frames    int          `json:"frames,omitempty"`
	FPS       int          `json:"fps,omitempty"`
	License   string       `json:"license,omitempty"`
	Source    *ModelSource `json:"source,omitempty"`
}

// EffectiveFrames — maxFrames, иначе frames.
func (m ModelSpec) EffectiveFrames() int {
	if m.MaxFrames > 0 {
		return m.MaxFrames
	}
	return m.Frames
}

// ModelSource — откуда взять веса (HuggingFace), как у media.
type ModelSource struct {
	Repo     string   `json:"repo"`
	Revision string   `json:"revision,omitempty"`
	Files    []string `json:"files,omitempty"`
}

func (s ModelSource) HFSource(label string) hfpull.Source {
	return hfpull.Source{Repo: s.Repo, Revision: s.Revision, Files: s.Files, Label: label}
}

func (s ModelSource) Key() string {
	rev := s.Revision
	if rev == "" {
		rev = hfpull.DefaultRevision
	}
	return s.Repo + "@" + rev
}

// EnabledValue — отсутствие поля = включён.
func (s EngineSpec) EnabledValue() bool {
	if s.Enabled == nil {
		return true
	}
	return s.Enabled.Set
}

// Switch — булево поле, задаваемое true/false или строкой ${VAR:-default}.
type Switch struct {
	Set bool
}

func (s *Switch) UnmarshalJSON(data []byte) error {
	var b bool
	if err := json.Unmarshal(data, &b); err == nil {
		s.Set = b
		return nil
	}
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("enabled: ожидалось true/false или строка ${VAR} — получено %s", string(data))
	}
	switch strings.ToLower(strings.TrimSpace(expandEnv(raw))) {
	case "1", "true", "yes", "on":
		s.Set = true
	case "", "0", "false", "no", "off":
		s.Set = false
	default:
		return fmt.Errorf("enabled: %q не похоже на булево (ожидалось true/false или ${VAR:-false})", raw)
	}
	return nil
}

// LoadCatalog читает и валидирует каталог. Пустой путь — ошибка: вызывающий
// отдельно решает, что «каталога нет» = встроенная синтетика.
func LoadCatalog(path string) (*Catalog, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("каталог движков %q: %w", path, err)
	}
	cat, err := ParseCatalog(body)
	if err != nil {
		return nil, fmt.Errorf("каталог движков %q: %w", path, err)
	}
	return cat, nil
}

var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

func expandEnv(s string) string {
	if !strings.Contains(s, "${") {
		return s
	}
	return envRef.ReplaceAllStringFunc(s, func(ref string) string {
		m := envRef.FindStringSubmatch(ref)
		if v := os.Getenv(m[1]); v != "" {
			return v
		}
		return m[2]
	})
}

// ParseCatalog разбирает и проверяет каталог; ошибки собираются все сразу.
func ParseCatalog(body []byte) (*Catalog, error) {
	var cat Catalog
	if err := unmarshalStrict(body, &cat); err != nil {
		return nil, err
	}
	if err := cat.Validate(); err != nil {
		return nil, err
	}
	return &cat, nil
}

// Validate проверяет каталог и раскрывает env-ссылки на месте.
func (c *Catalog) Validate() error {
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}
	if len(c.Engines) == 0 {
		add("в каталоге нет ни одного движка")
	}

	seenEngines := map[string]bool{}
	seenModels := map[string]string{}
	enabled := 0
	for i := range c.Engines {
		e := &c.Engines[i]
		e.Endpoint = strings.TrimRight(expandEnv(e.Endpoint), "/")
		where := fmt.Sprintf("engines[%d]", i)
		if e.ID == "" {
			add("%s: id не задан", where)
			where = fmt.Sprintf("engines[%d] (%q)", i, e.ID)
		} else if seenEngines[e.ID] {
			add("%s: id повторяется", where)
		}
		seenEngines[e.ID] = true

		if e.Kind != KindMotion {
			add("%s: kind %q не поддержан (ожидалось motion)", where, e.Kind)
		}
		switch e.Protocol {
		case ProtocolBuiltinMock:
			e.CancelGenerating = true
			if e.Lifecycle {
				add("%s: у %s не может быть lifecycle=true", where, ProtocolBuiltinMock)
			}
			e.Lifecycle = false
		case ProtocolHTTPJSON:
			if e.Endpoint == "" {
				add("%s: для http_json нужен endpoint", where)
			} else if u, err := url.Parse(e.Endpoint); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				add("%s: endpoint %q не похож на http(s)-адрес", where, e.Endpoint)
			}
		default:
			add("%s: protocol %q не поддержан (ожидалось %s|%s)", where, e.Protocol, ProtocolBuiltinMock, ProtocolHTTPJSON)
		}
		if e.EnabledValue() {
			enabled++
		}
		if len(e.Models) == 0 {
			add("%s: нет ни одной модели", where)
		}
		for j := range e.Models {
			m := &e.Models[j]
			mw := fmt.Sprintf("%s.models[%d]", where, j)
			if m.ID == "" {
				add("%s: id модели не задан", mw)
				continue
			}
			if prev, dup := seenModels[m.ID]; dup {
				add("%s: модель %q уже есть у движка %q", mw, m.ID, prev)
			}
			seenModels[m.ID] = e.ID
			if m.VRAMEstimateMB <= 0 {
				add("%s (%s): vramMb должен быть > 0", mw, m.ID)
			}
			if len(m.Formats) == 0 {
				add("%s (%s): нет форматов", mw, m.ID)
			}
			if m.MaxFrames < 0 || m.Frames < 0 {
				add("%s (%s): frames/maxFrames не могут быть отрицательными", mw, m.ID)
			}
			if m.FPS < 0 {
				add("%s (%s): fps не может быть отрицательным", mw, m.ID)
			}
			for _, f := range m.Formats {
				if !formatKnown(f) {
					add("%s (%s): формат %q не поддержан (glb|fbx|obj|png|mp4)", mw, m.ID, f)
					continue
				}
				if e.Protocol == ProtocolBuiltinMock && !mockFormats[f] {
					add("%s (%s): %s пишет только glb/fbx/png, формат %q объявлять нельзя", mw, m.ID, ProtocolBuiltinMock, f)
				}
			}
			if m.Source != nil {
				if _, err := m.Source.HFSource(e.ID + "/" + m.ID).Normalized(); err != nil {
					add("%s (%s): source: %v", mw, m.ID, err)
				}
				if e.Protocol == ProtocolBuiltinMock {
					add("%s (%s): у синтетики не может быть источника весов", mw, m.ID)
				}
			}
		}
	}
	if enabled == 0 && len(c.Engines) > 0 {
		add("все движки выключены — воркеру не на чем генерировать")
	}
	if len(problems) > 0 {
		return fmt.Errorf("каталог движков невалиден:\n  - %s", strings.Join(problems, "\n  - "))
	}
	return nil
}

func formatKnown(f string) bool {
	for _, x := range allowedFormats {
		if x == f {
			return true
		}
	}
	return false
}

// SupportedFormats — литеральный список форматов для сообщений 400.
func SupportedFormats() []string { return append([]string(nil), allowedFormats...) }
