// turn_policy_r890.go — R890 (2026-12-12): классификатор хода БЕЗ изменения
// поведения (shadow).
//
// ЗАЧЕМ. R889 показал, что повтор бывает не только по ошибке команды:
// `last_call_failed=false`, а в истории после R887 остаются два одинаковых
// успешных вызова. Прежде чем включать clean reset, нужно детерминированно
// классифицировать ходы и видеть, СКОЛЬКО раз сработал бы каждый вариант.
//
// R890 НИЧЕГО НЕ МЕНЯЕТ: он строит решение (normal / clean_reset / hold) и
// пишет его в трассу R889. Включение действия — отдельный R891 за флагом.
//
// ПОЧЕМУ НЕЛЬЗЯ РЕШАТЬ ПО ТЕКСТУ. Классификатор смотрит только на структуру:
// роли, подписи вызовов, guard-тексты и наличие реальной задачи. Текст клиента
// в решение и лог не попадает.
package main

import (
	"os"
	"strings"

	"ollama-loadbalancer/pkg/logger"
)

const (
	turnPolicyOffR890    = "off"
	turnPolicyShadowR890 = "shadow"

	actionNormalR890       = "normal"
	actionCleanResetR890   = "clean_reset"
	actionHoldR890         = "hold"
	actionTerminalR890     = "terminal" // зарезервировано для R892; в R890 не принимается
	turnPolicyMaxResetR890 = 1
)

// turnPolicyModeR890 — операторский выключатель.
//
// DEFAULT — shadow: классификация и запись в трассу, без изменения промпта.
// Это намеренно: R890 нужен, чтобы собирать данные на живом Cline. Значение
// "on" в R890 тоже трактуется как shadow — принудительное действие появится
// только в R891 вместе с reset-планом и счётчиком.
func turnPolicyModeR890() string {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_TURN_POLICY")))
	switch raw {
	case turnPolicyOffR890:
		return turnPolicyOffR890
	case turnPolicyShadowR890, "on", "1", "true":
		return turnPolicyShadowR890
	default:
		return turnPolicyShadowR890
	}
}

// turnPolicyDecisionR890 — детерминированное решение по одному ходу.
type turnPolicyDecisionR890 struct {
	Mode               string
	Action             string
	Reasons            []string
	Stats              historyStatsR889
	LastRole           string
	LastUserIsResume   bool
	LastUserIsToolHook bool
	CompactionSummary  bool
	PostTripResumption bool
	RealUserMessages   int
	HasTask            bool
	// План clean reset: сколько сообщений осталось бы и что именно сохраняем.
	KeepMessages     int
	DropMessages     int
	KeepSystem       int
	KeepFirstTask    int
	KeepLastRealUser int
	KeepLastToolPair int
	PlanNoteAdded    bool
}

func (d turnPolicyDecisionR890) fields() []interface{} {
	return []interface{}{
		"mode", d.Mode,
		"action", d.Action,
		"reasons", strings.Join(d.Reasons, ","),
		"last_role", d.LastRole,
		"last_user_is_resume", d.LastUserIsResume,
		"last_user_is_tool_hook", d.LastUserIsToolHook,
		"compaction_summary", d.CompactionSummary,
		"post_trip_resumption", d.PostTripResumption,
		"real_user_messages", d.RealUserMessages,
		"has_task", d.HasTask,
		"repeated_sigs", d.Stats.RepeatedSigs,
		"max_repeat", d.Stats.MaxRepeat,
		"top_repeat_sig", d.Stats.TopRepeatSig,
		"observed_pairs", d.Stats.ObservedPairs,
		"repeated_observed", d.Stats.RepeatedObserved,
		"max_observed_repeat", d.Stats.MaxObservedRepeat,
		"top_observed_sig", d.Stats.TopObservedSig,
		"guard_texts", d.Stats.GuardTexts,
		"resumptions", d.Stats.Resumptions,
		"last_call_failed", d.Stats.LastCallFailed,
		"keep_messages", d.KeepMessages,
		"drop_messages", d.DropMessages,
		"keep_system", d.KeepSystem,
		"keep_first_task", d.KeepFirstTask,
		"keep_last_real_user", d.KeepLastRealUser,
		"keep_last_tool_pair", d.KeepLastToolPair,
		"plan_note_added", d.PlanNoteAdded,
		"max_resets", turnPolicyMaxResetR890,
	}
}

