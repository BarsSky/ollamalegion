//go:build llama_stub

// tool_args_commands_r887_test.go — R887 (2026-12-12): run_commands.commands,
// в который попала строка с JSON-массивом, должен стать массивом строк.
//
// Живой вывод после инструкции R887:
//
//	{"commands": ["[\"& curl.exe …; Write-Output ''; …\"]"]}
//
// Такой вызов клиент выполнить не может: вместо команды он получает литерал
// массива. R435/R437 лечили соседние случаи (items:object и object→string), но
// items:string с вложенным JSON-массивом строк оставался.
package main

import (
	"encoding/json"
	"testing"

	"ollama-loadbalancer/c/bridge"
)

func runCommandsArrayStringSchemaR887() []openAITool {
	return []openAITool{{
		Type: "function",
		Function: openAIFunction{
			Name: "run_commands",
			Parameters: json.RawMessage(`{
				"type":"object",
				"properties":{"commands":{"type":"array","items":{"type":"string"}}},
				"required":["commands"]
			}`),
		},
	}}
}

func TestR887_CommandsStringifiedArrayBecomesArrayOfStrings(t *testing.T) {
	calls := []openAIToolCall{{
		ID:   "call_run_commands",
		Type: "function",
		Function: openAIFunctionCall{
			Name:      "run_commands",
			Arguments: `{"commands":["[\"curl.exe -s -o NUL https://example/a\",\"Write-Output ''\"]"]}`,
		},
	}}
	out := coerceToolCallsToSchema(calls, runCommandsArrayStringSchemaR887())
	if len(out) != 1 {
		t.Fatalf("вызовов %d, want 1", len(out))
	}
	var args map[string]interface{}
	if err := json.Unmarshal([]byte(out[0].Function.Arguments), &args); err != nil {
		t.Fatalf("arguments не JSON: %v (%s)", err, out[0].Function.Arguments)
	}
	commands, ok := args["commands"].([]interface{})
	if !ok {
		t.Fatalf("commands не массив: %T %v", args["commands"], args["commands"])
	}
	if len(commands) != 2 {
		t.Fatalf("commands=%v, want 2 строки (вложенный JSON-массив раскрыт)", commands)
	}
	for i, want := range []string{"curl.exe -s -o NUL https://example/a", "Write-Output ''"} {
		got, ok := commands[i].(string)
		if !ok || got != want {
			t.Errorf("commands[%d]=%v, want %q", i, commands[i], want)
		}
	}
}

func TestR887_NativeParsePathAlsoCoerces(t *testing.T) {
	calls := chatParseToolCallsWithSchemaR887([]bridge.ChatParseToolCall{{
		ID:        "call_run_commands",
		Name:      "run_commands",
		Arguments: `{"commands":["[\"curl.exe a\",\"Write-Output ''\"]"]}`,
	}}, runCommandsArrayStringSchemaR887())
	if len(calls) != 1 {
		t.Fatalf("вызовов %d, want 1", len(calls))
	}
	var args map[string]interface{}
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatalf("arguments не JSON: %v", err)
	}
	commands, _ := args["commands"].([]interface{})
	if len(commands) != 2 || commands[0] != "curl.exe a" || commands[1] != "Write-Output ''" {
		t.Fatalf("R867-путь не привёл commands: %v", args["commands"])
	}
}

func TestR887_CommandsPlainArrayUntouched(t *testing.T) {
	calls := []openAIToolCall{{
		ID:   "call_run_commands",
		Type: "function",
		Function: openAIFunctionCall{
			Name:      "run_commands",
			Arguments: `{"commands":["curl.exe a","curl.exe b"]}`,
		},
	}}
	out := coerceToolCallsToSchema(calls, runCommandsArrayStringSchemaR887())
	var args map[string]interface{}
	if err := json.Unmarshal([]byte(out[0].Function.Arguments), &args); err != nil {
		t.Fatalf("arguments не JSON: %v", err)
	}
	commands, _ := args["commands"].([]interface{})
	if len(commands) != 2 || commands[0] != "curl.exe a" || commands[1] != "curl.exe b" {
		t.Fatalf("обычный массив изменён: %v", commands)
	}
}
