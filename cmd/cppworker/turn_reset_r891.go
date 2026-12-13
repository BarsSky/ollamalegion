// turn_reset_r891.go — R891 (2026-12-12): граница хода после зацикливания.
//
// R889 показал цепочку, R890 — научился её классифицировать в shadow. R891
// применяет решение:
//
//	clean reset  — собрать промпт из system + исходной задачи + последней
//	               реальной инструкции + одной последней пары вызова/результата;
//	continuation — на следующих запросах той же задачи отбросить старый
//	               префикс и оставить только новые сообщения после reset;
//	terminal     — если после reset повтор снова появился, НЕ звать модель и
//	               вернуть обычный текстовый done-кадр.
//
// Почему нужен baseline. Cline не меняет свою историю после нашего reset:
// следующий запрос снова содержит старые повторы. Поэтому запоминаем длину и
// отпечаток префикса на момент reset; если префикс совпал, берём только suffix
// после него (новые ходы), а не заново весь яд. Если Cline сжал/переставил
// историю — это фиксируется как prefix_mismatch и reset пересобирается заново.
//
// Флаг: CPPWORKER_TURN_RESET=off|on. По умолчанию off; включается только
// оператором. R890-классификатор работает и без него.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/logger"
)

const (
	turnResetOffR891 = "off"
	turnResetOnR891  = "on"

	resetActionNoneR891         = "none"
	resetActionResetR891        = "reset"
	resetActionRetryR891        = "reset_retry"
	resetActionContinuationR891 = "continuation"
	resetActionTerminalR891     = "terminal"
	resetActionRebaseR891       = "rebase_reset"

	resetMaxPerTaskR891 = 1
	resetStateMaxR891   = 128
)

// terminalMessageR891 — видимый ответ без вызова модели. Текст не содержит
// деталей клиента; его достаточно, чтобы человек понял, что произошло.
const terminalMessageR891 = "Задача остановлена мостом: после сброса контекста " +
	"модель снова повторила тот же вызов инструмента. Начните новую задачу " +
	"или измените команду/аргументы; повтор текущего хода заблокирован."

// turnResetModeR891 — операторский флаг применения reset/terminal.
func turnResetModeR891() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_TURN_RESET"))) {
	case "on", "1", "true", "yes", "enabled":
		return turnResetOnR891
	default:
		return turnResetOffR891
	}
}

// resetStateR891 — состояние задачи после первого reset.
type resetStateR891 struct {
	TaskKey    string
	Baseline   int
	PrefixHash string
	Count      int
	Terminal   bool
	CreatedAt  time.Time
}

var turnResetStoreR891 struct {
	mu sync.Mutex
	m  map[string]*resetStateR891
}

func resetStateGetR891(taskKey string) *resetStateR891 {
	turnResetStoreR891.mu.Lock()
	defer turnResetStoreR891.mu.Unlock()
	if turnResetStoreR891.m == nil {
		return nil
	}
	s := turnResetStoreR891.m[taskKey]
	if s == nil {
		return nil
	}
	cp := *s
	return &cp
}

func resetStatePutR891(s *resetStateR891) {
	if s == nil || s.TaskKey == "" {
		return
	}
	turnResetStoreR891.mu.Lock()
	defer turnResetStoreR891.mu.Unlock()
	if turnResetStoreR891.m == nil {
		turnResetStoreR891.m = make(map[string]*resetStateR891)
	}
	// Простое ограничение размера: не даём кольцу задач расти бесконечно.
	if len(turnResetStoreR891.m) >= resetStateMaxR891 {
		var oldestKey string
		var oldest time.Time
		for k, v := range turnResetStoreR891.m {
			if oldestKey == "" || v.CreatedAt.Before(oldest) {
				oldestKey, oldest = k, v.CreatedAt
			}
		}
		delete(turnResetStoreR891.m, oldestKey)
	}
	cp := *s
	turnResetStoreR891.m[s.TaskKey] = &cp
}

func resetStateClearForTestR891() {
	turnResetStoreR891.mu.Lock()
	turnResetStoreR891.m = nil
	turnResetStoreR891.mu.Unlock()
}

