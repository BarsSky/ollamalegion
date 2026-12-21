//go:build llama_stub

// prompt_channel_r1065_test.go — P1/R1065: bridge policy is injected into
// system only; client user messages and tool results stay byte-for-byte intact.

package main

import (
	"strings"
	"testing"
)

func TestR1065_SystemPolicyChannelOnly(t *testing.T) {
	policy := "POLICY-ONE"
	base := []chatMessage{
		{Role: "system", Content: "base system"},
		{Role: "user", Content: "task"},
		{Role: "tool", ToolName: "read_files", Content: `[{"result":"ok"}]`},
	}
	out, system := appendSystemPolicyR1065(base, "base system", policy)
	if !strings.Contains(system, policy) || !strings.Contains(out[0].Content, policy) {
		t.Fatalf("policy missing from system: system=%q out=%+v", system, out)
	}
	if out[1].Content != base[1].Content || out[2].Content != base[2].Content {
		t.Fatalf("client user/tool messages were modified: %+v", out)
	}
	out2, _ := appendSystemPolicyR1065(out, system, policy)
	if strings.Count(out2[0].Content, policy) != 1 {
		t.Fatalf("policy duplicated: %q", out2[0].Content)
	}
}

func TestR1065_SystemPolicyCreatesSystemBeforeUser(t *testing.T) {
	base := []chatMessage{{Role: "user", Content: "task"}}
	out, system := appendSystemPolicyR1065(base, "", "POLICY-NEW")
	if out[0].Role != "system" || !strings.Contains(out[0].Content, "POLICY-NEW") || !strings.Contains(system, "POLICY-NEW") {
		t.Fatalf("system policy not created in system channel: %+v", out)
	}
	if out[1].Role != "user" || out[1].Content != "task" {
		t.Fatalf("user message changed: %+v", out[1])
	}
}

func TestR1065_TurnGuardHintStaysInSystem(t *testing.T) {
	base := []chatMessage{
		{Role: "system", Content: "base system"},
		{Role: "assistant", Content: "Готово?"},
		{Role: "user", Content: "продолжи"},
	}
	out, system := injectTurnGuardHintR832(base, "base system", "m", true)
	if !strings.Contains(system, turnGuardHintR832) {
		t.Fatalf("R832 hint missing from system: %q", system)
	}
	if out[1].Role != "assistant" || out[1].Content != "Готово?" || out[2].Content != "продолжи" {
		t.Fatalf("non-system messages changed: %+v", out)
	}
}

func TestR1065_ToolRepairInstructionStaysInSystem(t *testing.T) {
	base := []chatMessage{
		{Role: "system", Content: "base system"},
		{Role: "user", Content: "task"},
	}
	out := appendToolRepairInstruction(base, []string{"tool: missing required field"})
	if !strings.Contains(out[0].Content, "missing required field") {
		t.Fatalf("repair instruction not in system: %+v", out)
	}
	if out[1].Content != "task" {
		t.Fatalf("user message changed: %+v", out[1])
	}
}
