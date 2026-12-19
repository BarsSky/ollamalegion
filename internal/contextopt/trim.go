package contextopt

// trim.go — R914 C1: детерминированный планировщик обрезки контекста.
//
// Это чистый слой без сети и без модели: он получает JSON-тело chat-запроса,
// бюджет промпта и настройки, а возвращает новое тело и числа плана. Никаких
// вызовов LLM, никакой записи на диск, никакого текста переписки в Plan.
//
// Инварианты:
//   - system-сообщения не удаляются;
//   - последние два пользовательских хода (или единственный текущий) — не
//     удаляются; tool-call и его результаты — единый неделимый блок;
//   - при удалении старых сообщений добавляется один стабильный system-маркер;
//   - длинные tool-выводы сначала обрезаются до головы+хвоста;
//   - при отсутствии изменений возвращается исходное тело БАЙТ-В-БАЙТ;
//   - одинаковое тело даёт одинаковый план (prefix cache не ломается зря).
//
// Токены здесь — консервативная оценка pkg/tokencount по всему JSON. Точный
// счётчик/токенизатор остаётся в preflight; этот слой ошибается в безопасную
// сторону (может обрезать чуть больше), а не в сторону переполнения.

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"ollama-loadbalancer/pkg/tokencount"
)

// ErrNotChatBody — тело не содержит массива messages (embeddings, completions,
// generate с prompt и т.п.). Интеграция просто пропускает такой запрос.
var ErrNotChatBody = errors.New("contextopt: body is not a chat request")

// CompactedMarker — стабильный маркер, который добавляется при удалении старых
// сообщений. Он не содержит чисел/имён и потому не ломает prefix cache при
// повторном планировании. Полная история всегда остаётся у клиента.
const CompactedMarker = "[context compacted by balancer: earlier messages were omitted; the full history is kept by the client]"

// TrimPlan — результат планировщика для диагностики. Никакого текста
// переписки/инструментов здесь нет: только счётчики и токены.
type TrimPlan struct {
	Path               string `json:"path,omitempty"`
	BudgetTokens       int    `json:"budgetTokens"`
	TriggerTokens      int    `json:"triggerTokens"`
	TargetTokens       int    `json:"targetTokens"`
	BeforeTokens       int    `json:"beforeTokens"`
	AfterTokens        int    `json:"afterTokens"`
	MessagesBefore     int    `json:"messagesBefore"`
	MessagesAfter      int    `json:"messagesAfter"`
	ToolOutputsTrimmed int    `json:"toolOutputsTrimmed"`
	MessagesRemoved    int    `json:"messagesRemoved"`
	MarkerAdded        bool   `json:"markerAdded"`
	Changed            bool   `json:"changed"`
	Exceeded           bool   `json:"exceeded"`
	SkipReason         string `json:"skipReason,omitempty"`
}

// TrimResult — новое тело (или исходное) + числа плана.
//
// DroppedMessages — исходные сообщения, выброшенные из префикса. Это ТОЛЬКО
// память запроса: в TrimPlan/API/логи они не попадают. Нужны для фоновой
// сводки C2; если план не менялся или менялись только tool-выводы, пусто.
type TrimResult struct {
	Body            []byte
	Plan            TrimPlan
	DroppedMessages []json.RawMessage
}

type trimMessage struct {
	raw          json.RawMessage
	role         string
	content      string
	contentIsStr bool
	hasToolCalls bool
	// groupStart/groupEnd — индексы неделимой группы assistant(tool_calls)+
	// следующие tool/function, если сообщение входит в такую группу.
	groupStart int
	groupEnd   int
}

// EffectiveBudget — бюджет промпта в токенах.
//
// Приоритет: maxPromptTokens → окно минус reserve. window может быть 0, тогда
// берётся явное config.Window. Если окно неизвестно, бюджет 0 — интеграция
// пропустит оптимизацию (а не станет резать вслепую).
func (c Config) EffectiveBudget(window int) int {
	if window <= 0 {
		window = c.Window
	}
	if c.MaxPromptTokens > 0 {
		budget := c.MaxPromptTokens
		if window > 0 {
			if limit := window - c.ReserveTokens; limit > 0 && budget > limit {
				budget = limit
			}
		}
		return budget
	}
	if window <= 0 {
		return 0
	}
	budget := window - c.ReserveTokens
	if budget < 0 {
		budget = 0
	}
	return budget
}

// AllowsClient — можно ли обрабатывать клиента в данном режиме. off — нет;
// shadow — да (план считается, тело не меняется); auto — только allowlist;
// on — все, кроме deny. Deny всегда сильнее allow. Пустой client при auto
// считается неразрешённым.
func (c Config) AllowsClient(client string) bool {
	if c.Mode == ModeOff {
		return false
	}
	client = strings.TrimSpace(client)
	for _, d := range c.ClientsDeny {
		if client != "" && strings.EqualFold(strings.TrimSpace(d), client) {
			return false
		}
	}
	if c.Mode == ModeAuto {
		for _, a := range c.ClientsAllow {
			if client != "" && strings.EqualFold(strings.TrimSpace(a), client) {
				return true
			}
		}
		return false
	}
	return true
}

