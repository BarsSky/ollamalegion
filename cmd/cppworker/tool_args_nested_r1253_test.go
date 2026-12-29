package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// Cline advertises optional line bounds as anyOf integer|null; its runtime
// z.coerce.number() accepts "3". R1253 must coerce nested numeric strings
// before toolCallViolationsR1067 runs.
const readFilesAnyOfSchemaR1253 = `{"type":"object","properties":{"files":{"type":"array","items":{"type":"object","properties":{"path":{"type":"string"},"start_line":{"anyOf":[{"type":"integer"},{"type":"null"}]},"end_line":{"anyOf":[{"type":"integer"},{"type":"null"}]}},"required":["path"]}}},"required":["files"]}`

func readFilesAnyOfToolR1253() []openAITool {
	return []openAITool{{
		Type: "function",
		Function: openAIFunction{
			Name:       "read_files",
			Parameters: json.RawMessage(readFilesAnyOfSchemaR1253),
			Strict:     true,
		},
	}}
}

func readFilesArgsR1253(t *testing.T, args string) map[string]interface{} {
	t.Helper()
	calls := []openAIToolCall{{
		Type:     "function",
		Function: openAIFunctionCall{Name: "read_files", Arguments: args},
	}}
	out := coerceToolCallsToSchema(calls, readFilesAnyOfToolR1253())
	if len(out) != 1 {
		t.Fatalf("calls=%d, want 1", len(out))
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(out[0].Function.Arguments), &parsed); err != nil {
		t.Fatalf("arguments not JSON: %v (%q)", err, out[0].Function.Arguments)
	}
	return parsed
}

func TestR1253_NestedAnyOfNumericStringCoerced(t *testing.T) {
	parsed := readFilesArgsR1253(t, `{"files":[{"path":"a.go","start_line":"3","end_line":null}]}`)
	files, ok := parsed["files"].([]interface{})
	if !ok || len(files) != 1 {
		t.Fatalf("files=%T %v", parsed["files"], parsed["files"])
	}
	entry, ok := files[0].(map[string]interface{})
	if !ok {
		t.Fatalf("entry=%T", files[0])
	}
	if got, ok := entry["start_line"].(float64); !ok || got != 3 {
		t.Fatalf("start_line=%T %v, want number 3", entry["start_line"], entry["start_line"])
	}
	if entry["end_line"] != nil {
		t.Fatalf("end_line=%v, want null", entry["end_line"])
	}
	calls := []openAIToolCall{{Type: "function", Function: openAIFunctionCall{
		Name: "read_files", Arguments: `{"files":[{"path":"a.go","start_line":"3"}]}`,
	}}}
	coerced := coerceToolCallsToSchema(calls, readFilesAnyOfToolR1253())
	if v := toolCallViolationsR1067(coerced, readFilesAnyOfToolR1253()); len(v) != 0 {
		t.Fatalf("violations after coercion: %v", v)
	}
}

func TestR1253_NestedNonNumericStillExplicitError(t *testing.T) {
	parsed := readFilesArgsR1253(t, `{"files":[{"path":"a.go","start_line":"abc"}]}`)
	files := parsed["files"].([]interface{})
	entry := files[0].(map[string]interface{})
	if got, ok := entry["start_line"].(string); !ok || got != "abc" {
		t.Fatalf("non-numeric start_line was changed: %T %v", entry["start_line"], entry["start_line"])
	}
	calls := []openAIToolCall{{Type: "function", Function: openAIFunctionCall{
		Name: "read_files", Arguments: `{"files":[{"path":"a.go","start_line":"abc"}]}`,
	}}}
	coerced := coerceToolCallsToSchema(calls, readFilesAnyOfToolR1253())
	violations := toolCallViolationsR1067(coerced, readFilesAnyOfToolR1253())
	if len(violations) == 0 || !strings.Contains(violations[0], "start_line") {
		t.Fatalf("want explicit start_line violation, got %v", violations)
	}
}

func TestR1253_AnyOfStringBranchPreserved(t *testing.T) {
	tool := []openAITool{{
		Type: "function",
		Function: openAIFunction{
			Name:       "echo",
			Parameters: json.RawMessage(`{"type":"object","properties":{"v":{"anyOf":[{"type":"string"},{"type":"integer"}]}},"required":["v"]}`),
			Strict:     true,
		},
	}}
	calls := []openAIToolCall{{Type: "function", Function: openAIFunctionCall{
		Name: "echo", Arguments: `{"v":"1"}`,
	}}}
	out := coerceToolCallsToSchema(calls, tool)
	if len(out) != 1 {
		t.Fatalf("calls=%d", len(out))
	}
	var parsed map[string]interface{}
	_ = json.Unmarshal([]byte(out[0].Function.Arguments), &parsed)
	if v, ok := parsed["v"].(string); !ok || v != "1" {
		t.Fatalf("v=%T %v, want string \"1\"", parsed["v"], parsed["v"])
	}
}
