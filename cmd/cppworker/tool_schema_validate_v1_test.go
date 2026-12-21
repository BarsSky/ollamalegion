//go:build llama_stub

// tool_schema_validate_v1_test.go — V1/R1067: all declared tools are validated;
// explicit error responses contain no invalid tool_calls.

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestV1067_TypeArrayAndOneOf(t *testing.T) {
	tool := openAITool{
		Type: "function",
		Function: openAIFunction{
			Name: "plain",
			Parameters: json.RawMessage(`{
				"type":"object",
				"required":["v","x"],
				"properties":{
					"v":{"type":["string","null"]},
					"x":{"oneOf":[{"type":"number"},{"type":"integer"}]}
				}
			}`),
		},
	}
	valid := toolCallViolationsR1067([]openAIToolCall{callR247("plain", `{"v":null,"x":5.5}`)}, []openAITool{tool})
	if len(valid) != 0 {
		t.Fatalf("valid nullable/oneOf rejected: %v", valid)
	}
	badType := toolCallViolationsR1067([]openAIToolCall{callR247("plain", `{"v":5,"x":5.5}`)}, []openAITool{tool})
	if len(badType) == 0 {
		t.Fatal("nullable type violation accepted")
	}
	badOneOf := toolCallViolationsR1067([]openAIToolCall{callR247("plain", `{"v":null,"x":5}`)}, []openAITool{tool})
	if len(badOneOf) == 0 || !strings.Contains(strings.Join(badOneOf, " | "), "oneOf") {
		t.Fatalf("oneOf with two matching branches must fail: %v", badOneOf)
	}
}

func TestV1067_ExplicitErrorWritersDoNotEmitToolCalls(t *testing.T) {
	rec := httptest.NewRecorder()
	writeNativeToolSchemaErrorR1067(rec, "m", []string{"tool: missing required field"})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("native status=%d, want 422", rec.Code)
	}
	var native map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &native); err != nil {
		t.Fatalf("native error is not JSON: %v", err)
	}
	if native["code"] != "tool_schema_invalid" {
		t.Fatalf("native code=%v", native["code"])
	}

	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	writeOpenAIToolSchemaErrorSSER1067(rec, req, "m", "chatcmpl-test", 1, []string{"tool: missing required field"})
	body, _ := io.ReadAll(rec.Result().Body)
	if !strings.Contains(string(body), "tool_schema_invalid") || !strings.Contains(string(body), "finish_reason") {
		t.Fatalf("SSE error missing explicit fields: %s", body)
	}
	if strings.Contains(string(body), `"tool_calls"`) {
		t.Fatalf("SSE error emitted tool_calls: %s", body)
	}
}
