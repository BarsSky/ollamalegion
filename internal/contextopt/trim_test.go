package contextopt

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/tokencount"
)

func testOnConfig() Config {
	c := Defaults()
	c.Mode = ModeOn
	c.TriggerPct = 100
	c.TargetPct = 50
	c.ToolTrimChars = 1200
	return c
}

func testBody(t *testing.T, messages []map[string]interface{}) []byte {
	t.Helper()
	body := map[string]interface{}{
		"model":    "test-model",
		"stream":   false,
		"messages": messages,
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func message(role, content string) map[string]interface{} {
	return map[string]interface{}{"role": role, "content": content}
}

func assistantToolCall(id, name string) map[string]interface{} {
	return map[string]interface{}{
		"role":    "assistant",
		"content": "",
		"tool_calls": []map[string]interface{}{
			{"id": id, "type": "function", "function": map[string]interface{}{"name": name, "arguments": "{}"}},
		},
	}
}

func TestPlanTrimOffIsByteIdentical(t *testing.T) {
	c := testOnConfig()
	c.Mode = ModeOff
	body := testBody(t, []map[string]interface{}{
		message("system", strings.Repeat("s", 1000)),
		message("user", strings.Repeat("u", 1000)),
	})
	got, err := PlanTrim(c, 50, "/api/chat", body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Body, body) {
		t.Fatal("mode=off changed body bytes")
	}
	if got.Plan.Changed || got.Plan.MessagesRemoved != 0 || got.Plan.ToolOutputsTrimmed != 0 {
		t.Fatalf("mode=off plan = %+v", got.Plan)
	}
}

func TestPlanTrimBelowTriggerNoChanges(t *testing.T) {
	c := testOnConfig()
	body := testBody(t, []map[string]interface{}{
		message("system", "sys"),
		message("user", "hi"),
	})
	c.MaxPromptTokens = tokencount.EstimateBytes(body) + 100
	got, err := PlanTrim(c, 0, "/v1/chat/completions", body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Body, body) {
		t.Fatal("below-trigger request changed")
	}
	if got.Plan.Changed || got.Plan.BudgetTokens == 0 {
		t.Fatalf("plan = %+v", got.Plan)
	}
}

func TestPlanTrimDropsOldTurnsAndAddsMarker(t *testing.T) {
	c := testOnConfig()
	msgs := []map[string]interface{}{
		message("system", strings.Repeat("system prompt ", 20)),
		message("user", strings.Repeat("old-user ", 200)),
		message("assistant", strings.Repeat("old-assistant ", 200)),
		message("user", "second user"),
		message("assistant", "second assistant"),
		message("user", "latest user"),
		message("assistant", "latest assistant"),
	}
	body := testBody(t, msgs)
	before := tokencount.EstimateBytes(body)
	c.MaxPromptTokens = before - 1
	got, err := PlanTrim(c, 0, "/v1/chat/completions", body)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Plan.Changed || !got.Plan.MarkerAdded {
		t.Fatalf("expected compaction: %+v", got.Plan)
	}
	if got.Plan.MessagesRemoved == 0 {
		t.Fatalf("expected removed messages: %+v", got.Plan)
	}
	out := string(got.Body)
	if strings.Contains(out, strings.Repeat("old-user", 1)) || strings.Contains(out, strings.Repeat("old-assistant", 1)) {
		t.Fatalf("old protected turn was not removed:\n%s", out)
	}
	if !strings.Contains(out, "second user") || !strings.Contains(out, "latest user") || !strings.Contains(out, "latest assistant") {
		t.Fatalf("recent turns must be kept:\n%s", out)
	}
	if !strings.Contains(out, CompactedMarker) {
		t.Fatalf("marker missing:\n%s", out)
	}
	if strings.Count(out, CompactedMarker) != 1 {
		t.Fatalf("marker duplicated")
	}
	if got.Plan.AfterTokens >= before {
		t.Fatalf("after=%d before=%d", got.Plan.AfterTokens, before)
	}
	if strings.Contains(string(mustJSON(t, got.Plan)), "old-user") {
		t.Fatal("plan leaked message text")
	}
}

func TestPlanTrimMarkerDoesNotCreateSecondSystemMessage(t *testing.T) {
	// Живой дефект R914: cppworker падал (EOF, рестарт) на запросе с ДВУМЯ
	// system-сообщениями. Маркер обязан дописываться в существующий system, а не
	// создавать второй.
	c := testOnConfig()
	body := testBody(t, []map[string]interface{}{
		message("system", "original system prompt"),
		message("user", strings.Repeat("old user ", 300)),
		message("assistant", strings.Repeat("old assistant ", 300)),
		message("user", "second user"),
		message("assistant", "second answer"),
		message("user", "latest user"),
	})
	c.MaxPromptTokens = tokencount.EstimateBytes(body) - 1
	got, err := PlanTrim(c, 0, "/v1/chat/completions", body)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Plan.Changed || !got.Plan.MarkerAdded {
		t.Fatalf("expected compaction: %+v", got.Plan)
	}
	_, msgs, err := parseChatBody(got.Body)
	if err != nil {
		t.Fatal(err)
	}
	systemCount := 0
	systemWithMarker := false
	for _, m := range msgs {
		if m.role != "system" {
			continue
		}
		systemCount++
		if strings.Contains(m.content, CompactedMarker) {
			systemWithMarker = true
		}
	}
	if systemCount != 1 {
		t.Fatalf("optimizer created %d system messages; cppworker crashes on 2", systemCount)
	}
	if !systemWithMarker {
		t.Fatalf("marker was not merged into the existing system message:\n%s", got.Body)
	}
	if !strings.Contains(string(got.Body), "original system prompt") {
		t.Fatalf("original system prompt lost:\n%s", got.Body)
	}
}

func TestPlanTrimKeepsToolCallAndResultTogether(t *testing.T) {
	c := testOnConfig()
	c.ToolTrimChars = 0 // проверяем удаление группы целиком, не подменяя его tool-тримом
	msgs := []map[string]interface{}{
		message("system", "sys"),
		assistantToolCall("call-1", "read_file"),
		message("tool", strings.Repeat("tool-output ", 300)),
		message("user", "second user"),
		message("assistant", "second answer"),
		message("user", "latest user"),
		message("assistant", "latest answer"),
	}
	body := testBody(t, msgs)
	before := tokencount.EstimateBytes(body)
	c.MaxPromptTokens = before - 1
	got, err := PlanTrim(c, 0, "/api/chat", body)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Plan.Changed || got.Plan.MessagesRemoved == 0 {
		t.Fatalf("expected group drop: %+v", got.Plan)
	}
	out := string(got.Body)
	if strings.Contains(out, `"call-1"`) || strings.Contains(out, "read_file") || strings.Contains(out, "tool-output") {
		t.Fatalf("tool group was split or not fully removed:\n%s", out)
	}
	if !strings.Contains(out, "second user") || !strings.Contains(out, "latest answer") {
		t.Fatalf("protected tail lost:\n%s", out)
	}
}

func TestPlanTrimProtectsLatestToolGroupEvenAboveTail(t *testing.T) {
	c := testOnConfig()
	// The last two user messages are "old user" and "latest user": tail begins
	// at "old user", so this tool group is protected. This guards against a
	// future regression where a tail group is cut in half.
	body := testBody(t, []map[string]interface{}{
		message("system", "sys"),
		message("user", "old user"),
		assistantToolCall("tail-call", "run"),
		message("tool", "tail result"),
		message("user", "latest user"),
		message("assistant", "latest assistant"),
	})
	c.MaxPromptTokens = tokencount.EstimateBytes(body) - 1
	got, err := PlanTrim(c, 0, "/v1/chat/completions", body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got.Body), "tail-call") {
		t.Fatalf("latest protected tool group was removed: %+v", got.Plan)
	}
	if !strings.Contains(string(got.Body), "tail result") {
		t.Fatalf("latest protected tool result was removed: %+v", got.Plan)
	}
}

func TestPlanTrimToolOutputHeadTail(t *testing.T) {
	c := testOnConfig()
	c.ToolTrimChars = 100
	long := strings.Repeat("0123456789", 100)
	body := testBody(t, []map[string]interface{}{
		message("system", "sys"),
		message("user", "do it"),
		message("tool", long),
	})
	before := tokencount.EstimateBytes(body)
	c.MaxPromptTokens = before - 1
	got, err := PlanTrim(c, 0, "/api/chat", body)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Plan.Changed || got.Plan.ToolOutputsTrimmed != 1 {
		t.Fatalf("tool trim missing: %+v", got.Plan)
	}
	if got.Plan.MessagesRemoved != 0 || got.Plan.MarkerAdded {
		t.Fatalf("tool trim must not drop messages/add marker: %+v", got.Plan)
	}
	out := string(got.Body)
	if strings.Contains(out, long) {
		t.Fatal("long tool output still intact")
	}
	if !strings.Contains(out, "tool output trimmed") || !strings.Contains(out, "chars omitted") {
		t.Fatalf("trim marker missing in content:\n%s", out)
	}
	if !strings.Contains(out, "01234567890123456789") {
		t.Fatal("head of tool output lost")
	}
}

func TestPlanTrimIsDeterministicAndIdempotent(t *testing.T) {
	c := testOnConfig()
	body := testBody(t, []map[string]interface{}{
		message("system", strings.Repeat("sys ", 50)),
		message("user", strings.Repeat("u1 ", 200)),
		message("assistant", strings.Repeat("a1 ", 200)),
		message("user", "u2"),
		message("assistant", "a2"),
		message("user", "u3"),
		message("assistant", "a3"),
	})
	c.MaxPromptTokens = tokencount.EstimateBytes(body) - 1
	first, err := PlanTrim(c, 0, "/v1/chat/completions", body)
	if err != nil {
		t.Fatal(err)
	}
	second, err := PlanTrim(c, 0, "/v1/chat/completions", body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.Body, second.Body) {
		t.Fatal("same input produced different bodies")
	}
	again, err := PlanTrim(c, 0, "/v1/chat/completions", first.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again.Body, first.Body) {
		t.Fatalf("planner is not idempotent: %+v -> %+v", first.Plan, again.Plan)
	}
	if strings.Count(string(first.Body), CompactedMarker) > 1 {
		t.Fatal("compact marker duplicated")
	}
}

func TestPlanTrimUnsupportedAndInvalid(t *testing.T) {
	c := testOnConfig()
	body := []byte(`{"model":"m","prompt":"hello"}`)
	c.MaxPromptTokens = tokencount.EstimateBytes(body) - 1
	_, err := PlanTrim(c, 0, "/v1/completions", body)
	if !errors.Is(err, ErrNotChatBody) {
		t.Fatalf("err = %v, want ErrNotChatBody", err)
	}
	bad := testOnConfig()
	bad.TargetPct = 100
	if _, err := PlanTrim(bad, 0, "/api/chat", testBody(t, []map[string]interface{}{message("user", "x")})); err == nil {
		t.Fatal("invalid targetPct must fail validation before planning")
	}
}

func TestEffectiveBudgetAndClientEligibility(t *testing.T) {
	c := Defaults()
	c.ReserveTokens = 100
	if got := c.EffectiveBudget(1000); got != 900 {
		t.Fatalf("budget = %d", got)
	}
	c.MaxPromptTokens = 500
	if got := c.EffectiveBudget(1000); got != 500 {
		t.Fatalf("explicit budget = %d", got)
	}
	c.MaxPromptTokens = 2000
	// Явный бюджет не должен превышать окно-резерв: иначе preflight снова
	// увидит переполнение уже после «сжатия».
	if got := c.EffectiveBudget(1000); got != 900 {
		t.Fatalf("clamped budget = %d", got)
	}
	c = Defaults()
	c.Mode = ModeAuto
	c.ClientsAllow = []string{"cline"}
	c.ClientsDeny = []string{"openwebui"}
	if !c.AllowsClient("cline") || !c.AllowsClient("ClInE") {
		t.Fatal("allowlist case-insensitive match failed")
	}
	if c.AllowsClient("openwebui") || c.AllowsClient("") {
		t.Fatal("deny/empty client allowed in auto")
	}
	c.Mode = ModeOn
	if !c.AllowsClient("anything") {
		t.Fatal("mode=on should allow any client")
	}
	c.ClientsDeny = []string{"blocked"}
	if c.AllowsClient("blocked") {
		t.Fatal("deny must win in mode=on")
	}
	c.Mode = ModeOff
	if c.AllowsClient("cline") {
		t.Fatal("off must not allow")
	}
}

func mustJSON(t *testing.T, v interface{}) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
