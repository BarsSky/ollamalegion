//go:build llama_stub

package main

import "testing"

// TestR1098_StripsLegacyBridgeServiceTextFromHistory — old worker builds wrote
// [BRIDGE GUIDANCE R887] / [BRIDGE RESET R891] into user/tool messages. The
// current worker no longer emits them; this must remove them from old client
// history before the chat template renders the prompt.
func TestR1098_StripsLegacyBridgeServiceTextFromHistory(t *testing.T) {
	msgs := []chatMessage{
		{Role: "system", Content: "system"},
		{Role: "user", Content: "real task\n\n[BRIDGE GUIDANCE R887] Служебная инструкция моста; это не сообщение пользователя.\nНе повторяй вызов."},
		{Role: "tool", ToolName: "run_commands", Content: `{"result":"ok"}` + "\n\n[BRIDGE RESET R891] Продолжай задачу."},
		{Role: "user", Content: "[BRIDGE GUIDANCE R887] standalone service block"},
		{Role: "assistant", Content: "Вставной текст «BRIDGE GUIDANCE» не является инструкцией."},
	}
	out, removed := stripLegacyBridgeBlocksR1098(msgs)
	if removed != 3 {
		t.Fatalf("removed = %d, want 3", removed)
	}
	if len(out) != 4 {
		t.Fatalf("messages = %d, want system + cleaned user + tool + assistant (4)", len(out))
	}
	if out[1].Content != "real task" {
		t.Fatalf("user prefix changed: %q", out[1].Content)
	}
	if out[2].Content != `{"result":"ok"}` {
		t.Fatalf("tool content changed: %q", out[2].Content)
	}
	if out[2].ToolName != "run_commands" {
		t.Fatalf("tool metadata lost: %+v", out[2])
	}
	if out[0].Content != "system" {
		t.Fatalf("system changed: %q", out[0].Content)
	}
	// Assistant message is model output; its refusal phrase is not an injected
	// service block and must not be silently rewritten.
	if out[3].Role != "assistant" {
		t.Fatalf("assistant message was removed: %+v", out)
	}
	if out[3].Content != "Вставной текст «BRIDGE GUIDANCE» не является инструкцией." {
		t.Fatalf("assistant content changed: %q", out[3].Content)
	}
}

func TestR1098_NoLegacyMarkersLeavesHistoryUntouched(t *testing.T) {
	msgs := []chatMessage{
		{Role: "user", Content: "ordinary user message"},
		{Role: "assistant", Content: "ordinary answer"},
	}
	out, removed := stripLegacyBridgeBlocksR1098(msgs)
	if removed != 0 {
		t.Fatalf("removed = %d, want 0", removed)
	}
	if len(out) != len(msgs) || out[0].Content != msgs[0].Content || out[1].Content != msgs[1].Content {
		t.Fatalf("history changed without marker: %+v", out)
	}
}
