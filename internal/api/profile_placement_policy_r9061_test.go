package api

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR9061_ProfilePlacementPolicyValidation(t *testing.T) {
	valid := []string{"", types.PlacementPolicyAuto, types.PlacementPolicyRequireFullVRAM, types.PlacementPolicyAllowPartialOffload}
	for _, policy := range valid {
		p := types.LlamaCppModelProfile{ContextLength: 8192, PlacementPolicy: policy}
		if err := validateModelProfile(p); err != nil {
			t.Errorf("placementPolicy %q rejected: %v", policy, err)
		}
	}
	if err := validateModelProfile(types.LlamaCppModelProfile{ContextLength: 8192, PlacementPolicy: "full_vram"}); err == nil {
		t.Fatal("unknown placementPolicy must be rejected")
	}
}

func TestR9061_ReloadBodyCarriesPlacementPolicy(t *testing.T) {
	srv, captured := mockReloadCapture(t)
	host, port := splitHostPortTest(t, srv.URL)
	s := &Server{}
	backend := types.Backend{ID: "b1", Host: host, CppWorkerPort: port}
	if _, err := s.reloadModelOnCppWorker(backend, "m", types.LlamaCppModelProfile{
		ContextLength:   4096,
		PlacementPolicy: types.PlacementPolicyRequireFullVRAM,
	}); err != nil {
		t.Fatalf("reloadModelOnCppWorker: %v", err)
	}
	if got, ok := (*captured)["placementPolicy"].(string); !ok || got != types.PlacementPolicyRequireFullVRAM {
		t.Fatalf("reload body placementPolicy = %v, want require_full_vram", (*captured)["placementPolicy"])
	}
}

func TestR9061_ProfilePlacementPolicyMerge(t *testing.T) {
	existing := types.LlamaCppModelProfile{ContextLength: 8192, PlacementPolicy: types.PlacementPolicyRequireFullVRAM}
	out := mergeProfileUpdate(existing, types.LlamaCppModelProfile{PlacementPolicy: types.PlacementPolicyAuto}, profilePresence{})
	if out.PlacementPolicy != types.PlacementPolicyAuto {
		t.Fatalf("explicit auto did not clear require_full_vram: %q", out.PlacementPolicy)
	}
	out = mergeProfileUpdate(existing, types.LlamaCppModelProfile{ContextLength: 4096}, profilePresence{})
	if out.PlacementPolicy != types.PlacementPolicyRequireFullVRAM {
		t.Fatalf("partial update lost placementPolicy: %q", out.PlacementPolicy)
	}
}