// prefixHashR891 — отпечаток ПРЕФИКСА истории без записи текста в лог.
// Хешируем роли, длины/хеши content, tool_call id/name/args; этого достаточно,
// чтобы отличить «Cline дописал новые ходы» от «Cline переписал историю».
func prefixHashR891(msgs []chatMessage) string {
	h := sha256.New()
	for _, m := range msgs {
		fmt.Fprintf(h, "%s\x00%d\x00%x\x00", strings.ToLower(strings.TrimSpace(m.Role)), len(m.Content), sha256.Sum256([]byte(m.Content)))
		fmt.Fprintf(h, "%s\x00%s\x00", m.ToolCallID, m.Name)
		for _, tc := range m.ToolCalls {
			// Аргументы хешируем КАНОНИЧЕСКИ: Cline/JSON-пересериализация может
			// поменять \u0026 на &, порядок ключей и т.п. Сырые байты здесь давали
			// ложный prefix_mismatch на том же самом ходе.
			fmt.Fprintf(h, "%s\x00%s\x00%x\x00", tc.ID, tc.Function.Name, canonicalArgsHashR891(tc.Function.Arguments))
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// canonicalArgsHashR891 — sha256 канонического JSON (или сырых байт, если это
// не JSON). Нужен для стабильного сравнения префикса истории.
func canonicalArgsHashR891(raw []byte) []byte {
	var v interface{}
	if len(raw) > 0 && json.Unmarshal(raw, &v) == nil {
		if b, err := json.Marshal(v); err == nil {
			raw = b
		}
	}
	sum := sha256.Sum256(raw)
	return sum[:]
}

func prefixMatchesR891(msgs []chatMessage, baseline int, hash string) bool {
	if baseline <= 0 || baseline > len(msgs) || hash == "" {
		return false
	}
	return prefixHashR891(msgs[:baseline]) == hash
}

// buildResetMessagesR891 — чистый старт: system + задача + последняя реальная
// инструкция + последняя пара вызова/результата + короткая пометка моста.
func buildResetMessagesR891(msgs []chatMessage) ([]chatMessage, int, int) {
	keepIdx, _, _, _, _, _, _ := resetPlanR890(msgs)
	if len(keepIdx) == 0 {
		return nil, 0, 0
	}
	out := make([]chatMessage, 0, len(keepIdx)+1)
	for _, idx := range keepIdx {
		out = append(out, msgs[idx])
	}
	out = append(out, chatMessage{Role: "user", Content: resetNoteR891})
	return out, len(keepIdx), len(msgs) - len(keepIdx)
}

// buildContinuationMessagesR891 — system + задача + только suffix после
// baseline (новые ходы, появившиеся после reset) + пометка.
func buildContinuationMessagesR891(msgs []chatMessage, baseline int) ([]chatMessage, int) {
	keepIdx, _, _, _, _, _, _ := resetPlanR890(msgs)
	// Для продолжения берём только system/задачу, не старую последнюю пару:
	// suffix уже содержит новые результаты.
	out := make([]chatMessage, 0, len(keepIdx)+len(msgs)-baseline+1)
	seen := make(map[int]bool)
	for _, idx := range keepIdx {
		// Оставляем только system и user; пару/старые tool не дублируем.
		role := strings.ToLower(strings.TrimSpace(msgs[idx].Role))
		if role != "system" && role != "user" {
			continue
		}
		out = append(out, msgs[idx])
		seen[idx] = true
	}
	suffixStart := baseline
	if suffixStart < 0 {
		suffixStart = 0
	}
	if suffixStart > len(msgs) {
		suffixStart = len(msgs)
	}
	for i := suffixStart; i < len(msgs); i++ {
		if seen[i] {
			continue
		}
		out = append(out, msgs[i])
	}
	out = append(out, chatMessage{Role: "user", Content: resetNoteR891})
	return out, len(out)
}

const resetNoteR891 = "[BRIDGE RESET R891] Предыдущие повторные попытки и их результаты " +
	"опущены. Продолжай задачу с этого состояния. Не повторяй уже выполненный " +
	"вызов; если результата достаточно — переходи к следующему шагу."

// turnResetOutcomeR891 — что сделали и что писать в трассу.
type turnResetOutcomeR891 struct {
	Action           string
	Reason           string
	Kept             int
	Dropped          int
	Messages         int
	SuffixMessages   int
	SuffixRepeated   int
	SuffixCallRepeat int
	SuffixProgress   bool
	Terminal         bool
	Baseline         int
	StateCount       int
	PrefixMatched    bool
	PrefixRebased    bool
}

// applyTurnResetR891 — применить политику к текущему запросу.
func applyTurnResetR891(msgs []chatMessage, decision turnPolicyDecisionR890) ([]chatMessage, turnResetOutcomeR891) {
	out := turnResetOutcomeR891{Action: resetActionNoneR891}
	if decision.Action != actionCleanResetR890 {
		return msgs, out
	}
	taskKey := taskKeyR889(msgs)
	if taskKey == "" {
		out.Action = resetActionNoneR891
		out.Reason = "no_task_key"
		return msgs, out
	}
	state := resetStateGetR891(taskKey)
	if state != nil && state.Terminal {
		out.Action = resetActionTerminalR891
		out.Reason = "previous_terminal"
		out.Terminal = true
		return msgs, out
	}
	if state == nil {
		resetMsgs, kept, dropped := buildResetMessagesR891(msgs)
		if len(resetMsgs) == 0 {
			out.Action = resetActionNoneR891
			out.Reason = "empty_reset_plan"
			return msgs, out
		}
		state = &resetStateR891{
			TaskKey: taskKey, Baseline: len(msgs), PrefixHash: prefixHashR891(msgs),
			Count: 1, CreatedAt: time.Now().UTC(),
		}
		resetStatePutR891(state)
		out.Action = resetActionResetR891
		out.Reason = "first_reset"
		out.Kept, out.Dropped = kept, dropped
		out.Messages = len(resetMsgs)
		out.Baseline = state.Baseline
		out.StateCount = state.Count
		return resetMsgs, out
	}
	// Задача уже сбрасывалась. Если Cline дописал новые ходы — отдаём только
	// suffix; если переписал префикс — пересобираем reset, но не плодим resetCount.
	matched := prefixMatchesR891(msgs, state.Baseline, state.PrefixHash)
	out.Baseline = state.Baseline
	out.StateCount = state.Count
	out.PrefixMatched = matched
	if !matched {
		// Cline compaction сам переписывает старую часть истории (Context
		// summary + удаление сообщений). Это НЕ «клиент сломал prefix»: хэш
		// baseline после такого сжатия законно не совпадает. Иначе каждый
		// compaction approximation увеличивал бы resetCount и приводил к
		// terminal (живой случай 2026-12-13: два compaction подряд →
		// prefix_mismatch_cap). Пересобираем baseline без штрафа.
		if decision.CompactionSummary {
			resetMsgs, kept, dropped := buildResetMessagesR891(msgs)
			if len(resetMsgs) == 0 {
				out.Action = resetActionNoneR891
				out.Reason = "empty_compaction_rebase_plan"
				return msgs, out
			}
			state.Baseline = len(msgs)
			state.PrefixHash = prefixHashR891(msgs)
			state.Terminal = false
			resetStatePutR891(state)
			out.Action = resetActionRebaseR891
			out.Reason = "client_compaction_rebase"
			out.Kept, out.Dropped = kept, dropped
			out.Messages = len(resetMsgs)
			out.PrefixRebased = true
			return resetMsgs, out
		}
		state.Count++
		if state.Count > resetMaxPerTaskR891 {
			state.Terminal = true
			resetStatePutR891(state)
			out.Action = resetActionTerminalR891
			out.Reason = "prefix_mismatch_cap"
			out.Terminal = true
			return msgs, out
		}
		resetMsgs, kept, dropped := buildResetMessagesR891(msgs)
		if len(resetMsgs) == 0 {
			out.Action = resetActionNoneR891
			out.Reason = "empty_rebase_plan"
			return msgs, out
		}
		state.Baseline = len(msgs)
		state.PrefixHash = prefixHashR891(msgs)
		resetStatePutR891(state)
		out.Action = resetActionRebaseR891
		out.Reason = "prefix_mismatch"
		out.Kept, out.Dropped = kept, dropped
		out.Messages = len(resetMsgs)
		out.PrefixRebased = true
		return resetMsgs, out
	}
	suffix := msgs[state.Baseline:]
	out.SuffixMessages = len(suffix)
	if len(suffix) > 0 {
		suffixStats := analyzeHistoryR889(suffix)
		// R891: terminal только при повторе ПАРЫ «вызов + тот же результат».
		// Одинаковый polling с меняющимся выводом — не loop (Cline/OpenHands
		// делают детектор output-aware именно по этой причине).
		out.SuffixRepeated = suffixStats.MaxObservedRepeat
		out.SuffixCallRepeat = suffixStats.MaxRepeat
		for _, m := range suffix {
			if strings.EqualFold(strings.TrimSpace(m.Role), "tool") ||
				(strings.EqualFold(strings.TrimSpace(m.Role), "assistant") && len(m.ToolCalls) > 0) {
				out.SuffixProgress = true
				break
			}
		}
		// Terminal только когда ПОВТОРЯЕТСЯ ИМЕННО ПОСЛЕДНЯЯ пара. Повтор
		// где-то в середине suffix, после которого модель уже прочитала файл и
		// успешно выполнила новую команду, — не повод блокировать задачу.
		if out.SuffixProgress && suffixStats.LastTwoObservedSame {
			state.Terminal = true
			resetStatePutR891(state)
			out.Action = resetActionTerminalR891
			out.Reason = "repeat_after_reset"
			out.Terminal = true
			return msgs, out
		}
		// Guard-текст в suffix — это ещё не новый повтор. Если после reset
		// нового tool-прогресса нет (пользователь просто сказал «продолжи»),
		// отдаём чистый reset, а не terminal. Иначе пользователь не может
		// продолжить задачу после показа предохранителя.
		if !out.SuffixProgress {
			resetMsgs, kept, dropped := buildResetMessagesR891(msgs)
			if len(resetMsgs) == 0 {
				out.Action = resetActionNoneR891
				out.Reason = "empty_post_guard_plan"
				return msgs, out
			}
			out.Action = resetActionRetryR891
			out.Reason = "no_tool_progress_after_reset"
			out.Kept, out.Dropped = kept, dropped
			out.Messages = len(resetMsgs)
			return resetMsgs, out
		}
		cont, n := buildContinuationMessagesR891(msgs, state.Baseline)
		if len(cont) == 0 {
			out.Action = resetActionNoneR891
			out.Reason = "empty_continuation"
			return msgs, out
		}
		out.Action = resetActionContinuationR891
		out.Reason = "suffix_after_reset"
		out.Messages = n
		return cont, out
	}
	// Суффикса нет: Cline повторяет тот же запрос. Снова отдаём чистый reset,
	// не увеличивая счётчик; terminal поставит только новый повтор в suffix.
	resetMsgs, kept, dropped := buildResetMessagesR891(msgs)
	if len(resetMsgs) == 0 {
		out.Action = resetActionNoneR891
		out.Reason = "empty_retry_plan"
		return msgs, out
	}
	out.Action = resetActionRetryR891
	out.Reason = "no_new_messages"
	out.Kept, out.Dropped = kept, dropped
	out.Messages = len(resetMsgs)
	return resetMsgs, out
}

// resetFieldsR891 — поля для трассы (без текста клиента).
func (o turnResetOutcomeR891) fields() []interface{} {
	return []interface{}{
		"action", o.Action,
		"reason", o.Reason,
		"kept", o.Kept,
		"dropped", o.Dropped,
		"messages", o.Messages,
		"suffix_messages", o.SuffixMessages,
		"suffix_repeated", o.SuffixRepeated,
		"suffix_call_repeat", o.SuffixCallRepeat,
		"suffix_progress", o.SuffixProgress,
		"terminal", o.Terminal,
		"baseline", o.Baseline,
		"state_count", o.StateCount,
		"prefix_matched", o.PrefixMatched,
		"prefix_rebased", o.PrefixRebased,
	}
}

// writeTerminalR891 — обычный текстовый done-кадр без вызова модели.
func writeTerminalR891(w http.ResponseWriter, r *http.Request, req chatRequest) {
	createdAt := time.Now().UTC().Format(time.RFC3339)
	chunk := map[string]interface{}{
		"model":      req.Model,
		"created_at": createdAt,
		"message": map[string]string{
			"role":    "assistant",
			"content": terminalMessageR891,
		},
		"done":        true,
		"done_reason": "stop",
	}
	data, _ := json.Marshal(chunk)
	if req.Stream {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(append(data, '\n'))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append(data, '\n'))
}

// logTurnResetR891 — одна строка без содержимого.
func logTurnResetR891(requestID string, o turnResetOutcomeR891) {
	if o.Action == resetActionNoneR891 {
		return
	}
	logger.Get().Warnw("R891: turn reset/terminal",
		"request_id", requestID, "action", o.Action, "reason", o.Reason,
		"kept", o.Kept, "dropped", o.Dropped, "messages", o.Messages,
		"suffix_messages", o.SuffixMessages, "suffix_repeated", o.SuffixRepeated,
		"terminal", o.Terminal, "baseline", o.Baseline,
		"state_count", o.StateCount)
}
