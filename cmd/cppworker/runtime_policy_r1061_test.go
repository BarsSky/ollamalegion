package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func policyRequestR1061(p types.RuntimePolicy) *http.Request {
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.Header.Set(types.RuntimePolicyHeader, types.EncodeRuntimePolicyHeader(p))
	return r
}

func TestR1061ToolLoopPolicyHeaderOverridesEnv(t *testing.T) {
	t.Setenv("CPPWORKER_TOOL_LOOP_LIMIT", "2")
	limit := 5
	r := policyRequestR1061(types.RuntimePolicy{
		ToolLoopGuard: &types.ToolLoopGuardPolicy{Mode: types.ToolLoopGuardModeShadow, Limit: &limit},
	})
	mode, gotLimit := runtimeToolLoopPolicyForRequestR1061(r)
	if mode != types.ToolLoopGuardModeShadow || gotLimit != 5 {
		t.Fatalf("mode=%q limit=%d, want shadow/5", mode, gotLimit)
	}

	off := policyRequestR1061(types.RuntimePolicy{
		ToolLoopGuard: &types.ToolLoopGuardPolicy{Mode: types.ToolLoopGuardModeOff},
	})
	if mode, _ := runtimeToolLoopPolicyForRequestR1061(off); mode != types.ToolLoopGuardModeOff {
		t.Fatalf("policy off ignored, mode=%q", mode)
	}
}

func TestR1061ToolLoopPolicyFallsBackToEnv(t *testing.T) {
	t.Setenv("CPPWORKER_TOOL_LOOP_LIMIT", "2")
	mode, limit := runtimeToolLoopPolicyForRequestR1061(httptest.NewRequest("POST", "/api/chat", nil))
	if mode != types.ToolLoopGuardModeOn || limit != 2 {
		t.Fatalf("env fallback mode=%q limit=%d, want on/2", mode, limit)
	}
	t.Setenv("CPPWORKER_TOOL_LOOP_LIMIT", "0")
	mode, _ = runtimeToolLoopPolicyForRequestR1061(httptest.NewRequest("POST", "/api/chat", nil))
	if mode != types.ToolLoopGuardModeOff {
		t.Fatalf("env limit 0 mode=%q, want off", mode)
	}
}

func TestR1061ClientGuidancePolicyOverridesEnv(t *testing.T) {
	t.Setenv("CPPWORKER_CLIENT_TOOL_GUIDANCE", "0")
	if clientToolGuidanceEnabledForPolicyR1061("") {
		t.Fatal("env off fallback must stay off")
	}
	if !clientToolGuidanceEnabledForPolicyR1061("on") {
		t.Fatal("explicit on must override env off")
	}
	t.Setenv("CPPWORKER_CLIENT_TOOL_GUIDANCE", "1")
	if clientToolGuidanceEnabledForPolicyR1061("off") {
		t.Fatal("explicit off must override env on")
	}
}

func TestR1061ClientGuidanceHintPolicyOverridesEnv(t *testing.T) {
	t.Setenv("CPPWORKER_CLIENT_TOOL_GUIDANCE", "1")
	msgs := []chatMessage{
		{Role: "assistant", ToolCalls: []ollamaToolCall{{Function: ollamaToolCallFunction{Name: "run_commands"}}}},
		toolResultR859("run_commands", "[Command exited with code 1]"),
	}
	if hint := clientToolGuidanceHintWithPolicyR1061(msgs, "off"); hint != "" {
		t.Fatalf("explicit off still injected guidance: %q", hint)
	}
	t.Setenv("CPPWORKER_CLIENT_TOOL_GUIDANCE", "0")
	if hint := clientToolGuidanceHintWithPolicyR1061(msgs, "on"); hint == "" {
		t.Fatal("explicit on did not inject guidance")
	}
}

func TestR1061ToolLoopShadowDoesNotBlockCalls(t *testing.T) {
	model := "r1061-shadow-model"
	resetToolLoopR776(model)
	call := ollamaToolCall{Function: ollamaToolCallFunction{
		Name:      "run_commands",
		Arguments: json.RawMessage(`{"commands":["dir"]}`),
	}}
	_, trip1, _, _ := applyToolLoopGuardWithPolicyR1061(model, []ollamaToolCall{call}, types.ToolLoopGuardModeShadow, 2)
	if trip1 != "" {
		t.Fatalf("unexpected trip on first call: %s", trip1)
	}
	_, trip2, _, _ := applyToolLoopGuardWithPolicyR1061(model, []ollamaToolCall{call}, types.ToolLoopGuardModeShadow, 2)
	if trip2 != "" {
		t.Fatalf("unexpected trip on second delivered call: %s", trip2)
	}
	kept, trip3, _, shadow := applyToolLoopGuardWithPolicyR1061(model, []ollamaToolCall{call}, types.ToolLoopGuardModeShadow, 2)
	if trip3 == "" || !shadow || len(kept) != 1 {
		t.Fatalf("shadow result: kept=%d trip=%q shadow=%v", len(kept), trip3, shadow)
	}
}