// isContinuationR890 — служебное/короткое «продолжай», которое не является
// новой постановкой задачи. Именно этот текст пользователь отправлял в Cline
// после остановки; R887 ловил только [TASK RESUMPTION] и пропускал «продолжи».
func isContinuationR890(content string) bool {
	s := strings.ToLower(strings.TrimSpace(content))
	if s == "" {
		return false
	}
	if isTaskResumptionR887(content) || strings.Contains(s, "continue where you left off") {
		return true
	}
	switch s {
	case "продолжи", "продолжай", "продолжить", "продолжаем", "дальше",
		"continue", "go on", "resume":
		return true
	}
	return false
}

// isToolHookContextR890 — Cline после ask_question кладёт в историю не только
// role=tool с ответом, но и role=user с <hook_context source="ToolSuccess">.
// Это НЕ новое указание пользователя: иначе классификатор считает повтор
// ask_question «новой инструкцией» и не сбрасывает зацикленный ход.
func isToolHookContextR890(content string) bool {
	s := strings.TrimSpace(content)
	return strings.HasPrefix(s, "<hook_context") ||
		strings.Contains(s, `source="ToolSuccess"`) ||
		strings.Contains(s, "<hook_context")
}

// stripToolHookContextsR891 — убрать из ПРОМПТА (не из клиентской истории)
// role=user <hook_context source="ToolSuccess">, которые Cline вставляет после
// ask_question. Модель уже видит ответ в role=tool; пустой hook следом даёт
// два подряд user-сообщения и провоцирует повторный вопрос. Это исправление
// представления истории, а не клиентских данных.
func stripToolHookContextsR891(msgs []chatMessage) ([]chatMessage, int) {
	if len(msgs) == 0 {
		return msgs, 0
	}
	out := make([]chatMessage, 0, len(msgs))
	removed := 0
	for _, m := range msgs {
		if strings.EqualFold(strings.TrimSpace(m.Role), "user") && isToolHookContextR890(m.Content) {
			removed++
			continue
		}
		out = append(out, m)
	}
	if removed == 0 {
		return msgs, 0
	}
	return out, removed
}

// isCompactionSummaryR890 — Cline compaction пишет role=user «Context summary:».
// Это замена исходной задачи, её нужно сохранить в reset-плане как задачу.
func isCompactionSummaryR890(content string) bool {
	s := strings.TrimSpace(content)
	return strings.HasPrefix(s, "Context summary:") ||
		strings.Contains(strings.ToLower(s), "context summary:")
}

// isRealUserMessageR890 — сообщение пользователя, задающее/меняющее задачу.
func isRealUserMessageR890(content string) bool {
	if strings.TrimSpace(content) == "" {
		return false
	}
	if isContinuationR890(content) || isToolHookContextR890(content) {
		return false
	}
	return true
}

