// Package mediaengine — слой движков медиа-генерации: каталог, адаптеры и
// выбор движка под задание.
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ СЛОЙ. До него у медиа-воркера был один синтетический
// генератор, вшитый в main. Настоящий движок (ACE-Step для музыки, Hunyuan3D для
// мешей) — это отдельный образ на 10–15 ГБ с torch, который нельзя тащить в
// бинарник воркера и нельзя пересобирать ради каждой модели. Поэтому воркер
// знает только протокол, а «какой движок и какие модели» описано в каталоге
// JSON (docs/features/media-engines.ru.md):
//
//	config/media-engine-catalog.json → mediaengine.Registry → /api/media/capabilities
//
// Смена/добавление движка = правка каталога и (для нового движка) его образа, а
// не правка кода воркера — это и есть обещание фазы B2/C2 из
// docs/plans/2026-11-25-finetune-and-media-backends.md §3.4.
//
// ЧЕГО ЗДЕСЬ НЕТ. Очереди, прогресса и HTTP-контракта задания — они в genjob и
// genapi и от движка не зависят. Воркер без каталога работает на встроенном
// синтетическом движке: контракт можно проверять без GPU и без весов.
package mediaengine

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

// unmarshalStrict разбирает JSON, ЗАПРЕЩАЯ неизвестные поля. Каталог правится
// руками, и опечатка в имени поля (`vramEstimateMb` вместо `vramMb`) без этой
// проверки молча превратилась бы в ноль — то есть в «движок не сообщает VRAM», а
// это уже другой смысл. Здесь она становится ошибкой старта.
func unmarshalStrict(body []byte, v any) error {
	// BOM в начале файла. Windows-PowerShell 5.1 (`Set-Content -Encoding UTF8`) и
	// часть редакторов пишут UTF-8 с BOM, а json.Decoder отвечает на него
	// `invalid character 'ï'` — то есть «каталог битый», хотя он просто из
	// Windows-инструмента. Убираем молча: это не данные, а маркер кодировки.
	body = bytes.TrimPrefix(body, []byte{0xEF, 0xBB, 0xBF})
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("разбор JSON: %w", err)
	}
	// Хвост после объекта — тоже ошибка (два каталога в одном файле).
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("разбор JSON: лишние данные после объекта")
	}
	return nil
}

// Kind — вид медиа. Один тип бэкенда media_gen обслуживает оба вида: различие
// только в движке и форматах артефакта (см. план §5.1 — один тип дешевле двух).
const (
	KindAudio = "audio"
	KindMesh  = "mesh"
)

// Протоколы. builtin_mock — встроенная синтетика (контракт без GPU),
// http_json — внешний движок по документированному HTTP-протоколу.
const (
	ProtocolBuiltinMock = "builtin_mock"
	ProtocolHTTPJSON    = "http_json"
)

// Форматы артефактов, разложенные по видам. Список намеренно закрытый: формат,
// которого нет в таблице, — опечатка в каталоге, и узнать о ней лучше на старте,
// чем получить битый артефакт у клиента.
var kindFormats = map[string][]string{
	KindAudio: {"wav", "flac", "mp3"},
	KindMesh:  {"glb", "obj", "stl"},
}

// Catalog — корень config/media-engine-catalog.json.
type Catalog struct {
	Version   int          `json:"version"`
	UpdatedAt string       `json:"updatedAt,omitempty"`
	Notices   []string     `json:"notices,omitempty"`
	Engines   []EngineSpec `json:"engines"`
}

