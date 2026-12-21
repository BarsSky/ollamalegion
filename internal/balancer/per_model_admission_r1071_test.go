package balancer

import (
	"testing"
	"time"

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

// TestR1071_QueueWaitersAreKeyedByModel: a waiter for B must not be behind a
// waiter for A on the same backend, while queue stats still report the backend.
func TestR1071_QueueWaitersAreKeyedByModel(t *testing.T) {
	aq := newAdmissionQueue(time.Second)
	wa := aq.enqueueFor("bk", "A", "sA")
	wb := aq.enqueueFor("bk", "B", "sB")
	keyA := admissionQueueKeyR1071("bk", "A")
	keyB := admissionQueueKeyR1071("bk", "B")
	if !aq.canProceed(keyB, wb) {
		t.Fatal("B waiter is blocked by A waiter on the same backend")
	}
	if aq.canProceed(keyA, wb) {
		t.Fatal("B waiter must not be eligible in A's queue")
	}
	if !aq.canProceed(keyA, wa) {
		t.Fatal("A waiter must be eligible in A's queue")
	}
	stats := aq.stats(time.Second)
	if got := stats.ByBackend["bk"]; got != 2 {
		t.Fatalf("ByBackend[bk]=%d, want 2 (both model queues)", got)
	}
	if len(stats.WaitingDetail) != 2 {
		t.Fatalf("WaitingDetail=%d, want 2", len(stats.WaitingDetail))
	}
}
