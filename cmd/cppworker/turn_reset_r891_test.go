//go:build llama_stub

// turn_reset_r891_test.go — R891 (2026-12-12): clean reset → continuation →
// terminal на одной задаче.
package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func resetHistoryR891() []chatMessage {
	args := `{"command":"docker images"}`
	return []chatMessage{
		{Role: "system", Content: "system"},
		{Role: "user", Content: "исходная задача"},
		{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("run_commands", args)}},
		{Role: "tool", ToolName: "run_commands", Content: policySuccessResultR890()},
		{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("run_commands", args)}},
		{Role: "tool", ToolName: "run_commands", Content: policySuccessResultR890()},
		{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("run_commands", args)}},
		{Role: "tool", ToolName: "run_commands", Content: policySuccessResultR890()},
	}
}

func appendSameCallR891(msgs []chatMessage) []chatMessage {
	args := `{"command":"docker images"}`
	return append(msgs,
		chatMessage{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("run_commands", args)}},
		chatMessage{Role: "tool", ToolName: "run_commands", Content: policySuccessResultR890()},
	)
}

func TestR891_FirstRequestResetsAndDropsHistory(t *testing.T) {
	resetStateClearForTestR891()
	t.Cleanup(resetStateClearForTestR891)
	msgs := resetHistoryR891()
	d := classifyTurnPolicyR890(msgs)
	out, info := applyTurnResetR891(msgs, d)
	if info.Action != resetActionResetR891 {
		t.Fatalf("action=%s info=%+v, want reset", info.Action, info)
	}
	if len(out) >= len(msgs) {
		t.Fatalf("reset не уменьшил историю: %d → %d", len(msgs), len(out))
	}
	if !strings.Contains(out[len(out)-1].Content, "BRIDGE RESET R891") {
		t.Fatalf("нет пометки reset: %+v", out[len(out)-1])
	}
	for _, m := range out {
		if isLoopTripTextR887(m.Content) {
			t.Fatal("guard-текст остался в reset")
		}
	}
	if info.Kept == 0 || info.Dropped == 0 {
		t.Fatalf("kept/dropped не посчитаны: %+v", info)
	}
}

func TestR891_ContinuationKeepsOnlySuffix(t *testing.T) {
	resetStateClearForTestR891()
	t.Cleanup(resetStateClearForTestR891)
	msgs := resetHistoryR891()
	d := classifyTurnPolicyR890(msgs)
	if _, info := applyTurnResetR891(msgs, d); info.Action != resetActionResetR891 {
		t.Fatalf("first action=%s", info.Action)
	}
	// Cline дописал ответ модели и результат — это новые ходы после baseline.
	next := appendSameCallR891(msgs)
	cont, info := applyTurnResetR891(next, d)
	if info.Action != resetActionContinuationR891 {
		t.Fatalf("action=%s info=%+v, want continuation", info.Action, info)
	}
	if !info.PrefixMatched || info.SuffixMessages != 2 {
		t.Fatalf("prefix=%v suffix=%d, want true/2", info.PrefixMatched, info.SuffixMessages)
	}
	// В продолжении не должно быть старой стены повторов: только system, user,
	// suffix (2) и пометка.
	if len(cont) > 6 {
		t.Fatalf("continuation слишком большая: %d", len(cont))
	}
	if !strings.Contains(cont[len(cont)-1].Content, "BRIDGE RESET R891") {
		t.Fatal("нет пометки в continuation")
	}
}

func TestR891_GuardThenContinueDoesNotTerminal(t *testing.T) {
	resetStateClearForTestR891()
	t.Cleanup(resetStateClearForTestR891)
	msgs := resetHistoryR891()
	d := classifyTurnPolicyR890(msgs)
	applyTurnResetR891(msgs, d)
	// Cline показал guard-текст, пользователь написал «продолжи» — нового
	// tool-прогресса нет. Это должно дать reset, а не terminal.
	next := append(msgs,
		chatMessage{Role: "assistant", Content: "Инструмент «run_commands» вызван с теми же аргументами 3 раза подряд."},
		chatMessage{Role: "user", Content: "продолжи"},
	)
	_, info := applyTurnResetR891(next, d)
	if info.Action != resetActionRetryR891 || info.Terminal {
		t.Fatalf("action=%s terminal=%v info=%+v, want reset_retry", info.Action, info.Terminal, info)
	}
	if info.Reason != "no_tool_progress_after_reset" {
		t.Fatalf("reason=%s", info.Reason)
	}
}

