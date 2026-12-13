//go:build llama_stub

// loop_context_repair_r887_test.go — R887 (2026-12-12).
//
// Воспроизводит историю живого запроса Cline после зацикливания: одинаковый
// run_commands с bash-синтаксисом `echo;`, ошибка PowerShell, синтетические
// ответы R776 и служебные `[TASK RESUMPTION]`. Проверяет, что в промпт не
// попадают тексты предохранителя, старые неудачные пары схлопнуты, а в КОНЕЦ
// добавлена конкретная инструкция про PowerShell.
package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func toolCallR887(name, args string) ollamaToolCall {
	return ollamaToolCall{
		Function: ollamaToolCallFunction{
			Name:      name,
			Arguments: json.RawMessage(args),
		},
	}
}

func errorResultR887() string {
	return `[{"query":"& curl.exe -s -o NUL -w '%{http_code}' https://example/fastapi.tar.gz; echo;","result":"[Command exited with code 1]\n302\n[stderr]\nWrite-Output : Cannot process command because of one or more missing mandatory parameters: InputObject.\r\nCannot find path","error":"Command exited with code 1","success":false}]`
}

func loopHistoryR887() []chatMessage {
	return []chatMessage{
		{Role: "system", Content: "system"},
		{Role: "user", Content: "task"},
		{Role: "assistant", ToolCalls: []ollamaToolCall{toolCallR887("run_commands", `{"command":"echo; curl two"}`)}},
		{Role: "tool", ToolCallID: "call_run_commands", ToolName: "run_commands", Content: errorResultR887()},
		{Role: "assistant", Content: "Инструмент «run_commands» вызван с теми же аргументами 3 раза подряд. Результат не изменится, дальнейшие вызовы остановлены."},
		{Role: "user", Content: "[TASK RESUMPTION] Please continue where you left off."},
		{Role: "assistant", ToolCalls: []ollamaToolCall{toolCallR887("run_commands", `{"command":"echo; curl two"}`)}},
		{Role: "tool", ToolCallID: "call_run_commands", ToolName: "run_commands", Content: errorResultR887()},
		{Role: "user", Content: "[TASK RESUMPTION] Please continue where you left off."},
		{Role: "assistant", ToolCalls: []ollamaToolCall{toolCallR887("run_commands", `{"command":"echo; curl two"}`)}},
		{Role: "tool", ToolCallID: "call_run_commands", ToolName: "run_commands", Content: errorResultR887()},
	}
}

func TestR887_RepairRemovesTripTextAndCollapsesFailedPairs(t *testing.T) {
	msgs, hadTrip := repairLoopHistoryR887(loopHistoryR887(), "m")
	if !hadTrip {
		t.Fatal("hadTrip=false: синтетический ответ R776 не распознан")
	}
	for _, m := range msgs {
		if isLoopTripTextR887(m.Content) {
			t.Fatalf("текст предохранителя остался в промпте: %q", m.Content)
		}
	}
	// Пары: (assistant,tool) one failed, two failed, two failed. Осталась
	// последняя пара для подписи two; первая и вторая удалены.
	pairs := commandPairsR887(msgs)
	if len(pairs) != 1 {
		t.Fatalf("осталось пар %d, want 1 (последняя неудачная)", len(pairs))
	}
	if !pairs[0].failed {
		t.Fatalf("оставлена не неудачная пара: %+v", pairs[0])
	}
	// Остались system, user, два resumption-сообщения, последняя пара.
	if len(msgs) != 6 {
		t.Fatalf("после починки сообщений %d, want 6: %+v", len(msgs),
			func() []string {
				roles := make([]string, 0, len(msgs))
				for _, m := range msgs {
					roles = append(roles, m.Role)
				}
				return roles
			}())
	}
}

