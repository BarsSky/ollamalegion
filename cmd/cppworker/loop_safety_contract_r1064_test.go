//go:build llama_stub

// loop_safety_contract_r1064_test.go — L1 conformance fixture for the
// loop-safety contract. It reproduces the residual second-stand pattern:
// two delivered identical successful calls + one synthetic R776 guard text.
// No behaviour is changed by this test; it pins the current cross-layer
// semantics until the open contract decisions are made.

package main

import (
	"strings"
	"testing"
)

func TestL1_SecondStandResidualPattern(t *testing.T) {
	args := `{"command":"Write-Output same"}`
	call := policyToolCallR890("run_commands", args)
	okResult := policySuccessResultR890()
	guardText := "Инструмент «run_commands» вызван с теми же аргументами 3 раза подряд; " +
		"следующая попытка остановлена. Результат не изменится, дальнейшие вызовы остановлены."
	msgs := []chatMessage{
		{Role: "system", Content: "system"},
		{Role: "user", Content: "task"},
		{Role: "assistant", ToolCalls: []ollamaToolCall{call}},
		{Role: "tool", ToolName: "run_commands", Content: okResult},
		{Role: "assistant", ToolCalls: []ollamaToolCall{call}},
		{Role: "tool", ToolName: "run_commands", Content: okResult},
		{Role: "assistant", Content: guardText},
		{Role: "user", Content: "[TASK RESUMPTION] Please continue where you left off."},
	}

	stats := analyzeHistoryR889(msgs)
	if stats.MaxRepeat != 2 || stats.MaxObservedRepeat != 2 || stats.GuardTexts != 1 {
		t.Fatalf("history stats: max_repeat=%d max_observed=%d guard_texts=%d, want 2/2/1",
			stats.MaxRepeat, stats.MaxObservedRepeat, stats.GuardTexts)
	}
	if d := detectLoopR898(msgs); d.Trip {
		t.Fatalf("R898 must not treat the two delivered pairs as a full-history cycle: %+v", d)
	}
	if d := classifyTurnPolicyR890(msgs); d.Action != actionCleanResetR890 {
		t.Fatalf("R890 action=%s reasons=%v, want clean_reset candidate", d.Action, d.Reasons)
	}

	repaired, hadTrip := repairLoopHistoryR887(msgs, "m")
	if !hadTrip {
		t.Fatal("R887 did not recognize the synthetic R776 guard text")
	}
	if len(commandPairsR887(repaired)) != 2 {
		t.Fatalf("R887 collapsed successful pairs: pairs=%d, want 2", len(commandPairsR887(repaired)))
	}
	for _, m := range repaired {
		if isLoopTripTextR887(m.Content) {
			t.Fatalf("synthetic R776 guard text remained in prompt history: %q", m.Content)
		}
		if strings.Contains(m.Content, "[BRIDGE GUIDANCE") || strings.Contains(m.Content, "Служебная инструкция моста") {
			t.Fatalf("R887 injected service text into prompt history: %q", m.Content)
		}
	}
}
