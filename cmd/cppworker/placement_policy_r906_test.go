package main

import (
	"encoding/json"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR9061_LoadModelRequestDecodesZeroGPULayers(t *testing.T) {
	var req loadModelRequest
	if err := json.Unmarshal([]byte(`{"name":"m","gpuLayers":0,"placementPolicy":"require_full_vram"}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.GPULayers == nil || *req.GPULayers != 0 {
		t.Fatalf("gpuLayers = %v, want pointer to 0", req.GPULayers)
	}
	if req.PlacementPolicy == nil || *req.PlacementPolicy != types.PlacementPolicyRequireFullVRAM {
		t.Fatalf("placementPolicy = %v, want require_full_vram", req.PlacementPolicy)
	}
}

func TestR9061_ResolvePlacementPolicy(t *testing.T) {
	explicit := types.PlacementPolicyAllowPartialOffload
	invalid := "bogus"
	cases := []struct {
		name     string
		explicit *string
		profile  string
		want     string
		wantOK   bool
	}{
		{"default-auto", nil, "", types.PlacementPolicyAuto, true},
		{"profile-require", nil, types.PlacementPolicyRequireFullVRAM, types.PlacementPolicyRequireFullVRAM, true},
		{"explicit-wins", &explicit, types.PlacementPolicyRequireFullVRAM, types.PlacementPolicyAllowPartialOffload, true},
		{"invalid", &invalid, "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := resolvePlacementPolicyR906(tc.explicit, tc.profile)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("resolve = (%q,%v), want (%q,%v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestR9061_ResolveLoadParamsPlacementPolicy(t *testing.T) {
	seed := loadProfileSeedR364{PlacementPolicy: types.PlacementPolicyRequireFullVRAM}
	req := loadModelRequest{}
	got := resolveLoadParamsR364(req, seed, loadDefaultsR364{})
	if got.PlacementPolicy != types.PlacementPolicyRequireFullVRAM || got.PlacementPolicyInvalid {
		t.Fatalf("profile policy = %q invalid=%v, want require_full_vram", got.PlacementPolicy, got.PlacementPolicyInvalid)
	}

	explicit := types.PlacementPolicyAuto
	req.PlacementPolicy = &explicit
	got = resolveLoadParamsR364(req, seed, loadDefaultsR364{})
	if got.PlacementPolicy != types.PlacementPolicyAuto {
		t.Fatalf("explicit auto = %q, want auto (must override profile)", got.PlacementPolicy)
	}

	bad := "bogus"
	req.PlacementPolicy = &bad
	got = resolveLoadParamsR364(req, seed, loadDefaultsR364{})
	if !got.PlacementPolicyInvalid || got.PlacementPolicy != "" {
		t.Fatalf("invalid policy = %q invalid=%v, want invalid", got.PlacementPolicy, got.PlacementPolicyInvalid)
	}
}
