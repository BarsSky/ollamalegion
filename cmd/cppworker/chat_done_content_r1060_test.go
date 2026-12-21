package main

import (
	"strings"
	"testing"
)

// R1060: Ollama provider in Cline closes the text part on a done:true chunk
// before it processes message.content. If the worker already streamed text
// deltas and leaves a non-empty content tail in the done chunk, Cline receives
// a text-delta after text-end and reports "text part <id> not found".
func TestR1060_FinalDoneContentAfterDeltasBecomesDelta(t *testing.T) {
	finalChunk := map[string]interface{}{
		"done": true,
		"message": map[string]interface{}{
			"role":    "assistant",
			"content": "хвост ответа",
		},
	}
	var emitted []string
	if !finalDoneContentAsDeltaR1060(finalChunk, 10, func(s string) { emitted = append(emitted, s) }) {
		t.Fatal("final content after streamed deltas was not moved to a delta")
	}
	msg := finalChunk["message"].(map[string]interface{})
	if got, _ := msg["content"].(string); got != "" {
		t.Fatalf("done content = %q, want empty", got)
	}
	if got := strings.Join(emitted, ""); got != "хвост ответа" {
		t.Fatalf("emitted delta = %q, want %q", got, "хвост ответа")
	}
}

func TestR1060_DoneContentWithoutDeltasStaysInDone(t *testing.T) {
	finalChunk := map[string]interface{}{
		"done": true,
		"message": map[string]interface{}{
			"role":    "assistant",
			"content": "весь ответ",
		},
	}
	var emitted []string
	if finalDoneContentAsDeltaR1060(finalChunk, 0, func(s string) { emitted = append(emitted, s) }) {
		t.Fatal("done content was moved although no deltas were sent")
	}
	msg := finalChunk["message"].(map[string]interface{})
	if got, _ := msg["content"].(string); got != "весь ответ" {
		t.Fatalf("done content = %q, want %q", got, "весь ответ")
	}
	if len(emitted) != 0 {
		t.Fatalf("unexpected emitted deltas: %q", emitted)
	}
}
