// loop_context_repair.go — R887 (2026-12-12): чинить контекст ПОСЛЕ
// предохранителя цикла, а не только ответ.
//
// ЖИВОЙ РАЗБОР (Cline, стенд, 2026-12-12 09:56, prompt 73 654 симв. / 23 815
// токенов). В истории запроса:
//
//   - шесть одинаковых run_commands с bash-синтаксисом `echo;` в Windows
//     PowerShell (`echo` = Write-Output без InputObject → MissingMandatoryParameter);
//   - два assistant-сообщения, целиком равные тексту предохранителя R776
//     («Инструмент «run_commands» вызван с теми же аргументами 3 раза подряд…»);
//   - семь user-сообщений `[TASK RESUMPTION] Please continue where you left off.`
//
// Модель уже получала результат ошибки и system-подсказку R455 «ОСТАНОВИСЬ»,
// но подсказка лежала в НАЧАЛЕ system (перед 73 КБ истории), а последним перед
// генерацией был тот же неудачный вызов/результат. На следующем ходе модель
// дословно скопировала текст предохранителя как свой ответ, а после Retry
// Cline снова попросил «продолжить» — и цикл замкнулся: объяснение
// предохранителя стало частью истории и подсказкой «так надо отвечать».
//
// ЧТО ДЕЛАЕМ (только для промпта, историю клиента не переписываем):
//  1. выбрасываем assistant-сообщения с текстом предохранителя R776 — модель
//     не должна учиться его повторять;
//  2. схлопываем ПОВТОРНЫЕ ПАРЫ одинаковый run_commands + неуспешный
//     результат, оставляя последнюю пару: модель видит один свежий провал, а не
//     стену одинаковых попыток.
//
// R1063: guidance-инъекция в user/tool-сообщение удалена. Qwen4 распознаёт
// [BRIDGE GUIDANCE R887] как служебную инъекцию и отказывается её выполнять;
// подсказки такого рода должны быть явной system-политикой после проверки, а
// не подделкой сообщения пользователя/инструмента.
package main

import (
	"strings"

	"ollama-loadbalancer/pkg/logger"
)

const (
	// loopTripPrefixR887 — начало синтетического текста R776. Точный текст
	// зависит от имени инструмента и repeat_count; общий признак — эта фраза.
	loopTripPrefixR887 = "Инструмент «"
	loopTripMarkerR887 = "вызван с теми же аргументами"

	// taskResumptionR887 — служебный промпт Cline «продолжить с места остановки».
	// Именно после него модель повторяла уже остановленный вызов.
	taskResumptionR887 = "[TASK RESUMPTION]"

	// R1098: legacy service markers from worker builds before R1063/R1064.
	// Current code does not emit them, but old Cline histories still contain
	// them in user/tool messages. Qwen4-like models treat them as an injection
	// and refuse the turn, so they must not reach the prompt.
	legacyBridgeGuidanceMarkerR1098 = "[BRIDGE GUIDANCE"
	legacyBridgeResetMarkerR1098    = "[BRIDGE RESET"
)

// stripLegacyBridgeBlocksR1098 removes old service-text tails from user/tool
// messages. Old builds appended the block to the last user message or added a
// standalone user message; either form is cleaned here (prompt-only, the
// client's history is not modified). Assistant/system messages are left alone:
// the assistant refusal visible in a user report is model output, not a
// worker-injected service block.
func stripLegacyBridgeBlocksR1098(msgs []chatMessage) ([]chatMessage, int) {
	if len(msgs) == 0 {
		return msgs, 0
	}
	removed := 0
	out := make([]chatMessage, 0, len(msgs))
	for _, msg := range msgs {
		role := strings.ToLower(strings.TrimSpace(msg.Role))
		if role != "user" && role != "tool" {
			out = append(out, msg)
			continue
		}
		idx := earliestLegacyBridgeMarkerR1098(msg.Content)
		if idx < 0 {
			out = append(out, msg)
			continue
		}
		removed++
		msg.Content = strings.TrimSpace(msg.Content[:idx])
		if msg.Content == "" {
			continue
		}
		out = append(out, msg)
	}
	if removed == 0 {
		return msgs, 0
	}
	return out, removed
}

func earliestLegacyBridgeMarkerR1098(content string) int {
	idx := -1
	for _, marker := range []string{legacyBridgeGuidanceMarkerR1098, legacyBridgeResetMarkerR1098} {
		if at := strings.Index(content, marker); at >= 0 && (idx < 0 || at < idx) {
			idx = at
		}
	}
	return idx
}

// isLoopTripTextR887 — это синтетическое объяснение R776, а не ответ модели.
func isLoopTripTextR887(content string) bool {
	s := strings.TrimSpace(content)
	return strings.HasPrefix(s, loopTripPrefixR887) && strings.Contains(s, loopTripMarkerR887)
}

