// Package contextopt — R914: управляемый оптимизатор контекста балансера.
//
// C0 (этот этап) — конфигурация, полный выключатель, статус и аудит. Модуль
// НЕ меняет тела запросов, пока явно не включён (mode != off) и пока не
// реализован C1. Все параметры живут в отдельном JSON рядом с state.json;
// значения по умолчанию безопасны: mode=off.
//
// Почему отдельный конфиг, а не internal/settings: там значения только int64
// (HotReload-политика числовых лимитов), а оптимизатору нужны строковые
// режимы, бэкенд/модель и списки клиентов. Хранить строки в числах означало бы
// получить второй, невидимый оператору словарь.
package contextopt

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// Mode — глобальный режим оптимизатора.
type Mode string

const (
	ModeOff    Mode = "off"
	ModeShadow Mode = "shadow"
	ModeAuto   Mode = "auto"
	ModeOn     Mode = "on"
)

// Policy — что разрешено делать с историей.
type Policy string

const (
	PolicyTrim   Policy = "trim"
	PolicyHybrid Policy = "hybrid"
)

// SummaryMode — когда разрешена сводка.
type SummaryMode string

const (
	SummaryOff   SummaryMode = "off"
	SummaryAsync SummaryMode = "async"
)

// Executor — кто выполняет сводку/сжатие, если оно включено.
type Executor string

const (
	ExecutorSameBackend Executor = "same_backend"
	ExecutorDedicated   Executor = "dedicated"
)

// Config — все настройки C0/C1/C2. JSON-имена намеренно в camelCase, как у
// остальных секций конфигурации балансера.
type Config struct {
	Mode     Mode        `json:"mode"`
	Policy   Policy      `json:"policy"`
	Summary  SummaryMode `json:"summary"`
	Executor Executor    `json:"executor"`

	// Backend/Model нужны только для executor=dedicated. Пустые значения в
	// same_backend допустимы и означают «тот же бэкенд/модель запроса».
	Backend string `json:"backend"`
	Model   string `json:"model"`

	// Window — окно исполнителя, 0 = взять из выбранного бэкенда/модели.
	Window int `json:"window"`

	// MaxPromptTokens — жёсткий бюджет промпта. 0 = автоматически из
	// доступного окна минус reserve. Ненулевое значение позволяет, например,
	// на втором стенде держать серверное окно 131072, но оптимизировать под
	// клиентское 96000.
	MaxPromptTokens int `json:"maxPromptTokens"`

	// TriggerPct/TargetPct — порог срабатывания и целевой остаток в процентах
	// от бюджета промпта. trigger=100 означает «только перед переполнением»;
	// target должен быть меньше trigger, чтобы был гистерезис.
	TriggerPct int `json:"triggerPct"`
	TargetPct  int `json:"targetPct"`

	ReserveTokens int `json:"reserveTokens"`

	// KeepRelevancePct — доля содержания, которую нужно сохранить. 100
	// запрещено: это «не сжимать»; >90 — предупреждение.
	KeepRelevancePct int `json:"keepRelevancePct"`

	// ToolTrimChars — предел длинного tool-вывода при детерминированной
	// обрезке (голова+хвост). 0 = не обрезать пустые/маленькие выводы.
	ToolTrimChars int `json:"toolTrimChars"`

	TTLSec       int      `json:"ttlSec"`
	MaxSessions  int      `json:"maxSessions"`
	ClientsAllow []string `json:"clientsAllow"`
	ClientsDeny  []string `json:"clientsDeny"`

	// MaxCompactionsPerTurn — предохранитель от циклов; 0 = без отдельного
	// ограничения (общий лимит попыток всё равно будет в C1).
	MaxCompactionsPerTurn int `json:"maxCompactionsPerTurn"`
}

