package cppbackend

import "testing"

func TestR1134_SetOperatorFeatureGates(t *testing.T) {
	b := NewBackend(Config{})
	b.SetOperatorFeatureGates(true, true, false, true)
	cfg := b.Config()
	if !cfg.EnableMoECache || !cfg.EnableNCPUMoe || cfg.EnableMTP || !cfg.OperatorLoadShadow {
		t.Fatalf("gates = %v/%v/%v/%v, want true/true/false/true",
			cfg.EnableMoECache, cfg.EnableNCPUMoe, cfg.EnableMTP, cfg.OperatorLoadShadow)
	}
}
