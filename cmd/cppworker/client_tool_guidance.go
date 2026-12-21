// client_tool_guidance.go — R455/R456/R457 (2026-11-06): подсказки для
// трёх живых классов «инструменты перестали работать».
//
// ЖИВОЙ ПРОГОН (Cline + Qwen3.8-9B, стенд, 2026-11-06). Модель:
//  1. запустила команду `Get-ChildItem ... && Get-Content .gitignore` → exit 1
//     («Cannot find path»), и ПОВТОРИЛА её ещё раз;
//  2. после этого перестала пользоваться инструментами и выдала целую
//     HTML-страницу ТЕКСТОМ в чат (`tool_calls=0`, 8587 символов, stop).
//
// Почему существующая подсказка R445 не помогла: она ищет только ОТКАЗЫ клиента
// (`old_text was omitted`, `already exists`, `editor input too large`). Ошибки
// команд, повтор одинакового вызова и «файл текстом вместо вызова» в неё не
// входят — модель не получила ни одной инструкции и зациклилась.
//
// Правило, которому подчинены все три детектора: НЕ ВЫДУМЫВАТЬ действий за
// модель. Мы ничего не переписываем в её ответе и не подменяем результаты
// инструментов — только добавляем одну короткую инструкцию в system, привязанную
// к факту из истории. Данные клиента модель по-прежнему видит как есть.
package main

import (
	"fmt"
	"os"
	"strings"

	"ollama-loadbalancer/pkg/types"
)

const (
	// guidanceTailMessages — сколько последних результатов инструментов смотрим.
	guidanceTailMessages = 8

	// fileBodyInChatMinLen — с какой длины текст считается «телом файла».
	// Меньше 1500 символов — это обычный ответ или короткий пример, трогать не
	// надо (подсказка была бы шумом).
	fileBodyInChatMinLen = 1500
)

// commandFailedR455 — завершилась ли команда в этом результате с ошибкой.
//
// Разбираем «exited with code N» с N != 0 (код 0 — успех, это не ошибка), плюс
// типовые причины, при которых код может быть любым: файла нет, команда не
// найдена, каталог не найден.
func commandFailedR455(content string) bool {
	low := strings.ToLower(content)
	for _, marker := range []string{
		"cannot find path",
		"cannot find drive",
		"is not recognized as the name of a cmdlet",
		"commandnotfoundexception",
		"no such file or directory",
		"pathnotfoundexception",
		// R1047: Windows PowerShell ParseException/ParserError иногда приходит
		// без строки «exited with code N» (Cline показывает только хвост
		// категории ошибки). Без этих маркеров подсказка не появлялась вовсе.
		"parseexception",
		"parentcontainserrorrecordexception",
		"parsererror",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	// «exited with code N» / «exit code N» — ошибка только при N != 0.
	for _, marker := range []string{"exited with code", "exit code"} {
		idx := 0
		for {
			pos := strings.Index(low[idx:], marker)
			if pos < 0 {
				break
			}
			at := idx + pos + len(marker)
			idx = at
			rest := strings.TrimLeft(low[at:], " :=")
			digits := 0
			for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
				digits++
			}
			if digits == 0 {
				continue
			}
			if rest[:digits] != "0" {
				return true
			}
		}
	}
	return false
}

// commandFailureHintR455 — инструкция, если ПОСЛЕДНЯЯ команда завершилась
// ошибкой.
//
// R859 (2026-12-04): детектор больше НЕ сканирует любые tool-результаты и НЕ
// смотрит окно из 8 результатов.
//
// ЖИВОЙ ДЕФЕКТ (второй стенд, Cline + Qwen3.8-27B). Логи: 20 из 27 запросов
// получали подсказку «последние команды завершились ОШИБКОЙ», причём часть
// ходов состояла ТОЛЬКО из read_files — команд в них не было вовсе. При этом
// read_files-результат мог содержать текст файла/лога с «no such file or
// directory» или «exit code 1». Подсказка залипала на 8 tool-результатов и
// добавлялась в system КАЖДЫЙ ход: модель считала, что команды до сих пор
// падают, заново переоценивала задачу и повторяла цикл.
//
// Теперь:
//   - проверяется только ПОСЛЕДНИЙ tool-результат;
//   - он должен быть результатом КОМАНДНОГО инструмента (run_commands и т.п.);
//   - успешная последняя команда гасит подсказку, даже если раньше были ошибки;
//   - 3 подряд неуспешные команды дают не «попробуй ещё», а STOP-инструкцию.
func commandFailureHintR455(msgs []chatMessage) string {
	idx, toolName := latestToolResultR859(msgs)
	if idx < 0 || !isCommandToolNameR859(toolName) {
		return ""
	}
	if !commandFailedR455(msgs[idx].Content) {
		return ""
	}
	streak := commandFailureStreakR859(msgs)
	if streak >= 3 {
		return "ОСТАНОВИСЬ: последние " + fmt.Sprintf("%d", streak) + " командных вызова " +
			"завершились ОШИБКОЙ подряд. Не вызывай инструменты снова и не повторяй " +
			"анализ: сообщи пользователю, что окружение команд не работает, приведи " +
			"последнюю ошибку и запроси исправление окружения (shell, путь, права)."
	}
	return "Последняя команда завершилась ОШИБКОЙ (ненулевой код возврата или файл не найден). " +
		"Не повторяй ту же команду дословно: сначала проверь, существует ли файл или каталог " +
		"(Test-Path / dir / ls), исправь путь — либо используй другой инструмент, если файла действительно нет."
}

