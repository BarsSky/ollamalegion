//go:build llama_stub

// turn_policy_r890_test.go — R890 (2026-12-12): shadow-классификатор хода.
package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func policyToolCallR890(name, args string) ollamaToolCall {
	return ollamaToolCall{Function: ollamaToolCallFunction{Name: name, Arguments: json.RawMessage(args)}}
}

func policySuccessResultR890() string {
	return `[{"result":"ok","success":true}]`
}

func policyRepeatedHistoryR890() []chatMessage {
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

func TestR890_NormalHistoryIsNotReset(t *testing.T) {
	msgs := []chatMessage{
		{Role: "system", Content: "system"},
		{Role: "user", Content: "task"},
		{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("read_files", `{"files":["a"]}`)}},
		{Role: "tool", ToolName: "read_files", Content: `[{"result":"ok","success":true}]`},
	}
	d := classifyTurnPolicyR890(msgs)
	if d.Action != actionNormalR890 {
		t.Fatalf("action=%s reasons=%v, want normal", d.Action, d.Reasons)
	}
	if d.KeepMessages == 0 {
		t.Fatalf("план не посчитан: keep=%d drop=%d", d.KeepMessages, d.DropMessages)
	}
	// Для короткой нормальной истории план может сохранить все сообщения:
	// reset здесь не нужен, важен только посчитанный keep.
	if d.DropMessages < 0 {
		t.Fatalf("drop отрицательный: %d", d.DropMessages)
	}
}

func TestR890_RepeatedSuccessfulCallsAreResetCandidate(t *testing.T) {
	d := classifyTurnPolicyR890(policyRepeatedHistoryR890())
	if d.Action != actionCleanResetR890 {
		t.Fatalf("action=%s reasons=%v, want clean_reset", d.Action, d.Reasons)
	}
	joined := strings.Join(d.Reasons, ",")
	for _, want := range []string{"repeat_ge2", "last_call_success", "repeated_sig_ge2"} {
		if !strings.Contains(joined, want) {
			t.Errorf("reasons=%q не содержат %q", joined, want)
		}
	}
	if d.Stats.LastCallFailed {
		t.Error("последний результат успешен, last_call_failed должен быть false")
	}
	if d.KeepMessages >= d.Stats.Messages {
		t.Errorf("reset ничего не выбрасывает: keep=%d messages=%d", d.KeepMessages, d.Stats.Messages)
	}
}

func TestR890_SameArgsChangingOutputIsPollingNotReset(t *testing.T) {
	args := `{"command":"docker ps"}`
	msgs := []chatMessage{
		{Role: "system", Content: "system"},
		{Role: "user", Content: "task"},
		{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("run_commands", args)}},
		{Role: "tool", ToolName: "run_commands", Content: `[{"result":"container A","success":true}]`},
		{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("run_commands", args)}},
		{Role: "tool", ToolName: "run_commands", Content: `[{"result":"container A, B","success":true}]`},
		{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("run_commands", args)}},
		{Role: "tool", ToolName: "run_commands", Content: `[{"result":"container A, B, C","success":true}]`},
	}
	d := classifyTurnPolicyR890(msgs)
	if d.Action != actionNormalR890 {
		t.Fatalf("action=%s reasons=%v, want normal: одинаковый polling с меняющимся выводом — не loop", d.Action, d.Reasons)
	}
	if d.Stats.MaxRepeat < 3 || d.Stats.MaxObservedRepeat != 1 {
		t.Fatalf("call_repeat=%d observed=%d, want 3/1", d.Stats.MaxRepeat, d.Stats.MaxObservedRepeat)
	}
	if !strings.Contains(strings.Join(d.Reasons, ","), "repeat_args_output_changed") {
		t.Fatalf("reasons=%v", d.Reasons)
	}
}

