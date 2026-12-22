package main

import (
	"path/filepath"
	"testing"
)

func TestLogHistoryDirR1097(t *testing.T) {
	t.Setenv("LB_LOG_HISTORY_DIR", "")
	got := logHistoryDirR1097("/app/data/state.json")
	if want := filepath.Join("/app/data", "logs"); got != want {
		t.Fatalf("derived dir = %q, want %q", got, want)
	}

	t.Setenv("LB_LOG_HISTORY_DIR", "/var/lib/ollama-log-history")
	if got := logHistoryDirR1097("/app/data/state.json"); got != "/var/lib/ollama-log-history" {
		t.Fatalf("override dir = %q", got)
	}
	t.Setenv("LB_LOG_HISTORY_DIR", "")
	if got := logHistoryDirR1097(""); got != "/app/data/logs" {
		t.Fatalf("fallback dir = %q", got)
	}
}