// PlanTrim — построить детерминированный план и, при необходимости, новое тело.
//
// window — доступное окно конкретного бэкенда/модели. При mode=off тело не
// трогается и plan.Changed=false. Shadow/auto/on считаются одинаково; отличие
// применения — на стороне интеграции (shadow отбрасывает Body).
func PlanTrim(cfg Config, window int, path string, body []byte) (TrimResult, error) {
	plan := TrimPlan{Path: path, BeforeTokens: tokencount.EstimateBytes(body)}
	res := TrimResult{Body: body, Plan: plan}
	if cfg.Mode == ModeOff {
		return res, nil
	}
	if err := cfg.Validate(); err != nil {
		return res, err
	}
	budget := cfg.EffectiveBudget(window)
	if budget <= 0 {
		return res, nil
	}
	plan.BudgetTokens = budget
	plan.TriggerTokens = budget * cfg.TriggerPct / 100
	// keepRelevancePct — это «сколько содержания оставить». Для trim он
	// ограничивает цель сверху: при 60% режем глубже, чем targetPct=80. Если
	// keepRelevancePct мягче targetPct, действует targetPct (порог/цель — явный
	// бюджет пользователя).
	targetPct := cfg.TargetPct
	if cfg.KeepRelevancePct > 0 && cfg.KeepRelevancePct < targetPct {
		targetPct = cfg.KeepRelevancePct
	}
	plan.TargetTokens = budget * targetPct / 100
	if plan.TriggerTokens < 1 {
		plan.TriggerTokens = 1
	}
	if plan.TargetTokens < 1 {
		plan.TargetTokens = 1
	}
	if plan.TargetTokens > plan.TriggerTokens {
		plan.TargetTokens = plan.TriggerTokens
	}
	if plan.BeforeTokens <= plan.TriggerTokens {
		res.Plan = plan
		return res, nil
	}

	top, msgs, err := parseChatBody(body)
	if err != nil {
		return res, err
	}
	plan.MessagesBefore = len(msgs)
	if reason := historyHasClientCompactionMarker(msgs); reason != "" {
		plan.SkipReason = reason
		res.Plan = plan
		return res, nil
	}

	// 1. Длинные tool-выводы — голова + хвост.
	changed := false
	if cfg.ToolTrimChars > 0 {
		for i := range msgs {
			if msgs[i].role != "tool" && msgs[i].role != "function" {
				continue
			}
			if !msgs[i].contentIsStr || utf8.RuneCountInString(msgs[i].content) <= cfg.ToolTrimChars {
				continue
			}
			trimmed, ok := trimToolContent(msgs[i].raw, cfg.ToolTrimChars)
			if !ok {
				continue
			}
			msgs[i] = trimmed
			plan.ToolOutputsTrimmed++
			changed = true
		}
	}

	current := body
	if changed {
		current, err = marshalChatBody(top, msgs)
		if err != nil {
			return res, err
		}
	}
	currentTokens := tokencount.EstimateBytes(current)

	// 2. Если после tool-трима всё ещё выше цели — удаляем старые ходы.
	dropped := make(map[int]bool)
	if currentTokens > plan.TargetTokens {
		msgWithGroups, _ := attachGroups(msgs)
		msgs = msgWithGroups
		tailStart := protectedTailStart(msgs)
		tailStart = includeOverlappingGroup(msgs, tailStart)
		units := removableUnits(msgs, tailStart)
		units = orderRemovableUnits(msgs, units, tailStart)
		for _, unit := range units {
			if currentTokens <= plan.TargetTokens {
				break
			}
			for _, idx := range unit {
				dropped[idx] = true
			}
			kept := removeDropped(msgs, dropped)
			kept = insertMarkerIfNeeded(kept, true)
			current, err = marshalChatBody(top, kept)
			if err != nil {
				return res, err
			}
			currentTokens = tokencount.EstimateBytes(current)
			changed = true
		}
	}
	plan.MessagesRemoved = len(dropped)
	plan.MessagesAfter = len(msgs) - len(dropped)
	if len(dropped) > 0 {
		plan.MarkerAdded = true
		res.DroppedMessages = make([]json.RawMessage, 0, len(dropped))
		for i := range msgs {
			if dropped[i] {
				res.DroppedMessages = append(res.DroppedMessages, append(json.RawMessage(nil), msgs[i].raw...))
			}
		}
	}
	if !changed {
		res.Plan = plan
		return res, nil
	}
	plan.AfterTokens = currentTokens
	plan.Changed = true
	plan.Exceeded = plan.AfterTokens > plan.BudgetTokens
	res.Body = current
	res.Plan = plan
	return res, nil
}