func TestR891_OutputAwarePollingGuard(t *testing.T) {
	args := `{"command":"docker ps"}`
	polling := []chatMessage{
		{Role: "user", Content: "task"},
		{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("run_commands", args)}},
		{Role: "tool", ToolName: "run_commands", Content: `[{"result":"A","success":true}]`},
		{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("run_commands", args)}},
		{Role: "tool", ToolName: "run_commands", Content: `[{"result":"A,B","success":true}]`},
	}
	if st := analyzeHistoryR889(polling); !outputAwarePollingR891(st, 3) {
		t.Fatalf("polling не распознан: calls=%d observed=%d", st.MaxRepeat, st.MaxObservedRepeat)
	}
	loop := []chatMessage{
		{Role: "user", Content: "task"},
		{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("run_commands", args)}},
		{Role: "tool", ToolName: "run_commands", Content: `[{"result":"A","success":true}]`},
		{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("run_commands", args)}},
		{Role: "tool", ToolName: "run_commands", Content: `[{"result":"A","success":true}]`},
	}
	if st := analyzeHistoryR889(loop); outputAwarePollingR891(st, 3) {
		t.Fatalf("настоящий цикл принят за polling: calls=%d observed=%d", st.MaxRepeat, st.MaxObservedRepeat)
	}
}

func TestR891_StripToolHookContextsKeepsAnswer(t *testing.T) {
	msgs := []chatMessage{
		{Role: "user", Content: "task"},
		{Role: "tool", ToolName: "ask_question", Content: "Go"},
		{Role: "user", Content: `<hook_context source="ToolSuccess" tool_name="ask__question">The user has answered.</hook_context>`},
	}
	out, removed := stripToolHookContextsR891(msgs)
	if removed != 1 || len(out) != 2 {
		t.Fatalf("removed=%d len=%d, want 1/2", removed, len(out))
	}
	if out[1].Role != "tool" || out[1].Content != "Go" {
		t.Fatalf("ответ потерян: %+v", out[1])
	}
	for _, m := range out {
		if isToolHookContextR890(m.Content) {
			t.Fatalf("hook остался: %+v", m)
		}
	}
}

func TestR890_ClineCompactionAndToolHookIsResetCandidate(t *testing.T) {
	// Живой Cline после compaction: первый user — Context summary, после
	// ask_question Cline добавляет role=user <hook_context source="ToolSuccess">.
	// Именно хук ошибочно считался «новой инструкцией» и отключал reset.
	args := `{"question":"Какой стек?"}`
	msgs := []chatMessage{
		{Role: "system", Content: "system"},
		{Role: "user", Content: "Context summary: ## Goal Build a local Docker Hub"},
		{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("ask_question", args)}},
		{Role: "tool", ToolName: "ask_question", Content: "Go"},
		{Role: "user", Content: `<hook_context source="ToolSuccess" tool_name="ask__question" tool_call_id="call__ask__question">The user has answered the question.</hook_context>`},
		{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("ask_question", args)}},
		{Role: "tool", ToolName: "ask_question", Content: "Go"},
		{Role: "user", Content: `<hook_context source="ToolSuccess" tool_name="ask__question" tool_call_id="call__ask__question">The user has answered the question.</hook_context>`},
		{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("ask_question", args)}},
		{Role: "tool", ToolName: "ask_question", Content: "Go"},
		{Role: "user", Content: `<hook_context source="ToolSuccess" tool_name="ask__question" tool_call_id="call__ask__question">The user has answered the question.</hook_context>`},
	}
	d := classifyTurnPolicyR890(msgs)
	if d.Action != actionCleanResetR890 {
		t.Fatalf("action=%s reasons=%v, want clean_reset (compaction + tool hook + repeat)", d.Action, d.Reasons)
	}
	if !d.LastUserIsToolHook || d.RealUserMessages != 1 {
		t.Fatalf("hook=%v real_users=%d, want true/1 (summary, не hook)", d.LastUserIsToolHook, d.RealUserMessages)
	}
	if !strings.Contains(strings.Join(d.Reasons, ","), "tool_hook_after_loop") {
		t.Fatalf("reasons=%v", d.Reasons)
	}
	if d.KeepMessages == 0 || d.DropMessages == 0 {
		t.Fatalf("plan keep=%d drop=%d", d.KeepMessages, d.DropMessages)
	}
}

func TestR890_ContinuationAfterGuardIsResetCandidate(t *testing.T) {
	msgs := []chatMessage{
		{Role: "system", Content: "system"},
		{Role: "user", Content: "исходная задача"},
		{Role: "assistant", Content: "Инструмент «run_commands» вызван с теми же аргументами 3 раза подряд."},
		{Role: "user", Content: "продолжи"},
	}
	d := classifyTurnPolicyR890(msgs)
	if d.Action != actionCleanResetR890 {
		t.Fatalf("action=%s reasons=%v, want clean_reset", d.Action, d.Reasons)
	}
	if !d.LastUserIsResume || !d.PostTripResumption {
		t.Fatalf("resume=%v post_trip=%v, want true/true", d.LastUserIsResume, d.PostTripResumption)
	}
	if !strings.Contains(strings.Join(d.Reasons, ","), "continuation_after_loop") {
		t.Errorf("reasons=%v", d.Reasons)
	}
}

