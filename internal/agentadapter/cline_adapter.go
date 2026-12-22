// agentadapter/cline_adapter.go — Cline-specific task/compaction adapter.
//
// This is the ONLY place where Cline's compaction wording is interpreted.
// Core receives the resulting TaskContext explicitly and never scans message
// text for these markers.
package agentadapter

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/internal/agentprotocol"
)

const clineStateTTL = 2 * time.Hour

// clineStrictAssistantHintR1099 — клиентская специфика, перенесённая из ядра
// R1049. Ядро больше не знает про PowerShell/here-string; этот текст
// прикладывается только адаптером Cline и только к strict-assistant запросу
// с tools[]. Другие агенты его не получают.
const clineStrictAssistantHintR1099 = "Cline/PowerShell: не используй here-string @'...'@ и python -c для записи файлов; дроби большие записи на короткие команды."

type clineTaskState struct {
	Goal           string
	Clarifications []string
	LastSeen       time.Time
}

var clineState = struct {
	mu sync.Mutex
	m  map[string]*clineTaskState
}{m: make(map[string]*clineTaskState)}

// AnnotateRequest applies registered client adapters. Cline is currently the
// only adapter; the export is generic so core does not name Cline directly.
func AnnotateRequest(r *http.Request, body []byte) *http.Request {
	if r == nil || len(body) == 0 {
		return r
	}
	if ctx, ok := clineTaskContext(r, body); ok {
		return WithTaskContext(r, ctx)
	}
	return r
}

// AssistantHintForRequest returns an adapter-owned strict-assistant hint for
// the identified client. It is intentionally separate from TaskContext: the
// Cline system marker is an explicit client capability, not message-content
// inference for task state. The balancer forwards it only for strict-assistant
// requests; the worker never applies it to other agents.
func AssistantHintForRequest(r *http.Request, body []byte) (agent, hint string) {
	if r == nil || len(body) == 0 {
		return "", ""
	}
	req, err := agentprotocol.ParseRequestBody(clineProtocolForPath(r), body)
	if err != nil || len(req.Messages) == 0 {
		return "", ""
	}
	var systemParts []string
	for _, m := range req.Messages {
		if strings.EqualFold(strings.TrimSpace(m.Role), "system") {
			systemParts = append(systemParts, m.Content)
		}
	}
	systemText := strings.ToLower(strings.Join(systemParts, "\n"))
	if !strings.Contains(systemText, "you are cline") &&
		!strings.Contains(systemText, "cline, an ai coding agent") {
		return "", ""
	}
	return "cline", clineStrictAssistantHintR1099
}

func clineProtocolForPath(r *http.Request) agentprotocol.Protocol {
	if r != nil && strings.HasPrefix(strings.ToLower(r.URL.Path), "/v1/") {
		return agentprotocol.ProtocolOpenAIChat
	}
	return agentprotocol.ProtocolOllamaNative
}

func clineTaskContext(r *http.Request, body []byte) (TaskContext, bool) {
	req, err := agentprotocol.ParseRequestBody(clineProtocolForPath(r), body)
	if err != nil || len(req.Messages) == 0 {
		return TaskContext{}, false
	}
	var systemParts []string
	for _, m := range req.Messages {
		if strings.EqualFold(strings.TrimSpace(m.Role), "system") {
			systemParts = append(systemParts, m.Content)
		}
	}
	systemText := strings.Join(systemParts, "\n")
	if !strings.Contains(strings.ToLower(systemText), "you are cline") &&
		!strings.Contains(strings.ToLower(systemText), "cline, an ai coding agent") {
		return TaskContext{}, false
	}

	toolsCount := len(req.Tools)
	var realUsers []string
	hasCompaction := false
	hasSummaryRequest := false
	for _, m := range req.Messages {
		if !strings.EqualFold(strings.TrimSpace(m.Role), "user") {
			continue
		}
		text := m.Content
		if text == "" {
			continue
		}
		low := strings.ToLower(text)
		if toolsCount == 0 &&
			(strings.Contains(low, "summarize this session for continuation") ||
				strings.Contains(low, "summarize the provided coding session")) {
			hasSummaryRequest = true
			continue
		}
		if strings.Contains(low, "summarize this session for continuation") {
			hasSummaryRequest = true
			continue
		}
		if isClineCompactionText(low) {
			hasCompaction = true
			continue
		}
		if isClineSyntheticUserText(low) || isClineResumptionText(strings.TrimSpace(low)) {
			continue
		}
		realUsers = append(realUsers, text)
	}
	if hasSummaryRequest && toolsCount == 0 {
		return TaskContext{}, false
	}

	key := clineTaskID(r, req.Model)
	now := time.Now().UTC()
	clineState.mu.Lock()
	defer clineState.mu.Unlock()
	for k, st := range clineState.m {
		if now.Sub(st.LastSeen) > clineStateTTL {
			delete(clineState.m, k)
		}
	}
	st := clineState.m[key]
	newTask := false
	if st == nil {
		if len(realUsers) == 0 {
			return TaskContext{}, false
		}
		newTask = true
		st = &clineTaskState{Goal: realUsers[0]}
		clineState.m[key] = st
		realUsers = realUsers[1:]
	} else if len(realUsers) > 0 && len(req.Messages) <= 2 && toolsCount > 0 {
		newTask = true
		st.Goal = realUsers[0]
		st.Clarifications = nil
		realUsers = realUsers[1:]
	}
	st.LastSeen = now
	for _, u := range realUsers {
		if u == st.Goal {
			continue
		}
		if len(st.Clarifications) > 0 && st.Clarifications[len(st.Clarifications)-1] == u {
			continue
		}
		st.Clarifications = append(st.Clarifications, u)
		if len(st.Clarifications) > 8 {
			st.Clarifications = st.Clarifications[len(st.Clarifications)-8:]
		}
	}
	if st.Goal == "" {
		return TaskContext{}, false
	}
	return TaskContext{
		TaskID:         key,
		Goal:           st.Goal,
		Clarifications: append([]string(nil), st.Clarifications...),
		Compaction:     hasCompaction,
		NewTask:        newTask,
	}, true
}

func isClineCompactionText(low string) bool {
	return strings.Contains(low, "<system_notice>") ||
		strings.Contains(low, "</system_notice>") ||
		strings.Contains(low, "earlier context was compacted") ||
		strings.Contains(low, "summary of your actions after the request above") ||
		strings.HasPrefix(strings.TrimSpace(low), "[task resumption]")
}

func isClineSyntheticUserText(low string) bool {
	t := strings.TrimSpace(low)
	return strings.HasPrefix(t, "context summary:") ||
		strings.HasPrefix(t, "summarize this session for continuation") ||
		strings.HasPrefix(t, "summarize the provided coding session")
}

func isClineResumptionText(low string) bool {
	switch low {
	case "продолжи", "продолжай", "continue", "continue.":
		return true
	default:
		return false
	}
}

func clineTaskID(r *http.Request, model string) string {
	ip := strings.TrimSpace(r.Header.Get("X-Real-IP"))
	if ip == "" {
		ip = strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
	}
	if ip == "" {
		ip = strings.TrimSpace(r.RemoteAddr)
	}
	if i := strings.LastIndex(ip, ":"); i > 0 && strings.Count(ip, ":") == 1 {
		ip = ip[:i]
	}
	ua := strings.TrimSpace(r.UserAgent())
	if len(ua) > 120 {
		ua = ua[:120]
	}
	sum := sha256.Sum256([]byte("cline|" + ip + "|" + ua + "|" + strings.TrimSpace(model)))
	return "cline:" + hex.EncodeToString(sum[:8])
}
