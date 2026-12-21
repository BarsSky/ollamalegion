//go:build llama_stub

// loop_context_repair_r887_test.go — R887 (2026-12-12).
//
// Воспроизводит историю живого запроса Cline после зацикливания: одинаковый
// run_commands с bash-синтаксисом `echo;`, ошибка PowerShell, синтетические
// ответы R776 и служебные `[TASK RESUMPTION]`. Проверяет, что в промпт не
// попадают тексты предохранителя, старые неудачные пары схлопнуты, а
// service-text инъекция [BRIDGE GUIDANCE] отсутствует (удалена в R1063).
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

func TestR1063_PromptHasNoBridgeGuidanceInjection(t *testing.T) {
	msgs, hadTrip := repairLoopHistoryR887(loopHistoryR887(), "m")
	if !hadTrip {
		t.Fatal("hadTrip=false: R887 cleanup did not recognize the R776 trip")
	}
	for _, m := range msgs {
		if strings.Contains(m.Content, "[BRIDGE GUIDANCE") || strings.Contains(m.Content, "Служебная инструкция моста") {
			t.Fatalf("R887 must not inject bridge service text into messages: %q", m.Content)
		}
	}
	prompt, err := buildChatPromptWithOptions(loopHistoryR887(), "test-model", chatPromptOptions{})
	if err != nil {
		t.Skipf("chat template недоступен в этой сборке: %v", err)
	}
	if strings.Contains(prompt, "[BRIDGE GUIDANCE") {
		t.Fatal("собранный промпт содержит удалённую bridge guidance-инъекцию")
	}
	if strings.Contains(prompt, "Инструмент «run_commands» вызван с теми же аргументами") {
		t.Error("синтетический ответ R776 всё ещё в промпте")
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