// Defaults — безопасные значения. mode=off: без явного действия
// администратора модуль не влияет ни на один запрос.
func Defaults() Config {
	return Config{
		Mode:             ModeOff,
		Policy:           PolicyTrim,
		Summary:          SummaryOff,
		Executor:         ExecutorSameBackend,
		TriggerPct:       100,
		TargetPct:        80,
		ReserveTokens:    1024,
		KeepRelevancePct: 80,
		ToolTrimChars:    1200,
		TTLSec:           1800,
		MaxSessions:      512,
		ClientsAllow:     []string{},
		ClientsDeny:      []string{},
	}
}

// Clone возвращает глубокую копию (срезы не разделяются между снимками).
func (c Config) Clone() Config {
	out := c
	out.ClientsAllow = append([]string(nil), c.ClientsAllow...)
	out.ClientsDeny = append([]string(nil), c.ClientsDeny...)
	if out.ClientsAllow == nil {
		out.ClientsAllow = []string{}
	}
	if out.ClientsDeny == nil {
		out.ClientsDeny = []string{}
	}
	return out
}

// Normalize приводит списки и строки к каноническому виду без изменения
// чисел. Списки очищаются от пустых элементов и дубликатов, порядок
// сохраняется.
func (c *Config) Normalize() {
	c.Mode = Mode(strings.ToLower(strings.TrimSpace(string(c.Mode))))
	c.Policy = Policy(strings.ToLower(strings.TrimSpace(string(c.Policy))))
	c.Summary = SummaryMode(strings.ToLower(strings.TrimSpace(string(c.Summary))))
	c.Executor = Executor(strings.ToLower(strings.TrimSpace(string(c.Executor))))
	c.Backend = strings.TrimSpace(c.Backend)
	c.Model = strings.TrimSpace(c.Model)
	c.ClientsAllow = cleanStrings(c.ClientsAllow)
	c.ClientsDeny = cleanStrings(c.ClientsDeny)
}

