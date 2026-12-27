//go:build llama_stub

package cppbackend

import (
	"context"
	"strings"
	"testing"
	"time"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/pkg/types"
)

func r1101Plan() *types.SlotPlan {
	return &types.SlotPlan{
		Version:  types.SlotPlanVersion,
		TotalCtx: 32768,
		Classes: []types.SlotPlanClass{
			{Name: "small", Count: 1, Ctx: 8192},
			{Name: "big", Count: 1, Ctx: 24576},
		},
	}
}

func TestR1101_NormalizeSlotPlanLoadOpts(t *testing.T) {
	opts := LoadModelOpts{
		ContextSize:   12345,
		ContextPerSeq: 4096,
		Parallel:      1,
		Advanced:      &types.LlamaAdvanced{},
		SlotPlan:      r1101Plan(),
	}
	if err := NormalizeSlotPlanLoadOptsR1101(&opts); err != nil {
		t.Fatalf("NormalizeSlotPlanLoadOptsR1101: %v", err)
	}
	if opts.ContextSize != 49152 || opts.ContextPerSeq != 24576 || opts.Parallel != 2 {
		t.Fatalf("opts context/parallel = (%d,%d,%d), want (49152,24576,2)",
			opts.ContextSize, opts.ContextPerSeq, opts.Parallel)
	}
	if opts.Advanced == nil || opts.Advanced.KVUnified == nil || !*opts.Advanced.KVUnified {
		t.Fatal("kv_unified must be true for slot plan")
	}
	if opts.EnableBatchedParallel == nil || !*opts.EnableBatchedParallel {
		t.Fatal("multi-slot plan must enable batched parallel")
	}
}

func TestR1157_MTPWithSlotPlanRejected(t *testing.T) {
	t.Setenv("CPPWORKER_ENABLE_MTP_PARALLEL", "0")
	mtp := true
	opts := LoadModelOpts{
		SlotPlan:     r1101Plan(),
		OperatorLoad: &types.OperatorLoadOptions{MTP: &mtp},
	}
	err := NormalizeSlotPlanLoadOptsR1101(&opts)
	if err == nil || !strings.Contains(err.Error(), "MTP+slotPlan is disabled") {
		t.Fatalf("MTP+slotPlan error = %v, want explicit fail-closed when disabled", err)
	}
	t.Setenv("CPPWORKER_ENABLE_MTP_PARALLEL", "1")
	opts = LoadModelOpts{
		SlotPlan:     r1101Plan(),
		OperatorLoad: &types.OperatorLoadOptions{MTP: &mtp},
	}
	if err := NormalizeSlotPlanLoadOptsR1101(&opts); err != nil {
		t.Fatalf("parallel-MTP gate must allow MTP+slotPlan: %v", err)
	}
	t.Setenv("CPPWORKER_ENABLE_MTP_PARALLEL", "")
	mtpOff := false
	opts = LoadModelOpts{
		SlotPlan:     r1101Plan(),
		OperatorLoad: &types.OperatorLoadOptions{MTP: &mtpOff},
	}
	if err := NormalizeSlotPlanLoadOptsR1101(&opts); err != nil {
		t.Fatalf("MTP=false with slotPlan must remain allowed: %v", err)
	}
}

func TestR1101_NormalizeSlotPlanRejectsConflicts(t *testing.T) {
	off := false
	opts := LoadModelOpts{SlotPlan: r1101Plan(), EnableBatchedParallel: &off}
	if err := NormalizeSlotPlanLoadOptsR1101(&opts); err == nil {
		t.Fatal("multi-slot plan with batched=false must fail")
	}
	opts = LoadModelOpts{SlotPlan: r1101Plan(), Advanced: &types.LlamaAdvanced{KVUnified: &off}}
	if err := NormalizeSlotPlanLoadOptsR1101(&opts); err == nil {
		t.Fatal("plan with kv_unified=false must fail")
	}
}

func TestR1101_ReservedSeqRegistration(t *testing.T) {
	bs, err := NewBatchedScheduler(BatchedSchedulerConfig{Model: &bridge.ModelHandle{}, NParallel: 2})
	if err != nil {
		t.Fatalf("NewBatchedScheduler: %v", err)
	}
	id, state, err := bs.RegisterSessionAtSeq(BatchedSessionParams{Prompt: []int32{1}, MaxTokens: 1}, 1)
	if err != nil || state == nil || state.SeqID != 1 {
		t.Fatalf("reserved register = id=%v state=%+v err=%v, want seq=1", id, state, err)
	}
	if _, _, err := bs.RegisterSessionAtSeq(BatchedSessionParams{Prompt: []int32{1}, MaxTokens: 1}, 1); err == nil {
		t.Fatal("duplicate reserved seq_id must fail")
	}
	_, state2, err := bs.RegisterSession(BatchedSessionParams{Prompt: []int32{1}, MaxTokens: 1})
	if err != nil || state2 == nil || state2.SeqID != 0 {
		t.Fatalf("automatic alloc = state=%+v err=%v, want seq=0", state2, err)
	}
}

func TestR1101_SlotPlanNeedTokensAndPlanManager(t *testing.T) {
	mgr, comp, err := NewSlotPlanManagerR1101(r1101Plan(), 32768)
	if err != nil {
		t.Fatalf("NewSlotPlanManagerR1101: %v", err)
	}
	inst := &modelInstance{slotPlan: mgr}
	need := slotPlanNeedTokensR1101(inst, 1000, bridge.DefaultGenerationParams())
	if need != 1000+4096+1 {
		t.Fatalf("need = %d, want prompt+default budget+1", need)
	}
	// 8k-запрос должен занять small, а не big; big освободим для большого.
	lease, err := mgr.Acquire(context.Background(), 8192, "")
	if err != nil {
		t.Fatalf("acquire small: %v", err)
	}
	defer lease.Release()
	if lease.Cap != 8192 {
		t.Fatalf("small need got cap=%d, want 8192", lease.Cap)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := mgr.Acquire(ctx, 8192, ""); err == nil {
		t.Fatal("second small request must not occupy free big slot")
	}
	_ = comp
}
