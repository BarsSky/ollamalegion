package main

import (
	"testing"

	"ollama-loadbalancer/c/bridge"
)

// R1126: non-stream chat maps the structured parser channels into the
// worker's response fields, including tool calls. The fake session verifies the
// mapping without a live model.
func TestFeedNonStreamParseR1126_MapsChannelsAndTools(t *testing.T) {
	tool := openAITool{
		Type: "function",
		Function: openAIFunction{
			Name: "get_weather",
		},
	}
	f := &fakeParseSessionR867{
		failAt: -1,
		chunks: []bridge.ChatParseChunk{{
			ReasoningContent: "think",
			Content:          "answer",
			ToolCalls: []bridge.ChatParseToolCall{{
				Name:      "get_weather",
				Arguments: `{"city":"Moscow"}`,
			}},
		}},
	}
	got := feedNonStreamParseR1126(f, "raw output", []openAITool{tool})
	if !got.used {
		t.Fatal("used=false, want true")
	}
	if got.reasoning != "think" || got.content != "answer" {
		t.Fatalf("channels = %q / %q, want think / answer", got.reasoning, got.content)
	}
	if len(got.calls) != 1 || got.calls[0].Function.Name != "get_weather" {
		t.Fatalf("calls = %#v, want one get_weather call", got.calls)
	}
	if !f.finaled {
		t.Fatal("session не получил isFinal=true")
	}
	if !f.closed {
		t.Fatal("session не закрыт после нестримового разбора")
	}
}

func TestFeedNonStreamParseR1126_ErrorFallsBack(t *testing.T) {
	f := &fakeParseSessionR867{failAt: 0}
	got := feedNonStreamParseR1126(f, "raw output", nil)
	if got.used {
		t.Fatal("used=true при ошибке парсера")
	}
	if !f.closed {
		t.Fatal("session не закрыт после ошибки")
	}
}
