package agentadapter

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func clineTestBody(t *testing.T, system string, hasTools bool, users ...string) []byte {
	t.Helper()
	msgs := []map[string]string{{"role": "system", "content": system}}
	for _, u := range users {
		msgs = append(msgs, map[string]string{"role": "user", "content": u})
	}
	body := map[string]interface{}{"model": "m", "messages": msgs}
	if hasTools {
		body["tools"] = []map[string]interface{}{{
			"type":     "function",
			"function": map[string]interface{}{"name": "editor", "parameters": map[string]interface{}{"type": "object"}},
		}}
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return data
}

func resetClineStateForTest(t *testing.T) {
	t.Helper()
	clineState.mu.Lock()
	clineState.m = map[string]*clineTaskState{}
	clineState.mu.Unlock()
	t.Cleanup(func() {
		clineState.mu.Lock()
		clineState.m = map[string]*clineTaskState{}
		clineState.mu.Unlock()
	})
}

func TestClineAssistantHintIsAdapterOnly(t *testing.T) {
	resetClineStateForTest(t)
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.42:5555"
	agent, hint := AssistantHintForRequest(r, clineTestBody(t, "You are Cline, an AI coding agent.", true, "Write app.py"))
	if agent != "cline" || hint == "" {
		t.Fatalf("Cline hint missing: agent=%q hint=%q", agent, hint)
	}
	other := httptest.NewRequest("POST", "/api/chat", nil)
	other.RemoteAddr = "192.0.2.42:5555"
	if a, h := AssistantHintForRequest(other, clineTestBody(t, "You are a generic assistant", true, "Write app.py")); a != "" || h != "" {
		t.Fatalf("non-Cline got adapter hint: agent=%q hint=%q", a, h)
	}
}

func TestClineAdapterNonClineNoContext(t *testing.T) {
	resetClineStateForTest(t)
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.40:5555"
	r.Header.Set("User-Agent", "other-agent")
	r = AnnotateRequest(r, clineTestBody(t, "You are a generic assistant", true, "Сделай отчёт"))
	if _, ok := TaskContextFromRequest(r); ok {
		t.Fatal("non-Cline request must not get Cline task context")
	}
}

func TestClineAdapterTaskStartAndCompaction(t *testing.T) {
	resetClineStateForTest(t)
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.41:5555"
	r.Header.Set("User-Agent", "cline-test")
	r = AnnotateRequest(r, clineTestBody(t, "You are Cline, an AI coding agent.", true, "Write app.py"))
	ctx, ok := TaskContextFromRequest(r)
	if !ok || ctx.Goal != "Write app.py" || !ctx.NewTask || ctx.Compaction {
		t.Fatalf("start context = %+v ok=%v", ctx, ok)
	}
	if ctx.TaskID == "" {
		t.Fatal("task id is empty")
	}

	comp := httptest.NewRequest("POST", "/api/chat", nil)
	comp.RemoteAddr = "192.0.2.41:5555"
	comp.Header.Set("User-Agent", "cline-test")
	comp = AnnotateRequest(comp, clineTestBody(t, "You are Cline, an AI coding agent.", true,
		"продолжи<SYSTEM_NOTICE>\nEarlier context was compacted. Summary of your actions after the request above:\nFiles read: app.py\n</SYSTEM_NOTICE>"))
	cctx, ok := TaskContextFromRequest(comp)
	if !ok || !cctx.Compaction || cctx.Goal != "Write app.py" {
		t.Fatalf("compaction context = %+v ok=%v", cctx, ok)
	}
	if len(cctx.Clarifications) != 0 {
		t.Fatalf("synthetic compaction became clarification: %v", cctx.Clarifications)
	}
}

func TestClineAdapterSummaryRequestDoesNotReplaceTask(t *testing.T) {
	resetClineStateForTest(t)
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.42:5555"
	r.Header.Set("User-Agent", "cline-test")
	start := AnnotateRequest(r, clineTestBody(t, "You are Cline, an AI coding agent.", true, "Write app.py"))
	if _, ok := TaskContextFromRequest(start); !ok {
		t.Fatal("task start not recognized")
	}

	summary := httptest.NewRequest("POST", "/api/chat", nil)
	summary.RemoteAddr = "192.0.2.42:5555"
	summary.Header.Set("User-Agent", "cline-test")
	summary = AnnotateRequest(summary, clineTestBody(t, "You are Cline, an AI coding agent.", false,
		"Summarize this session for continuation. Be concise and factual."))
	if _, ok := TaskContextFromRequest(summary); ok {
		t.Fatal("summarization request must not emit task context")
	}

	comp := httptest.NewRequest("POST", "/api/chat", nil)
	comp.RemoteAddr = "192.0.2.42:5555"
	comp.Header.Set("User-Agent", "cline-test")
	comp = AnnotateRequest(comp, clineTestBody(t, "You are Cline, an AI coding agent.", true,
		"продолжи<SYSTEM_NOTICE>Earlier context was compacted.</SYSTEM_NOTICE>"))
	if ctx, ok := TaskContextFromRequest(comp); !ok || ctx.Goal != "Write app.py" || !ctx.Compaction {
		t.Fatalf("task changed after summary request: %+v ok=%v", ctx, ok)
	}
}

func TestClineAdapterSyntheticContextSummaryNotClarification(t *testing.T) {
	resetClineStateForTest(t)
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.43:5555"
	r.Header.Set("User-Agent", "cline-test")
	first := AnnotateRequest(r, clineTestBody(t, "You are Cline, an AI coding agent.", true, "Write app.py"))
	if _, ok := TaskContextFromRequest(first); !ok {
		t.Fatal("task start not recognized")
	}
	next := httptest.NewRequest("POST", "/api/chat", nil)
	next.RemoteAddr = "192.0.2.43:5555"
	next.Header.Set("User-Agent", "cline-test")
	next = AnnotateRequest(next, clineTestBody(t, "You are Cline, an AI coding agent.", true,
		"Context summary:\n## Goal\nOld summary text"))
	ctx, ok := TaskContextFromRequest(next)
	if !ok || ctx.Goal != "Write app.py" {
		t.Fatalf("goal changed: %+v ok=%v", ctx, ok)
	}
	if len(ctx.Clarifications) != 0 {
		t.Fatalf("synthetic context summary became clarification: %v", ctx.Clarifications)
	}
}

func TestClineAdapterNewTaskReplacesGoal(t *testing.T) {
	resetClineStateForTest(t)
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.44:5555"
	r.Header.Set("User-Agent", "cline-test")
	AnnotateRequest(r, clineTestBody(t, "You are Cline, an AI coding agent.", true, "First task"))
	next := httptest.NewRequest("POST", "/api/chat", nil)
	next.RemoteAddr = "192.0.2.44:5555"
	next.Header.Set("User-Agent", "cline-test")
	next = AnnotateRequest(next, clineTestBody(t, "You are Cline, an AI coding agent.", true, "Second task"))
	ctx, ok := TaskContextFromRequest(next)
	if !ok || !ctx.NewTask || ctx.Goal != "Second task" {
		t.Fatalf("new task context = %+v ok=%v", ctx, ok)
	}
}