// latestToolResultR859 — индекс последнего tool-результата и имя инструмента.
//
// Имя берём из tool_name/name результата; если клиент их не прислал — ищем
// tool_call_id в предыдущих assistant.tool_calls. Безымянный результат НЕ
// считаем командным: иначе снова начнём лечить чтение файлов как команды.
func latestToolResultR859(msgs []chatMessage) (int, string) {
	for i := len(msgs) - 1; i >= 0; i-- {
		if !strings.EqualFold(msgs[i].Role, "tool") {
			continue
		}
		return i, toolResultNameR859(msgs, i)
	}
	return -1, ""
}

func toolResultNameR859(msgs []chatMessage, idx int) string {
	m := msgs[idx]
	if n := strings.TrimSpace(m.ToolName); n != "" {
		return n
	}
	if n := strings.TrimSpace(m.Name); n != "" {
		return n
	}
	if id := strings.TrimSpace(m.ToolCallID); id != "" {
		for j := idx - 1; j >= 0; j-- {
			for _, tc := range msgs[j].ToolCalls {
				if strings.TrimSpace(tc.ID) == id && strings.TrimSpace(tc.Function.Name) != "" {
					return tc.Function.Name
				}
			}
		}
	}
	// Нет id/name: допускаем единственный вызов в ближайшем assistant-сообщении
	// (старые клиенты и юнит-тесты). При нескольких вызовах имя неоднозначно.
	for j := idx - 1; j >= 0; j-- {
		if strings.EqualFold(msgs[j].Role, "tool") {
			break
		}
		if strings.EqualFold(msgs[j].Role, "assistant") && len(msgs[j].ToolCalls) == 1 {
			return msgs[j].ToolCalls[0].Function.Name
		}
	}
	return ""
}

// isCommandToolNameR859 — является ли инструмент командным. Список намеренно
// покрывает Cline/Roo/общие имена; read_files/search_codebase сюда не входят.
func isCommandToolNameR859(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return false
	}
	if i := strings.LastIndexAny(n, "./\\"); i >= 0 {
		n = n[i+1:]
	}
	switch n {
	case "run_commands", "run_command", "execute_command", "run_terminal_cmd",
		"terminal", "shell", "bash", "powershell", "cmd", "command":
		return true
	}
	return false
}

// commandFailureStreakR859 — сколько последних КОМАНДНЫХ результатов подряд
// завершились ошибкой. Чтения/поиски между ними не сбрасывают серию: модель
// может чередовать read_files и run_commands, оставаясь в цикле. Успешная
// команда серию сбрасывает.
func commandFailureStreakR859(msgs []chatMessage) int {
	streak := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		if !strings.EqualFold(msgs[i].Role, "tool") {
			continue
		}
		name := toolResultNameR859(msgs, i)
		if !isCommandToolNameR859(name) {
			continue
		}
		if commandFailedR455(msgs[i].Content) {
			streak++
			if streak >= 3 {
				return streak
			}
			continue
		}
		break
	}
	return streak
}

