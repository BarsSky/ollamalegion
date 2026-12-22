//go:build llama_stub

package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR1099AgentHintHeaderDecode(t *testing.T) {
	r := httptest.NewRequest("POST", "/api/chat", nil)
	raw := types.EncodeAdapterHintHeader(types.AdapterHint{
		Agent: types.AdapterAgentCline, StrictAssistant: "Cline/PowerShell hint",
	})
	r.Header.Set(types.AdapterHintHeader, raw)
	if got := agentHintFromRequestR1099(r); got != "Cline/PowerShell hint" {
		t.Fatalf("decoded hint = %q", got)
	}
	r.Header.Set(types.AdapterHintHeader, "not-base64!")
	if got := agentHintFromRequestR1099(r); got != "" {
		t.Fatalf("invalid hint accepted: %q", got)
	}
}

func TestR1099AdapterHintOnlyForStrictToolRequests(t *testing.T) {
	tools := []openAITool{testToolR1049("editor", `{}`)}
	if got := assistantAdapterHintForOptionsR1099(chatPromptOptions{
		AgentHint: "hint", StrictAssistant: true, Tools: tools,
	}); got != "hint" {
		t.Fatalf("strict tools hint = %q", got)
	}
	if got := assistantAdapterHintForOptionsR1099(chatPromptOptions{
		AgentHint: "hint", StrictAssistant: false, Tools: tools,
	}); got != "" {
		t.Fatalf("non-strict hint leaked: %q", got)
	}
	if got := assistantAdapterHintForOptionsR1099(chatPromptOptions{
		AgentHint: "hint", StrictAssistant: true,
	}); got != "" {
		t.Fatalf("tool-less hint leaked: %q", got)
	}
}

func TestR1099StrictPromptIncludesAdapterHint(t *testing.T) {
	t.Setenv("CPPWORKER_TEMPLATE_TOOLS", "prompt")
	msgs := []chatMessage{{Role: "user", Content: "Write app.py"}}
	tools := []openAITool{testToolR1049("editor", `{"type":"object","properties":{"path":{"type":"string"},"new_text":{"type":"string"}}}`)}
	prompt, err := buildChatPromptWithOptions(msgs, "gemma-4-test", chatPromptOptions{
		Tools: tools, StrictAssistant: true, AgentHint: "ADAPTER-HINT-R1099",
	})
	if err != nil {
		t.Fatalf("build prompt: %v", err)
	}
	if !strings.Contains(prompt, "ADAPTER-HINT-R1099") {
		t.Fatalf("adapter hint did not reach strict prompt:\n%s", prompt)
	}
	if !strings.Contains(prompt, "СТРОГИЙ РЕЖИМ ПОМОЩНИКА") {
		t.Fatalf("R1049 strict policy disappeared:\n%s", prompt)
	}
	plain, err := buildChatPromptWithOptions(msgs, "gemma-4-test", chatPromptOptions{
		Tools: tools, StrictAssistant: false, AgentHint: "ADAPTER-HINT-R1099",
	})
	if err != nil {
		t.Fatalf("build plain prompt: %v", err)
	}
	if strings.Contains(plain, "ADAPTER-HINT-R1099") {
		t.Fatalf("adapter hint leaked into non-strict prompt:\n%s", plain)
	}
}

func TestR1049CorePolicyHasNoClineShellSyntax(t *testing.T) {
	tools := []openAITool{
		testToolR1049("editor", `{"type":"object","properties":{"path":{"type":"string"},"new_text":{"type":"string"}}}`),
		testToolR1049("run_commands", `{"type":"object","properties":{"commands":{"type":"array"}}}`),
	}
	policy := assistantStrictPolicyR1049(tools)
	if strings.Contains(policy, "here-string") || strings.Contains(policy, "python -c") {
		t.Fatalf("Cline/PowerShell specificity leaked into core R1049: %q", policy)
	}
	if !strings.Contains(policy, "editor") || !strings.Contains(policy, "run_commands") {
		t.Fatalf("capability policy lost declared tools: %q", policy)
	}
}