func TestR891_NonTrailingRepeatDoesNotTerminal(t *testing.T) {
	resetStateClearForTestR891()
	t.Cleanup(resetStateClearForTestR891)
	msgs := resetHistoryR891()
	d := classifyTurnPolicyR890(msgs)
	applyTurnResetR891(msgs, d)
	// suffix: A, A, затем другой успешный вызов B. Повтор A уже исправлен
	// моделью, последняя пара уникальна — terminal ложный.
	next := appendSameCallR891(msgs)
	next = appendSameCallR891(next)
	next = append(next,
		chatMessage{Role: "assistant", ToolCalls: []ollamaToolCall{
			policyToolCallR890("read_files", `{"files":[{"path":"d:\\x"}]}`),
		}},
		chatMessage{Role: "tool", ToolName: "read_files", Content: `[{"result":"ok","success":true}]`},
	)
	_, info := applyTurnResetR891(next, d)
	if info.Action == resetActionTerminalR891 || info.Terminal {
		t.Fatalf("action=%s terminal=%v info=%+v, want continuation after progress", info.Action, info.Terminal, info)
	}
	if info.Action != resetActionContinuationR891 {
		t.Fatalf("action=%s info=%+v, want continuation", info.Action, info)
	}
}

func TestR891_RepeatAfterResetTerminal(t *testing.T) {
	resetStateClearForTestR891()
	t.Cleanup(resetStateClearForTestR891)
	msgs := resetHistoryR891()
	d := classifyTurnPolicyR890(msgs)
	applyTurnResetR891(msgs, d)
	next := appendSameCallR891(msgs)
	if _, info := applyTurnResetR891(next, d); info.Action != resetActionContinuationR891 {
		t.Fatalf("continuation action=%s", info.Action)
	}
	// Второй одинаковый вызов в suffix после reset — терминальная остановка.
	third := appendSameCallR891(next)
	_, info := applyTurnResetR891(third, d)
	if info.Action != resetActionTerminalR891 || !info.Terminal {
		t.Fatalf("action=%s terminal=%v info=%+v, want terminal", info.Action, info.Terminal, info)
	}
	// Повторный запрос после terminal обязан остаться terminal без модели.
	_, retry := applyTurnResetR891(third, d)
	if retry.Action != resetActionTerminalR891 {
		t.Fatalf("retry action=%s, want terminal", retry.Action)
	}
}

func TestR891_SameArgsChangingOutputIsNotTerminal(t *testing.T) {
	resetStateClearForTestR891()
	t.Cleanup(resetStateClearForTestR891)
	msgs := resetHistoryR891()
	d := classifyTurnPolicyR890(msgs)
	applyTurnResetR891(msgs, d)
	// suffix: одинаковые аргументы, но РАЗНЫЙ вывод (легитимный polling).
	args := `{"command":"docker ps"}`
	next := append(msgs,
		chatMessage{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("run_commands", args)}},
		chatMessage{Role: "tool", ToolName: "run_commands", Content: `[{"result":"container A","success":true}]`},
		chatMessage{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("run_commands", args)}},
		chatMessage{Role: "tool", ToolName: "run_commands", Content: `[{"result":"container A, B","success":true}]`},
	)
	_, info := applyTurnResetR891(next, d)
	if info.Action != resetActionContinuationR891 || info.Terminal {
		t.Fatalf("action=%s terminal=%v info=%+v, want continuation (вывод менялся)", info.Action, info.Terminal, info)
	}
	if info.SuffixCallRepeat < 2 || info.SuffixRepeated != 1 {
		t.Fatalf("suffix call_repeat=%d observed=%d, want >=2/1", info.SuffixCallRepeat, info.SuffixRepeated)
	}
}

func TestR891_PrefixMismatchIsBounded(t *testing.T) {
	resetStateClearForTestR891()
	t.Cleanup(resetStateClearForTestR891)
	msgs := resetHistoryR891()
	d := classifyTurnPolicyR890(msgs)
	applyTurnResetR891(msgs, d)
	// Cline переписал старую часть (compaction/rebase) — отпечаток не совпадёт.
	mutated := append([]chatMessage(nil), msgs...)
	// Меняем system, а не первое user-сообщение: task_key должен остаться тем
	// же, иначе это уже другая задача и новый state — не тот сценарий.
	mutated[0].Content = "изменённый system"
	_, info := applyTurnResetR891(mutated, d)
	if info.Action != resetActionTerminalR891 {
		t.Fatalf("action=%s info=%+v, want terminal после исчерпания rebase", info.Action, info)
	}
}

