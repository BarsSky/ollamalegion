//go:build llama_stub

// tool_args_repair_r1047_test.go — R1047 (2026-12-20).
//
// Фиксирует живой дефект Cline + Qwen3.8-9B: модель отдала аргументы
// вложенными JSON-строками, местами без закрывающего хвоста. Coerce R887
// заворачивал весь блок в `path`/`commands`, клиент выполнял JSON как
// PowerShell-команду и получал ParseException; затем модель повторяла тот же
// вызов. Здесь проверяется восстановление формы без выполнения мусора.
package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func repairSchemaR1047(name, params string) []openAITool {
	return []openAITool{{
		Type: "function",
		Function: openAIFunction{
			Name:       name,
			Parameters: json.RawMessage(params),
		},
	}}
}

func runCommandsSchemaR1047() []openAITool {
	return repairSchemaR1047("run_commands", `{
		"type":"object",
		"properties":{"commands":{"type":"array","items":{"type":"string"}}},
		"required":["commands"]
	}`)
}

func editorSchemaR1047() []openAITool {
	return repairSchemaR1047("editor", `{
		"type":"object",
		"properties":{
			"path":{"type":"string"},
			"new_text":{"type":"string"}
		},
		"required":["path","new_text"]
	}`)
}

func coerceOneR1047(t *testing.T, name, args string, tools []openAITool) (map[string]interface{}, bool) {
	t.Helper()
	calls := coerceToolCallsToSchema([]openAIToolCall{{
		Type:     "function",
		Function: openAIFunctionCall{Name: name, Arguments: args},
	}}, tools)
	if len(calls) == 0 {
		return nil, false
	}
	var got map[string]interface{}
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &got); err != nil {
		t.Fatalf("arguments are not JSON object: %v: %s", err, calls[0].Function.Arguments)
	}
	return got, true
}

func TestR1047_NestedCommandsObjectStringBecomesArray(t *testing.T) {
	raw := `{"commands":"{\"commands\":[\"cd D:\\\\hub; Write-Output hi\"]}"}`
	got, ok := coerceOneR1047(t, "run_commands", raw, runCommandsSchemaR1047())
	if !ok {
		t.Fatal("call dropped; expected unwrap")
	}
	commands, ok := got["commands"].([]interface{})
	if !ok || len(commands) != 1 {
		t.Fatalf("commands=%T %v, want array of one command", got["commands"], got["commands"])
	}
	if commands[0] != `cd D:\hub; Write-Output hi` {
		t.Fatalf("commands[0]=%v", commands[0])
	}
}

func TestR1047_TruncatedNestedCommandsRecovered(t *testing.T) {
	// Точно форма из живого запроса: JSON-строка с объектом, у которого не
	// хватает закрывающей кавычки команды, `]` и `}`.
	inner := `{"commands":["cd D:\\docker_view_reg\\hub-server; Write-Output hi`
	outer, _ := json.Marshal(inner)
	got, ok := coerceOneR1047(t, "run_commands", string(outer), runCommandsSchemaR1047())
	if !ok {
		t.Fatal("truncated nested call dropped; completion expected")
	}
	commands, ok := got["commands"].([]interface{})
	if !ok || len(commands) != 1 {
		t.Fatalf("commands=%T %v, want array", got["commands"], got["commands"])
	}
	if commands[0] != `cd D:\docker_view_reg\hub-server; Write-Output hi` {
		t.Fatalf("commands[0]=%v", commands[0])
	}
}

func TestR1047_TruncatedEditorObjectRecovered(t *testing.T) {
	inner := `{"path":"D:\\hub\\app.py","new_text":"print(\"hi\")\n"`
	outer, _ := json.Marshal(inner)
	got, ok := coerceOneR1047(t, "editor", string(outer), editorSchemaR1047())
	if !ok {
		t.Fatal("truncated editor call dropped; completion expected")
	}
	if got["path"] != `D:\hub\app.py` {
		t.Fatalf("path=%v", got["path"])
	}
	if got["new_text"] != "print(\"hi\")\n" {
		t.Fatalf("new_text=%v", got["new_text"])
	}
}

func TestR1047_WholeEditorObjectInPathFieldUnwrapped(t *testing.T) {
	raw := `{"path":"{\"path\":\"D:\\\\hub\\\\app.py\",\"new_text\":\"hi\"}"}`
	got, ok := coerceOneR1047(t, "editor", raw, editorSchemaR1047())
	if !ok {
		t.Fatal("call dropped; expected unwrap of whole object in path")
	}
	if got["path"] != `D:\hub\app.py` || got["new_text"] != "hi" {
		t.Fatalf("unwrapped args wrong: %v", got)
	}
}

func TestR1047_UnrecoverableJSONObjectIsNotWrappedIntoPath(t *testing.T) {
	raw := `{"path":}`
	got, ok := coerceOneR1047(t, "editor", raw, editorSchemaR1047())
	if ok {
		t.Fatalf("unrecoverable JSON must be dropped, got %v", got)
	}
}

