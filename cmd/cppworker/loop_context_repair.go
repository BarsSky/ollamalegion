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
//     стену одинаковых попыток;
//  3. добавляем короткую инструкцию В КОНЕЦ последнего user/tool-сообщения
//     (после истории): что именно сломалось в PowerShell и что нельзя
//     повторять тот же вызов. Это то место, до которого внимание модели
//     доходит в длинном контексте.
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

	// guidanceMarkerR887 — защита от повторной вставки одной и той же инструкции.
	guidanceMarkerR887 = "[BRIDGE GUIDANCE R887]"
)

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

// latestCommandFailureInfoR887 — последний командный результат и его вызов.
type latestCommandFailureInfoR887 struct {
	found      bool
	failed     bool
	args       string
	repeat     int // сколько раз та же подпись встретилась в истории
	resultText string
}

func latestCommandFailureR887(msgs []chatMessage) latestCommandFailureInfoR887 {
	var out latestCommandFailureInfoR887
	idx, toolName := latestToolResultR859(msgs)
	if idx < 0 || !isCommandToolNameR859(toolName) {
		return out
	}
	out.found = true
	out.resultText = msgs[idx].Content
	out.failed = commandFailedR455(out.resultText)
	// Вызов — ближайший assistant перед результатом.
	for j := idx - 1; j >= 0; j-- {
		if strings.EqualFold(strings.TrimSpace(msgs[j].Role), "assistant") {
			if len(msgs[j].ToolCalls) > 0 {
				last := msgs[j].ToolCalls[len(msgs[j].ToolCalls)-1]
				out.args = string(last.Function.Arguments)
				sig := commandSignatureR887(last)
				for _, p := range commandPairsR887(msgs) {
					if p.signature == sig {
						out.repeat++
					}
				}
			}
			break
		}
	}
	return out
}

// powershellAndOperatorR887 — PowerShell 5.1 упал на bash-операторе && / ||.
// Это ParseException, а не ошибка пути: без отдельной подсказки модель
// повторяла `cd ... && dir` три раза подряд.
func powershellAndOperatorR887(args, result string) bool {
	lowArgs := strings.ToLower(args)
	lowRes := strings.ToLower(result)
	if !strings.Contains(lowArgs, "&&") && !strings.Contains(lowArgs, "||") {
		return false
	}
	for _, marker := range []string{
		"parseexception", "parentcontainserrorrecordexception", "parsererror",
		"is not a valid statement separator", "token '&&'", "token '||'",
	} {
		if strings.Contains(lowRes, marker) {
			return true
		}
	}
	return false
}

