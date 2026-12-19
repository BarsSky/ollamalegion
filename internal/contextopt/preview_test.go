package contextopt

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestPreviewComputesPlanEvenWhenModeOff(t *testing.T) {
	body := testBody(t, []map[string]interface{}{
		message("system", "sys"),
		message("user", strings.Repeat("old-user ", 300)),
		message("assistant", strings.Repeat("old-assistant ", 300)),
		message("user", "recent user"),
		message("assistant", "recent answer"),
		message("user", "latest user"),
	})
	cfg := Defaults()
	cfg.Mode = ModeOff
	cfg.Policy = PolicyHybrid
	cfg.Summary = SummaryAsync
	cfg.Window = 4096
	cfg.MaxPromptTokens = 1000
	cfg.TargetPct = 50
	cfg.KeepRelevancePct = 80
	cfg.ReserveTokens = 0
	store := newStore("")
	ResetRuntimeStats()
	before := store.SessionCount()
	out, err := BuildPreview(store, PreviewInput{Config: cfg, Body: body, Window: 4096, Client: "Cline"})
	if err != nil {
		t.Fatal(err)
	}
	if !out.PreviewOnly || out.ConfiguredMode != ModeOff || out.WouldApply {
		t.Fatalf("preview flags = %+v", out)
	}
	if !out.Plan.Changed || len(out.DroppedMessages) == 0 || len(out.ResultBody) == 0 {
		t.Fatalf("preview did not compute a plan: %+v", out.Plan)
	}
	if !strings.Contains(strings.Join(out.Warnings, " "), "mode=off") {
		t.Fatalf("missing mode=off warning: %v", out.Warnings)
	}
	if out.Summary.State != "none" || !out.Summary.WouldSchedule {
		t.Fatalf("summary preview = %+v", out.Summary)
	}
	if got := store.SessionCount(); got != before {
		t.Fatalf("preview created/changed sessions: %d -> %d", before, got)
	}
	if got := RuntimeSnapshot(); got.Calls != 0 || got.SummaryCalls != 0 || got.Applied != 0 {
		t.Fatalf("preview touched runtime statistics: %+v", got)
	}
}

func TestPreviewAdminSummaryTextComesFromCacheOnly(t *testing.T) {
	cfg := Defaults()
	cfg.Mode = ModeOn
	cfg.Policy = PolicyHybrid
	cfg.Summary = SummaryAsync
	cfg.Window = 4096
	cfg.MaxPromptTokens = 1000
	cfg.TargetPct = 50
	cfg.KeepRelevancePct = 80
	cfg.ReserveTokens = 0
	body := testBody(t, []map[string]interface{}{
		message("system", "sys"),
		message("user", strings.Repeat("old-user ", 300)),
		message("assistant", strings.Repeat("old-assistant ", 300)),
		message("user", "recent user"),
		message("assistant", "recent answer"),
		message("user", "latest user"),
	})
	store := newStore("")
	first, err := BuildPreview(store, PreviewInput{Config: cfg, Body: body, Window: 4096})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.DroppedMessages) == 0 {
		t.Fatal("test needs dropped messages")
	}
	const secretKey = "user:alice"
	secretText := "[сжато балансером: 2 сообщений, вычищено 0; полная история у клиента]\nCACHED-SUMMARY"
	id := SessionPublicID(secretKey)
	if _, ok := store.SessionTouch(secretKey, "headers", "m", "Cline"); !ok {
		t.Fatal("touch failed")
	}
	hash := HashMessages(first.DroppedMessages)
	if !store.SessionMarkSummaryPending(secretKey, hash, SummaryMeta{Executor: "same_backend", Model: "m"}) {
		t.Fatal("pending failed")
	}
	if !store.SessionSetSummary(secretKey, hash, secretText, SummaryMeta{Executor: "same_backend", Model: "m"}) {
		t.Fatal("set summary failed")
	}
	out, err := BuildPreview(store, PreviewInput{Config: cfg, Body: body, Window: 4096, SessionID: id})
	if err != nil {
		t.Fatal(err)
	}
	if out.Summary.State != string(SummaryReady) || out.Summary.Text != secretText {
		t.Fatalf("summary preview did not use cache: %+v", out.Summary)
	}
	if !out.Summary.WouldFit || !out.Summary.WouldApply || len(out.SummaryBody) == 0 {
		t.Fatalf("summary apply preview = %+v", out.Summary)
	}
	if out.Session == nil || out.Session.ID != id {
		t.Fatalf("session metadata missing: %+v", out.Session)
	}
	// Dry-run не должен менять состояние/счётчики и не должен выдавать текст в
	// обычном API-снимке сессий.
	ResetRuntimeStats()
	if _, err := BuildPreview(store, PreviewInput{Config: cfg, Body: body, Window: 4096, SessionID: id}); err != nil {
		t.Fatal(err)
	}
	if rt := RuntimeSnapshot(); rt.Calls != 0 || rt.SummaryCalls != 0 {
		t.Fatalf("preview touched runtime: %+v", rt)
	}
	sessionsJSON, _ := json.Marshal(store.Sessions())
	if strings.Contains(string(sessionsJSON), "CACHED-SUMMARY") {
		t.Fatalf("summary text leaked into normal session list: %s", sessionsJSON)
	}
}

