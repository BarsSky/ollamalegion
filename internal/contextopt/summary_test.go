package contextopt

import (
	"encoding/json"
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/tokencount"
)

func TestSummaryBudgetFollowsKeepRelevance(t *testing.T) {
	cases := []struct {
		source, keep, want int
	}{
		{1000, 80, 800},
		{1000, 60, 600},
		{10, 40, 4},
		{0, 80, 0},
	}
	for _, tc := range cases {
		if got := SummaryBudgetTokens(tc.source, tc.keep); got != tc.want {
			t.Errorf("SummaryBudgetTokens(%d,%d)=%d, want %d", tc.source, tc.keep, got, tc.want)
		}
	}
	c := Defaults()
	c.Policy = PolicyHybrid
	c.Summary = SummaryAsync
	c.KeepRelevancePct = 100
	if err := c.Validate(); err == nil {
		t.Fatal("keepRelevance=100 must be rejected")
	}
	c.KeepRelevancePct = 95
	c.Policy = PolicyTrim
	if warn := strings.Join(c.Warnings(), " "); !strings.Contains(warn, "сводка async не используется") {
		t.Fatalf("expected trim+async summary warning, got %q", warn)
	}
}

func TestKeepRelevanceTightensTrimTarget(t *testing.T) {
	body := testBody(t, []map[string]interface{}{
		message("system", "sys"),
		message("user", strings.Repeat("u", 200)),
		message("assistant", strings.Repeat("a", 200)),
		message("user", strings.Repeat("v", 200)),
		message("assistant", strings.Repeat("b", 200)),
		message("user", "latest"),
	})
	c := testOnConfig()
	c.Window = 2000
	c.MaxPromptTokens = 1000
	c.ReserveTokens = 0
	c.TargetPct = 80
	c.KeepRelevancePct = 80
	if p, err := PlanTrim(c, 0, "/v1/chat/completions", body); err != nil || p.Plan.TargetTokens != 800 {
		t.Fatalf("keep=80 target = %d, err=%v", p.Plan.TargetTokens, err)
	}
	c.KeepRelevancePct = 60
	if p, err := PlanTrim(c, 0, "/v1/chat/completions", body); err != nil || p.Plan.TargetTokens != 600 {
		t.Fatalf("keep=60 target = %d, err=%v", p.Plan.TargetTokens, err)
	}
	// Мягкий keep не ослабляет явный targetPct: 60 < 80, поэтому действует 60.
	c.TargetPct = 55
	c.KeepRelevancePct = 90
	if p, err := PlanTrim(c, 0, "/v1/chat/completions", body); err != nil || p.Plan.TargetTokens != 550 {
		t.Fatalf("target=55 keep=90 target = %d, err=%v", p.Plan.TargetTokens, err)
	}
}

func TestPlanTrimCapturesDroppedMessagesForSummary(t *testing.T) {
	c := testOnConfig()
	body := testBody(t, []map[string]interface{}{
		message("system", "sys"),
		message("user", "DROPPED-USER "+strings.Repeat("x", 1000)),
		message("assistant", "DROPPED-ASSISTANT "+strings.Repeat("y", 1000)),
		message("user", "second kept"),
		message("assistant", "second answer"),
		message("user", "kept"),
	})
	c.MaxPromptTokens = tokencount.EstimateBytes(body) - 1
	got, err := PlanTrim(c, 0, "/v1/chat/completions", body)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.DroppedMessages) != 2 {
		t.Fatalf("dropped = %d, want 2", len(got.DroppedMessages))
	}
	joined := ""
	for _, m := range got.DroppedMessages {
		joined += string(m)
	}
	if !strings.Contains(joined, "DROPPED-USER") || !strings.Contains(joined, "DROPPED-ASSISTANT") {
		t.Fatalf("dropped messages missing expected content: %s", joined)
	}
	if strings.Contains(joined, "kept") {
		t.Fatalf("kept message leaked into dropped set: %s", joined)
	}
	planJSON, _ := json.Marshal(got.Plan)
	if strings.Contains(string(planJSON), "DROPPED") {
		t.Fatal("dropped message text leaked into TrimPlan JSON")
	}
}

func TestInjectSystemTextKeepsSingleSystem(t *testing.T) {
	body := testBody(t, []map[string]interface{}{
		message("system", "original system"),
		message("user", "old "+strings.Repeat("x", 1000)),
		message("assistant", "old answer"),
		message("user", "first kept"),
		message("assistant", "ok"),
		message("user", "latest"),
	})
	c := testOnConfig()
	c.MaxPromptTokens = tokencount.EstimateBytes(body) - 1
	trimmed, err := PlanTrim(c, 0, "/v1/chat/completions", body)
	if err != nil {
		t.Fatal(err)
	}
	summary := SummaryHeader(2, 0) + "\nThe old messages discussed X."
	out, ok := InjectSystemText(trimmed.Body, summary)
	if !ok {
		t.Fatal("inject failed")
	}
	_, msgs, err := parseChatBody(out)
	if err != nil {
		t.Fatal(err)
	}
	systemCount := 0
	hasSummary := false
	for _, m := range msgs {
		if m.role == "system" {
			systemCount++
			if strings.Contains(m.content, SummaryHeader(2, 0)) && strings.Contains(m.content, "discussed X") {
				hasSummary = true
			}
		}
	}
	if systemCount != 1 {
		t.Fatalf("system count = %d; cppworker would crash", systemCount)
	}
	if !hasSummary {
		t.Fatalf("summary not injected into system:\n%s", out)
	}
	// Сводка не попадает в план/наружу.
	planJSON, _ := json.Marshal(trimmed.Plan)
	if strings.Contains(string(planJSON), "discussed X") {
		t.Fatal("summary text leaked into TrimPlan JSON")
	}
}

func TestTurnIDAndMessageHashAreStable(t *testing.T) {
	a := testBody(t, []map[string]interface{}{message("user", "one"), message("assistant", "x"), message("user", "same?")})
	b := testBody(t, []map[string]interface{}{message("user", "different history"), message("assistant", "x"), message("user", "same?")})
	if TurnID(a) == "" || TurnID(a) != TurnID(b) {
		t.Fatalf("turn ID must depend on the last user message: %q vs %q", TurnID(a), TurnID(b))
	}
	c := testBody(t, []map[string]interface{}{message("user", "one"), message("assistant", "x"), message("user", "other")})
	if TurnID(c) == TurnID(a) {
		t.Fatal("different last user message produced the same turn ID")
	}
	ha := HashMessages([]json.RawMessage{json.RawMessage(`{"role":"user","content":"a"}`)})
	hb := HashMessages([]json.RawMessage{json.RawMessage(`{"role":"user","content":"a"}`)})
	hc := HashMessages([]json.RawMessage{json.RawMessage(`{"role":"user","content":"b"}`)})
	if ha == "" || ha != hb || ha == hc {
		t.Fatalf("HashMessages unstable: %q %q %q", ha, hb, hc)
	}
	pretty := HashMessages([]json.RawMessage{json.RawMessage("{\n  \"role\": \"user\",\n  \"content\": \"a\"\n}")})
	if pretty != ha {
		t.Fatalf("HashMessages must ignore JSON whitespace: %q vs %q", pretty, ha)
	}
}