// resetPlanR890 — какие сообщения остались бы после clean reset.
//
// Сохраняем:
//   - все system-сообщения (без них Cline-инструкции теряются);
//   - первое реальное user-сообщение (исходная задача);
//   - последнее реальное user-сообщение, если оно другое (уточнение задачи);
//   - последнюю пару assistant tool_call + tool result (последний факт, на
//     котором можно продолжить), только если она есть и валидна.
//
// Не сохраняем: synthetic-ответы R776, [TASK RESUMPTION]/«продолжи»,
// повторные вызовы и результаты.
func resetPlanR890(msgs []chatMessage) (keepIdx []int, keepSystem, keepFirstTask, keepLastUser, keepLastPair int, keep, drop int) {
	keepSet := make(map[int]bool)
	for i := range msgs {
		if strings.EqualFold(strings.TrimSpace(msgs[i].Role), "system") {
			keepSet[i] = true
			keepSystem++
		}
	}
	firstTask, lastRealUser := -1, -1
	for i := range msgs {
		if !strings.EqualFold(strings.TrimSpace(msgs[i].Role), "user") {
			continue
		}
		if !isRealUserMessageR890(msgs[i].Content) {
			continue
		}
		if firstTask < 0 {
			firstTask = i
		}
		lastRealUser = i
	}
	if firstTask >= 0 {
		keepSet[firstTask] = true
		keepFirstTask = 1
	}
	if lastRealUser >= 0 && lastRealUser != firstTask {
		keepSet[lastRealUser] = true
		keepLastUser = 1
	}
	// Последняя валидная пара assistant(tool_calls) → tool.
	lastTool := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if strings.EqualFold(strings.TrimSpace(msgs[i].Role), "tool") {
			lastTool = i
			break
		}
	}
	if lastTool >= 0 {
		for j := lastTool - 1; j >= 0; j-- {
			if strings.EqualFold(strings.TrimSpace(msgs[j].Role), "assistant") {
				if len(msgs[j].ToolCalls) > 0 {
					keepSet[j] = true
					keepSet[lastTool] = true
					keepLastPair = 2
				}
				break
			}
		}
	}
	for i := range msgs {
		if keepSet[i] {
			keepIdx = append(keepIdx, i)
		}
	}
	keep = len(keepIdx)
	drop = len(msgs) - keep
	return keepIdx, keepSystem, keepFirstTask, keepLastUser, keepLastPair, keep, drop
}

// classifyTurnPolicyR890 — структурная классификация без чтения текста.
func classifyTurnPolicyR890(msgs []chatMessage) turnPolicyDecisionR890 {
	d := turnPolicyDecisionR890{Mode: turnPolicyShadowR890}
	d.Stats = analyzeHistoryR889(msgs)
	if len(msgs) == 0 {
		d.Action = actionHoldR890
		d.Reasons = []string{"empty_history"}
		return d
	}
	d.LastRole = strings.ToLower(strings.TrimSpace(msgs[len(msgs)-1].Role))
	// Реальные user-сообщения и последнее служебное «продолжай».
	lastUserContent := ""
	for i := range msgs {
		if !strings.EqualFold(strings.TrimSpace(msgs[i].Role), "user") {
			continue
		}
		lastUserContent = msgs[i].Content
		if isCompactionSummaryR890(msgs[i].Content) {
			d.CompactionSummary = true
		}
		if isRealUserMessageR890(msgs[i].Content) {
			d.RealUserMessages++
		}
	}
	d.LastUserIsToolHook = d.LastRole == "user" && isToolHookContextR890(lastUserContent)
	d.LastUserIsResume = d.LastRole == "user" &&
		(isContinuationR890(lastUserContent) || d.LastUserIsToolHook)
	d.HasTask = d.RealUserMessages > 0
	d.PostTripResumption = d.Stats.GuardTexts > 0 && (d.LastUserIsResume || d.Stats.MaxObservedRepeat >= 2)

	// План reset считаем всегда: он нужен и для clean_reset, и для анализа
	// ложных срабатываний (видно, что именно было бы выброшено).
	_, d.KeepSystem, d.KeepFirstTask, d.KeepLastRealUser, d.KeepLastToolPair, d.KeepMessages, d.DropMessages =
		resetPlanR890(msgs)
	d.PlanNoteAdded = d.KeepMessages > 0

	reasons := make([]string, 0, 6)
	switch {
	case !d.HasTask:
		d.Action = actionHoldR890
		reasons = append(reasons, "no_real_user_task")
	case d.LastUserIsResume:
		// Продолжение после остановки — самый сильный кандидат на сброс.
		if d.Stats.MaxObservedRepeat >= 2 || d.Stats.GuardTexts > 0 {
			d.Action = actionCleanResetR890
			if d.LastUserIsToolHook {
				reasons = append(reasons, "tool_hook_after_loop")
			} else {
				reasons = append(reasons, "continuation_after_loop")
			}
		} else {
			d.Action = actionNormalR890
			if d.Stats.MaxRepeat >= 2 {
				reasons = append(reasons, "repeat_args_output_changed")
			} else if d.LastUserIsToolHook {
				reasons = append(reasons, "tool_hook_without_loop")
			} else {
				reasons = append(reasons, "continuation_without_loop")
			}
		}
	case d.LastRole == "user":
		// Новое реальное указание пользователя: не сбрасываем историю за спиной.
		// Если в истории был цикл, это увидит следующий ход по tool-результатам.
		d.Action = actionNormalR890
		reasons = append(reasons, "new_user_instruction")
	case d.LastRole != "tool":
		d.Action = actionHoldR890
		reasons = append(reasons, "unexpected_last_role")
	case d.Stats.MaxObservedRepeat >= 2:
		// R891: сброс только если повторяется ПАРА «вызов + тот же результат».
		// Одинаковые аргументы с меняющимся выводом — это polling, не loop.
		d.Action = actionCleanResetR890
		reasons = append(reasons, "repeat_observation_ge2", "repeat_ge2")
	case d.Stats.MaxRepeat >= 2:
		// Аргументы повторяются, но наблюдение меняется: не сбрасываем.
		d.Action = actionNormalR890
		reasons = append(reasons, "repeat_args_output_changed")
	case d.Stats.GuardTexts > 0:
		d.Action = actionCleanResetR890
		reasons = append(reasons, "guard_text_in_history")
	default:
		d.Action = actionNormalR890
		reasons = append(reasons, "no_loop_markers")
	}
	if d.Action == actionCleanResetR890 {
		if d.Stats.MaxRepeat >= 2 {
			reasons = append(reasons, "repeated_sig_ge2")
		}
		if d.Stats.MaxObservedRepeat >= 2 {
			reasons = append(reasons, "observed_sig_ge2")
		}
		if d.Stats.LastCallFailed {
			reasons = append(reasons, "last_call_failed")
		} else {
			reasons = append(reasons, "last_call_success")
		}
		if d.Stats.GuardTexts > 0 {
			reasons = append(reasons, "guard_text_seen")
		}
		if d.PostTripResumption {
			reasons = append(reasons, "post_trip_resumption")
		}
		if d.KeepMessages == 0 {
			d.Action = actionHoldR890
			reasons = append(reasons, "empty_reset_plan")
		}
	}
	d.Reasons = reasons
	return d
}

