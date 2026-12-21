// image_tool_loop_ollama_stream_r1070.go — T1b/R1070: stream-compatible
// server-tool loop for native /api/chat.
//
// The old loop always forced a non-stream first turn, which bypassed the
// worker's streaming R776/V1 path and hid streaming from the client. For
// stream clients we now keep the worker turn streaming: content frames are
// forwarded immediately; only the final frame (which may contain server-owned
// image/UniMate calls) is held for the decision. If the model called only
// client tools or made no tool call, that final frame is forwarded. If it
// called a server-owned tool, the call is executed here and the follow-up
// response is appended (non-stream follow-up, as before).
package balancer

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

func (lr *LlamaCppRouter) newOllamaChatUpstreamRequestR1070(r *http.Request, a imageToolLoopArgsOllama, body []byte, accept string) (*http.Request, error) {
	if a.backendURL == "" {
		return nil, fmt.Errorf("empty backend url")
	}
	endpoint := strings.TrimRight(a.backendURL, "/") + ollamaChatPath
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", accept)
	if token := lr.proxy.cppWorkerAPITokenFor(a.backendURL); token != "" {
		req.Header.Set(types.HeaderXAPIToken, token)
	}
	copyLoopWorkerHeadersR1070(req, r)
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	} else {
		req.Header.Set("X-Forwarded-For", lr.proxy.getClientRealIP(r))
	}
	req.Header.Set("X-Real-IP", lr.proxy.getClientRealIP(r))
	return req, nil
}

// copyLoopWorkerHeadersR1070 preserves the request identity across the direct
// loop requests. Without these the worker cannot scope R776 or apply the
// per-backend runtime policy.
func copyLoopWorkerHeadersR1070(req, r *http.Request) {
	if req == nil || r == nil {
		return
	}
	for _, name := range []string{types.RuntimePolicyHeader, "X-Session-ID", requestIDHeader, "X-Client-ID", "X-Tab-ID"} {
		if v := r.Header.Get(name); v != "" {
			req.Header.Set(name, v)
		}
	}
}

// postOllamaChatStream is the streaming first-turn transport. The caller owns
// resp.Body and must close it.
func (lr *LlamaCppRouter) postOllamaChatStream(r *http.Request, a imageToolLoopArgsOllama, body []byte) (*http.Response, error) {
	req, err := lr.newOllamaChatUpstreamRequestR1070(r, a, body, "application/x-ndjson")
	if err != nil {
		return nil, err
	}
	client := a.client
	if client == nil {
		client = lr.proxy.streamingClient
	}
	return client.Do(req)
}

func beginOllamaChatStreamR1070(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	Flush(w)
}

func writeOllamaChatLineR1070(w http.ResponseWriter, line []byte) {
	if len(line) == 0 {
		return
	}
	_, _ = w.Write(ensureTrailingNewline(line))
	Flush(w)
}

