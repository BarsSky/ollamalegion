// tool_schema_error_r1067.go — V1/R1067: explicit error responses for invalid
// tool arguments. An invalid call is never delivered to the client.
package main

import (
	"encoding/json"
	"net/http"
	"strings"
)

func toolSchemaErrorMessageR1067(violations []string) string {
	msg := "Tool call arguments do not match the declared JSON Schema: " + strings.Join(violations, "; ")
	if len([]rune(msg)) > 4000 {
		msg = string([]rune(msg)[:4000]) + "…"
	}
	return msg
}

func writeNativeToolSchemaErrorR1067(w http.ResponseWriter, model string, violations []string) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]interface{}{
		"error":      toolSchemaErrorMessageR1067(violations),
		"code":       "tool_schema_invalid",
		"model":      model,
		"violations": violations,
	})
}

func writeOpenAIToolSchemaErrorJSONR1067(w http.ResponseWriter, violations []string) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]interface{}{
		"error": map[string]interface{}{
			"message": toolSchemaErrorMessageR1067(violations),
			"type":    "invalid_request_error",
			"code":    "tool_schema_invalid",
		},
		"violations": violations,
	})
}

func writeOpenAIToolSchemaErrorChunkR1067(sw *safeStreamWriter, model, chatID string, created int64, violations []string) {
	if sw == nil {
		return
	}
	message := toolSchemaErrorMessageR1067(violations)
	chunk := map[string]interface{}{
		"id":      chatID,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   model,
		"choices": []map[string]interface{}{{
			"index":         0,
			"delta":         map[string]string{},
			"finish_reason": "error",
		}},
		"error": map[string]interface{}{
			"message": message,
			"type":    "invalid_request_error",
			"code":    "tool_schema_invalid",
		},
	}
	errJSON, _ := json.Marshal(chunk)
	sw.Writef("data: %s\n\n", errJSON)
	sw.Writef("data: [DONE]\n\n")
	sw.Flush()
}

func writeOpenAIToolSchemaErrorSSER1067(w http.ResponseWriter, r *http.Request, model, chatID string, created int64, violations []string) {
	sw, ok := newStreamWriterR493(w, r, "writeOpenAIToolSchemaErrorSSER1067", model, "text/event-stream")
	if !ok {
		return
	}
	sw.WriteHeader(http.StatusOK)
	sw.Flush()
	writeOpenAIToolSchemaErrorChunkR1067(sw, model, chatID, created, violations)
}

func writeNativeToolSchemaStreamErrorR1067(w http.ResponseWriter, sw *safeStreamWriter, model, createdAt string, violations []string) {
	if sw == nil {
		return
	}
	writeToolsStreamGenerationError(w, sw, model, createdAt, &toolSchemaInvalidErrorR1067{violations: violations})
}

type toolSchemaInvalidErrorR1067 struct {
	violations []string
}

func (e *toolSchemaInvalidErrorR1067) Error() string {
	if e == nil {
		return "tool schema invalid"
	}
	return toolSchemaErrorMessageR1067(e.violations)
}
