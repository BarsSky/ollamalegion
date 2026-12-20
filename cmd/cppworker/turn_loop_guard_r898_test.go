package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func loopPairMsgsR898(name, args, result string) []chatMessage {
	return []chatMessage{
		{Role: "assistant", ToolCalls: []ollamaToolCall{{
			ID: "call_" + name, Type: "function",
			Function: ollamaToolCallFunction{Name: name, Arguments: json.RawMessage(args)},
		}}},
		{Role: "tool", ToolName: name, Content: result},
	}
}

func loopHistoryR898(parts ...[]chatMessage) []chatMessage {
	out := []chatMessage{{Role: "system", Content: "s"}, {Role: "user", Content: "task"}}
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func TestR898_ConsecutiveReadRepeatTrips(t *testing.T) {
	p := loopPairMsgsR898("read_files", `{"files":["a.py"]}`, `[{"result":"same"}]`)
	msgs := loopHistoryR898(p, p, p)
	d := detectLoopR898(msgs)
	if !d.Trip || d.Reason != "consecutive_pair_repeat" || d.Period != 1 {
		t.Fatalf("trip=%v reason=%s period=%d, want consecutive", d.Trip, d.Reason, d.Period)
	}
	if !d.ReadOnly || !strings.Contains(d.ToolNames, "read_files") {
		t.Fatalf("read_only=%v tools=%s", d.ReadOnly, d.ToolNames)
	}
}

func TestR898_PollingWithChangingResultDoesNotTrip(t *testing.T) {
	a := loopPairMsgsR898("run_commands", `{"command":"status"}`, `[{"result":"running"}]`)
	b := loopPairMsgsR898("run_commands", `{"command":"status"}`, `[{"result":"done"}]`)
	c := loopPairMsgsR898("run_commands", `{"command":"status"}`, `[{"result":"done-again"}]`)
	if d := detectLoopR898(loopHistoryR898(a, b, c)); d.Trip {
		t.Fatalf("polling ложно принят за цикл: %+v", d)
	}
}

func TestR898_AlternatingReadCycleTrips(t *testing.T) {
	a := loopPairMsgsR898("read_files", `{"files":["a.py"]}`, `[{"result":"A"}]`)
	b := loopPairMsgsR898("read_files", `{"files":["b.py"]}`, `[{"result":"B"}]`)
	msgs := loopHistoryR898(a, b, a, b)
	d := detectLoopR898(msgs)
	if !d.Trip || d.Reason != "read_only_cycle" || d.Period != 2 {
		t.Fatalf("trip=%v reason=%s period=%d, want read_only_cycle/2", d.Trip, d.Reason, d.Period)
	}
	if !d.ReadOnly || d.Cycles != 2 {
		t.Fatalf("read_only=%v cycles=%d", d.ReadOnly, d.Cycles)
	}
}

func TestR898_AlternatingNonReadCycleDoesNotTrip(t *testing.T) {
	a := loopPairMsgsR898("editor", `{"path":"a","new_text":"x"}`, `[{"result":"ok"}]`)
	b := loopPairMsgsR898("read_files", `{"files":["a"]}`, `[{"result":"x"}]`)
	if d := detectLoopR898(loopHistoryR898(a, b, a, b)); d.Trip {
		t.Fatalf("editor/read cycle не должен быть read-only guard: %+v", d)
	}
}

func TestR898_ExactPeriod4NonReadCycleTrips(t *testing.T) {
	// Живой Cline 2026-12-20: run_commands → run_commands → read_files →
	// run_commands с одинаковыми результатами, точный цикл периода 4.
	a := loopPairMsgsR898("run_commands", `{"commands":["cd D:\\app","python -c x"]}`, `[{"success":true,"result":""}]`)
	b := loopPairMsgsR898("run_commands", `{"commands":["cd D:\\app","python w.py"]}`, `[{"success":true,"result":""}]`)
	c := loopPairMsgsR898("read_files", `{"files":[{"path":"app.py"}]}`, `[{"error":"ENOENT","success":false}]`)
	d := loopPairMsgsR898("run_commands", `{"commands":["cd D:\\app","python -c print"]}`, `[{"success":true,"result":""}]`)
	msgs := loopHistoryR898(a, b, c, d, a, b, c, d, a, b, c, d)
	got := detectLoopR898(msgs)
	if !got.Trip || got.Reason != "exact_cycle" || got.Period != 4 || got.Cycles != 3 {
		t.Fatalf("trip=%v reason=%s period=%d cycles=%d, want exact_cycle/4/3",
			got.Trip, got.Reason, got.Period, got.Cycles)
	}
	if got.ReadOnly {
		t.Fatalf("4-шаговый цикл с run_commands не read-only: %+v", got)
	}
}

func TestR898_ExactPeriod4NeedsThreeCycles(t *testing.T) {
	a := loopPairMsgsR898("run_commands", `{"commands":["a"]}`, `[{"success":true,"result":""}]`)
	b := loopPairMsgsR898("run_commands", `{"commands":["b"]}`, `[{"success":true,"result":""}]`)
	c := loopPairMsgsR898("read_files", `{"files":["c"]}`, `[{"error":"ENOENT"}]`)
	d := loopPairMsgsR898("run_commands", `{"commands":["d"]}`, `[{"success":true,"result":""}]`)
	if got := detectLoopR898(loopHistoryR898(a, b, c, d, a, b, c, d)); got.Trip {
		t.Fatalf("два цикла периода 4 без read-only не должны ловиться: %+v", got)
	}
}

func TestR898_DistinctReadsDoNotTrip(t *testing.T) {
	a := loopPairMsgsR898("read_files", `{"files":["a"]}`, `[{"result":"A"}]`)
	b := loopPairMsgsR898("read_files", `{"files":["b"]}`, `[{"result":"B"}]`)
	c := loopPairMsgsR898("read_files", `{"files":["c"]}`, `[{"result":"C"}]`)
	if d := detectLoopR898(loopHistoryR898(a, b, c)); d.Trip {
		t.Fatalf("разные чтения ложно цикл: %+v", d)
	}
}

func TestR898_LongReadOnlyStreakTripsEvenWithNewResults(t *testing.T) {
	var parts [][]chatMessage
	for i := 0; i < loopGuardReadOnlyStreakR898; i++ {
		parts = append(parts, loopPairMsgsR898("read_files",
			`{"files":["f`+string(rune('a'+i))+`.py"]}`,
			`[{"result":"version-`+string(rune('a'+i))+`"}]`))
	}
	d := detectLoopR898(loopHistoryR898(parts...))
	if !d.Trip || d.Reason != "read_only_streak" || d.Repeats < loopGuardReadOnlyStreakR898 {
		t.Fatalf("trip=%v reason=%s repeats=%d, want read_only_streak", d.Trip, d.Reason, d.Repeats)
	}
}

func TestR898_GuardWriterHasNoToolCalls(t *testing.T) {
	rec := httptest.NewRecorder()
	writeLoopGuardR898(rec, httptest.NewRequest("POST", "/api/chat", nil), chatRequest{Model: "m", Stream: true})
	body := strings.TrimSpace(rec.Body.String())
	if str := "tool_calls"; strings.Contains(body, str) {
		t.Fatalf("guard отдал tool_calls: %s", body)
	}
	if !strings.Contains(body, "цикл") || !strings.Contains(body, `"done":true`) {
		t.Fatalf("guard body=%s", body)
	}
	var chunk map[string]interface{}
	if err := json.Unmarshal([]byte(body), &chunk); err != nil {
		t.Fatalf("не NDJSON: %v (%s)", err, body)
	}
	if chunk["done"] != true || chunk["done_reason"] != "stop" {
		t.Fatalf("chunk=%v", chunk)
	}
}

func TestR898_ModeSwitch(t *testing.T) {
	t.Setenv("CPPWORKER_LOOP_GUARD_MODE", "")
	if got := loopGuardModeR898(); got != loopGuardOnR898 {
		t.Fatalf("default=%s, want on", got)
	}
	t.Setenv("CPPWORKER_LOOP_GUARD_MODE", "shadow")
	if got := loopGuardModeR898(); got != loopGuardShadowR898 {
		t.Fatalf("shadow=%s", got)
	}
	t.Setenv("CPPWORKER_LOOP_GUARD_MODE", "off")
	if got := loopGuardModeR898(); got != loopGuardOffR898 {
		t.Fatalf("off=%s", got)
	}
}