func parseChatBody(body []byte) (map[string]json.RawMessage, []trimMessage, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return nil, nil, err
	}
	raw, ok := top["messages"]
	if !ok || len(raw) == 0 {
		return nil, nil, ErrNotChatBody
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) == 0 {
		return nil, nil, ErrNotChatBody
	}
	msgs := make([]trimMessage, 0, len(rows))
	for _, r := range rows {
		msgs = append(msgs, parseTrimMessage(r))
	}
	return top, msgs, nil
}

func parseTrimMessage(raw json.RawMessage) trimMessage {
	var doc struct {
		Role      string          `json:"role"`
		Content   json.RawMessage `json:"content"`
		ToolCalls json.RawMessage `json:"tool_calls"`
	}
	_ = json.Unmarshal(raw, &doc)
	m := trimMessage{raw: raw, role: strings.ToLower(strings.TrimSpace(doc.Role)), groupStart: -1, groupEnd: -1}
	if s, ok := rawContentString(doc.Content); ok {
		m.content = s
		m.contentIsStr = true
	}
	m.hasToolCalls = rawHasToolCallsR914(doc.ToolCalls)
	return m
}

func rawContentString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, true
	}
	return "", false
}

func rawHasToolCallsR914(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	t := strings.TrimSpace(string(raw))
	if t == "" || t == "null" || t == "{}" || t == "[]" {
		return false
	}
	var a []json.RawMessage
	if err := json.Unmarshal(raw, &a); err == nil {
		return len(a) > 0
	}
	return true
}

// trimToolContent — заменить content длинного tool-вывода на голову+хвост и
// пометку. Возвращает новое сообщение; другие поля сообщения сохраняются.
func trimToolContent(raw json.RawMessage, cap int) (trimMessage, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return trimMessage{}, false
	}
	contentRaw, ok := fields["content"]
	if !ok {
		return trimMessage{}, false
	}
	s, ok := rawContentString(contentRaw)
	if !ok {
		return trimMessage{}, false
	}
	runes := []rune(s)
	if len(runes) <= cap {
		return trimMessage{}, false
	}
	head := cap / 2
	tail := cap - head
	removed := len(runes) - cap
	var b strings.Builder
	b.WriteString(string(runes[:head]))
	fmt.Fprintf(&b, "\n…[balancer: tool output trimmed, %d chars omitted]…\n", removed)
	b.WriteString(string(runes[len(runes)-tail:]))
	newContent, err := json.Marshal(b.String())
	if err != nil {
		return trimMessage{}, false
	}
	fields["content"] = newContent
	newRaw, err := json.Marshal(fields)
	if err != nil {
		return trimMessage{}, false
	}
	return parseTrimMessage(newRaw), true
}

// attachGroups размечает неделимые группы assistant(tool_calls)+tool/function.
func attachGroups(msgs []trimMessage) ([]trimMessage, bool) {
	out := append([]trimMessage(nil), msgs...)
	changed := false
	for i := 0; i < len(out); i++ {
		if out[i].role != "assistant" || !out[i].hasToolCalls {
			continue
		}
		j := i + 1
		for j < len(out) && (out[j].role == "tool" || out[j].role == "function") {
			j++
		}
		for k := i; k < j; k++ {
			out[k].groupStart = i
			out[k].groupEnd = j
			changed = true
		}
	}
	return out, changed
}

// protectedTailStart — индекс начала неприкосновенного хвоста: последние два
// пользовательских хода. Если пользовательских ходов меньше двух, защищается
// последний (или всё сообщение при его отсутствии).
func protectedTailStart(msgs []trimMessage) int {
	users := make([]int, 0, 2)
	for i := range msgs {
		if msgs[i].role == "user" {
			users = append(users, i)
		}
	}
	if len(users) == 0 {
		return 0
	}
	if len(users) >= 2 {
		return users[len(users)-2]
	}
	return users[0]
}

func includeOverlappingGroup(msgs []trimMessage, tail int) int {
	for i := 0; i < tail && i < len(msgs); i++ {
		if msgs[i].groupStart >= 0 && msgs[i].groupEnd > tail {
			tail = msgs[i].groupStart
		}
	}
	return tail
}

