package contextopt

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSessionsTTLLRUAndDelete(t *testing.T) {
	s := Init("")
	cfg := Defaults()
	cfg.Mode = ModeOn
	cfg.TTLSec = 10
	cfg.MaxSessions = 2
	if _, err := s.Update(cfg, "admin"); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 19, 18, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	s.SessionTouch("key-a", "headers", "model", "Cline")
	now = now.Add(time.Second)
	s.SessionTouch("key-b", "body", "model", "OpenWebUI")
	now = now.Add(time.Second)
	s.SessionTouch("key-a", "headers", "model", "Cline") // a снова свежая
	now = now.Add(time.Second)
	s.SessionTouch("key-c", "conv-hash", "model", "") // должен вытеснить b

	if s.SessionCount() != 2 {
		t.Fatalf("count = %d, want 2", s.SessionCount())
	}
	ids := newSessionID("key-a")
	// b вытеснена, a и c остались.
	if !s.DeleteSession(newSessionID("key-c")) {
		t.Fatal("expected key-c present")
	}
	if s.DeleteSession(newSessionID("key-b")) {
		t.Fatal("key-b should have been evicted by LRU")
	}
	if s.SessionCount() != 1 {
		t.Fatalf("count after delete = %d, want 1", s.SessionCount())
	}
	if !s.DeleteSession(ids) {
		t.Fatal("expected key-a present")
	}
	if s.SessionCount() != 0 {
		t.Fatalf("count after all deletes = %d", s.SessionCount())
	}

	s.SessionTouch("expiring", "headers", "model", "Cline")
	now = now.Add(11 * time.Second)
	if got := s.SessionCount(); got != 0 {
		t.Fatalf("TTL did not remove session: count=%d", got)
	}
}

func TestSessionSummaryCacheAndPrivacy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	s := Init(path)
	cfg := Defaults()
	cfg.Mode = ModeOn
	cfg.Policy = PolicyHybrid
	cfg.Summary = SummaryAsync
	if _, err := s.Update(cfg, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.SessionTouch("user:alice", "headers", "qwen", "Cline"); !ok {
		t.Fatal("touch failed")
	}
	if !s.SessionMarkSummaryPending("user:alice", "hash-1", SummaryMeta{Executor: "same_backend", Model: "qwen", Messages: 3}) {
		t.Fatal("mark pending failed")
	}
	if got := s.SessionSummaryPending("user:alice", "hash-1"); !got {
		t.Fatal("pending not reported")
	}
	if s.SessionMarkSummaryPending("user:alice", "hash-2", SummaryMeta{}) {
		t.Fatal("second concurrent summary must not start")
	}
	secret := "SECRET-CONVERSATION-TEXT should never be in the API"
	if !s.SessionSetSummary("user:alice", "hash-1", secret, SummaryMeta{Executor: "same_backend", Model: "qwen", Messages: 3}) {
		t.Fatal("set summary failed")
	}
	if text, state, ok := s.SessionSummary("user:alice", "hash-1"); !ok || state != SummaryReady || text != secret {
		t.Fatalf("summary cache = (%q,%q,%v)", text, state, ok)
	}
	if _, _, ok := s.SessionSummary("user:alice", "other-hash"); ok {
		t.Fatal("summary from another prefix must not be reused")
	}

	// Наружу — только метаданные; ни ключа, ни текста.
	info := s.Sessions()
	raw, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) || strings.Contains(string(raw), "user:alice") {
		t.Fatalf("API snapshot leaked private session data: %s", raw)
	}
	if !strings.Contains(string(raw), newSessionID("user:alice")) {
		t.Fatalf("API snapshot misses hashed session ID: %s", raw)
	}

	// Сессии не пишутся на диск: в файле настроек только конфиг.
	fileData, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fileData), secret) || strings.Contains(string(fileData), "user:alice") ||
		strings.Contains(string(fileData), "hash-1") {
		t.Fatalf("session data leaked into persisted config: %s", fileData)
	}

	// Смена префикса: старую сводку не отдаём, но новая pending-задача возможна.
	if !s.SessionMarkSummaryPending("user:alice", "hash-2", SummaryMeta{}) {
		t.Fatal("new pending after ready should be allowed")
	}
	s.SessionFailSummary("user:alice", "hash-2", "summary_backend_unavailable")
	if _, state, ok := s.SessionSummary("user:alice", "hash-2"); ok || state != SummaryFailed {
		t.Fatalf("failed summary state = %q, ok=%v", state, ok)
	}
}

func TestSessionsDoNotSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	s := Init(path)
	cfg := Defaults()
	cfg.Mode = ModeOn
	if _, err := s.Update(cfg, "admin"); err != nil {
		t.Fatal(err)
	}
	s.SessionTouch("user:alice", "headers", "m", "Cline")
	if s.SessionCount() != 1 {
		t.Fatal("session was not created")
	}
	s2 := Init(path)
	if got := s2.SessionCount(); got != 0 {
		t.Fatalf("sessions survived restart: %d", got)
	}
}

func TestSessionSummaryRetryOnlyOnNewTurn(t *testing.T) {
	s := Init("")
	s.SessionTouch("k", "headers", "m", "Cline")
	if !s.SessionMarkSummaryPending("k", "h", SummaryMeta{}) {
		t.Fatal("pending failed")
	}
	s.SessionNoteCompaction("k", "turn-1", 100, 80)
	s.SessionFailSummary("k", "h", "summary_http_500")
	if !s.SessionSummaryRetryAllowed("k", "h", "turn-2") {
		t.Fatal("new turn must be allowed to retry a failed summary")
	}
	if s.SessionSummaryRetryAllowed("k", "h", "turn-1") {
		t.Fatal("same turn must not retry a failed summary")
	}
}

func TestSessionCompactionsPerTurn(t *testing.T) {
	s := Init("")
	s.SessionTouch("conv:abc", "conv-hash", "model", "curl")
	if !s.SessionCanCompact("conv:abc", "turn-1", 1) {
		t.Fatal("first compaction of a new turn must be allowed")
	}
	s.SessionNoteCompaction("conv:abc", "turn-1", 1000, 800)
	if s.SessionCanCompact("conv:abc", "turn-1", 1) {
		t.Fatal("second compaction of the same turn must be blocked")
	}
	if !s.SessionCanCompact("conv:abc", "turn-2", 1) {
		t.Fatal("new turn must reset the limit")
	}
	if !s.SessionCanCompact("conv:abc", "turn-2", 0) {
		t.Fatal("limit 0 means unlimited")
	}
}

func TestSessionTTLPrunedFromSnapshotCount(t *testing.T) {
	s := Init("")
	cfg := Defaults()
	cfg.TTLSec = 5
	if _, err := s.Update(cfg, "admin"); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 19, 18, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.SessionTouch("k", "headers", "m", "c")
	if snap := s.Snapshot(); snap.Sessions != 1 {
		t.Fatalf("snapshot sessions = %d, want 1", snap.Sessions)
	}
	now = now.Add(6 * time.Second)
	if snap := s.Snapshot(); snap.Sessions != 0 {
		t.Fatalf("snapshot sessions after TTL = %d, want 0", snap.Sessions)
	}
}
