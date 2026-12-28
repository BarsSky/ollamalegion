// standard_surface_fidelity_r1220_test.go — R1220 / P-9.
//
// The buffered OpenAI path is used when the image/UniMate server-tool loop
// needs the complete turn before deciding whether to forward it. It must not
// silently drop message fields that the direct streaming path would carry.
// This is a standard OpenAI-surface contract, not a DSH/Cline-specific rule.

package balancer

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func sseDeltasR1220(t *testing.T, body string) []map[string]interface{} {
	t.Helper()
	var out []map[string]interface{}
	for _, frame := range strings.Split(body, "\n\n") {
		frame = strings.TrimSpace(frame)
		if !strings.HasPrefix(frame, "data: ") {
			continue
		}
		data := strings.TrimPrefix(frame, "data: ")
		if data == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta map[string]interface{} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			t.Fatalf("invalid SSE chunk %q: %v", data, err)
		}
		for _, choice := range chunk.Choices {
			if choice.Delta != nil {
				out = append(out, choice.Delta)
			}
		}
	}
	return out
}

func TestR1220_BufferedSSEPreservesReasoningAndOtherMessageFields(t *testing.T) {
	raw := []byte(`{
		"id":"chatcmpl-r1220",
		"model":"m",
		"created":1700000000,
		"choices":[{
			"index":0,
			"message":{
				"role":"assistant",
				"reasoning_content":"сначала проверяю",
				"refusal":"cannot comply",
				"annotations":[{"type":"example","value":"kept"}],
				"content":"готовый ответ"
			},
			"finish_reason":"stop"
		}]
	}`)
	rec := httptest.NewRecorder()
	synthesizeChatSSE(rec, raw, "m", http.StatusOK)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	deltas := sseDeltasR1220(t, rec.Body.String())
	var reasoningAt, contentAt, refusalAt, annotationsAt = -1, -1, -1, -1
	for i, delta := range deltas {
		if _, ok := delta["reasoning_content"]; ok && reasoningAt < 0 {
			reasoningAt = i
		}
		if _, ok := delta["content"]; ok && contentAt < 0 {
			contentAt = i
		}
		if _, ok := delta["refusal"]; ok && refusalAt < 0 {
			refusalAt = i
		}
		if _, ok := delta["annotations"]; ok && annotationsAt < 0 {
			annotationsAt = i
		}
	}
	if reasoningAt < 0 {
		t.Fatal("buffered SSE lost reasoning_content")
	}
	if contentAt < 0 {
		t.Fatal("buffered SSE lost content")
	}
	if refusalAt < 0 {
		t.Fatal("buffered SSE lost refusal")
	}
	if annotationsAt < 0 {
		t.Fatal("buffered SSE lost annotations")
	}
	if reasoningAt > contentAt {
		t.Fatalf("reasoning_content delta must precede content: reasoning=%d content=%d", reasoningAt, contentAt)
	}
	contentCount := 0
	for _, delta := range deltas {
		if _, ok := delta["content"]; ok {
			contentCount++
		}
	}
	if contentCount != 1 {
		t.Fatalf("content duplicated: %d content deltas", contentCount)
	}
}

func TestR1220_BufferedOllamaNDJSONKeepsThinking(t *testing.T) {
	raw := []byte(`{
		"model":"m",
		"created_at":"2026-12-28T00:00:00Z",
		"message":{"role":"assistant","thinking":"план","content":"ответ"},
		"done":true,
		"done_reason":"stop"
	}`)
	rec := httptest.NewRecorder()
	synthesizeOllamaChatNDJSON(rec, raw, "m", http.StatusOK)
	lines := strings.Split(strings.TrimSpace(rec.Body.String()), "\n")
	if len(lines) < 1 {
		t.Fatal("empty NDJSON response")
	}
	var first struct {
		Message map[string]interface{} `json:"message"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("invalid first NDJSON line %q: %v", lines[0], err)
	}
	if first.Message == nil || first.Message["thinking"] != "план" {
		t.Fatalf("Ollama buffered path lost thinking: %+v", first.Message)
	}
	if first.Message["content"] != "ответ" {
		t.Fatalf("Ollama buffered path lost content: %+v", first.Message)
	}
}

func TestR1220_BufferedSSEKeepsReasoningWithToolCalls(t *testing.T) {
	raw := []byte(`{
		"id":"chatcmpl-r1220-tool",
		"model":"m",
		"created":1700000000,
		"choices":[{
			"index":0,
			"message":{
				"role":"assistant",
				"reasoning_content":"нужен инструмент",
				"tool_calls":[{
					"id":"call_1",
					"type":"function",
					"function":{"name":"read","arguments":"{\"path\":\"a.txt\"}"}
				}]
			},
			"finish_reason":"tool_calls"
		}]
	}`)
	rec := httptest.NewRecorder()
	synthesizeChatSSE(rec, raw, "m", http.StatusOK)
	deltas := sseDeltasR1220(t, rec.Body.String())

	var sawReasoning, sawToolCalls bool
	for _, delta := range deltas {
		if _, ok := delta["reasoning_content"]; ok {
			sawReasoning = true
		}
		if _, ok := delta["tool_calls"]; ok {
			sawToolCalls = true
		}
	}
	if !sawReasoning {
		t.Fatal("buffered SSE with tool_calls lost reasoning_content")
	}
	if !sawToolCalls {
		t.Fatal("buffered SSE lost tool_calls")
	}
}
