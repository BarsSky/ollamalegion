package contextopt

import (
	"strings"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/tokencount"
)

func TestC3_ClientCompactionMarkerDetection(t *testing.T) {
	body := testBody(t, []map[string]interface{}{
		message("system", "sys"),
		message("user", "old"),
		message("assistant", "Summary: the client compacted this history itself"),
		message("user", "latest"),
	})
	info, err := InspectHistory(body)
	if err != nil {
		t.Fatal(err)
	}
	if info.Messages != 4 || info.ClientCompactionReason != "marker" {
		t.Fatalf("history = %+v", info)
	}
	for _, content := range []string{
		"Compressed history: ...",
		"## Summary: ...",
		"[сводка] ...",
		"Сводка: ...",
	} {
		if !isClientCompactionMarker(content) {
			t.Errorf("marker not detected: %q", content)
		}
	}
	for _, content := range []string{
		"plain system prompt",
		"system prompt\n\n" + CompactedMarker,
		"[сжато балансером: 2 сообщений] ...",
		"Please provide a summary later.",
	} {
		if isClientCompactionMarker(content) {
			t.Errorf("false-positive marker: %q", content)
		}
	}
}

func TestC3_PlanTrimSkipsWhenClientCompactionMarkerPresent(t *testing.T) {
	c := testOnConfig()
	body := testBody(t, []map[string]interface{}{
		message("system", "Summary: client-side summary"),
		message("user", strings.Repeat("old ", 300)),
		message("assistant", strings.Repeat("answer ", 300)),
		message("user", "recent"),
		message("user", "latest"),
	})
	c.MaxPromptTokens = 1
	got, err := PlanTrim(c, 0, "/v1/chat/completions", body)
	if err != nil {
		t.Fatal(err)
	}
	if got.Plan.SkipReason != "marker" || got.Plan.Changed {
		t.Fatalf("plan = %+v", got.Plan)
	}
	if string(got.Body) != string(body) {
		t.Fatal("skipped plan changed the body")
	}
}

func TestC3_PreviewExposesClientCompactionSkipReason(t *testing.T) {
	cfg := testOnConfig()
	cfg.MaxPromptTokens = 200
	cfg.TargetPct = 50
	cfg.KeepRelevancePct = 80
	cfg.Window = 4096
	body := testBody(t, []map[string]interface{}{
		message("system", "Summary: client-side summary"),
		message("user", strings.Repeat("old ", 300)),
		message("assistant", strings.Repeat("answer ", 300)),
		message("user", "recent"),
		message("user", "latest"),
	})
	out, err := BuildPreview(newStore(""), PreviewInput{Config: cfg, Body: body, Window: 4096})
	if err != nil {
		t.Fatal(err)
	}
	if out.SkipReason != "marker" || out.WouldApply || len(out.Warnings) == 0 {
		t.Fatalf("preview = %+v", out)
	}
}

func TestC3_RelevanceDropsUnrelatedBeforeRelevantOldTurn(t *testing.T) {
	body := testBody(t, []map[string]interface{}{
		message("system", "sys"),
		message("user", "alpha deployment plan details"),
		message("assistant", "alpha deployment confirmed"),
		message("user", strings.Repeat("cooking recipe ", 500)),
		message("assistant", strings.Repeat("garden furniture ", 500)),
		message("user", "recent message"),
		message("assistant", "recent answer"),
		message("user", "latest question about alpha deployment"),
	})
	c := testOnConfig()
	c.TriggerPct = 100
	c.TargetPct = 99
	c.KeepRelevancePct = 99
	c.MaxPromptTokens = tokencount.EstimateBytes(body) - 1
	got, err := PlanTrim(c, 0, "/v1/chat/completions", body)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Plan.Changed {
		t.Fatalf("expected compaction: %+v", got.Plan)
	}
	joined := string(got.Body)
	if !strings.Contains(joined, "alpha deployment plan details") {
		t.Fatalf("relevant old turn was dropped:\n%s", joined)
	}
	if strings.Contains(joined, "cooking recipe") {
		t.Fatalf("least-relevant old unit was kept:\n%s", joined)
	}
}

func TestC3_HistoryShrinkAndClientSuppression(t *testing.T) {
	now := time.Date(2026, 12, 19, 21, 0, 0, 0, time.UTC)
	s := newStore("")
	s.now = func() time.Time { return now }
	s.cfg.TTLSec = 10
	if shrunk, first := s.SessionObserveHistory("key", 7); shrunk || !first {
		t.Fatalf("first observe = shrunk:%v first:%v", shrunk, first)
	}
	if shrunk, first := s.SessionObserveHistory("key", 8); shrunk || first {
		t.Fatalf("grow observe = shrunk:%v first:%v", shrunk, first)
	}
	if shrunk, _ := s.SessionObserveHistory("key", 5); !shrunk {
		t.Fatal("history shrink not detected")
	}
	s.NoteClientSelfCompaction("Cline", "header")
	if reason, ok := s.ClientSelfCompaction("cline"); !ok || reason != "header" {
		t.Fatalf("client suppression = %q %v", reason, ok)
	}
	if warnings := s.Snapshot().Warnings; len(warnings) == 0 ||
		!strings.Contains(strings.Join(warnings, "\n"), "self-compaction") {
		t.Fatalf("self-compaction warning missing: %v", warnings)
	}
	now = now.Add(11 * time.Second)
	if _, ok := s.ClientSelfCompaction("cline"); ok {
		t.Fatal("client suppression did not expire with TTL")
	}
}
