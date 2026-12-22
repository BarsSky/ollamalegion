package api

import (
	"encoding/json"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR1101_NormalizeAndValidateProfileSlotPlan(t *testing.T) {
	plan := &types.SlotPlan{
		Version:  types.SlotPlanVersion,
		TotalCtx: 393216,
		Classes: []types.SlotPlanClass{
			{Name: "agent", Count: 2, Ctx: 131072, Priority: 10},
			{Name: "chat", Count: 6, Ctx: 16384},
		},
	}
	p := types.LlamaCppModelProfile{SlotPlan: plan}
	if err := normalizeModelProfileSlotPlanR1101(&p, profilePresence{}); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if p.ContextLength != 393216 || p.Parallel != 8 || p.ContextPerSeq != 131072 {
		t.Fatalf("derived profile = ctx=%d parallel=%d perSeq=%d, want 393216/8/131072",
			p.ContextLength, p.Parallel, p.ContextPerSeq)
	}
	if p.Advanced == nil || p.Advanced.KVUnified == nil || !*p.Advanced.KVUnified {
		t.Fatal("derived profile must set kv_unified=true")
	}
	if err := validateModelProfile(p); err != nil {
		t.Fatalf("validate derived profile: %v", err)
	}

	// Явно переданное несовпадающее окно/parallel — ошибка, а не тихая подмена.
	p2 := types.LlamaCppModelProfile{SlotPlan: plan}
	wrong := 262144
	if err := normalizeModelProfileSlotPlanR1101(&p2, profilePresence{ContextLength: &wrong}); err == nil {
		t.Fatal("conflicting contextLength was silently replaced")
	}
	badParallel := 3
	if err := normalizeModelProfileSlotPlanR1101(&p2, profilePresence{Parallel: &badParallel}); err == nil {
		t.Fatal("conflicting parallel was silently replaced")
	}
}

func TestR1101_ProfileMergeSlotPlanPresence(t *testing.T) {
	existing := types.LlamaCppModelProfile{ContextLength: 8192, Parallel: 1}
	raw, _ := json.Marshal(&types.SlotPlan{
		Version:  types.SlotPlanVersion,
		TotalCtx: 32768,
		Classes:  []types.SlotPlanClass{{Name: "chat", Count: 2, Ctx: 16384}},
	})
	upd := types.LlamaCppModelProfile{SlotPlan: &types.SlotPlan{Version: types.SlotPlanVersion, TotalCtx: 32768, Classes: []types.SlotPlanClass{{Name: "chat", Count: 2, Ctx: 16384}}}}
	incoming := mergeProfileUpdate(existing, upd, profilePresence{SlotPlan: raw})
	if err := normalizeModelProfileSlotPlanR1101(&incoming, profilePresence{SlotPlan: raw}); err != nil {
		t.Fatalf("normalize merged: %v", err)
	}
	if incoming.SlotPlan == nil || incoming.Parallel != 2 || incoming.ContextLength != 32768 {
		t.Fatalf("merged plan = %#v, want plan and derived 2/32768", incoming)
	}
	// Явный null снимает план; остальные поля остаются.
	cleared := mergeProfileUpdate(incoming, types.LlamaCppModelProfile{}, profilePresence{SlotPlan: json.RawMessage("null")})
	if cleared.SlotPlan != nil {
		t.Fatalf("explicit null did not clear SlotPlan: %#v", cleared.SlotPlan)
	}
}
