package logger

import (
	"testing"
	"time"
)

func TestLogJournalRotatesPreviousSession(t *testing.T) {
	dir := t.TempDir()
	j, err := OpenLogJournal(dir, DefaultLogJournalMaxBytes)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	j.Append(LogEntry{Time: time.Unix(1, 0), Level: "info", Message: "first"})
	j.Append(LogEntry{Time: time.Unix(2, 0), Level: "warn", Message: "second"})
	if err := j.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	next, err := OpenLogJournal(dir, DefaultLogJournalMaxBytes)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	prev := next.PreviousEntries(10)
	if len(prev) != 2 || prev[0].Message != "first" || prev[1].Message != "second" {
		t.Fatalf("previous session entries = %+v, want first,second", prev)
	}
	if prev[1].Level != "warn" || !prev[1].Time.Equal(time.Unix(2, 0)) {
		t.Fatalf("previous entry metadata lost: %+v", prev[1])
	}
	if err := next.Close(); err != nil {
		t.Fatalf("close next: %v", err)
	}
}

func TestLogBrokerRestoresPreviousWithoutRewritingIt(t *testing.T) {
	dir := t.TempDir()
	j, err := OpenLogJournal(dir, DefaultLogJournalMaxBytes)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	b := NewAggregatingLogBroker(10)
	b.AttachJournal(j)
	b.RestoreHistory([]LogEntry{{
		Time: time.Unix(10, 0), Level: "info", Message: "previous-session-entry",
	}})

	// Restored entries must be visible to the current broker and its exports.
	snap := b.Snapshot()
	if len(snap) != 1 || snap[0].Message != "previous-session-entry" {
		t.Fatalf("restored snapshot = %+v", snap)
	}

	b.Publish(LogEntry{Time: time.Unix(11, 0), Level: "info", Message: "current-session-entry"})
	snap = b.Snapshot()
	if len(snap) != 2 || snap[0].Message != "previous-session-entry" || snap[1].Message != "current-session-entry" {
		t.Fatalf("snapshot after publish = %+v", snap)
	}
	b.Stop()

	reopened, err := OpenLogJournal(dir, DefaultLogJournalMaxBytes)
	if err != nil {
		t.Fatalf("reopen after broker stop: %v", err)
	}
	prev := reopened.PreviousEntries(10)
	if len(prev) != 1 || prev[0].Message != "current-session-entry" {
		// Restored history was intentionally not written to the current session
		// file; only newly published entries belong in the next previous file.
		t.Fatalf("previous session file after stop = %+v, want only current-session-entry", prev)
	}
	if err := reopened.Close(); err != nil {
		t.Fatalf("close reopened: %v", err)
	}
}
