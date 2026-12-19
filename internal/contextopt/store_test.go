package contextopt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreDefaultsOffInMemory(t *testing.T) {
	s := Init("")
	got := s.Current()
	if got.Mode != ModeOff {
		t.Fatalf("mode = %q, want off", got.Mode)
	}
	snap := s.Snapshot()
	if snap.Active {
		t.Fatal("off must not report active")
	}
	if snap.Persisted {
		t.Fatal("in-memory store must not report persistence")
	}
	if snap.Stage != "C3" {
		t.Fatalf("stage = %q", snap.Stage)
	}
}

func TestStoreUpdatePersistsAndAudits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	s := Init(path)
	cfg := Defaults()
	cfg.Mode = ModeOn
	cfg.Backend = "cppworker-gpu"
	cfg.Model = "qwen"
	cfg.Window = 131072
	cfg.MaxPromptTokens = 96000
	cfg.ClientsAllow = []string{"cline", "cline", "openwebui"}
	if _, err := s.Update(cfg, "skyadmin"); err != nil {
		t.Fatalf("update: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("persisted file: %v", err)
	}
	if !strings.Contains(string(raw), `"maxPromptTokens": 96000`) {
		t.Fatalf("persisted config missing maxPromptTokens:\n%s", raw)
	}

	// Новый Store читает файл и получает ту же конфигурацию.
	s2 := Init(path)
	got := s2.Current()
	if got.Mode != ModeOn || got.Backend != "cppworker-gpu" || got.MaxPromptTokens != 96000 {
		t.Fatalf("reloaded config = %+v", got)
	}
	if len(got.ClientsAllow) != 2 || got.ClientsAllow[0] != "cline" || got.ClientsAllow[1] != "openwebui" {
		t.Fatalf("reloaded clients = %#v", got.ClientsAllow)
	}
	snap := s2.Snapshot()
	if len(snap.Audit) != 0 {
		t.Fatalf("audit in memory should be empty after process restart, got %d", len(snap.Audit))
	}
	// Аудит живёт в процессе, где было изменение.
	snap1 := s.Snapshot()
	if len(snap1.Audit) != 1 || snap1.Audit[0].Actor != "skyadmin" || snap1.Audit[0].Action != "update" {
		t.Fatalf("audit = %#v", snap1.Audit)
	}
	if len(snap1.Audit[0].Changes) == 0 {
		t.Fatal("audit must list changed fields")
	}
	for _, ch := range snap1.Audit[0].Changes {
		if strings.Contains(ch.Old, "cline") || strings.Contains(ch.Old, "message") {
			t.Fatalf("audit contains unexpected content: %#v", ch)
		}
	}
}

func TestStoreUpdateInvalidDoesNotPersistOrChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	s := Init(path)
	cfg := Defaults()
	cfg.Mode = ModeShadow
	if _, err := s.Update(cfg, "admin"); err != nil {
		t.Fatalf("initial update: %v", err)
	}

	bad := Defaults()
	bad.KeepRelevancePct = 100
	if _, err := s.Update(bad, "admin"); err == nil {
		t.Fatal("expected validation error")
	}
	if got := s.Current(); got.Mode != ModeShadow {
		t.Fatalf("bad update changed config: %+v", got)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"mode": "off"`) {
		t.Fatalf("bad update must not persist:\n%s", raw)
	}
}

func TestStoreUpdateNoChangesNoAudit(t *testing.T) {
	s := Init("")
	before := s.Snapshot()
	if _, err := s.Update(Defaults(), "admin"); err != nil {
		t.Fatal(err)
	}
	after := s.Snapshot()
	if len(after.Audit) != len(before.Audit) {
		t.Fatalf("no-op update appended audit: %#v", after.Audit)
	}
}

func TestStoreResetToDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	s := Init(path)
	cfg := Defaults()
	cfg.Mode = ModeOn
	cfg.MaxPromptTokens = 5000
	cfg.Window = 8000
	if _, err := s.Update(cfg, "admin"); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Reset("admin")
	if err != nil {
		t.Fatal(err)
	}
	if snap.Config.Mode != ModeOff || snap.Config.MaxPromptTokens != 0 || snap.Config.Window != 0 {
		t.Fatalf("reset config = %+v", snap.Config)
	}
	if sn := s.Snapshot(); sn.Audit[len(sn.Audit)-1].Action != "reset" {
		t.Fatalf("reset audit = %#v", sn.Audit)
	}
	// Reset сохраняется на диск: следующий Init также видит defaults.
	if got := Init(path).Current(); got.Mode != ModeOff {
		t.Fatalf("reset not persisted: %+v", got)
	}
}

func TestStoreInvalidFileFallsBackToOff(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, []byte(`{"mode": "on", "keepRelevancePct": 100}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s := Init(path)
	got := s.Current()
	if got.Mode != ModeOff {
		t.Fatalf("invalid file must fall back to off, got %q", got.Mode)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("fallback defaults invalid: %v", err)
	}
}