// removableUnits — неделимые единицы до защищённого хвоста в порядке от старых
// к новым. system не входит; orphan tool/function не трогаем.
func removableUnits(msgs []trimMessage, tail int) [][]int {
	var units [][]int
	for i := 0; i < tail && i < len(msgs); i++ {
		m := msgs[i]
		if m.role == "system" {
			continue
		}
		if m.groupStart >= 0 {
			if i != m.groupStart || m.groupEnd > tail {
				continue
			}
			unit := make([]int, 0, m.groupEnd-m.groupStart)
			for k := m.groupStart; k < m.groupEnd; k++ {
				unit = append(unit, k)
			}
			units = append(units, unit)
			i = m.groupEnd - 1
			continue
		}
		if m.role == "tool" || m.role == "function" {
			// Сиротский tool-результат: его вызова нет в истории. Не удаляем —
			// это может быть ровно тот случай, который ловит context_guard.
			continue
		}
		units = append(units, []int{i})
	}
	return units
}

func removeDropped(msgs []trimMessage, dropped map[int]bool) []trimMessage {
	out := make([]trimMessage, 0, len(msgs))
	for i := range msgs {
		if dropped[i] {
			continue
		}
		out = append(out, msgs[i])
	}
	return out
}

func insertMarkerIfNeeded(msgs []trimMessage, marker bool) []trimMessage {
	if !marker {
		return msgs
	}
	for i := range msgs {
		if strings.Contains(msgs[i].content, CompactedMarker) {
			return msgs
		}
	}
	// КРИТИЧНО: cppworker падает на запросе с ДВУМЯ system-сообщениями
	// (подтверждено живым тестом R914: два system → EOF/рестарт воркера).
	// Поэтому маркер не добавляется отдельным system-сообщением, если system
	// уже есть: он дописывается в конец первого system-сообщения. Только при
	// полном отсутствии system создаётся одно system-сообщение с маркером.
	for i := range msgs {
		if msgs[i].role != "system" {
			continue
		}
		if updated, ok := appendMarkerToMessage(msgs[i].raw, CompactedMarker); ok {
			msgs[i] = updated
		}
		return msgs
	}
	markerRaw, _ := json.Marshal(map[string]string{
		"role":    "system",
		"content": CompactedMarker,
	})
	markerMsg := parseTrimMessage(markerRaw)
	out := make([]trimMessage, 0, len(msgs)+1)
	out = append(out, markerMsg)
	out = append(out, msgs...)
	return out
}

// appendMarkerToMessage дописывает маркер в content сообщения.
func appendMarkerToMessage(raw json.RawMessage, marker string) (trimMessage, bool) {
	return appendTextToMessage(raw, marker)
}

// appendTextToMessage дописывает текст в content сообщения, сохраняя
// остальные поля. Строковый content — основной случай; массив частей
// поддерживается добавлением текстовой части. Неизвестный тип не ломаем.
func appendTextToMessage(raw json.RawMessage, text string) (trimMessage, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return parseTrimMessage(raw), false
	}
	contentRaw, hasContent := fields["content"]
	if !hasContent || len(contentRaw) == 0 || strings.TrimSpace(string(contentRaw)) == "null" {
		newContent, err := json.Marshal(text)
		if err != nil {
			return parseTrimMessage(raw), false
		}
		fields["content"] = newContent
		newRaw, err := json.Marshal(fields)
		if err != nil {
			return parseTrimMessage(raw), false
		}
		return parseTrimMessage(newRaw), true
	}
	if s, ok := rawContentString(contentRaw); ok {
		newContent, err := json.Marshal(s + "\n\n" + text)
		if err != nil {
			return parseTrimMessage(raw), false
		}
		fields["content"] = newContent
		newRaw, err := json.Marshal(fields)
		if err != nil {
			return parseTrimMessage(raw), false
		}
		return parseTrimMessage(newRaw), true
	}
	var parts []json.RawMessage
	if err := json.Unmarshal(contentRaw, &parts); err == nil {
		textRaw, _ := json.Marshal(map[string]string{
			"type": "text",
			"text": "\n\n" + text,
		})
		parts = append(parts, textRaw)
		newContent, err := json.Marshal(parts)
		if err != nil {
			return parseTrimMessage(raw), false
		}
		fields["content"] = newContent
		newRaw, err := json.Marshal(fields)
		if err != nil {
			return parseTrimMessage(raw), false
		}
		return parseTrimMessage(newRaw), true
	}
	// Неизвестный content: НЕ создаём второй system — это опаснее отсутствия
	// маркера. Сообщения всё равно будут сокращены.
	return parseTrimMessage(raw), false
}

func marshalChatBody(top map[string]json.RawMessage, msgs []trimMessage) ([]byte, error) {
	rows := make([]json.RawMessage, len(msgs))
	for i := range msgs {
		rows[i] = msgs[i].raw
	}
	msgRaw, err := json.Marshal(rows)
	if err != nil {
		return nil, err
	}
	out := make(map[string]json.RawMessage, len(top))
	for k, v := range top {
		out[k] = v
	}
	out["messages"] = msgRaw
	return json.Marshal(out)
}