// EngineSpec — один движок в каталоге.
//
// Enabled по умолчанию true: движок, объявленный в каталоге, считается рабочим,
// пока его явно не выключили. Так добавление записи ничего не ломает, а
// выключение («образ ещё не собран») — осознанное действие.
type EngineSpec struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Protocol string `json:"protocol"`
	// Endpoint — базовый URL движка (без хвостового слэша). Поддерживает
	// ${VAR} и ${VAR:-default}: адрес движка зависит от стенда (loopback в
	// одной машине, имя контейнера в compose), а каталог один.
	Endpoint string `json:"endpoint,omitempty"`
	// TokenEnv — ИМЯ переменной с токеном движка. В каталоге не секрет, а
	// ссылка на него (как MEDIA_BALANCER_TOKEN в compose).
	TokenEnv string `json:"tokenEnv,omitempty"`
	// OutputDirEnv — ИМЯ переменной с корнем вывода на стороне движка. Нужно,
	// когда движок в другом контейнере и видит общий том под другим путём.
	OutputDirEnv string `json:"outputDirEnv,omitempty"`
	// Enabled — включён ли движок. Отсутствие поля = включён; `false` =
	// объявлен, но не используется. Строковая форма с ${VAR:-default}
	// поддержана намеренно (Switch): включение движка на конкретном стенде —
	// это переменная окружения, а не пересборка образа воркера с правкой
	// каталога. Живой сценарий (2026-11-28): ACE-Step поднят на хосте, каталог
	// лежит в образе, включать нужно на одном стенде и не нужно на другом.
	Enabled *Switch `json:"enabled,omitempty"`
	// CancelGenerating — честный флаг: умеет ли движок отменять задание В
	// ПОЛЁТЕ. У многих диффузионных движков отмена невозможна, и обещать её
	// нельзя (план §5.4, ловушка 6).
	CancelGenerating bool `json:"cancelGenerating"`
	// TimeoutSec — потолок одного прогона. У движка он свой: синтез песни
	// минутами, объект — секундами.
	TimeoutSec int `json:"timeoutSec,omitempty"`
	// HealthPath — путь health-пробы (по умолчанию /health). У движков на
	// Gradio/FastAPI он часто другой; проба принадлежит движку, а не воркеру.
	HealthPath string      `json:"healthPath,omitempty"`
	Models     []ModelSpec `json:"models"`
}

// ModelSpec — модель движка. VRAMEstimateMB — ОЦЕНКА пика (веса + активации +
// VAE/пиксельные буферы), а не размер файла: для гейта балансера этого
// достаточно, для честного «влезет/не влезет» — калибруется по факту.
type ModelSpec struct {
	ID             string   `json:"id"`
	VRAMEstimateMB int      `json:"vramMb"`
	MaxDurationSec int      `json:"maxDurationSec,omitempty"`
	Formats        []string `json:"formats"`
	// Default — модель по умолчанию для движка (если ни одна не помечена,
	// берётся первая).
	Default bool `json:"default,omitempty"`
	// Steps — подсказка воркеру, сколько шагов просить по умолчанию.
	Steps int `json:"steps,omitempty"`
	// Source — откуда взять веса. Отсутствие источника означает «веса
	// приходят с образом движка или ставятся вручную»: каталог не может
	// знать про них ничего, и гейт такую модель не проверяет.
	Source *ModelSource `json:"source,omitempty"`
}

// ModelSource — источник весов модели на HuggingFace.
//
// ЗАЧЕМ В КАТАЛОГЕ, А НЕ В ВОРКЕРЕ. «Какая модель чем является» — это свойство
// модели, а не кода: у ACE-Step веса лежат в репозитории ACE-Music/Ace-Step1.5,
// у Hunyuan3D-mini — в tencent/Hunyuan3D-2mini, и добавлять третий движок
// оператор должен правкой каталога. Воркер по этой записи умеет ровно две
// вещи: сказать «установлено/нет» и скачать недостающее.
type ModelSource struct {
	// Repo — owner/name на HuggingFace.
	Repo string `json:"repo"`
	// Revision — ветка/тег/коммит (по умолчанию main).
	Revision string `json:"revision,omitempty"`
	// Files — шаблоны путей в репозитории. Пусто — весь репозиторий.
	// Синтаксис — hfpull.Source.Files (литерал каталога, "**", "*.ext").
	Files []string `json:"files,omitempty"`
}

// HFSource превращает запись каталога в источник загрузчика. Label нужен
// только для сообщений («ace-step-1.5/acestep-v15-turbo»).
//
// ПОЧЕМУ ПРЕОБРАЗОВАНИЕ, А НЕ ВТОРАЯ СТРУКТУРА: правила проверки repo/revision
// и сопоставления шаблонов живут в hfpull; вторая копия разошлась бы с первой
// на первом же хитром шаблоне (ровно этот класс дефектов уже был с ролями
// файлов image-bundle).
func (s ModelSource) HFSource(label string) hfpull.Source {
	return hfpull.Source{Repo: s.Repo, Revision: s.Revision, Files: s.Files, Label: label}
}

// Key — repo@revision (для карт состояния и для UI).
func (s ModelSource) Key() string {
	rev := s.Revision
	if rev == "" {
		rev = hfpull.DefaultRevision
	}
	return s.Repo + "@" + rev
}

// Enabled сообщает, включён ли движок (отсутствие поля = включён).
func (s EngineSpec) EnabledValue() bool {
	if s.Enabled == nil {
		return true
	}
	return s.Enabled.Set
}

// Switch — булево поле каталога, которое можно задать и строкой.
//
// ЗАЧЕМ. `"enabled": "${MEDIA_ACE_STEP_ENABLED:-false}"` включает движок
// переменной окружения: каталог печётся в образ, а «включён/выключен» зависит
// от стенда. Без этого включение настоящего движка требовало бы пересборки
// образа воркера — то есть правки кода вместо правки конфигурации, ровно то,
// что обещает фаза B2.
type Switch struct {
	Set bool
}