// runOllamaStreamingFirstTurnR1070 runs one streaming worker turn, forwards
// content frames immediately, executes managed tools if their call appears in
// the final frame, and appends the follow-up. It returns true when the response
// was fully handled; false only when nothing was written and the caller may
// fall back to the normative path.
func (lr *LlamaCppRouter) runOllamaStreamingFirstTurnR1070(w http.ResponseWriter, r *http.Request, a imageToolLoopArgsOllama) bool {
	body1, err := setStreamFlag(a.bodyBuf, true)
	if err != nil {
		logger.Get().Warnw("T1b: prepare streaming first turn failed", "error", err)
		return false
	}
	resp, err := lr.postOllamaChatStream(r, a, body1)
	if err != nil {
		logger.Get().Warnw("T1b: streaming first turn failed", "backend", a.backendURL, "error", err)
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, imageToolUpstreamLimitBytes))
		if nctxErr := ParseCppWorkerError(raw, resp.StatusCode, a.backendID); nctxErr != nil {
			if errors.Is(nctxErr, bridge.ErrNCtxNeedsReload) || errors.Is(nctxErr, bridge.ErrPromptTooLong) {
				lr.proxy.handleNCtxReload(r.Context(), w, r, a.backendID, a.model, nctxErr, a.bodyBuf)
				return true
			}
		}
		lr.writeOllamaChatResponse(w, a, raw, resp.StatusCode, true)
		return true
	}

	// R298: the streaming first turn is a real client-facing stream; keep the
	// shared silence watchdog. Closing the body wakes the blocking read.
	stallWatch := newStreamStallWatch(streamStallAbortTimeout(), streamFirstFrameAbortTimeout(), func(stallEvent) {
		_ = resp.Body.Close()
	})
	stallWatch.Start()
	defer stallWatch.Stop()

	started := false
	var finalRaw []byte
	var callMsg map[string]interface{}
	var calls []imageToolCall
	reader := bufio.NewReader(resp.Body)
	for {
		line, readErr := reader.ReadBytes('\n')
		stallWatch.Touch()
		trimmed := strings.TrimSpace(string(line))
		if trimmed != "" {
			var doc map[string]interface{}
			if err := json.Unmarshal([]byte(trimmed), &doc); err != nil {
				// Malformed upstream line: preserve it, but do not try to decide
				// tool ownership from it.
				if !started {
					beginOllamaChatStreamR1070(w)
					started = true
				}
				writeOllamaChatLineR1070(w, line)
			} else {
				msg, _ := doc["message"].(map[string]interface{})
				managed := extractImageToolCalls(msg)
				done, _ := doc["done"].(bool)
				switch {
				case len(managed) > 0:
					// Hold the frame containing server-owned calls. Do not
					// forward a tool_call frame that the client cannot execute.
					calls = managed
					callMsg = msg
				case done:
					finalRaw = append([]byte(nil), line...)
				default:
					if !started {
						beginOllamaChatStreamR1070(w)
						started = true
					}
					writeOllamaChatLineR1070(w, line)
				}
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				logger.Get().Warnw("T1b: streaming first turn read failed", "error", readErr)
			}
			break
		}
	}

	if len(calls) == 0 {
		if len(finalRaw) == 0 {
			if !started {
				return false
			}
			return true
		}
		if !started {
			beginOllamaChatStreamR1070(w)
		}
		writeOllamaChatLineR1070(w, finalRaw)
		return true
	}

	cfg := lr.proxy.imageToolSettings()
	results := make([]map[string]interface{}, 0, len(calls))
	generations := 0
	for _, call := range calls {
		if !call.isListCall() {
			if generations >= cfg.MaxCalls {
				results = append(results, map[string]interface{}{
					"status": "error",
					"error":  "image tool generation limit exhausted",
				})
				continue
			}
			generations++
		}
		results = append(results, lr.executeOneImageToolCallOllama(r, a, call))
	}
	body2, err := buildOllamaFollowUpBody(a.bodyBuf, callMsg, calls, results)
	if err != nil {
		logger.Get().Errorw("T1b: follow-up body build failed", "error", err)
		lr.writeOllamaStreamingToolFallbackR1070(w, a, callMsg, results, started)
		return true
	}
	body2, _ = setStreamFlag(body2, false)
	raw2, status2, err := lr.postOllamaChat(r, a, body2)
	if err != nil || status2 >= 400 {
		logger.Get().Warnw("T1b: follow-up failed", "error", err, "status", status2)
		lr.writeOllamaStreamingToolFallbackR1070(w, a, callMsg, results, started)
		return true
	}
	raw2 = ensureImageMarkdownOllama(raw2, results)
	if started {
		lr.writeOllamaChatContinuationR1070(w, a, raw2, status2)
	} else {
		lr.writeOllamaChatResponse(w, a, raw2, status2, true)
	}
	return true
}

// writeOllamaStreamingToolFallbackR1070 sends a fallback either as a normal
// synthesized stream (headers not sent yet) or as a continuation.
func (lr *LlamaCppRouter) writeOllamaStreamingToolFallbackR1070(w http.ResponseWriter, a imageToolLoopArgsOllama, assistant map[string]interface{}, results []map[string]interface{}, started bool) {
	raw := ollamaToolFallbackRawR1070(a, assistant, results)
	if started {
		lr.writeOllamaChatContinuationR1070(w, a, raw, http.StatusOK)
		return
	}
	lr.writeOllamaChatResponse(w, a, raw, http.StatusOK, true)
}