func TestR890_NewUserInstructionIsNotResetBehindUserBack(t *testing.T) {
	msgs := policyRepeatedHistoryR890()
	msgs = append(msgs, chatMessage{Role: "user", Content: "нет, используй другой реестр"})
	d := classifyTurnPolicyR890(msgs)
	if d.Action != actionNormalR890 {
		t.Fatalf("action=%s reasons=%v, want normal (новое указание пользователя)", d.Action, d.Reasons)
	}
	if !strings.Contains(strings.Join(d.Reasons, ","), "new_user_instruction") {
		t.Errorf("reasons=%v, нет new_user_instruction", d.Reasons)
	}
}

func TestR890_NoRealTaskHolds(t *testing.T) {
	d := classifyTurnPolicyR890([]chatMessage{
		{Role: "system", Content: "system"},
		{Role: "user", Content: "[TASK RESUMPTION] Please continue where you left off."},
	})
	if d.Action != actionHoldR890 {
		t.Fatalf("action=%s reasons=%v, want hold", d.Action, d.Reasons)
	}
	if !strings.Contains(strings.Join(d.Reasons, ","), "no_real_user_task") {
		t.Errorf("reasons=%v", d.Reasons)
	}
}

func TestR890_ResetPlanDropsGuardAndResumptions(t *testing.T) {
	msgs := []chatMessage{
		{Role: "system", Content: "system"},
		{Role: "user", Content: "task"},
		{Role: "assistant", Content: "Инструмент «run_commands» вызван с теми же аргументами 3 раза подряд."},
		{Role: "user", Content: "[TASK RESUMPTION] Please continue where you left off."},
		{Role: "assistant", ToolCalls: []ollamaToolCall{policyToolCallR890("run_commands", `{"command":"x"}`)}},
		{Role: "tool", ToolName: "run_commands", Content: policySuccessResultR890()},
	}
	kept, _, _, _, _, keep, drop := resetPlanR890(msgs)
	if keep == 0 || drop == 0 {
		t.Fatalf("keep=%d drop=%d", keep, drop)
	}
	for _, idx := range kept {
		if isLoopTripTextR887(msgs[idx].Content) {
			t.Fatalf("в план reset попал guard-текст: %+v", msgs[idx])
		}
		if isContinuationR890(msgs[idx].Content) {
			t.Fatalf("в план reset попало «продолжай»: %+v", msgs[idx])
		}
	}
}

func TestR890_DecisionGoesToTraceWithoutClientText(t *testing.T) {
	secret := "СЕКРЕТНЫЙ-ТЕКСТ"
	msgs := policyRepeatedHistoryR890()
	msgs[1].Content = secret
	d := classifyTurnPolicyR890(msgs)
	tr := newTurnTraceR889("req-r890", "m", "/api/chat", msgs)
	recordTurnPolicyR890(tr, d, "req-r890")
	snap := tr.Snapshot()
	if len(snap.Stages) != 1 || snap.Stages[0].Stage != "turn_policy" {
		t.Fatalf("stages=%+v", snap.Stages)
	}
	raw, _ := json.Marshal(snap)
	if strings.Contains(string(raw), secret) {
		t.Fatalf("текст клиента попал в трассу: %s", raw)
	}
	if snap.Stages[0].Fields["action"] != actionCleanResetR890 {
		t.Fatalf("action=%v", snap.Stages[0].Fields["action"])
	}
}

func TestR890_ModeOffAndShadow(t *testing.T) {
	t.Setenv("CPPWORKER_TURN_POLICY", "off")
	if got := turnPolicyModeR890(); got != turnPolicyOffR890 {
		t.Fatalf("off mode=%q", got)
	}
	t.Setenv("CPPWORKER_TURN_POLICY", "")
	if got := turnPolicyModeR890(); got != turnPolicyShadowR890 {
		t.Fatalf("default mode=%q, want shadow", got)
	}
	t.Setenv("CPPWORKER_TURN_POLICY", "on")
	if got := turnPolicyModeR890(); got != turnPolicyShadowR890 {
		t.Fatalf("R890 must treat on as shadow until R891, got %q", got)
	}
}