// isTaskResumptionR887 — Cline прислал служебный «продолжи» после остановки.
func isTaskResumptionR887(content string) bool {
	s := strings.TrimSpace(content)
	return strings.HasPrefix(s, taskResumptionR887) ||
		strings.Contains(strings.ToLower(s), "continue where you left off")
}

// commandSignatureR887 — подпись командного вызова (имя + канонизированные
// аргументы). Та же функция, что у R776: один и тот же вызов не должен
// распознаваться по-разному в разных местах.
func commandSignatureR887(call ollamaToolCall) string {
	return toolCallSignatureR776(call.Function.Name, call.Function.Arguments)
}

// loopCallPairR887 — assistant-вызов и следующий за ним tool-результат.
type loopCallPairR887 struct {
	assistant int
	tool      int
	signature string
	failed    bool
}

// commandPairsR887 — пары «assistant tool_call → tool result» подряд идущих
// сообщений. Только командные инструменты: read_files к циклу команд отношения
// не имеет и схлопываться не должен.
func commandPairsR887(msgs []chatMessage) []loopCallPairR887 {
	var out []loopCallPairR887
	for i := 0; i < len(msgs)-1; i++ {
		if !strings.EqualFold(strings.TrimSpace(msgs[i].Role), "assistant") ||
			len(msgs[i].ToolCalls) != 1 ||
			!strings.EqualFold(strings.TrimSpace(msgs[i+1].Role), "tool") ||
			!isCommandToolNameR859(msgs[i].ToolCalls[0].Function.Name) {
			continue
		}
		out = append(out, loopCallPairR887{
			assistant: i,
			tool:      i + 1,
			signature: commandSignatureR887(msgs[i].ToolCalls[0]),
			failed:    commandFailedR455(msgs[i+1].Content),
		})
	}
	return out
}

// repairLoopHistoryR887 — выбросить синтетические ответы R776 и схлопнуть
// повторные неуспешные командные пары, оставив последнюю.
//
// Возвращает новый срез (исходный не меняется) и признак «в истории был
// остановленный предохранителем ход» — он нужен для инструкции после Retry.
func repairLoopHistoryR887(msgs []chatMessage, modelName string) ([]chatMessage, bool) {
	if len(msgs) == 0 {
		return msgs, false
	}
	drop := make(map[int]bool)
	hadTrip := false
	tripCount := 0
	for i := range msgs {
		if strings.EqualFold(strings.TrimSpace(msgs[i].Role), "assistant") &&
			isLoopTripTextR887(msgs[i].Content) {
			drop[i] = true
			hadTrip = true
			tripCount++
		}
	}

	// Схлопывание пар: для одной подписи оставляем только ПОСЛЕДНЮЮ неуспешную
	// пару. Если последняя пара успешна — старые неуспешные всё равно шумят, но
	// их не трогаем: успех уже показывает модели другой исход.
	pairs := commandPairsR887(msgs)
	lastFailed := map[string]int{}
	for idx, p := range pairs {
		if p.failed {
			lastFailed[p.signature] = idx
		}
	}
	collapsed := 0
	for idx, p := range pairs {
		if !p.failed || lastFailed[p.signature] == idx {
			continue
		}
		// Не трогаем пару, которая уже удалена из-за R776 (на всякий случай).
		if !drop[p.assistant] && !drop[p.tool] {
			drop[p.assistant] = true
			drop[p.tool] = true
			collapsed++
		}
	}
	if !hadTrip && collapsed == 0 {
		return msgs, false
	}
	out := make([]chatMessage, 0, len(msgs)-len(drop))
	for i := range msgs {
		if !drop[i] {
			out = append(out, msgs[i])
		}
	}
	if logger.Get() != nil {
		logger.Get().Infow("R887: контекст цикла почищен для промпта",
			"model", modelName,
			"removed_loop_trip", tripCount,
			"collapsed_failed_pairs", collapsed,
			"messages_before", len(msgs), "messages_after", len(out))
	}
	return out, hadTrip
}

// commandArgsNestedJSONR887 — модель положила объект аргументов строкой во
// внутрь поля (`{"commands":"{...}"}` / `{"path":"{...}"}`). Такой вызов
// Cline выполняет как JSON-текст; сначала надо передать нормальную форму.
func commandArgsNestedJSONR887(args string) bool {
	low := strings.ToLower(args)
	for _, marker := range []string{
		`"commands":"{`, `"commands": "{`,
		`"path":"{`, `"path": "{`,
		`"files":"{`, `"files": "{`,
		`"commands":"[`, `"commands": "[`,
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return strings.HasPrefix(strings.TrimSpace(args), `"`) &&
		strings.Contains(low, `commands`)
}
