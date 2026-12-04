// client_tool_guidance_r859_test.go — R859: детектор ошибок команд не должен
// срабатывать на read_files и не должен залипать на старых ошибках.
package main

import (
	"strings"
	"testing"
)

func toolResultR859(name, content string) chatMessage {
	return chatMessage{Role: "tool", ToolName: name, Content: content}
}

// TestR859_ReadFilesWithErrorTextDoesNotTrigger — прочитанный файл/лог с текстом
// «No such file or directory» НЕ является ошибкой команды.
func TestR859_ReadFilesWithErrorTextDoesNotTrigger(t *testing.T) {
	msgs := []chatMessage{
		{Role: "user", Content: "изучи проект"},
		{Role: "assistant", ToolCalls: []ollamaToolCall{{Function: ollamaToolCallFunction{Name: "read_files"}}}},
		toolResultR859("read_files", "pip.txt: No such file or directory\nexit code 1\n"),
	}
	if hint := commandFailureHintR455(msgs); hint != "" {
		t.Fatalf("R859: read_files с текстом ошибки не должен включать command_failed: %q", hint)
	}
}

// TestR859_OldFailureThenSuccessDoesNotTrigger — последняя команда успешна,
// старая ошибка не должна залипать.
func TestR859_OldFailureThenSuccessDoesNotTrigger(t *testing.T) {
	msgs := []chatMessage{
		toolResultR859("run_commands", "[Command exited with code 1]"),
		toolResultR859("run_commands", "[Command exited with code 0]"),
	}
	if hint := commandFailureHintR455(msgs); hint != "" {
		t.Fatalf("R859: успешная последняя команда должна гасить подсказку: %q", hint)
	}
}

// TestR859_LatestFailingCommandTriggers — последняя команда упала: подсказка есть.
func TestR859_LatestFailingCommandTriggers(t *testing.T) {
	msgs := []chatMessage{
		toolResultR859("run_commands", "[Command exited with code 1]"),
	}
	hint := commandFailureHintR455(msgs)
	if hint == "" || !strings.Contains(hint, "Не повторяй") {
		t.Fatalf("R859: после падения последней команды нужна подсказка: %q", hint)
	}
}

// TestR859_ReadAfterFailureDoesNotTrigger — после ошибки команды модель ушла в
// read_files; «последняя команда» здесь уже не последняя, залипания быть не должно.
func TestR859_ReadAfterFailureDoesNotTrigger(t *testing.T) {
	msgs := []chatMessage{
		toolResultR859("run_commands", "[Command exited with code 1]"),
		toolResultR859("read_files", "Dockerfile contents: no such file or directory\n"),
	}
	if hint := commandFailureHintR455(msgs); hint != "" {
		t.Fatalf("R859: read_files после ошибки не должен повторять command_failed: %q", hint)
	}
}

// TestR859_ThreeFailuresStop — не «попробуй ещё», а STOP после трёх подряд.
func TestR859_ThreeFailuresStop(t *testing.T) {
	msgs := []chatMessage{
		toolResultR859("run_commands", "[Command exited with code 1]"),
		toolResultR859("run_commands", "[Command exited with code 2]"),
		toolResultR859("run_commands", "Cannot find path 'D:\\x'\n[Command exited with code 1]"),
	}
	hint := commandFailureHintR455(msgs)
	if !strings.Contains(hint, "ОСТАНОВИСЬ") {
		t.Fatalf("R859: после 3 ошибок подряд нужна STOP-инструкция, got: %q", hint)
	}
	if streak := commandFailureStreakR859(msgs); streak != 3 {
		t.Fatalf("R859: streak = %d, want 3", streak)
	}
}

// TestR859_ToolCallIDMapping — имя инструмента восстанавливается по tool_call_id,
// если tool_name/name клиент не прислал.
func TestR859_ToolCallIDMapping(t *testing.T) {
	msgs := []chatMessage{
		{Role: "assistant", ToolCalls: []ollamaToolCall{{
			ID:       "call-1",
			Function: ollamaToolCallFunction{Name: "run_commands"},
		}}},
		{Role: "tool", ToolCallID: "call-1", Content: "[Command exited with code 1]"},
	}
	if idx, name := latestToolResultR859(msgs); idx < 0 || name != "run_commands" {
		t.Fatalf("R859: tool_call_id mapping = (%d, %q), want run_commands", idx, name)
	}
	if hint := commandFailureHintR455(msgs); hint == "" {
		t.Fatal("R859: ошибка run_commands по tool_call_id должна давать подсказку")
	}
}

// TestR859_KillSwitch — CPPWORKER_CLIENT_TOOL_GUIDANCE=0 отключает подсказки.
func TestR859_KillSwitch(t *testing.T) {
	t.Setenv("CPPWORKER_CLIENT_TOOL_GUIDANCE", "0")
	msgs := []chatMessage{
		toolResultR859("run_commands", "[Command exited with code 1]"),
		{Role: "assistant", Content: strings.Repeat("x", 2000)},
	}
	if hint := clientToolGuidanceHint(msgs); hint != "" {
		t.Fatalf("R859: kill switch не отключил подсказки: %q", hint)
	}
}