func TestR891_ClientCompactionRebasesWithoutCount(t *testing.T) {
	resetStateClearForTestR891()
	t.Cleanup(resetStateClearForTestR891)
	msgs := resetHistoryR891()
	d := classifyTurnPolicyR890(msgs)
	d.CompactionSummary = true
	applyTurnResetR891(msgs, d)
	// Cline compaction заменил старую часть истории; task_key тот же.
	mutated := append([]chatMessage(nil), msgs...)
	mutated[0].Content = "сжатый system"
	mutated = append(mutated,
		chatMessage{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("run_commands", `{"command":"new"}`)}},
		chatMessage{Role: "tool", ToolName: "run_commands", Content: `[{"result":"ok","success":true}]`},
	)
	_, info := applyTurnResetR891(mutated, d)
	if info.Action != resetActionRebaseR891 || info.Reason != "client_compaction_rebase" {
		t.Fatalf("action=%s reason=%s info=%+v, want client_compaction_rebase", info.Action, info.Reason, info)
	}
	if info.Terminal {
		t.Fatal("compaction не должен давать terminal")
	}
	if info.PrefixMatched || !info.PrefixRebased {
		t.Fatalf("prefix matched=%v rebased=%v, want false/true", info.PrefixMatched, info.PrefixRebased)
	}
	// Следующий запрос с тем же префиксом должен уже матчиться и не тратить resetCount.
	next := append(mutated,
		chatMessage{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("run_commands", `{"command":"next"}`)}},
		chatMessage{Role: "tool", ToolName: "run_commands", Content: `[{"result":"ok","success":true}]`},
	)
	_, info2 := applyTurnResetR891(next, d)
	if info2.Action == resetActionTerminalR891 || info2.Terminal {
		t.Fatalf("после compaction-rebase снова terminal: %+v", info2)
	}
}

func TestR891_PrefixHashCanonicalizesEscapes(t *testing.T) {
	a := []chatMessage{{Role: "assistant", ToolCalls: []ollamaToolCall{{
		ID: "c", Function: ollamaToolCallFunction{Name: "run_commands", Arguments: json.RawMessage(`{"command":"a\u0026b"}`)},
	}}}}
	b := []chatMessage{{Role: "assistant", ToolCalls: []ollamaToolCall{{
		ID: "c", Function: ollamaToolCallFunction{Name: "run_commands", Arguments: json.RawMessage(`{"command":"a&b"}`)},
	}}}}
	if prefixHashR891(a) != prefixHashR891(b) {
		t.Fatal("семантически одинаковые arguments дали разный prefix hash")
	}
}

func TestR891_UniqueToolCallIDsAgainstHistory(t *testing.T) {
	history := []chatMessage{
		{Role: "assistant", ToolCalls: []ollamaToolCall{{ID: "call_run_commands", Function: ollamaToolCallFunction{Name: "run_commands"}}}},
	}
	calls := []openAIToolCall{
		{ID: "call_run_commands", Type: "function", Function: openAIFunctionCall{Name: "run_commands", Arguments: `{"commands":["a"]}`}},
		{ID: "call_run_commands", Type: "function", Function: openAIFunctionCall{Name: "run_commands", Arguments: `{"commands":["b"]}`}},
	}
	ensureUniqueToolCallIDsR891(calls, history)
	if calls[0].ID == "call_run_commands" || calls[1].ID == "call_run_commands" {
		t.Fatalf("ID не уникальны: %q %q", calls[0].ID, calls[1].ID)
	}
	if calls[0].ID == calls[1].ID {
		t.Fatalf("дубль в одном ответе: %q", calls[0].ID)
	}
	if !strings.HasPrefix(calls[0].ID, "call_run_commands_") || !strings.HasPrefix(calls[1].ID, "call_run_commands_") {
		t.Fatalf("формат ID: %q %q", calls[0].ID, calls[1].ID)
	}
}

func TestR891_TerminalResponseHasNoToolCalls(t *testing.T) {
	rec := httptest.NewRecorder()
	req := chatRequest{Model: "m", Stream: true}
	writeTerminalR891(rec, nil, req)
	if rec.Code != 200 {
		t.Fatalf("status=%d", rec.Code)
	}
	body := strings.TrimSpace(rec.Body.String())
	if !strings.Contains(body, "Задача остановлена мостом") {
		t.Fatalf("body=%s", body)
	}
	if strings.Contains(body, "tool_calls") {
		t.Fatalf("terminal отдал tool_calls: %s", body)
	}
	var chunk map[string]interface{}
	if err := json.Unmarshal([]byte(body), &chunk); err != nil {
		t.Fatalf("не NDJSON/JSON: %v (%s)", err, body)
	}
	if chunk["done"] != true || chunk["done_reason"] != "stop" {
		t.Fatalf("chunk=%v", chunk)
	}
}

func TestR891_ModeFlagDefaultOff(t *testing.T) {
	t.Setenv("CPPWORKER_TURN_RESET", "")
	if got := turnResetModeR891(); got != turnResetOffR891 {
		t.Fatalf("default=%s, want off", got)
	}
	t.Setenv("CPPWORKER_TURN_RESET", "on")
	if got := turnResetModeR891(); got != turnResetOnR891 {
		t.Fatalf("on=%s", got)
	}
}