// UnmarshalJSON принимает true/false или строку (в т.ч. с ${VAR:-default}).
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

// LoadCatalog читает каталог с диска. Пустой путь — ошибка: «нет каталога» и
// «каталог путей» должен различать вызывающий код (воркер в этом случае берёт
// встроенный синтетический движок).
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

// envRef — ${VAR} или ${VAR:-default}.
var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

// expandEnv раскрывает ${VAR} и ${VAR:-default}. Пустая переменная окружения
// считается «не задана» — иначе `${VAR:-default}` давал бы пустой адрес, а
// пустой адрес в каталоге означает совсем другое (ошибка валидации).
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

// ParseCatalog разбирает и проверяет каталог. Ошибки собираются ВСЕ: каталог
// правят руками, и получить список из восьми замечаний дешевле, чем чинить по
// одному за прогон.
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
	seenModels := map[string]string{} // model id -> engine id (голое имя должно быть уникальным)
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

		switch e.Kind {
		case KindAudio, KindMesh:
		default:
			add("%s: kind %q не поддержан (audio|mesh)", where, e.Kind)
		}

		switch e.Protocol {
		case ProtocolBuiltinMock:
			// Синтетика отменяется всегда: задание прерывается в самой
			// горутине, движку нечего останавливать.
			e.CancelGenerating = true
		case ProtocolHTTPJSON:
			if e.Endpoint == "" {
				add("%s: для http_json нужен endpoint", where)
			} else if u, err := url.Parse(e.Endpoint); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				add("%s: endpoint %q не похож на http(s)-адрес", where, e.Endpoint)
			}
		default:
			add("%s: protocol %q не поддержан (%s|%s)", where, e.Protocol, ProtocolBuiltinMock, ProtocolHTTPJSON)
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
			// Источник весов проверяется ТЕМИ ЖЕ правилами, что и загрузчик
			// (hfpull.Source.Normalized): кривой repo/шаблон должен падать на
			// старте воркера, а не через час на загрузке 10 ГБ.
			if m.Source != nil {
				if _, err := m.Source.HFSource(e.ID + "/" + m.ID).Normalized(); err != nil {
					add("%s (%s): source: %v", mw, m.ID, err)
				}
				if e.Protocol == ProtocolBuiltinMock {
					add("%s (%s): у синтетики не может быть источника весов", mw, m.ID)
				}
			}
			for _, f := range m.Formats {
				if !formatAllowed(e.Kind, f) {
					add("%s (%s): формат %q не подходит для kind=%s (ожидалось %s)",
						mw, m.ID, f, e.Kind, strings.Join(kindFormats[e.Kind], "|"))
					continue
				}
				// Встроенная синтетика пишет только wav/glb. Объявить ей flac
				// или obj значило бы пообещать в capabilities формат, на
				// котором она честно упадёт, — то есть соврать клиенту.
				if e.Protocol == ProtocolBuiltinMock && f != mockFormat(e.Kind) {
					add("%s (%s): %s пишет только %s, формат %q объявлять нельзя",
						mw, m.ID, ProtocolBuiltinMock, mockFormat(e.Kind), f)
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

func formatAllowed(kind, format string) bool {
	for _, f := range kindFormats[kind] {
		if f == format {
			return true
		}
	}
	return false
}

// mockFormat — единственный формат артефакта встроенной синтетики по виду.
func mockFormat(kind string) string {
	if kind == KindMesh {
		return "glb"
	}
	return "wav"
}

// KindOfFormat — вид медиа по формату артефакта. Пустая строка — формат не
// поддержан: вызывающий обязан вернуть 400 с перечнем допустимых (ловушка 1 из
// плана §5.4 — «тихая нормализация неизвестного значения»).
func KindOfFormat(format string) (string, bool) {
	switch format {
	case "wav", "flac", "mp3", "audio":
		return KindAudio, true
	case "glb", "obj", "stl", "mesh", "3d":
		return KindMesh, true
	default:
		return "", false
	}
}

// NormalizeFormat приводит клиентский синоним к каноническому формату.
func NormalizeFormat(format string) (string, bool) {
	switch format {
	case "", "wav", "audio":
		return "wav", true
	case "flac":
		return "flac", true
	case "mp3":
		return "mp3", true
	case "glb", "mesh", "3d":
		return "glb", true
	case "obj":
		return "obj", true
	case "stl":
		return "stl", true
	default:
		return "", false
	}
}
