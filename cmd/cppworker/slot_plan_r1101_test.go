package main

import (
	"net/http/httptest"
	"testing"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/pkg/types"
)

func r1101WorkerPlan() *types.SlotPlan {
	return &types.SlotPlan{
		Version:  types.SlotPlanVersion,
		TotalCtx: 32768,
		Classes: []types.SlotPlanClass{
			{Name: "chat", Count: 2, Ctx: 16384},
		},
	}
}

func TestR1101_LoadProfileSeedCarriesSlotPlan(t *testing.T) {
	plan := r1101WorkerPlan()
	seed := loadProfileSeedR364{SlotPlan: plan}
	out := resolveLoadParamsR364(loadModelRequest{}, seed, loadDefaultsR364{})
	if out.SlotPlan == nil || out.SlotPlan.SlotCount() != 2 {
		t.Fatalf("seed slot plan = %#v, want 2 slots", out.SlotPlan)
	}
	reqPlan := r1101WorkerPlan()
	reqPlan.Classes[0].Count = 3
	out = resolveLoadParamsR364(loadModelRequest{SlotPlan: reqPlan}, seed, loadDefaultsR364{})
	if out.SlotPlan == nil || out.SlotPlan.SlotCount() != 3 {
		t.Fatalf("request slot plan must win over seed, got %#v", out.SlotPlan)
	}
}

func TestR1101_ExplicitLegacyFieldsMustMatchPlan(t *testing.T) {
	plan := r1101WorkerPlan()
	okCtx := 32768
	okParallel := 2
	okPer := 16384
	if err := validateSlotPlanExplicitFieldsR1101(plan, &okCtx, &okParallel, &okPer); err != nil {
		t.Fatalf("matching fields rejected: %v", err)
	}
	badCtx := 16384
	if err := validateSlotPlanExplicitFieldsR1101(plan, &badCtx, nil, nil); err == nil {
		t.Fatal("conflicting contextSize accepted")
	}
	badParallel := 3
	if err := validateSlotPlanExplicitFieldsR1101(plan, nil, &badParallel, nil); err == nil {
		t.Fatal("conflicting parallel accepted")
	}
	badPer := 8192
	if err := validateSlotPlanExplicitFieldsR1101(plan, nil, nil, &badPer); err == nil {
		t.Fatal("conflicting contextPerSeq accepted")
	}
	if !slotPlanEqualR1101(plan, plan.Clone()) {
		t.Fatal("cloned plan must compare equal")
	}
	other := plan.Clone()
	other.Classes[0].Count = 3
	if slotPlanEqualR1101(plan, other) {
		t.Fatal("changed plan compared equal")
	}
}

func TestR1101_SlotClassHeaderAppliesOnlyExplicitly(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/chat", nil)
	req.Header.Set(SlotClassHeaderR1101, "agent")
	params := bridge.DefaultGenerationParams()
	ApplySlotClassHeaderR1101(req, &params)
	if params.SlotClass != "agent" {
		t.Fatalf("SlotClass = %q, want agent", params.SlotClass)
	}
	req2 := httptest.NewRequest("POST", "/api/chat", nil)
	params2 := bridge.DefaultGenerationParams()
	ApplySlotClassHeaderR1101(req2, &params2)
	if params2.SlotClass != "" {
		t.Fatalf("no header must leave SlotClass empty, got %q", params2.SlotClass)
	}
}