func cleanStrings(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// Validate проверяет инварианты конфигурации. Возвращает ошибку с именем
// поля, чтобы API/UI могли показать её рядом с нужным контролом.
func (c *Config) Validate() error {
	c.Normalize()
	switch c.Mode {
	case ModeOff, ModeShadow, ModeAuto, ModeOn:
	default:
		return fmt.Errorf("mode: unsupported value %q", c.Mode)
	}
	switch c.Policy {
	case PolicyTrim, PolicyHybrid:
	default:
		return fmt.Errorf("policy: unsupported value %q", c.Policy)
	}
	switch c.Summary {
	case SummaryOff, SummaryAsync:
	default:
		return fmt.Errorf("summary: unsupported value %q", c.Summary)
	}
	switch c.Executor {
	case ExecutorSameBackend, ExecutorDedicated:
	default:
		return fmt.Errorf("executor: unsupported value %q", c.Executor)
	}
	if c.Executor == ExecutorDedicated {
		if c.Backend == "" {
			return fmt.Errorf("backend: required when executor=dedicated")
		}
		if c.Model == "" {
			return fmt.Errorf("model: required when executor=dedicated")
		}
	}
	if c.Window < 0 {
		return fmt.Errorf("window: must be >= 0")
	}
	if c.MaxPromptTokens < 0 {
		return fmt.Errorf("maxPromptTokens: must be >= 0")
	}
	if c.TriggerPct < 1 || c.TriggerPct > 100 {
		return fmt.Errorf("triggerPct: must be in 1..100")
	}
	if c.TargetPct < 1 || c.TargetPct > 99 {
		return fmt.Errorf("targetPct: must be in 1..99")
	}
	if c.TargetPct >= c.TriggerPct {
		return fmt.Errorf("targetPct: must be less than triggerPct")
	}
	if c.ReserveTokens < 0 {
		return fmt.Errorf("reserveTokens: must be >= 0")
	}
	if c.KeepRelevancePct < 40 || c.KeepRelevancePct > 99 {
		return fmt.Errorf("keepRelevancePct: must be in 40..99 (100 is not allowed)")
	}
	if c.ToolTrimChars < 0 {
		return fmt.Errorf("toolTrimChars: must be >= 0")
	}
	if c.TTLSec <= 0 {
		return fmt.Errorf("ttlSec: must be > 0")
	}
	if c.MaxSessions <= 0 {
		return fmt.Errorf("maxSessions: must be > 0")
	}
	if c.MaxCompactionsPerTurn < 0 {
		return fmt.Errorf("maxCompactionsPerTurn: must be >= 0")
	}
	if c.Window > 0 && c.MaxPromptTokens > 0 && c.MaxPromptTokens > c.Window {
		return fmt.Errorf("maxPromptTokens: must not exceed window")
	}
	return nil
}

// Warnings возвращает неблокирующие замечания к уже валидной конфигурации.
// Они не отменяют сохранение: администратор может сознательно выбрать
// агрессивный/неполный профиль, но должен видеть последствия.
func (c Config) Warnings() []string {
	c.Normalize()
	var out []string
	if c.KeepRelevancePct > 90 {
		out = append(out, "keepRelevancePct > 90: сжатие будет очень слабым")
	}
	if c.Mode == ModeAuto && len(c.ClientsAllow) == 0 {
		out = append(out, "mode=auto, но clientsAllow пуст: авто-режим не подхватит ни одного клиента")
	}
	if c.Executor == ExecutorDedicated && c.Summary == SummaryOff {
		out = append(out, "executor=dedicated, но summary=off: выделенный исполнитель сейчас не используется")
	}
	if c.Summary != SummaryOff && c.Executor == ExecutorSameBackend && c.Mode == ModeOff {
		out = append(out, "mode=off: настройки summary не действуют, пока оптимизатор выключен")
	}
	if c.Summary != SummaryOff && c.Executor == ExecutorSameBackend && c.Mode != ModeOff {
		out = append(out, "summary включён на same_backend: на слабом GPU сводка может занять десятки секунд; для второго стенда предпочтите dedicated")
	}
	if c.Summary == SummaryAsync && c.Policy == PolicyTrim {
		out = append(out, "policy=trim: сводка async не используется (нужен policy=hybrid)")
	}
	if c.Policy == PolicyHybrid && c.Summary == SummaryOff {
		out = append(out, "policy=hybrid, но summary=off: сводка не генерируется, работает только trim")
	}
	if c.Mode == ModeShadow {
		out = append(out, "mode=shadow: тело запроса не меняется, считаются только планы/метрики")
	}
	if overlap := overlapStrings(c.ClientsAllow, c.ClientsDeny); len(overlap) > 0 {
		out = append(out, "clientsAllow и clientsDeny пересекаются: "+strings.Join(overlap, ", ")+"; deny должен иметь приоритет")
	}
	return out
}

func overlapStrings(a, b []string) []string {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	inB := make(map[string]bool, len(b))
	for _, s := range b {
		inB[s] = true
	}
	var out []string
	seen := make(map[string]bool)
	for _, s := range a {
		if inB[s] && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// FieldChange — одно изменённое поле для аудита/диагностики. Текст переписки
// сюда не попадает никогда: только параметры оптимизатора.
type FieldChange struct {
	Field string `json:"field"`
	Old   string `json:"old"`
	New   string `json:"new"`
}

// ChangesTo сравнивает две конфигурации и возвращает список изменённых полей.
// Используется для аудита и future-диагностики; порядок стабилен (по имени JSON).
func ChangesTo(oldCfg, newCfg Config) []FieldChange {
	a := configMap(oldCfg)
	b := configMap(newCfg)
	seen := make(map[string]bool, len(a)+len(b))
	for k := range a {
		seen[k] = true
	}
	for k := range b {
		seen[k] = true
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []FieldChange
	for _, k := range keys {
		av, aok := a[k]
		bv, bok := b[k]
		if !aok {
			av = nil
		}
		if !bok {
			bv = nil
		}
		if reflect.DeepEqual(av, bv) {
			continue
		}
		out = append(out, FieldChange{Field: k, Old: shortJSON(av), New: shortJSON(bv)})
	}
	return out
}

func configMap(c Config) map[string]interface{} {
	raw, _ := json.Marshal(c)
	var m map[string]interface{}
	_ = json.Unmarshal(raw, &m)
	return m
}

func shortJSON(v interface{}) string {
	if v == nil {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
