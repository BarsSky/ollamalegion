// handlers_openai_stream_structured.go — R1127: structured OpenAI chat SSE.
//
// writeOpenAIChatStream (the legacy text parser) stays as fallback. When the
// active template produces a common_chat_session, this writer feeds every token
// through the same parser as /api/chat and emits content / reasoning_content /
// tool_calls from the parser's channels.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/pkg/logger"
)

// writeOpenAIStructuredChatStreamR1127 returns false before writing headers if
// the structural parser is unavailable; the caller then runs the legacy writer.
func writeOpenAIStructuredChatStreamR1127(
	w http.ResponseWriter,
	r *http.Request,
	modelName, prompt string,
	params bridge.GenerationParams,
	includeUsage bool,
	tools []openAITool,
	noThinkingPrompt string,
	msgs []chatMessage,
	enableThinking bool,
) bool {
	if err := clampNPredictToFitContext(modelName, prompt, &params); err != nil {
		var perr *PromptExceedsNCtxError
		if errors.As(err, &perr) {
			writePromptExceedsNCtxResponse(w, perr)
		} else {
			writeError(w, http.StatusInternalServerError, err.Error())
		}
		return true
	}

	run := &toolsStreamRun{
		modelName:     modelName,
		prompt:        prompt,
		parseMsgs:     msgs,
		parseSurface:  "/v1/chat/completions",
		r:             r,
		streamContent: true,
	}
	if len(tools) > 0 {
		if encoded, err := json.Marshal(tools); err == nil {
			run.parseToolsJSON = string(encoded)
		}
	}
	if !run.requestParseR867(prompt, enableThinking) {
		return false
	}
	defer func() {
		if run.parseSess != nil {
			run.parseSess.Close()
			run.parseSess = nil
		}
	}()

	sw, ok := newStreamWriterR493(w, r, "writeOpenAIStructuredChatStreamR1127", modelName, "text/event-stream")
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming not supported")
		return true
	}
	sw.WriteHeader(http.StatusOK)
	prefillStartTime := time.Now()
	sw.Writef(": prefill_started_at=%s\n\n", prefillStartTime.Format(time.RFC3339Nano))
	sw.Flush()

	ctx := r.Context()
	chatID := fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	created := time.Now().Unix()
	var streamErr error
	defer func() {
		recordLastPromptFromErrorWithContext(modelName, "/v1/chat/completions", prompt, &params, len(tools) > 0, streamErr, r)
	}()

	stopCh := make(chan struct{})
	var keepaliveWG sync.WaitGroup
	keepaliveInterval := getHeartbeatInterval(15 * time.Second)
	keepaliveWG.Add(1)
	go func() {
		defer keepaliveWG.Done()
		ticker := time.NewTicker(keepaliveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopCh:
				return
			case <-ticker.C:
				if !sw.Writef(": keepalive\n\n") || !sw.Flush() {
					return
				}
			}
		}
	}()
	defer func() {
		close(stopCh)
		keepaliveWG.Wait()
	}()

	writeDelta := func(delta map[string]interface{}) bool {
		if sw.IsBroken() {
			return false
		}
		chunk := map[string]interface{}{
			"id":      chatID,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   modelName,
			"choices": []map[string]interface{}{{
				"index":         0,
				"delta":         delta,
				"finish_reason": nil,
			}},
		}
		data, _ := json.Marshal(chunk)
		if !sw.Writef("data: %s\n\n", data) {
			return false
		}
		return sw.Flush()
	}

	var outputBuf strings.Builder
	var rsSentHeader bool
	var clientBroken bool
	var reasoningAutoSeen bool
	toolsActive := len(tools) > 0 && toolsStreamContentEnabled()
	var contentHold toolsContentHoldR764

	sendHeader := func() bool {
		if rsSentHeader {
			return true
		}
		rsSentHeader = true
		return writeDelta(map[string]interface{}{"role": "assistant"})
	}

	run.emitThinkingDelta = func(delta string) {
		delta = strings.ReplaceAll(delta, `\\n`, "\n")
		delta = sanitizeStreamText(delta)
		if delta == "" {
			return
		}
		if !reasoningAutoSeen {
			reasoningAutoSeen = true
			if backend != nil && backend.AutoEnableReasoning(modelName) {
				logger.Get().Warnw("reasoning auto-detected mid-stream",
					"handler", "writeOpenAIStructuredChatStreamR1127", "model", modelName)
			}
		}
		if !sendHeader() || !writeDelta(map[string]interface{}{"reasoning_content": delta}) {
			clientBroken = true
		}
	}
	run.emitContentDelta = func(delta string) {
		delta = strings.ReplaceAll(delta, `\\n`, "\n")
		delta = sanitizeStreamText(delta)
		if delta == "" {
			return
		}
		for _, part := range contentHold.admit(delta, toolsActive) {
			if part == "" {
				continue
			}
			if !sendHeader() || !writeDelta(map[string]interface{}{"content": part}) {
				clientBroken = true
				return
			}
		}
	}

	callback := func(token string) bool {
		if clientBroken || sw.IsBroken() {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		default:
		}
		outputBuf.WriteString(token)
		run.feedParseR867(token)
		sw.IncTokens(1)
		return !clientBroken && !sw.IsBroken()
	}

	currentPrompt := prompt
	lastPromptUsed := prompt
	var fullOutput string
	var finalChunk bridge.ChatParseChunk
	for attempt := 0; attempt < 2; attempt++ {
		outputBuf.Reset()
		contentHold = toolsContentHoldR764{}
		streamErr = generateStreamWithRamFallback(ctx, modelName, currentPrompt, params, callback, false)
		if streamErr != nil {
			maybeRestartOnMemorySlotError(streamErr, modelName)
			writeOpenAIStreamErrorR1127(sw, modelName, chatID, created, streamErr)
			return true
		}
		finalChunk, _ = run.finishParseR867()
		fullOutput = outputBuf.String()
		lastPromptUsed = currentPrompt

		if attempt == 0 && noThinkingPrompt != "" &&
			shouldRetryWithoutThinkingR783(true, prompt, fullOutput, noThinkingPrompt) &&
			len(finalChunk.ToolCalls) == 0 &&
			strings.TrimSpace(finalChunk.Content) == "" &&
			parseToolCallsForRequest(fullOutput, tools) == nil {
			logger.Get().Warnw("writeOpenAIStructuredChatStream: reasoning spent the whole budget — retrying with thinking disabled (R783)",
				"model", modelName,
				"attempt1_len", len(fullOutput),
				"reasoning_chars", reasoningCharsRawR394(fullOutput))
			if !run.requestParseR867(noThinkingPrompt, false) {
				break
			}
			currentPrompt = noThinkingPrompt
			continue
		}
		break
	}

	// Finalize visible content and tool calls from the last parse chunk.
	toolCalls := chatParseToolCallsWithSchemaR887(finalChunk.ToolCalls, tools)
	if len(tools) > 0 {
		if recovered, used := preferCompleteRawToolCallsR1048(fullOutput, toolCalls, tools); used {
			toolCalls = recovered
		}
	}
	if len(toolCalls) > 0 {
		if violations := toolCallViolationsR1067(toolCalls, tools); len(violations) > 0 {
			logger.Get().Warnw("tool args invalid — explicit error (stream /v1)",
				"model", modelName, "violations", truncateForLog(strings.Join(violations, "; "), 300))
			writeOpenAIToolSchemaErrorChunkR1067(sw, modelName, chatID, created, violations)
			return true
		}
	}

	// Flush the content hold tail. The structural parser has already separated
	// valid calls; the hold protects an unclosed/unrecognised call from leaking.
	for _, part := range contentHold.flush() {
		if part == "" {
			continue
		}
		if !sendHeader() || !writeDelta(map[string]interface{}{"content": part}) {
			clientBroken = true
			break
		}
	}

	if len(toolCalls) == 0 && strings.TrimSpace(cleanFinalContent(fullOutput)) == "" {
		writeOpenAIErrorChunkR1127(sw, modelName, chatID, created, "model produced an empty response (inference succeeded but output is empty).", "error")
		return true
	}
	if len(toolCalls) == 0 && strings.TrimSpace(finalChunk.Content) == "" && strings.TrimSpace(cleanFinalContent(fullOutput)) != "" {
		// Parser produced no visible content although raw text existed; be
		// honest about an empty parsed answer rather than inventing text.
		writeOpenAIErrorChunkR1127(sw, modelName, chatID, created, "model produced no visible content after parsing", "error")
		return true
	}

	generatedTokens := countTokensSafe(modelName, fullOutput)
	truncated := toolsBudgetExhaustedR394(params.NPredict, generatedTokens)
	finishReason := "stop"
	finalDelta := map[string]interface{}{"role": "assistant", "content": nil}
	if len(toolCalls) > 0 {
		finalDelta["tool_calls"] = indexedToolCalls(toolCalls)
		finishReason = "tool_calls"
	} else if truncated {
		finishReason = "length"
	}
	stopDelta, _ := json.Marshal(map[string]interface{}{
		"id":      chatID,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   modelName,
		"choices": []map[string]interface{}{{
			"index":         0,
			"delta":         finalDelta,
			"finish_reason": finishReason,
		}},
	})
	sw.Writef("data: %s\n\n", stopDelta)
	if includeUsage {
		completionText := fullOutput
		if len(toolCalls) > 0 {
			completionText = serializeToolCallsForUsage(indexedToolCalls(toolCalls))
		}
		writeOpenAIUsageChunk(sw, chatID, created, modelName, lastPromptUsed, completionText, true)
	}
	sw.Writef("data: [DONE]\n\n")
	sw.Flush()
	return true
}

