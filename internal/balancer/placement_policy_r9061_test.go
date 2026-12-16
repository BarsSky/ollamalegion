package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR9061_ValidateProfilePlacementPolicy(t *testing.T) {
	valid := []string{"", types.PlacementPolicyAuto, types.PlacementPolicyRequireFullVRAM, types.PlacementPolicyAllowPartialOffload}
	for _, policy := range valid {
		if err := ValidateProfile(types.LlamaCppModelProfile{PlacementPolicy: policy}); err != nil {
			t.Errorf("ValidateProfile(%q) = %v, want nil", policy, err)
		}
	}
	for _, policy := range []string{"full_vram", "partial", "on"} {
		if err := ValidateProfile(types.LlamaCppModelProfile{PlacementPolicy: policy}); err == nil {
			t.Errorf("ValidateProfile(%q) = nil, want error", policy)
		}
	}
}

func TestR9061_ProfilePlacementPolicyReachesLoadRequest(t *testing.T) {
	req := ModelOpRequest{ModelName: "m"}
	applyProfileLoadParams(&req, types.LlamaCppModelProfile{PlacementPolicy: types.PlacementPolicyRequireFullVRAM})
	if req.PlacementPolicy == nil || *req.PlacementPolicy != types.PlacementPolicyRequireFullVRAM {
		t.Fatalf("profile placementPolicy = %v, want require_full_vram", req.PlacementPolicy)
	}
	body := buildLlamaCppLoadBody(req, nil, nil, false)
	if got := body["placementPolicy"]; got != types.PlacementPolicyRequireFullVRAM {
		t.Fatalf("load body placementPolicy = %v, want require_full_vram", got)
	}

	explicit := types.PlacementPolicyAllowPartialOffload
	req2 := ModelOpRequest{ModelName: "m", PlacementPolicy: &explicit}
	applyProfileLoadParams(&req2, types.LlamaCppModelProfile{PlacementPolicy: types.PlacementPolicyRequireFullVRAM})
	if req2.PlacementPolicy == nil || *req2.PlacementPolicy != types.PlacementPolicyAllowPartialOffload {
		t.Fatalf("explicit placementPolicy was overwritten: %v", req2.PlacementPolicy)
	}

	noPolicy := ModelOpRequest{ModelName: "m"}
	applyProfileLoadParams(&noPolicy, types.LlamaCppModelProfile{})
	body = buildLlamaCppLoadBody(noPolicy, nil, nil, false)
	if _, ok := body["placementPolicy"]; ok {
		t.Fatalf("empty placementPolicy must be omitted from load body: %v", body)
	}

	// Закреплённый профиль идёт через applyPinnedProfileLoadParamsR901 и
	// обязан переносить политику так же, как остальные поля загрузки.
	pinnedReq := ModelOpRequest{ModelName: "m"}
	applyPinnedProfileLoadParamsR901(&pinnedReq, types.LlamaCppModelProfile{
		Pinned:          true,
		PlacementPolicy: types.PlacementPolicyRequireFullVRAM,
	})
	if pinnedReq.PlacementPolicy == nil || *pinnedReq.PlacementPolicy != types.PlacementPolicyRequireFullVRAM {
		t.Fatalf("pinned placementPolicy = %v, want require_full_vram", pinnedReq.PlacementPolicy)
	}
}
