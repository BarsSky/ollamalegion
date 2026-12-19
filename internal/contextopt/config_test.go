package contextopt

import (
	"strings"
	"testing"
)

func TestDefaultsAreOffAndValid(t *testing.T) {
	def := Defaults()
	if def.Mode != ModeOff {
		t.Fatalf("mode = %q, want off", def.Mode)
	}
	if err := def.Validate(); err != nil {
		t.Fatalf("defaults must be valid: %v", err)
	}
	if got := def.Clone(); got.Mode != def.Mode || len(got.ClientsAllow) != 0 {
		t.Fatalf("clone: %+v", got)
	}
	// Defensive copy: изменения копии не должны менять defaults.
	got := def.Clone()
	got.ClientsAllow = append(got.ClientsAllow, "cline")
	if len(def.ClientsAllow) != 0 {
		t.Fatal("Clone shared ClientsAllow slice with source")
	}
}

func TestConfigValidation(t *testing.T) {
	base := Defaults()
	tests := []struct {
		name string
		edit func(*Config)
		want string
	}{
		{"mode", func(c *Config) { c.Mode = "loud" }, "mode:"},
		{"policy", func(c *Config) { c.Policy = "summary-only" }, "policy:"},
		{"summary", func(c *Config) { c.Summary = "sync" }, "summary:"},
		{"executor", func(c *Config) { c.Executor = "remote" }, "executor:"},
		{"dedicated backend", func(c *Config) { c.Executor = ExecutorDedicated; c.Model = "m" }, "backend:"},
		{"dedicated model", func(c *Config) { c.Executor = ExecutorDedicated; c.Backend = "b" }, "model:"},
		{"trigger low", func(c *Config) { c.TriggerPct = 0 }, "triggerPct:"},
		{"trigger high", func(c *Config) { c.TriggerPct = 101 }, "triggerPct:"},
		{"target", func(c *Config) { c.TargetPct = 0 }, "targetPct:"},
		{"target >= trigger", func(c *Config) { c.TriggerPct = 90; c.TargetPct = 90 }, "targetPct:"},
		{"keep 100", func(c *Config) { c.KeepRelevancePct = 100 }, "keepRelevancePct:"},
		{"ttl", func(c *Config) { c.TTLSec = 0 }, "ttlSec:"},
		{"sessions", func(c *Config) { c.MaxSessions = 0 }, "maxSessions:"},
		{"budget", func(c *Config) { c.MaxPromptTokens = -1 }, "maxPromptTokens:"},
		{"budget over window", func(c *Config) { c.Window = 1000; c.MaxPromptTokens = 1001 }, "maxPromptTokens:"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base.Clone()
			tc.edit(&cfg)
			err := cfg.Validate()
			if err == nil {
				t.Fatalf("want error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err, tc.want)
			}
		})
	}
}

func TestConfigNormalizeAndWarnings(t *testing.T) {
	cfg := Defaults()
	cfg.Mode = " AUTO "
	cfg.Policy = " TRIM "
	cfg.Summary = " OFF "
	cfg.Executor = " SAME_BACKEND "
	cfg.ClientsAllow = []string{" cline ", "cline", ""}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if cfg.Mode != ModeAuto || cfg.Policy != PolicyTrim || cfg.Executor != ExecutorSameBackend {
		t.Fatalf("not normalized: %+v", cfg)
	}
	if len(cfg.ClientsAllow) != 1 || cfg.ClientsAllow[0] != "cline" {
		t.Fatalf("clients not cleaned: %#v", cfg.ClientsAllow)
	}
	// auto без allowlist — предупреждение, но не блокировка.
	auto := Defaults()
	auto.Mode = ModeAuto
	auto.Validate()
	var has bool
	for _, w := range auto.Warnings() {
		if strings.Contains(w, "clientsAllow") {
			has = true
		}
	}
	if !has {
		t.Fatalf("auto without allowlist must warn: %#v", auto.Warnings())
	}
	high := Defaults()
	high.KeepRelevancePct = 95
	if err := high.Validate(); err != nil {
		t.Fatalf("95%% relevance must be allowed (warning only): %v", err)
	}
	if !strings.Contains(strings.Join(high.Warnings(), "|"), "keepRelevancePct") {
		t.Fatalf(">90 warning missing: %#v", high.Warnings())
	}
	ded := Defaults()
	ded.Executor = ExecutorDedicated
	ded.Backend = "cyborg"
	ded.Model = "qwen3-4b"
	if err := ded.Validate(); err != nil {
		t.Fatalf("dedicated config: %v", err)
	}
	// При summary=off и dedicated виден warning, а не отказ.
	if !strings.Contains(strings.Join(ded.Warnings(), "|"), "summary=off") {
		t.Fatalf("dedicated/summary off warning missing: %#v", ded.Warnings())
	}
}

func TestChangesTo(t *testing.T) {
	oldCfg := Defaults()
	newCfg := oldCfg.Clone()
	newCfg.Mode = ModeShadow
	newCfg.ClientsAllow = []string{"cline"}
	changes := ChangesTo(oldCfg, newCfg)
	if len(changes) != 2 {
		t.Fatalf("changes = %#v, want 2", changes)
	}
	if changes[0].Field != "clientsAllow" || changes[1].Field != "mode" {
		t.Fatalf("unexpected order/fields: %#v", changes)
	}
	if changes[1].Old != `"off"` || changes[1].New != `"shadow"` {
		t.Fatalf("mode change = %#v", changes[1])
	}
	if got := ChangesTo(oldCfg, oldCfg.Clone()); len(got) != 0 {
		t.Fatalf("identical configs changed: %#v", got)
	}
}
