//go:build llama_stub

// loop_guard_session_r1064_test.go — L1 decisions D-L1-1/D-L1-2:
// R776 is output-aware and session-scoped; identical args with changing last
// two results are polling, not a loop.

package main

import (
	"net/http/httptest"
	"testing"
)

func TestR1064_R776SessionScope(t *testing.T) {
	resetToolLoopR776("m-session")
	t.Cleanup(func() { resetToolLoopR776("m-session") })
	call := loopCall(t, "read_files", `{"path":"/a.txt"}`)

	if kept, sig, _, _ := applyToolLoopGuardWithPolicyForRequestR1064(
		"m-session", "sess-a", []ollamaToolCall{call}, "on", 1, nil); len(kept) != 1 || sig != "" {
		t.Fatalf("session A first call: kept=%d sig=%q", len(kept), sig)
	}
	if kept, sig, count, _ := applyToolLoopGuardWithPolicyForRequestR1064(
		"m-session", "sess-a", []ollamaToolCall{call}, "on", 1, nil); len(kept) != 0 || sig == "" || count != 1 {
		t.Fatalf("session A second call must trip: kept=%d sig=%q count=%d", len(kept), sig, count)
	}
	if kept, sig, _, _ := applyToolLoopGuardWithPolicyForRequestR1064(
		"m-session", "sess-b", []ollamaToolCall{call}, "on", 1, nil); len(kept) != 1 || sig != "" {
		t.Fatalf("session B must be independent: kept=%d sig=%q", len(kept), sig)
	}
}

func TestR1064_R776PollingResetsCounterAndStableTailCountsAgain(t *testing.T) {
	resetToolLoopR776("m-poll")
	t.Cleanup(func() { resetToolLoopR776("m-poll") })
	call := loopCall(t, "run_commands", `{"command":"status"}`)
	polling := []chatMessage{
		{Role: "assistant", ToolCalls: []ollamaToolCall{call}},
		{Role: "tool", ToolName: "run_commands", Content: `[{"result":"running"}]`},
		{Role: "assistant", ToolCalls: []ollamaToolCall{call}},
		{Role: "tool", ToolName: "run_commands", Content: `[{"result":"done"}]`},
	}
	stable := []chatMessage{
		{Role: "assistant", ToolCalls: []ollamaToolCall{call}},
		{Role: "tool", ToolName: "run_commands", Content: `[{"result":"done"}]`},
		{Role: "assistant", ToolCalls: []ollamaToolCall{call}},
		{Role: "tool", ToolName: "run_commands", Content: `[{"result":"done"}]`},
	}

	// Seed a tripped delivery count, then present a polling history. R776
	// must deliver and reset the counter instead of blocking.
	if kept, sig, _, _ := applyToolLoopGuardWithPolicyForRequestR1064(
		"m-poll", "s", []ollamaToolCall{call}, "on", 1, nil); len(kept) != 1 || sig != "" {
		t.Fatalf("seed call: kept=%d sig=%q", len(kept), sig)
	}
	if kept, sig, _, _ := applyToolLoopGuardWithPolicyForRequestR1064(
		"m-poll", "s", []ollamaToolCall{call}, "on", 1, polling); len(kept) != 1 || sig != "" {
		t.Fatalf("polling must not be blocked: kept=%d sig=%q", len(kept), sig)
	}
	// Once the tail stabilizes, the reset counter starts again and trips on
	// the next over-limit call.
	if kept, sig, _, _ := applyToolLoopGuardWithPolicyForRequestR1064(
		"m-poll", "s", []ollamaToolCall{call}, "on", 1, stable); len(kept) != 1 || sig != "" {
		t.Fatalf("first stable call: kept=%d sig=%q", len(kept), sig)
	}
	if kept, sig, count, _ := applyToolLoopGuardWithPolicyForRequestR1064(
		"m-poll", "s", []ollamaToolCall{call}, "on", 1, stable); len(kept) != 0 || sig == "" || count != 1 {
		t.Fatalf("second stable call must trip: kept=%d sig=%q count=%d", len(kept), sig, count)
	}
}

func TestR1064_LoopSessionKeyFromHeader(t *testing.T) {
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.Header.Set("X-Session-ID", "  sess-1  ")
	if got := loopSessionKeyForRequestR1064(r); got != "sess-1" {
		t.Fatalf("session key=%q, want sess-1", got)
	}
}