// powershellParseErrorR887 — любой ParseException/ParserError PowerShell.
func powershellParseErrorR887(result string) bool {
	low := strings.ToLower(result)
	for _, marker := range []string{
		"parseexception", "parentcontainserrorrecordexception", "parsererror",
		"is not a valid statement separator", "the string is missing the terminator",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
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

// powershellEchoNoArgR887 — та самая ошибка Cline: `echo;` в PowerShell — это
// Write-Output без InputObject. Возвращает true и текст-пояснение для модели.
func powershellEchoNoArgR887(args, result string) bool {
	lowArgs := strings.ToLower(args)
	lowRes := strings.ToLower(result)
	if !strings.Contains(lowRes, "writeoutput") &&
		!strings.Contains(lowRes, "write-output") {
		return false
	}
	if !strings.Contains(lowRes, "missingmandatoryparameter") &&
		!strings.Contains(lowRes, "missing mandatory parameters") &&
		!strings.Contains(lowRes, "inputobject") {
		return false
	}
	return strings.Contains(lowArgs, "echo") || strings.Contains(lowArgs, "write-output")
}

// loopGuidanceR887 — короткая инструкция, которая ставится В КОНЕЦ промпта.
//
// Не содержит текста клиента: только факт ошибки, тип синтаксиса и запрет
// повторять. Логи — без аргументов команды.
func loopGuidanceR887(msgs []chatMessage, hadTrip bool) string {
	return loopGuidanceWithRepeatR887(msgs, hadTrip, 0)
}

// loopGuidanceWithRepeatR887 — то же, но с числом повторов ДО R887-схлопывания:
// repairLoopHistoryR887 оставляет только последнюю неудачную пару, и без этого
// параметра модель не видела, что тот же вызов уже был 2 раза.
func loopGuidanceWithRepeatR887(msgs []chatMessage, hadTrip bool, repeatBefore int) string {
	if len(msgs) == 0 {
		return ""
	}
	last := msgs[len(msgs)-1]
	resumption := isTaskResumptionR887(last.Content)
	// Если последний ход — обычный текст пользователя (не продолжение после
	// остановки), не вмешиваемся. Инструкция нужна только на границе
	// «tool result» или «продолжи после остановки».
	if !resumption && !strings.EqualFold(strings.TrimSpace(last.Role), "tool") {
		return ""
	}
	cf := latestCommandFailureR887(msgs)
	if cf.found && repeatBefore > cf.repeat {
		cf.repeat = repeatBefore
	}
	if !cf.failed && !resumption && !hadTrip {
		return ""
	}

	var b strings.Builder
	b.WriteString(guidanceMarkerR887)
	b.WriteString(" Служебная инструкция моста; это не сообщение пользователя.\n")
	if resumption && (hadTrip || cf.repeat >= 2) {
		b.WriteString("Предыдущий ход был остановлен из-за повторяющегося вызова инструмента. ")
		b.WriteString("Не повторяй остановленный вызов и не копируй текст остановки в ответ.\n")
	}
	if cf.found && cf.failed {
		b.WriteString("Последний командный вызов завершился ОШИБКОЙ. ")
		if commandArgsNestedJSONR887(cf.args) {
			b.WriteString("Аргументы вызова были переданы строкой с вложенным JSON — так нельзя. ")
			b.WriteString("Передавай `commands` обычным JSON-массивом строк, `path`/`new_text` — полями объекта; ")
			b.WriteString("не оборачивай весь объект аргументов в строку. НЕ повторяй тот же вызов.\n")
		} else if powershellAndOperatorR887(cf.args, cf.resultText) {
			b.WriteString("Среда — Windows PowerShell 5.1: операторы `&&` и `||` не поддерживаются, ")
			b.WriteString("это ParseException. НЕ повторяй команду дословно. Замени `&&` на `;`, ")
			b.WriteString("выполни шаги отдельными командами или через `if ($LASTEXITCODE -eq 0) { ... }`.\n")
		} else if powershellParseErrorR887(cf.resultText) {
			b.WriteString("PowerShell не разобрал синтаксис (ParseException/ParserError). ")
			b.WriteString("НЕ повторяй ту же команду: проверь кавычки, скобки, `&&`/`||`, here-string и путь; ")
			b.WriteString("исправь синтаксис и вызови изменённую команду.\n")
		} else if powershellEchoNoArgR887(cf.args, cf.resultText) {
			b.WriteString("Среда — Windows PowerShell: `echo` без аргумента — это Write-Output без InputObject, ")
			b.WriteString("поэтому строка падает. НЕ повторяй её дословно. Замени `echo;` на `Write-Output '';` ")
			b.WriteString("либо оберни всю cmd-строку в `cmd /c \"...\"` (для `&`, `%VAR%`, `-o NUL`), ")
			b.WriteString("исправь синтаксис и вызови инструмент снова.\n")
		} else {
			b.WriteString("Не повторяй ту же команду дословно: сначала исправь причину из stderr ")
			b.WriteString("(путь, shell, права) и вызови изменённую команду.\n")
		}
	}
	if cf.repeat >= 2 {
		b.WriteString("Этот же вызов с теми же аргументами уже встречался ")
		b.WriteString(strconvItoaR887(cf.repeat))
		b.WriteString(" раз; результат не менялся. Не повторяй его.\n")
	}
	if hadTrip {
		b.WriteString("Текст предохранителя цикла не является ответом модели: не копируй его. ")
		b.WriteString("Либо исправь команду, либо дай финальный ответ с причиной.\n")
	}
	return strings.TrimSpace(b.String())
}

// strconvItoaR887 — маленький локальный int→string без лишнего импорта в
// горячем файле (там уже есть encoding/json и strings).
func strconvItoaR887(n int) string {
	if n == 0 {
		return "0"
	}
	var digits [20]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	return string(digits[i:])
}

// applyLoopGuidanceR887 — положить инструкцию В КОНЕЦ промпта.
//
// Если последнее сообщение — user, дописываем в него; если tool/assistant —
// добавляем отдельное user-сообщение. Так шаблон чата видит инструкцию
// последней, а не в system за 60 КБ истории.
func applyLoopGuidanceR887(msgs []chatMessage, guidance string) []chatMessage {
	guidance = strings.TrimSpace(guidance)
	if guidance == "" || len(msgs) == 0 {
		return msgs
	}
	out := append([]chatMessage(nil), msgs...)
	last := len(out) - 1
	if strings.EqualFold(strings.TrimSpace(out[last].Role), "user") {
		if strings.Contains(out[last].Content, guidanceMarkerR887) {
			return out
		}
		out[last].Content = strings.TrimSpace(out[last].Content) + "\n\n" + guidance
		return out
	}
	out = append(out, chatMessage{Role: "user", Content: guidance})
	return out
}
