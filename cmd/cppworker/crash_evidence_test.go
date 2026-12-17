package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCrashEvidenceRotatesPreviousRun(t *testing.T) {
	dir := t.TempDir()
	current := filepath.Join(dir, "crash.json")
	previous := current + ".previous"
	first := crashEvidenceSnapshot{
		SavedAt:   time.Now().UTC().Add(-time.Minute),
		LlamaTail: []string{"ggml-rpc: remote server crashed"},
	}
	if err := writeCrashEvidence(current, first); err != nil {
		t.Fatal(err)
	}
	rotateCrashEvidence(current, previous)
	second := crashEvidenceSnapshot{SavedAt: time.Now().UTC(), LlamaTail: []string{"new run"}}
	if err := writeCrashEvidence(current, second); err != nil {
		t.Fatal(err)
	}
	rawPrev, err := os.ReadFile(previous)
	if err != nil {
		t.Fatalf("previous snapshot missing: %v", err)
	}
	var got crashEvidenceSnapshot
	if err := json.Unmarshal(rawPrev, &got); err != nil {
		t.Fatalf("previous snapshot invalid: %v", err)
	}
	if len(got.LlamaTail) != 1 || got.LlamaTail[0] != "ggml-rpc: remote server crashed" {
		t.Fatalf("previous tail = %v, want crashed line", got.LlamaTail)
	}
	// Текущий файл после ротации не должен содержать строки прошлого запуска.
	rawCurrent, err := os.ReadFile(current)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawCurrent), "remote server crashed") {
		t.Fatalf("current snapshot leaked previous-run line: %s", rawCurrent)
	}
}

func TestCrashEvidenceHandlerShowsPrevious(t *testing.T) {
	dir := t.TempDir()
	current := filepath.Join(dir, "cppworker-crash-evidence.json")
	previous := current + ".previous"
	t.Setenv(crashEvidenceEnv, current)
	if err := writeCrashEvidence(current, crashEvidenceSnapshot{
		SavedAt:      time.Now().UTC(),
		LoadFailures: map[string]loadFailureEntry{"m": {Model: "m", Err: "current"}},
	}); err != nil {
		t.Fatal(err)
	}
	// Снимок прошлого запуска — то, что оператор должен увидеть после restart.
	if err := writeCrashEvidence(previous, crashEvidenceSnapshot{
		SavedAt:   time.Now().UTC().Add(-time.Minute),
		LlamaTail: []string{"abort while loading"},
	}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/cppworker/crash-evidence", nil)
	handleCrashEvidence(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var out struct {
		Enabled  bool                   `json:"enabled"`
		Current  map[string]interface{} `json:"current"`
		Previous map[string]interface{} `json:"previous"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("handler response invalid: %v body=%s", err, rec.Body.String())
	}
	if !out.Enabled {
		t.Fatal("crash evidence must be enabled with explicit path")
	}
	prevTail, _ := out.Previous["llamaTail"].([]interface{})
	if len(prevTail) != 1 || prevTail[0] != "abort while loading" {
		t.Fatalf("previous.llamaTail = %v, want abort line", prevTail)
	}
	if out.Current == nil {
		t.Fatal("current snapshot missing")
	}
}

func TestCrashEvidenceBuildsFromWorkerSources(t *testing.T) {
	loadFailures.clear("crash-evidence-test-model")
	loadFailures.record("crash-evidence-test-model", os.ErrPermission)
	t.Cleanup(func() { loadFailures.clear("crash-evidence-test-model") })
	snap := buildCrashEvidenceSnapshot(time.Now())
	if snap.SavedAt.IsZero() {
		t.Fatal("SavedAt is zero")
	}
	if len(snap.LoadFailures) == 0 {
		t.Fatal("load failures not included in snapshot")
	}
}
