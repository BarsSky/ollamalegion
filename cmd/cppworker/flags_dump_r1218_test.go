package main

import (
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
)

func TestR1218_EffectiveSnapshotIncludesOperatorGates(t *testing.T) {
	prev := currentConfig
	currentConfig = &cppbackend.Config{
		EnableMoECache:        true,
		EnableNCPUMoe:         true,
		EnableMTP:             true,
		OperatorLoadShadow:    true,
		EnableBatchedParallel: true,
	}
	defer func() { currentConfig = prev }()
	snap := flagsEffectiveSnapshotR786()
	for _, key := range []string{
		"enable_moe_cache", "enable_n_cpu_moe", "enable_mtp",
		"operator_load_shadow", "enable_batched_parallel", "mtp_parallel",
	} {
		if _, ok := snap[key]; !ok {
			t.Fatalf("effective snapshot missing %q: %#v", key, snap)
		}
	}
}
