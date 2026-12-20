package contextopt

// preview.go — админский dry-run план: что оставить/выбросить/сжать и что
// произойдёт со сводкой. Ничего не пишется и не меняется: PlanTrim — чистая
// функция, сессия только читается, runtime-счётчики не трогаются, модель не
// вызывается.
//
// Текст сообщений/сводки возвращается ТОЛЬКО этим путём (handler проверяет
// admin). В обычных списках сессий и диагностике текста нет.

import (
	"encoding/json"
	"strings"

	"ollama-loadbalancer/pkg/tokencount"
)

// PreviewInput — вход dry-run. Config уже нормализован/валидирован вызывающим
// (или будет валидирован здесь).
type PreviewInput struct {
	Config    Config
	Window    int
	Path      string
	Client    string
	Body      []byte
	SessionID string
}

// PreviewSummary — состояние сводки в предпросмотре. Text заполняется только
// для готовой кешированной сводки, совпавшей с выброшенным префиксом.
type PreviewSummary struct {
	Enabled            bool   `json:"enabled"`
	State              string `json:"state"` // disabled|not_needed|none|pending|ready|failed
	Text               string `json:"text,omitempty"`
	Header             string `json:"header,omitempty"`
	Hash               string `json:"hash,omitempty"`
	Messages           int    `json:"messages"`
	ToolOutputsTrimmed int    `json:"toolOutputsTrimmed"`
	WouldSchedule      bool   `json:"wouldSchedule"`
	WouldFit           bool   `json:"wouldFit"`
	WouldApply         bool   `json:"wouldApply"`
	Error              string `json:"error,omitempty"`
	SessionID          string `json:"sessionId,omitempty"`
}

// PreviewResult — ответ dry-run. ResultBody и SummaryBody — JSON-объекты тела
// запроса после trim / после применения готовой сводки; DroppedMessages —
// выброшенные сообщения. Всё это admin-only.
type PreviewResult struct {
	PreviewOnly        bool              `json:"previewOnly"`
	Stage              string            `json:"stage"`
	Path               string            `json:"path"`
	Client             string            `json:"client,omitempty"`
	Window             int               `json:"window"`
	ConfiguredMode     Mode              `json:"configuredMode"`
	ComputedWithMode   Mode              `json:"computedWithMode"`
	ClientAllowed      bool              `json:"clientAllowed"`
	WouldApply         bool              `json:"wouldApply"`
	Warnings           []string          `json:"warnings,omitempty"`
	Plan               TrimPlan          `json:"plan"`
	SkipReason         string            `json:"skipReason,omitempty"`
	ResultBody         json.RawMessage   `json:"resultBody,omitempty"`
	SummaryBody        json.RawMessage   `json:"summaryBody,omitempty"`
	AfterSummaryTokens int               `json:"afterSummaryTokens,omitempty"`
	DroppedMessages    []json.RawMessage `json:"droppedMessages,omitempty"`
	Summary            PreviewSummary    `json:"summary"`
	Session            *SessionInfo      `json:"session,omitempty"`
}

