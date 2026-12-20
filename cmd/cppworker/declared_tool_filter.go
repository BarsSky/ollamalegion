// declared_tool_filter.go — R428/R1057: a model-generated tool call whose name
// the client did not declare is not forwarded as tool_calls.
//
// R1057 correction. R428 previously renamed known writer-tool synonyms
// (for example write_file -> editor) and rewrote their arguments. That silently
// substituted tools and violated the canonical contract (tool definitions and
// arguments are client-owned; only protocol shape may change). R1057 removes
// all alias mapping; an undeclared call is dropped with an explicit warning so
// the client never receives a call it cannot execute.
package main

import "ollama-loadbalancer/pkg/logger"

// filterUndeclaredToolCalls — leave only calls whose exact name is declared by
// the client. Unknown names are dropped, never renamed or substituted.
func filterUndeclaredToolCalls(calls []openAIToolCall, tools []openAITool) []openAIToolCall {
	if len(calls) == 0 || len(tools) == 0 {
		return calls
	}
	declared := make(map[string]bool, len(tools))
	for _, t := range tools {
		if t.Function.Name != "" {
			declared[t.Function.Name] = true
		}
	}
	out := make([]openAIToolCall, 0, len(calls))
	for _, call := range calls {
		if declared[call.Function.Name] {
			out = append(out, call)
			continue
		}
		if logger.Get() != nil {
			logger.Get().Warnw("R1057: tool call dropped — name is not declared by the client",
				"name", call.Function.Name, "declared_count", len(declared))
		}
	}
	return out
}