// clientToolGuidanceEnabledR859 — операторский выключатель подсказок.
// Пусто/1/true — включено; 0/false/no/off — выключено.
func clientToolGuidanceEnabledR859() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_CLIENT_TOOL_GUIDANCE")))
	switch v {
	case "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

// clientToolGuidanceEnabledForPolicyR1061 — explicit per-request override.
func clientToolGuidanceEnabledForPolicyR1061(policyMode string) bool {
	switch types.NormalizeClientGuidanceMode(policyMode) {
	case types.ClientGuidanceModeOn:
		return true
	case types.ClientGuidanceModeOff:
		return false
	default:
		return clientToolGuidanceEnabledR859()
	}
}

// toolCallSignatureR456 — сигнатура вызова для сравнения повторов: имя + аргументы.
func toolCallSignatureR456(tc ollamaToolCall) string {
	args := strings.TrimSpace(string(tc.Function.Arguments))
	// Пробелы/переводы строк в JSON не делают вызов другим — сравниваем
	// компактную форму.
	if compact := normalizeToolArgsForCompareR456(args); compact != "" {
		args = compact
	}
	return strings.ToLower(tc.Function.Name) + "|" + args
}

// normalizeToolArgsForCompareR456 — убрать пробелы ВНЕ строковых литералов.
func normalizeToolArgsForCompareR456(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	inString := false
	escaped := false
	for _, r := range s {
		if inString {
			b.WriteRune(r)
			if escaped {
				escaped = false
				continue
			}
			switch r {
			case '\\':
				escaped = true
			case '"':
				inString = false
			}
			continue
		}
		switch r {
		case ' ', '\t', '\n', '\r':
			continue
		case '"':
			inString = true
		}
		b.WriteRune(r)
	}
	return b.String()
}

// repeatedToolCallHintR456 — инструкция, если два последних вызова совпали.
//
// Живой факт: модель запускала ОДНУ И ТУ ЖЕ команду четыре раза, получая один и
// тот же отказ. Такой цикл в логах не виден вообще — отсюда и эта проверка.
func repeatedToolCallHintR456(msgs []chatMessage) string {
	sigs := make([]string, 0, guidanceTailMessages)
	for i := len(msgs) - 1; i >= 0 && len(sigs) < guidanceTailMessages; i-- {
		if !strings.EqualFold(msgs[i].Role, "assistant") || len(msgs[i].ToolCalls) == 0 {
			continue
		}
		// Идём по истории назад: внутри одного сообщения вызовы идут в прямом
		// порядке, поэтому добавляем их в обратном — так первым в sigs окажется
		// САМЫЙ ПОЗДНИЙ вызов.
		for j := len(msgs[i].ToolCalls) - 1; j >= 0; j-- {
			sigs = append(sigs, toolCallSignatureR456(msgs[i].ToolCalls[j]))
		}
	}
	if len(sigs) < 2 {
		return ""
	}
	if sigs[0] == "" || sigs[0] != sigs[1] {
		return ""
	}
	return "Ты уже вызывал этот инструмент с ТЕМИ ЖЕ аргументами, и результат не изменился. " +
		"Не повторяй вызов: измени аргументы (проверь путь/имя) или выбери другой инструмент."
}

// looksLikeFileBodyR457 — похож ли текст ответа на содержимое файла целиком.
//
// Узкое правило: текст С НАЧАЛА выглядит как документ или как блок кода в
// ограде, и он длинный. Короткий пример в ответе (10 строк кода) подсказку не
// вызывает — иначе мы мешали бы нормальным объяснениям.
func looksLikeFileBodyR457(content string) bool {
	trimmed := strings.TrimSpace(content)
	if len(trimmed) < fileBodyInChatMinLen {
		return false
	}
	low := strings.ToLower(trimmed)
	for _, prefix := range []string{
		"<!doctype html",
		"<html",
		"<?xml",
		"```html",
		"```htm",
		"```css",
		"```javascript",
		"```js",
		"```typescript",
		"```ts",
		"```json",
		"package main",
		"#!/usr/bin/env",
	} {
		if strings.HasPrefix(low, prefix) {
			return true
		}
	}
	// Текст с «вот файл» и целым документом дальше: документ внутри ответа.
	if idx := strings.Index(low, "<!doctype html"); idx >= 0 && idx < 400 {
		return true
	}
	return false
}

// fileBodyAnswerHintR457 — инструкция, если предыдущий ответ был файлом текстом.
func fileBodyAnswerHintR457(msgs []chatMessage) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if !strings.EqualFold(msgs[i].Role, "assistant") {
			continue
		}
		// Вызов инструмента — это нормальный путь, подсказка не нужна.
		if len(msgs[i].ToolCalls) > 0 {
			return ""
		}
		if looksLikeFileBodyR457(msgs[i].Content) {
			return "В предыдущем ответе содержимое файла было выведено ТЕКСТОМ в чат, и файл не создан. " +
				"Не выводи содержимое файлов в ответ: создавай и изменяй их объявленным файловым инструментом, " +
				"а в тексте пиши только короткое описание и следующий шаг."
		}
		return ""
	}
	return ""
}

// clientToolGuidanceHint — wrapper for tests/internal callers using the env
// default. Prompt assembly uses clientToolGuidanceHintWithPolicyR1061.
func clientToolGuidanceHint(msgs []chatMessage) string {
	return clientToolGuidanceHintWithPolicyR1061(msgs, "")
}

// clientToolGuidanceHintWithPolicyR1061 — R1061 per-backend override. An
// explicit on/off wins; empty falls back to CPPWORKER_CLIENT_TOOL_GUIDANCE.
func clientToolGuidanceHintWithPolicyR1061(msgs []chatMessage, policyMode string) string {
	if len(msgs) == 0 || !clientToolGuidanceEnabledForPolicyR1061(policyMode) {
		return ""
	}
	parts := make([]string, 0, 3)
	// R832 (2026-12-03): внутренние номера задач из текста промпта убраны.
	//
	// ЖИВОЙ ФАКТ (дамп промпта Cline-сессии): модель читала
	// «Инструкции по инструментам … - R455: Последние команды завершились
	// ОШИБКОЙ …» — то есть наш внутренний номер правки был частью инструкции.
	// Модели он ничего не говорит, а место занимает; номера остаются в коде,
	// логах и CHANGELOG.
	if h := commandFailureHintR455(msgs); h != "" {
		parts = append(parts, h)
	}
	if h := repeatedToolCallHintR456(msgs); h != "" {
		parts = append(parts, h)
	}
	if h := fileBodyAnswerHintR457(msgs); h != "" {
		parts = append(parts, h)
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("Инструкции по инструментам (найдено в истории, выполни прежде чем отвечать):\n- %s",
		strings.Join(parts, "\n- "))
}
