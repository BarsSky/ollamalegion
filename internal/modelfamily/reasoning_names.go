// reasoning_names.go — R1126: legacy name-based reasoning defaults as data.
//
// R1124 removed the env list CPPWORKER_REASONING_ARCHS, but the worker still
// carried a hardcoded fragment list for names that are not yet covered by a
// concrete family module. The list is model data, not worker logic, so it lives
// here. New families must declare Capabilities.ReasoningDefault; this file is
// only the compatibility fallback for existing names and suffixes.
package modelfamily

import "strings"

// reasoningNameFragments is the former cmd/cppworker.ReasoningArchPrefixes
// data. Matching is case-insensitive substring matching; entries are fragments,
// not necessarily prefixes (for example "-thinking" and "qwen3.8").
var reasoningNameFragments = []string{
	"qwen3.5", "qwen3.6", "qwen3.5moe", "qwen35moe", "qwen35",
	"qwen3.8", "qwen38",
	"qwen4", "qwen4exp",
	"qwen3moe", "qwen3-thinking", "qwen3_thinking",
	"deepseek-r1", "deepseek_r1", "deepseekr1",
	"kimi-k2", "kimi_k2", "kimik2",
	"gemma4", "gemma-4",
	"seed-oss", "seedoss",
	"apriel",
	"smallthinker",
	"step3.5", "step-3.5",
	// Separator-anchored suffix forms: "qwen3-32b-thinking" matches
	// "-thinking"; "llama-3.1-8b" does not match; "my-thinking-model" does.
	"-thinking", ":thinking", "_thinking", "/thinking", ".thinking",
	"-reasoning", ":reasoning",
	"-r1", "_r1",
	"-instruct-r1",
}

// ReasoningNameFragments returns a copy of the compatibility name fragments.
// Callers use it for diagnostics; capability decisions should use
// IsReasoningName or, preferably, CapabilitiesFor(...).ReasoningDefault.
func ReasoningNameFragments() []string {
	return append([]string(nil), reasoningNameFragments...)
}

// IsReasoningName reports whether the model name matches the legacy reasoning
// compatibility data. Behavior is identical to the pre-R1126 worker fallback.
func IsReasoningName(modelName string) bool {
	if modelName == "" {
		return false
	}
	lower := strings.ToLower(modelName)
	for _, fragment := range reasoningNameFragments {
		if strings.Contains(lower, strings.ToLower(fragment)) {
			return true
		}
	}
	return false
}