func TestR1047_GemmaWrappedArrayStillWorks(t *testing.T) {
	raw := `"{[\"ls -A\"]}"`
	got, ok := coerceOneR1047(t, "run_commands", raw, runCommandsSchemaR1047())
	if !ok {
		t.Fatal("Gemma wrapped array call dropped")
	}
	commands, _ := got["commands"].([]interface{})
	if len(commands) != 1 || commands[0] != "ls -A" {
		t.Fatalf("commands=%v", got["commands"])
	}
}

func TestR1047_R887GuidanceNamesNestedJSONArguments(t *testing.T) {
	msgs := []chatMessage{
		{Role: "user", Content: "task"},
		{Role: "assistant", ToolCalls: []ollamaToolCall{
			toolCallR887("run_commands", `{"commands":"{\"commands\":[\"cd D:\"]}"}`),
		}},
		{Role: "tool", ToolName: "run_commands", Content: `+ FullyQualifiedErrorId : ParseException`},
	}
	g := loopGuidanceR887(msgs, false)
	for _, want := range []string{"вложенным JSON", "JSON-массивом", "НЕ повторяй"} {
		if !strings.Contains(g, want) {
			t.Fatalf("guidance has no %q:\n%s", want, g)
		}
	}
}

func TestR1047_R887PreservesRepeatCountBeforeCollapse(t *testing.T) {
	msgs := []chatMessage{
		{Role: "user", Content: "task"},
		{Role: "assistant", ToolCalls: []ollamaToolCall{toolCallR887("run_commands", `{"commands":["dir && dir"]}`)}},
		{Role: "tool", ToolName: "run_commands", Content: "[Command exited with code 1]\n+ FullyQualifiedErrorId : ParseException"},
		{Role: "assistant", ToolCalls: []ollamaToolCall{toolCallR887("run_commands", `{"commands":["dir && dir"]}`)}},
		{Role: "tool", ToolName: "run_commands", Content: "[Command exited with code 1]\n+ FullyQualifiedErrorId : ParseException"},
	}
	repaired, trip := repairLoopHistoryR887(msgs, "m")
	plain := loopGuidanceR887(repaired, trip)
	full := loopGuidanceWithRepeatR887(repaired, trip, 2)
	if !strings.Contains(full, "уже встречался 2 раз") {
		t.Fatalf("repeat count lost:\n%s", full)
	}
	if strings.Contains(plain, "уже встречался 2 раз") {
		t.Fatalf("control without repeat count changed: %s", plain)
	}
}

func TestR1047_HistoryDropsFailedNestedArgumentPairs(t *testing.T) {
	msgs := []chatMessage{
		{Role: "user", Content: "task"},
		{Role: "assistant", ToolCalls: []ollamaToolCall{
			toolCallR887("run_commands", `{"commands":"{\"commands\":[\"cd D:\"]}"}`),
		}},
		{Role: "tool", ToolName: "run_commands", Content: "[Command exited with code 1]\nParseException"},
		{Role: "assistant", ToolCalls: []ollamaToolCall{
			toolCallR887("read_files", `{"files":[{"path":"D:\\x"}]}`),
		}},
		{Role: "tool", ToolName: "read_files", Content: `[{"result":"ok","success":true}]`},
	}
	out, dropped := dropMalformedToolHistoryR1047(msgs)
	if dropped != 2 {
		t.Fatalf("dropped=%d, want 2 (assistant + tool of malformed pair)", dropped)
	}
	if len(out) != 3 {
		t.Fatalf("messages=%d, want 3: %+v", len(out), out)
	}
	for _, m := range out {
		if strings.Contains(string(m.Content), "ParseException") {
			t.Fatal("failed malformed pair left in prompt")
		}
		for _, tc := range m.ToolCalls {
			if tc.Function.Name == "run_commands" {
				t.Fatal("malformed run_commands call left in prompt")
			}
		}
	}
}

func TestR1047_HistoryKeepsValidPairs(t *testing.T) {
	msgs := []chatMessage{
		{Role: "user", Content: "task"},
		{Role: "assistant", ToolCalls: []ollamaToolCall{
			toolCallR887("run_commands", `{"commands":["dir"]}`),
		}},
		{Role: "tool", ToolName: "run_commands", Content: "[Command exited with code 1]"},
	}
	if out, dropped := dropMalformedToolHistoryR1047(msgs); dropped != 0 || len(out) != 3 {
		t.Fatalf("valid pair changed: dropped=%d len=%d", dropped, len(out))
	}
}

func TestR1047_ParseExceptionIsCommandFailure(t *testing.T) {
	msg := strings.Join([]string{
		`+ CategoryInfo          : NotSpecified: (:) [], ParentContainsErrorRecordException`,
		`+ FullyQualifiedErrorId : ParseException`,
	}, "\n")
	if !commandFailedR455(msg) {
		t.Fatal("PowerShell ParseException must be a command failure even without exit code line")
	}
}