func TestR887_EndGuidanceNamesPowerShellEcho(t *testing.T) {
	msgs, hadTrip := repairLoopHistoryR887(loopHistoryR887(), "m")
	g := loopGuidanceR887(msgs, hadTrip)
	if g == "" {
		t.Fatal("guidance пуст: модель снова получит только system-подсказку в начале")
	}
	for _, want := range []string{"Windows PowerShell", "echo", "Write-Output", "cmd /c", "не повторяй"} {
		if !strings.Contains(strings.ToLower(g), strings.ToLower(want)) {
			t.Errorf("guidance не содержит %q:\n%s", want, g)
		}
	}
	if strings.Contains(g, "curl two") || strings.Contains(g, "example/fastapi") {
		t.Error("guidance содержит текст команды клиента — так нельзя")
	}
	out := applyLoopGuidanceR887(msgs, g)
	last := out[len(out)-1]
	if last.Role != "user" || !strings.Contains(last.Content, guidanceMarkerR887) {
		t.Fatalf("инструкция не оказалась последним user-сообщением: %+v", last)
	}
	if !strings.Contains(last.Content, "Windows PowerShell") {
		t.Fatal("последнее сообщение не содержит инструкцию")
	}
}

func TestR887_ResumptionAfterTripGetsGuidance(t *testing.T) {
	msgs := []chatMessage{
		{Role: "user", Content: "task"},
		{Role: "tool", ToolName: "run_commands", Content: errorResultR887()},
		{Role: "assistant", Content: "Инструмент «run_commands» вызван с теми же аргументами 3 раза подряд. Результат не изменится."},
		{Role: "user", Content: "[TASK RESUMPTION] Please continue where you left off."},
	}
	repaired, hadTrip := repairLoopHistoryR887(msgs, "m")
	if !hadTrip {
		t.Fatal("hadTrip=false")
	}
	g := loopGuidanceR887(repaired, hadTrip)
	if !strings.Contains(g, "остановлен") || !strings.Contains(g, "Не повторяй") {
		t.Fatalf("для resumption нет запрета повтора:\n%s", g)
	}
	out := applyLoopGuidanceR887(repaired, g)
	if out[len(out)-1].Role != "user" || !strings.Contains(out[len(out)-1].Content, guidanceMarkerR887) {
		t.Fatalf("guidance не в конце: %+v", out[len(out)-1])
	}
}

func TestR887_SuccessfulCommandNoGuidance(t *testing.T) {
	msgs := []chatMessage{
		{Role: "user", Content: "task"},
		{Role: "assistant", ToolCalls: []ollamaToolCall{toolCallR887("run_commands", `{"command":"Write-Output ok"}`)}},
		{Role: "tool", ToolCallID: "call_run_commands", ToolName: "run_commands", Content: `[{"query":"Write-Output ok","result":"ok","success":true}]`},
	}
	if g := loopGuidanceR887(msgs, false); g != "" {
		t.Fatalf("guidance на успешную команду: %s", g)
	}
}

func TestR887_PromptBuilderSeesGuidanceAtEnd(t *testing.T) {
	prompt, err := buildChatPromptWithOptions(loopHistoryR887(), "test-model", chatPromptOptions{})
	if err != nil {
		t.Skipf("chat template недоступен в этой сборке: %v", err)
	}
	if strings.Contains(prompt, "Инструмент «run_commands» вызван с теми же аргументами") {
		t.Error("синтетический ответ R776 всё ещё в промпте")
	}
	if !strings.Contains(prompt, guidanceMarkerR887) {
		t.Fatal("guidance R887 не попала в собранный промпт")
	}
	if !strings.Contains(prompt, "Windows PowerShell") {
		t.Fatal("в промпте нет конкретной инструкции про PowerShell")
	}
	if idx := strings.Index(prompt, guidanceMarkerR887); idx < len(prompt)/2 {
		t.Errorf("guidance стоит в начале промпта (idx=%d из %d), а должна быть в конце", idx, len(prompt))
	}
}

func TestR887_GuardTextDetection(t *testing.T) {
	for _, s := range []string{
		"Инструмент «run_commands» вызван с теми же аргументами 3 раза подряд. Результат не изменится.",
		"  Инструмент «editor» вызван с теми же аргументами 2 раза подряд.",
	} {
		if !isLoopTripTextR887(s) {
			t.Errorf("не распознан текст предохранителя: %q", s)
		}
	}
	for _, s := range []string{"", "Обычный ответ", "Инструмент «editor» изменён"} {
		if isLoopTripTextR887(s) {
			t.Errorf("ложное распознавание: %q", s)
		}
	}
	if !isTaskResumptionR887("[TASK RESUMPTION] Please continue where you left off.") {
		t.Error("resumption не распознан")
	}
}
