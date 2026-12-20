package main

import (
	"encoding/json"
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func testToolR1049(name, params string) openAITool {
	return openAITool{Type: "function", Function: openAIFunction{Name: name, Parameters: json.RawMessage(params)}}
}

func TestR1049StrictPolicyUsesAvailableFileTool(t *testing.T) {
	tools := []openAITool{
		testToolR1049("editor", `{"type":"object","properties":{"path":{"type":"string"},"new_text":{"type":"string"}}}`),
		testToolR1049("run_commands", `{"type":"object","properties":{"commands":{"type":"array"}}}`),
	}
	policy := assistantStrictPolicyR1049(tools)
	if !strings.Contains(policy, "editor") || !strings.Contains(policy, "run_commands") {
		t.Fatalf("policy must mention declared tools: %q", policy)
	}
	if strings.Contains(policy, "write_file") {
		t.Fatalf("policy mentions undeclared write_file: %q", policy)
	}
}

func TestR1049StrictPolicyAdaptsToSimilarTool(t *testing.T) {
	tools := []openAITool{
		testToolR1049("write_file", `{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}}}`),
		testToolR1049("bash", `{"type":"object","properties":{"command":{"type":"string"}}}`),
	}
	policy := assistantStrictPolicyR1049(tools)
	if !strings.Contains(policy, "write_file") || !strings.Contains(policy, "bash") {
		t.Fatalf("policy must use write_file/bash: %q", policy)
	}
	if strings.Contains(policy, "editor") {
		t.Fatalf("policy must not mention editor when absent: %q", policy)
	}
}

func TestR1049StrictPolicyShellOnly(t *testing.T) {
	tools := []openAITool{testToolR1049("run_commands", `{"type":"object","properties":{"commands":{"type":"array"}}}`)}
	policy := assistantStrictPolicyR1049(tools)
	if !strings.Contains(policy, "нет объявленного файлового инструмента") {
		t.Fatalf("shell-only policy should degrade safely: %q", policy)
	}
	if strings.Contains(policy, "editor") {
		t.Fatalf("shell-only policy must not mention editor: %q", policy)
	}
}

func TestR1049StrictPolicyNoToolsAndNoFileTools(t *testing.T) {
	if got := assistantStrictPolicyR1049(nil); got != "" {
		t.Fatalf("no tools policy = %q, want empty", got)
	}
	readOnly := []openAITool{testToolR1049("read_files", `{"type":"object","properties":{"path":{"type":"string"}}}`)}
	policy := assistantStrictPolicyR1049(readOnly)
	if strings.Contains(policy, "editor") || strings.Contains(policy, "run_commands") {
		t.Fatalf("read-only policy must not mention absent tools: %q", policy)
	}
	if !strings.Contains(policy, "нет инструмента изменения файлов") {
		t.Fatalf("read-only policy = %q", policy)
	}
}

func TestR1049StrictFlagInjectsSystemPrompt(t *testing.T) {
	system := "base"
	updated, policy := injectStrictAssistantPolicyR1049(system, []openAITool{testToolR1049("editor", `{}`)}, true)
	if policy == "" || !strings.Contains(updated, types.AssistantPolicyStrict) && !strings.Contains(updated, "СТРОГИЙ РЕЖИМ") {
		t.Fatalf("policy not injected: %q", updated)
	}
	if got, _ := injectStrictAssistantPolicyR1049(system, []openAITool{testToolR1049("editor", `{}`)}, false); got != system {
		t.Fatalf("strict=false changed system: %q", got)
	}
}
