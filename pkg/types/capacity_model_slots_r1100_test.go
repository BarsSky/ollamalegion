//go:build llama_stub

package types

import "testing"

// R1100: operator maxConcurrentRequests is no longer an artificial ceiling
// over the slots a loaded model actually exposes. The worker owns parallel
// (max_slots); the balancer must route up to that fact.
func TestR1100_ModelSlotsOverrideOperatorCeiling(t *testing.T) {
	resetCapacityCachesR501()
	t.Cleanup(resetCapacityCachesR501)
	t.Setenv(capacityModeEnvR501, "on")

	b := &Backend{
		ID:                           "gpu",
		Type:                         BackendTypeLlamaCpp,
		RuntimeModelSlots:            2,
		RuntimeModelSlotsByModel:     map[string]int{"A": 1, "B": 1},
		RuntimeMaxConcurrentRequests: 1, // explicit operator value, must not cap facts
		RuntimeCapacityOperatorSet:   true,
	}
	if got, src := b.ResolveCapacity(); got != 2 || src != CapacitySourceModelSlots {
		t.Fatalf("ResolveCapacity() = (%d, %q), want (2, %q): model slots are the fact",
			got, src, CapacitySourceModelSlots)
	}
	if got := ResolveEffectiveCapacity(2, 1, false, 1); got != 2 {
		t.Fatalf("ResolveEffectiveCapacity(2, 1, ...) = %d, want 2", got)
	}
	if got, src := ResolveEffectiveCapacityV2WithSourceR501(2, 1, 0, 1); got != 2 || src != CapacitySourceModelSlots {
		t.Fatalf("ResolveEffectiveCapacityV2WithSourceR501(2, 1, 0, 1) = (%d, %q), want (2, %q)",
			got, src, CapacitySourceModelSlots)
	}
}