// outputAwarePollingR891 — повторяются аргументы, но наблюдения разные.
// Такой ход нельзя останавливать как цикл: это polling/ожидание изменения
// состояния. Cline и OpenHands делают loop detection output-aware именно по
// этой причине.
func outputAwarePollingR891(s historyStatsR889, limit int) bool {
	if limit <= 0 || s.MaxRepeat < 2 {
		return false
	}
	return s.MaxObservedRepeat < s.MaxRepeat && s.MaxRepeat+1 >= limit
}

// recordTurnPolicyR890 — записать решение в трассу и лог. Ничего не меняет.
func recordTurnPolicyR890(trace *TurnTraceR889, d turnPolicyDecisionR890, requestID string) {
	if trace != nil {
		trace.Stage("turn_policy", "classified", d.Action, d.fields()...)
	}
	if d.Action == actionNormalR890 {
		logger.Get().Debugw("R890: turn policy shadow",
			"request_id", requestID, "action", d.Action,
			"reasons", strings.Join(d.Reasons, ","),
			"repeated_sigs", d.Stats.RepeatedSigs, "max_repeat", d.Stats.MaxRepeat)
		return
	}
	// Кандидат на reset/hold — Warn: это ровно те ходы, которые надо разобрать.
	logger.Get().Warnw("R890: turn policy candidate (shadow, поведение не меняется)",
		"request_id", requestID,
		"action", d.Action,
		"reasons", strings.Join(d.Reasons, ","),
		"repeated_sigs", d.Stats.RepeatedSigs,
		"max_repeat", d.Stats.MaxRepeat,
		"top_repeat_sig", d.Stats.TopRepeatSig,
		"guard_texts", d.Stats.GuardTexts,
		"resumptions", d.Stats.Resumptions,
		"last_call_failed", d.Stats.LastCallFailed,
		"last_user_is_resume", d.LastUserIsResume,
		"post_trip_resumption", d.PostTripResumption,
		"real_user_messages", d.RealUserMessages,
		"keep_messages", d.KeepMessages,
		"drop_messages", d.DropMessages,
	)
}
