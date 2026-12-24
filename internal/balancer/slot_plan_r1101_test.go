//go:build llama_stub

package balancer

import (
	"testing"

	"ollama-loadbalancer/internal/slotplan"
	"ollama-loadbalancer/pkg/types"
)

func r1101BalancerPlan() *types.SlotPlan {
	// 2×131k + 6×16k — только пример из плана; код не должен знать эти числа.
	return &types.SlotPlan{
		Version:  types.SlotPlanVersion,
		TotalCtx: 393216,
		Classes: []types.SlotPlanClass{
			{Name: "agent", Count: 2, Ctx: 131072, Priority: 10},
			{Name: "chat", Count: 6, Ctx: 16384},
		},
	}
}

func TestR1101_ProfileSlotPlanReachesLoadSpecAndBody(t *testing.T) {
	prof := types.LlamaCppModelProfile{Pinned: true, SlotPlan: r1101BalancerPlan()}
	p := &Proxy{config: &types.LoadBalancerConfig{
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{"qwen": prof},
	}}
	spec := p.ResolveRequestLoadSpec("qwen", []byte(`{"parallel":8}`), "b1", ResolvedNumCtx{})
	if spec == nil || spec.Request.SlotPlan == nil {
		t.Fatal("profile slot plan did not reach request-origin ResolvedLoadSpec")
	}
	if got := spec.Request.SlotPlan.SlotCount(); got != 8 {
		t.Fatalf("slot plan count = %d, want 8", got)
	}
	applyProfileLoadParams(&spec.Request, prof)
	if spec.Request.ContextSize == nil || *spec.Request.ContextSize != 393216 {
		t.Fatalf("load contextSize = %v, want plan total 393216", spec.Request.ContextSize)
	}
	if spec.Request.ContextPerSeq != nil {
		t.Fatalf("load contextPerSeq = %v, want nil for plan", *spec.Request.ContextPerSeq)
	}
	if spec.Request.Parallel == nil || *spec.Request.Parallel != 8 {
		t.Fatalf("load parallel = %v, want plan slot count 8", spec.Request.Parallel)
	}
	if spec.Request.Advanced == nil || spec.Request.Advanced.KVUnified == nil || !*spec.Request.Advanced.KVUnified {
		t.Fatal("load advanced.kv_unified must be true for slot plan")
	}
	body := buildLlamaCppLoadBody(spec.Request, nil, nil, false)
	if _, ok := body["slotPlan"]; !ok {
		t.Fatal("load body has no slotPlan")
	}
	if parallel, _ := p.resolveAutoLoadPlanParamsR909("qwen", "b1", spec); parallel != 8 {
		t.Fatalf("R900 plan parallel = %d, want 8 from plan", parallel)
	}
}

func TestR1101_ValidateProfileSlotPlanAndConflicts(t *testing.T) {
	plan := r1101BalancerPlan()
	if err := slotplan.Validate(plan, slotplan.Limits{MaxSlots: slotplan.MaxEngineSlots}); err != nil {
		t.Fatalf("plan compile: %v", err)
	}
	// total_ctx > 262144 допустим для плана: старый предел одного равного окна
	// не должен блокировать Qwen4 1M-класс.
	prof := types.LlamaCppModelProfile{ContextLength: 393216, Parallel: 8, ContextPerSeq: 131072, SlotPlan: plan}
	if err := ValidateProfile(prof); err != nil {
		t.Fatalf("ValidateProfile(plan) = %v, want nil", err)
	}
	prof.ContextLength = 262144
	if err := ValidateProfile(prof); err == nil {
		t.Fatal("ValidateProfile accepted conflicting contextLength")
	}
	prof = types.LlamaCppModelProfile{ContextLength: 393216, Parallel: 3, ContextPerSeq: 131072, SlotPlan: plan}
	if err := ValidateProfile(prof); err == nil {
		t.Fatal("ValidateProfile accepted conflicting parallel")
	}
}

func TestR1101_ReloadHintsCarrySlotPlan(t *testing.T) {
	prof := types.LlamaCppModelProfile{Pinned: true, SlotPlan: r1101BalancerPlan()}
	p := &Proxy{config: &types.LoadBalancerConfig{
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{"qwen": prof},
	}}
	hints := p.reloadHintsFor("b1", "qwen")
	if hints.SlotPlan == nil || hints.SlotPlan.SlotCount() != 8 {
		t.Fatalf("reload hints plan = %#v, want 8 slots", hints.SlotPlan)
	}
	if hints.Parallel != 8 {
		t.Fatalf("reload hints parallel = %d, want 8", hints.Parallel)
	}
	payload := map[string]interface{}{"name": "qwen"}
	applyReloadHintsToPayload(payload, hints)
	if _, ok := payload["slotPlan"]; !ok {
		t.Fatal("reload payload lost slotPlan")
	}
}

func TestR1101_PinnedProfileSlotPlanReachesLoadBody(t *testing.T) {
	prof := types.LlamaCppModelProfile{Pinned: true, SlotPlan: r1101BalancerPlan()}
	req := ModelOpRequest{ModelName: "qwen"}
	applyPinnedProfileLoadParamsR901(&req, prof)
	if req.SlotPlan == nil || req.SlotPlan.SlotCount() != 8 {
		t.Fatalf("pinned profile slotPlan lost: %#v", req.SlotPlan)
	}
	body := buildLlamaCppLoadBody(req, nil, nil, false)
	if _, ok := body["slotPlan"]; !ok {
		t.Fatal("pinned-profile load body has no slotPlan")
	}
	if body["contextSize"] != 393216 || body["parallel"] != 8 {
		t.Fatalf("load body context/parallel = %#v/%#v, want 393216/8", body["contextSize"], body["parallel"])
	}
	adv, _ := body["advanced"].(*types.LlamaAdvanced)
	if adv == nil || adv.KVUnified == nil || !*adv.KVUnified {
		t.Fatalf("load body advanced.kv_unified = %#v, want true", adv)
	}
}
