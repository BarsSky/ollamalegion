//go:build llama_stub

// turn_trace_r889_test.go — R889 (2026-12-12): трасса хода должна быть
// детерминированной, машинно-читаемой и НЕ содержать текст клиента.
package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestR889_TraceStagesAreOrderedAndContentFree(t *testing.T) {
	secret := "СЕКРЕТНЫЙ-ТЕКСТ-КЛИЕНТА"
	msgs := []chatMessage{
		{Role: "system", Content: secret + " system"},
		{Role: "user", Content: secret + " task"},
		{Role: "assistant", Content: "Инструмент «run_commands» вызван с теми же аргументами 3 раза подряд."},
		{Role: "user", Content: "[TASK RESUMPTION] Please continue where you left off."},
	}
	tr := newTurnTraceR889("req-r889-1", "test-model", "/api/chat", msgs)
	tr.Stage("request", "received", "ok", "messages", len(msgs), "tools", 0)
	stats := analyzeHistoryR889(msgs)
	tr.Stage("history", "received", "ok", stats.kv()...)
	tr.Stage("history", "repaired", "ok", "guard_texts_before", stats.GuardTexts, "guard_texts_after", 0)
	tr.Finish("text")

	snap := tr.Snapshot()
	if snap.RequestID != "req-r889-1" || snap.Outcome != "text" {
		t.Fatalf("bad header: %+v", snap)
	}
	if len(snap.Stages) != 3 {
		t.Fatalf("stages=%d, want 3", len(snap.Stages))
	}
	for i, st := range snap.Stages {
		if st.Seq != i+1 {
			t.Errorf("stage %d seq=%d, want %d", i, st.Seq, i+1)
		}
		if st.At.IsZero() || st.Stage == "" || st.Event == "" || st.Outcome == "" {
			t.Errorf("stage %d неполная: %+v", i, st)
		}
	}
	if stats.GuardTexts != 1 || stats.Resumptions != 1 {
		t.Fatalf("stats guard=%d resumptions=%d, want 1/1", stats.GuardTexts, stats.Resumptions)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("трасса утащила текст клиента: %s", raw)
	}
	// Хеш задачи — не текст; он должен быть стабильным.
	if !strings.HasPrefix(snap.TaskKey, "task:") {
		t.Errorf("task_key=%q, want task:<hex>", snap.TaskKey)
	}
}

func TestR889_HistoryStatsCountsWithoutText(t *testing.T) {
	args := `{"command":"echo secret-command"}`
	msgs := []chatMessage{
		{Role: "system", Content: "system secret"},
		{Role: "user", Content: "task secret"},
		{Role: "assistant", ToolCalls: []ollamaToolCall{{Function: ollamaToolCallFunction{Name: "run_commands", Arguments: json.RawMessage(args)}}}},
		{Role: "tool", ToolName: "run_commands", Content: `[{"result":"[Command exited with code 1] secret","success":false}]`},
		{Role: "assistant", ToolCalls: []ollamaToolCall{{Function: ollamaToolCallFunction{Name: "run_commands", Arguments: json.RawMessage(args)}}}},
		{Role: "tool", ToolName: "run_commands", Content: `[{"result":"ok","success":true}]`},
	}
	stats := analyzeHistoryR889(msgs)
	if stats.Messages != 6 || stats.User != 1 || stats.ToolCalls != 2 {
		t.Fatalf("stats=%+v", stats)
	}
	if stats.RepeatedSigs != 1 || stats.MaxRepeat != 2 {
		t.Fatalf("repeated=%d max=%d, want 1/2", stats.RepeatedSigs, stats.MaxRepeat)
	}
	if stats.LastToolName != "run_commands" || stats.LastCallFailed {
		t.Fatalf("last tool failed=%v name=%q, want success run_commands", stats.LastCallFailed, stats.LastToolName)
	}
	raw, _ := json.Marshal(stats.kv())
	if strings.Contains(string(raw), "secret-command") || strings.Contains(string(raw), "task secret") {
		t.Fatalf("stats утащили текст: %s", raw)
	}
}

func TestR892_TimingSplitFields(t *testing.T) {
	chunk := map[string]interface{}{
		"prompt_eval_count":    int64(27000),
		"prompt_eval_duration": int64(5 * int64(time.Second)),
		"eval_count":           int64(84),
		"eval_duration":        int64(2 * int64(time.Second)),
		"load_duration":        int64(70 * int64(time.Second)),
		"total_duration":       int64(7 * int64(time.Second)),
	}
	fields := traceTimingFieldsR892(chunk)
	m := map[string]interface{}{}
	for i := 0; i+1 < len(fields); i += 2 {
		m[fields[i].(string)] = fields[i+1]
	}
	if m["prompt_eval_ms"] != int64(5000) || m["eval_ms"] != int64(2000) || m["load_ms"] != int64(70000) {
		t.Fatalf("timing fields=%+v", m)
	}
	if m["prefill_share_pct"] != 71 {
		t.Fatalf("prefill_share_pct=%v, want 71", m["prefill_share_pct"])
	}
	if m["generation_tps"] != 42.0 {
		t.Fatalf("generation_tps=%v, want 42", m["generation_tps"])
	}
}

func TestR889_LastTurnEndpoint(t *testing.T) {
	// Изолируем глобальное кольцо от других тестов.
	turnTraceStoreR889.mu.Lock()
	oldLatest, oldRing := turnTraceStoreR889.latest, turnTraceStoreR889.ring
	turnTraceStoreR889.latest, turnTraceStoreR889.ring = nil, nil
	turnTraceStoreR889.mu.Unlock()
	t.Cleanup(func() {
		turnTraceStoreR889.mu.Lock()
		turnTraceStoreR889.latest, turnTraceStoreR889.ring = oldLatest, oldRing
		turnTraceStoreR889.mu.Unlock()
	})

	tr := newTurnTraceR889("req-r889-endpoint", "m", "/api/chat", []chatMessage{{Role: "user", Content: "x"}})
	tr.Stage("request", "received", "ok", "messages", 1)
	tr.Finish("text")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/v1/cppworker/debug/last-turn", nil)
	handleDebugLastTurnR889(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	trace, _ := got["trace"].(map[string]interface{})
	if trace == nil || trace["request_id"] != "req-r889-endpoint" {
		t.Fatalf("endpoint trace=%v", got)
	}
}
