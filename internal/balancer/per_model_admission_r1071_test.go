package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// TestR1071_TwoModelsOneSlotEachDoNotSerialize — PM Stage 0/1 artifact:
// one backend, two loaded models with max_slots=1 each. Acquiring A must not
// consume B's only slot, while a second A must still be refused.
func TestR1071_TwoModelsOneSlotEachDoNotSerialize(t *testing.T) {
	t.Setenv("LB_CAPACITY_FROM_MODEL_SLOTS", "true")
	p := capacityHarness(t, 1, 0)
	poller := &llamaCppMetricsPoller{proxy: p}
	poller.adoptCapacityFromLoadedModels("bk", []types.LlamaCppModel{
		{Name: "A", State: "loaded", MaxSlots: 1, Parallel: 1},
		{Name: "B", State: "loaded", MaxSlots: 1, Parallel: 1},
	})

	if !p.tryAcquireSlotForModel("bk", "A") {
		t.Fatal("A: first slot was not acquired")
	}
	if !p.tryAcquireSlotForModel("bk", "B") {
		t.Fatal("B: blocked by A although B has its own free slot")
	}
	if p.tryAcquireSlotForModel("bk", "A") {
		t.Fatal("A: second concurrent slot exceeded model capacity=1")
	}
	p.releaseSlotForModel("bk", "A")
	if !p.tryAcquireSlotForModel("bk", "A") {
		t.Fatal("A: slot was not returned after release")
	}
}
