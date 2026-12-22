//go:build llama_stub

// capacity_operator_r1093_test.go — R1093.
//
// Two 1-slot models on one backend have two independent cppworker instances;
// a node-owned runtimeMax=1 is an echo of n_parallel, not an operator cap.
// The legacy resolver used to collapse them to one admission slot and label
// the value "operator". Auto=0 is an explicit operator decision and must not be
// overwritten by a heartbeat.
package types

import "testing"

func TestR1093_NodeOwnedRuntimeDoesNotCollapseTwoModels(t *testing.T) {
	// Even the legacy/off mode must not cap known model slots with a node-owned
	// runtimeMax; otherwise the shadow default silently keeps the bug alive.
	for _, mode := range []string{"off", "shadow", "on"} {
		t.Run(mode, func(t *testing.T) {
			resetCapacityCachesR501()
			t.Cleanup(resetCapacityCachesR501)
			t.Setenv(capacityModeEnvR501, mode)
			b := &Backend{
				ID:                "gpu",
				Type:              BackendTypeLlamaCpp,
				MaxConcurrentReqs: 1,
				// Two loaded models, each parallel=1.
				RuntimeModelSlots:            2,
				RuntimeModelSlotsByModel:     map[string]int{"A": 1, "B": 1},
				RuntimeMaxConcurrentRequests: 1,
				RuntimeCapacityFromNode:      true,
				NodeClaimedCapacity:          1,
			}
			got, src := b.ResolveCapacity()
			if got != 2 {
				t.Fatalf("effective=%d source=%q, want 2 (both model slots), not the node n_parallel=1", got, src)
			}
			if src != CapacitySourceModelSlots {
				t.Fatalf("source=%q, want %q: node-owned runtime is not an operator cap", src, CapacitySourceModelSlots)
			}
		})
	}
}

func TestR1093_AutoOperatorLimitDoesNotBecomeNodeOne(t *testing.T) {
	resetCapacityCachesR501()
	t.Cleanup(resetCapacityCachesR501)
	t.Setenv(capacityModeEnvR501, "on")
	b := &Backend{
		ID:                           "gpu",
		Type:                         BackendTypeLlamaCpp,
		RuntimeModelSlots:            2,
		RuntimeModelSlotsByModel:     map[string]int{"A": 1, "B": 1},
		RuntimeCapacityOperatorSet:   true, // operator chose auto (0)
		RuntimeMaxConcurrentRequests: 0,
		RuntimeCapacityFromNode:      false,
		NodeClaimedCapacity:          1,
	}
	got, src := b.ResolveCapacity()
	if got != 2 || src != CapacitySourceModelSlots {
		t.Fatalf("auto + two slots = (%d, %q), want (2, %q)", got, src, CapacitySourceModelSlots)
	}
}

func TestR1093_NodeOwnedRuntimeIsAutoForOperatorInput(t *testing.T) {
	nodeOwned := &Backend{
		ID:                           "gpu",
		RuntimeCapacityFromNode:      true,
		RuntimeMaxConcurrentRequests: 1,
	}
	if got := nodeOwned.OperatorCapacityLimit(); got != 0 {
		t.Fatalf("node-owned runtime shown as operator limit=%d, want 0 (auto)", got)
	}
	legacyExplicit := &Backend{
		ID:                           "gpu",
		RuntimeCapacityFromNode:      false,
		RuntimeMaxConcurrentRequests: 2,
	}
	if got := legacyExplicit.OperatorCapacityLimit(); got != 2 {
		t.Fatalf("legacy explicit operator limit=%d, want 2", got)
	}
}

func TestR1093_ExplicitOperatorLimitDoesNotCapModelSlotsR1100(t *testing.T) {
	resetCapacityCachesR501()
	t.Cleanup(resetCapacityCachesR501)
	t.Setenv(capacityModeEnvR501, "on")
	b := &Backend{
		ID:                           "gpu",
		Type:                         BackendTypeLlamaCpp,
		RuntimeModelSlots:            2,
		RuntimeModelSlotsByModel:     map[string]int{"A": 1, "B": 1},
		RuntimeCapacityOperatorSet:   true,
		RuntimeMaxConcurrentRequests: 1, // operator intent, not a hard model-slot ceiling
		RuntimeCapacityFromNode:      false,
	}
	got, src := b.ResolveCapacity()
	if got != 2 || src != CapacitySourceModelSlots {
		t.Fatalf("explicit operator intent = (%d, %q), want (2, %q): R1100 model slots are the fact",
			got, src, CapacitySourceModelSlots)
	}
}
