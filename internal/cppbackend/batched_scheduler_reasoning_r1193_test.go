package cppbackend

import (
	"testing"

	"ollama-loadbalancer/c/bridge"
)

func TestR1193_ReasoningBlocksMTP(t *testing.T) {
	bs, err := NewBatchedScheduler(BatchedSchedulerConfig{
		Model:     &bridge.ModelHandle{},
		NParallel: 2,
		MTP:       true,
	})
	if err != nil {
		t.Fatalf("NewBatchedScheduler: %v", err)
	}
	id, state, err := bs.RegisterSession(BatchedSessionParams{
		Prompt:    []int32{1},
		MaxTokens: 4,
		Reasoning: true,
	})
	if err != nil {
		t.Fatalf("RegisterSession: %v", err)
	}
	if !state.Reasoning {
		t.Fatal("reasoning session must be marked for MTP fallback")
	}
	if !bs.mtpBlocked.Load() {
		t.Fatal("active reasoning session must block MTP for the batch")
	}
	if bs.mtpAllReady([]*BatchedSessionState{state}) {
		t.Fatal("MTP tick must not run while reasoning session is active")
	}
	bs.UnregisterSession(id)
	if bs.mtpBlocked.Load() {
		t.Fatal("MTP block must clear when the last session is unregistered")
	}
}