// writeOpenAIStreamErrorR1127 is the stream-level error path (headers are
// already sent). It mirrors the legacy writer's OpenAI error frames.
func writeOpenAIStreamErrorR1127(sw *safeStreamWriter, modelName, chatID string, created int64, streamErr error) {
	if errors.Is(streamErr, bridge.ErrAborted) {
		chunk := map[string]interface{}{
			"id":      chatID,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   modelName,
			"choices": []map[string]interface{}{{
				"index":         0,
				"delta":         map[string]string{},
				"finish_reason": "stop",
			}},
			"cancelled": true,
		}
		data, _ := json.Marshal(chunk)
		sw.Writef("data: %s\n\n", data)
		sw.Writef("data: [DONE]\n\n")
		sw.Flush()
		return
	}
	if rdtErr, ok := streamErr.(*ReloadDisabledForToolsError); ok {
		writeOpenAIErrorChunkR1127(sw, modelName, chatID, created, rdtErr.Error(), "tools_reload_disabled")
		return
	}
	if rllErr, ok := streamErr.(*ReloadLoopLimitError); ok {
		writeOpenAIErrorChunkR1127(sw, modelName, chatID, created, rllErr.Error(), "reload_loop_limit")
		return
	}
	writeOpenAIErrorChunkR1127(sw, modelName, chatID, created, streamErr.Error(), "error")
}

func writeOpenAIErrorChunkR1127(sw *safeStreamWriter, modelName, chatID string, created int64, message, code string) {
	chunk := map[string]interface{}{
		"id":      chatID,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   modelName,
		"choices": []map[string]interface{}{{
			"index":         0,
			"delta":         map[string]string{},
			"finish_reason": "error",
		}},
		"error": message,
	}
	if code != "" && code != "error" {
		chunk["code"] = code
	}
	data, _ := json.Marshal(chunk)
	sw.Writef("data: %s\n\n", data)
	sw.Writef("data: [DONE]\n\n")
	sw.Flush()
}
