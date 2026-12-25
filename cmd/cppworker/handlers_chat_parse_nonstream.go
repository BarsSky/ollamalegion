// handlers_chat_parse_nonstream.go — R1126: structural parser for non-stream
// chat responses, shared by /api/chat and /v1/chat/completions.
//
// The streaming tools path already uses llama.cpp's common_chat_session. Until
// R1126 the non-stream paths still guessed content/reasoning/tool_calls with
// the legacy text parsers. This helper opens the same template-driven session,
// feeds the complete generated output with isFinal=true, and returns the
// parser's channels. If the parser is unavailable/mismatched it returns
// used=false and the caller keeps its legacy fallback.
package main

import (
	"encoding/json"
	"net/http"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/pkg/logger"
)

type nonStreamParseR1126 struct {
	reasoning string
	content   string
	calls     []openAIToolCall
	used      bool
}

// parseNonStreamChatR1126 opens the structured session under the same rules as
// the streaming tools path (chat parse switch, template auto-parser, generation
// prompt suffix, tools/reasoning support) and feeds the complete output.
func parseNonStreamChatR1126(
	modelName, prompt, raw string,
	tools []openAITool,
	msgs []chatMessage,
	enableThinking bool,
	surface string,
	r *http.Request,
) nonStreamParseR1126 {
	if !chatParseEnabledR867() {
		return nonStreamParseR1126{}
	}
	run := &toolsStreamRun{
		modelName:    modelName,
		parseMsgs:    msgs,
		parseSurface: surface,
		r:            r,
	}
	if len(tools) > 0 {
		if encoded, err := json.Marshal(tools); err == nil {
			run.parseToolsJSON = string(encoded)
		}
	}
	if !run.requestParseR867(prompt, enableThinking) {
		return nonStreamParseR1126{}
	}
	return feedNonStreamParseR1126(run.parseSess, raw, tools)
}

// feedNonStreamParseR1126 is split out so a fake session can verify the
// channel mapping without a loaded model.
func feedNonStreamParseR1126(
	sess chatParseSessionR867, raw string, tools []openAITool,
) nonStreamParseR1126 {
	if sess == nil {
		return nonStreamParseR1126{}
	}
	chunk, err := sess.Feed(raw, true)
	sess.Close()
	if err != nil {
		logger.Get().Warnw("R1126: non-stream structural parse failed; using legacy fallback",
			"error", err)
		return nonStreamParseR1126{}
	}
	return nonStreamParseR1126{
		reasoning: chunk.ReasoningContent,
		content:   chunk.Content,
		calls:     chatParseToolCallsWithSchemaR887(chunk.ToolCalls, tools),
		used:      true,
	}
}

// Compile-time assurance that the bridge session satisfies the worker's small
// parser interface; the concrete type is returned by backend.NewChatParseSession.
var _ chatParseSessionR867 = (*bridge.ChatParseSession)(nil)