// BuildPreview считает dry-run план. Не меняет конфиг/сессии/статистику и не
// вызывает модель. Ошибка ErrNotChatBody или иная ошибка разбора тела
// возвращается вызывающему (handler отдаёт 400).
func BuildPreview(store *Store, in PreviewInput) (PreviewResult, error) {
	cfg := in.Config.Clone()
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return PreviewResult{}, err
	}
	if strings.TrimSpace(in.Path) == "" {
		in.Path = "/v1/chat/completions"
	}
	if in.Window < 0 {
		return PreviewResult{}, errWindowNegative
	}
	client := strings.TrimSpace(in.Client)
	allowed := cfg.AllowsClient(client)

	// Предпросмотр считает план даже при live mode=off/auto: иначе админ не
	// увидит, что будет при включении. wouldApply честно показывает, применилось
	// бы это сейчас. PlanTrim — чистая функция, состояние не меняет.
	computeCfg := cfg.Clone()
	computeCfg.Mode = ModeOn
	res, err := PlanTrim(computeCfg, in.Window, in.Path, in.Body)
	if err != nil {
		return PreviewResult{}, err
	}
	wouldApplyPlan := cfg.Mode != ModeOff && cfg.Mode != ModeShadow && allowed && res.Plan.Changed

	out := PreviewResult{
		PreviewOnly:      true,
		Stage:            "C3",
		Path:             in.Path,
		Client:           client,
		Window:           in.Window,
		ConfiguredMode:   cfg.Mode,
		ComputedWithMode: ModeOn,
		ClientAllowed:    allowed,
		WouldApply:       wouldApplyPlan,
		Plan:             res.Plan,
		SkipReason:       res.Plan.SkipReason,
		ResultBody:       append(json.RawMessage(nil), res.Body...),
		DroppedMessages:  res.DroppedMessages,
		Summary: PreviewSummary{
			Enabled:            cfg.Policy == PolicyHybrid && cfg.Summary == SummaryAsync,
			State:              "disabled",
			Messages:           len(res.DroppedMessages),
			ToolOutputsTrimmed: res.Plan.ToolOutputsTrimmed,
		},
	}

	if cfg.Mode == ModeOff {
		out.Warnings = append(out.Warnings, "mode=off: план посчитан принудительно для предпросмотра; в live запросы не меняются")
	}
	if cfg.Mode == ModeShadow {
		out.Warnings = append(out.Warnings, "mode=shadow: план считается, но тело live-запроса не меняется")
	}
	if cfg.Mode == ModeAuto && !allowed {
		out.Warnings = append(out.Warnings, "клиент не входит в auto allowlist; wouldApply=false")
	}
	if cfg.Mode == ModeOn && !allowed {
		out.Warnings = append(out.Warnings, "клиент в denylist; wouldApply=false")
	}
	if in.Window <= 0 && cfg.MaxPromptTokens <= 0 {
		out.Warnings = append(out.Warnings, "окно неизвестно: задайте window в запросе или MaxPromptTokens, иначе бюджета нет")
	}
	if res.Plan.Exceeded {
		out.Warnings = append(out.Warnings, "после сжатия бюджет всё ещё превышен")
	}
	if res.Plan.SkipReason != "" {
		out.Warnings = append(out.Warnings, "клиент сам сжимает историю ("+res.Plan.SkipReason+"): live-оптимизатор уступит")
	}

	// Читаем кеш только если явно указан sessionId; ключ сессии наружу не идёт.
	var sessionInfo *SessionInfo
	var cachedText string
	if store != nil && strings.TrimSpace(in.SessionID) != "" {
		if info, text, ok := store.SessionPreviewByID(strings.TrimSpace(in.SessionID)); ok {
			sessionInfo = &info
			cachedText = text
			out.Session = sessionInfo
		} else {
			out.Warnings = append(out.Warnings, "сессия не найдена (истекла или закрыта)")
		}
	}

	if out.Summary.Enabled {
		if len(res.DroppedMessages) == 0 {
			out.Summary.State = "not_needed"
		} else {
			hash := HashMessages(res.DroppedMessages)
			out.Summary.Hash = hash
			out.Summary.State = "none"
			out.Summary.Header = SummaryHeader(len(res.DroppedMessages), res.Plan.ToolOutputsTrimmed)
			out.Summary.WouldSchedule = true
			if sessionInfo != nil && sessionInfo.SummaryHash == hash {
				out.Summary.State = string(sessionInfo.SummaryState)
				out.Summary.SessionID = sessionInfo.ID
				out.Summary.Error = sessionInfo.SummaryError
				switch sessionInfo.SummaryState {
				case SummaryReady:
					if cachedText != "" {
						out.Summary.Text = cachedText
						out.Summary.WouldSchedule = false
					}
				case SummaryPending:
					out.Summary.WouldSchedule = false
				case SummaryFailed:
					// Новый ход мог бы повторить попытку; preview не знает turnID.
					out.Summary.WouldSchedule = false
				}
			}
			if out.Summary.State == string(SummaryReady) && out.Summary.Text != "" {
				if merged, ok := InjectSystemText(res.Body, out.Summary.Text); ok {
					after := tokencount.EstimateBytes(merged)
					if res.Plan.BudgetTokens > 0 && after <= res.Plan.BudgetTokens {
						out.Summary.WouldFit = true
						out.SummaryBody = append(json.RawMessage(nil), merged...)
						out.AfterSummaryTokens = after
					}
				}
			}
			out.Summary.WouldApply = wouldApplyPlan && out.Summary.WouldFit
		}
	}
	return out, nil
}

type previewError string

func (e previewError) Error() string { return string(e) }

const errWindowNegative previewError = "window must be >= 0"