func TestPreviewDoesNotPersistConfigOverride(t *testing.T) {
	path := t.TempDir() + "/" + FileName
	s := Init(path)
	cfg := Defaults()
	cfg.Mode = ModeOn
	if _, err := s.Update(cfg, "admin"); err != nil {
		t.Fatal(err)
	}
	override := cfg
	override.Mode = ModeOff
	override.Window = 4096
	override.MaxPromptTokens = 1000
	body := testBody(t, []map[string]interface{}{message("system", "s"), message("user", "u")})
	out, err := BuildPreview(s, PreviewInput{Config: override, Body: body, Window: 4096})
	if err != nil {
		t.Fatal(err)
	}
	if out.WouldApply {
		t.Fatal("needs mode on for wouldApply")
	}
	// Общий конфиг не изменился: preview не вызывает Update и ничего не пишет.
	if got := s.Current(); got.Mode != ModeOn {
		t.Fatalf("preview persisted override: %+v", got)
	}
}

func TestPreviewSummaryWithoutSessionIsMetadataOnly(t *testing.T) {
	cfg := Defaults()
	cfg.Mode = ModeOn
	cfg.Policy = PolicyHybrid
	cfg.Summary = SummaryAsync
	cfg.Window = 4096
	cfg.MaxPromptTokens = 1000
	cfg.TargetPct = 50
	body := testBody(t, []map[string]interface{}{
		message("system", "sys"),
		message("user", strings.Repeat("old ", 1000)),
		message("assistant", strings.Repeat("ans ", 1000)),
		message("user", "middle user"),
		message("assistant", "middle answer"),
		message("user", "recent"),
	})
	out, err := BuildPreview(newStore(""), PreviewInput{Config: cfg, Body: body, Window: 4096})
	if err != nil {
		t.Fatal(err)
	}
	if out.Summary.Enabled != true || out.Summary.State != "none" || out.Summary.Text != "" {
		t.Fatalf("summary without session = %+v", out.Summary)
	}
	if out.Summary.WouldApply || out.Session != nil {
		t.Fatalf("unexpected apply/session: %+v", out)
	}
}

// Чтобы preview-код не отрывался от TTL-семантики сессий: чтение по ID после
// истечения TTL должно честно сообщать «не найдено».
func TestPreviewSessionIDExpiresWithTTL(t *testing.T) {
	cfg := Defaults()
	cfg.TTLSec = 1
	s := newStore("")
	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.cfg = cfg
	s.SessionTouch("k", "headers", "m", "c")
	sessionID := SessionPublicID("k")
	now = now.Add(2 * time.Second)
	if _, _, ok := s.SessionPreviewByID(sessionID); ok {
		t.Fatal("expired session still visible to preview")
	}
}
