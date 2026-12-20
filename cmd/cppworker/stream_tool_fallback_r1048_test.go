//go:build llama_stub

// stream_tool_fallback_r1048_test.go — R1048 (2026-12-20).
//
// Воспроизводит живой разрыв streaming-парсера: модель отдала полный Qwen XML
// с Windows-путём (одинарные `\`, невалидный JSON-escape), структурный парсер
// вернул только `["cd D:`, а legacy-разбор полного raw-вывода сохраняет всю
// команду. R1048 должен предпочесть полные аргументы, а не закрывать префикс.
package main

import (
	"encoding/json"
	"strings"
	"testing"

	"ollama-loadbalancer/c/bridge"
)

func TestR1048_RawFallbackRestoresFullTruncatedCommand(t *testing.T) {
	raw := "<tool_call>\n<function=run_commands>\n<parameter=commands>\n" +
		`["cd D:\docker_view_reg\hub-server; Remove-Item -Path 'app.py' -Force"]` +
		"\n</parameter>\n</function>\n</tool_call>"
	structural := []openAIToolCall{{
		ID:   "call_run_commands_0",
		Type: "function",
		Function: openAIFunctionCall{
			Name:      "run_commands",
			Arguments: `{"commands":["cd D:"]}`,
		},
	}}
	got, changed := preferCompleteRawToolCallsR1048(raw, structural, runCommandsSchemaR1047())
	if !changed {
		t.Fatal("fallback did not trigger for truncated structural args")
	}
	if len(got) != 1 || got[0].Function.Name != "run_commands" {
		t.Fatalf("unexpected calls: %+v", got)
	}
	if got[0].ID != "call_run_commands_0" {
		t.Fatalf("id lost: %q", got[0].ID)
	}
	var args struct {
		Commands []string `json:"commands"`
	}
	if err := json.Unmarshal([]byte(got[0].Function.Arguments), &args); err != nil {
		t.Fatalf("arguments are not valid JSON: %v: %s", err, got[0].Function.Arguments)
	}
	if len(args.Commands) != 1 ||
		args.Commands[0] != `cd D:\docker_view_reg\hub-server; Remove-Item -Path 'app.py' -Force` {
		t.Fatalf("full command not restored: %v", args.Commands)
	}
}

func TestR1048_ValidStructuralArgsAreKept(t *testing.T) {
	raw := "<tool_call>\n<function=run_commands>\n<parameter=commands>\n" +
		`["dir"]` +
		"\n</parameter>\n</function>\n</tool_call>"
	structural := []openAIToolCall{{
		ID:   "call_run_commands_0",
		Type: "function",
		Function: openAIFunctionCall{
			Name:      "run_commands",
			Arguments: `{"commands":["dir"]}`,
		},
	}}
	got, changed := preferCompleteRawToolCallsR1048(raw, structural, runCommandsSchemaR1047())
	if changed {
		t.Fatalf("valid call unexpectedly replaced: %+v", got)
	}
	if got[0].Function.Arguments != structural[0].Function.Arguments {
		t.Fatalf("arguments changed: %q", got[0].Function.Arguments)
	}
}

func TestR1048_NoFalseFallbackForDifferentCommand(t *testing.T) {
	raw := "<tool_call>\n<function=run_commands>\n<parameter=commands>\n" +
		`["dir"]` +
		"\n</parameter>\n</function>\n</tool_call>"
	structural := []openAIToolCall{{
		ID:   "call_run_commands_0",
		Type: "function",
		Function: openAIFunctionCall{
			Name:      "run_commands",
			Arguments: `{"commands":["echo different"]}`,
		},
	}}
	if got, changed := preferCompleteRawToolCallsR1048(raw, structural, runCommandsSchemaR1047()); changed {
		t.Fatalf("non-prefix args replaced: %+v", got)
	}
}

func TestR1048_ParseAttemptWrapperUsesRawFallback(t *testing.T) {
	raw := "<tool_call>\n<function=run_commands>\n<parameter=commands>\n" +
		`["cd D:\docker_view_reg\hub-server; Remove-Item -Path 'app.py' -Force"]` +
		"\n</parameter>\n</function>\n</tool_call>"
	h := newParseHarnessR867(t, false)
	h.run.parseActive = true
	h.run.parseDone = true
	h.run.parseLast = bridge.ChatParseChunk{ToolCalls: []bridge.ChatParseToolCall{{
		ID:        "call_run_commands_0",
		Name:      "run_commands",
		Arguments: `{"commands":["cd D:"]}`,
	}}}
	_, _, calls, _, _ := h.run.parseAttemptR867(raw, nil, runCommandsSchemaR1047())
	if len(calls) != 1 {
		t.Fatalf("calls=%d", len(calls))
	}
	var args struct {
		Commands []string `json:"commands"`
	}
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatalf("bad args JSON: %v", err)
	}
	if len(args.Commands) != 1 ||
		args.Commands[0] != `cd D:\docker_view_reg\hub-server; Remove-Item -Path 'app.py' -Force` {
		t.Fatalf("wrapper returned truncated command: %v", args.Commands)
	}
}

func TestR1048_EmptyStructuralRecoversQwenXmlCall(t *testing.T) {
	raw := "<tool_call>\n<function=run_commands>\n<parameter=commands>\n" +
		`["Get-ChildItem"]` +
		"\n</parameter>\n</function>\n</tool_call>"
	got, changed := preferCompleteRawToolCallsR1048(raw, nil, runCommandsSchemaR1047())
	if !changed || len(got) != 1 || !strings.Contains(got[0].Function.Arguments, "Get-ChildItem") {
		t.Fatalf("raw fallback failed: changed=%v calls=%+v", changed, got)
	}
}
