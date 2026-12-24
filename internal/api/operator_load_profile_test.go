package api

import (
	"encoding/json"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR1115_OperatorLoadProfileMergeAndValidation(t *testing.T) {
	body := []byte(`{"operatorLoad":{"moeCacheMib":256,"nCpuMoe":2,"mtp":false}}`)
	var upd types.LlamaCppModelProfile
	if err := json.Unmarshal(body, &upd); err != nil {
		t.Fatalf("decode profile: %v", err)
	}
	var presence profilePresence
	if err := json.Unmarshal(body, &presence); err != nil {
		t.Fatalf("decode presence: %v", err)
	}
	out := mergeProfileUpdate(types.LlamaCppModelProfile{ContextLength: 8192}, upd, presence)
	if out.OperatorLoad == nil || out.OperatorLoad.MoECacheMib == nil || *out.OperatorLoad.MoECacheMib != 256 ||
		out.OperatorLoad.NCPUMoe == nil || *out.OperatorLoad.NCPUMoe != 2 ||
		out.OperatorLoad.MTP == nil || *out.OperatorLoad.MTP {
		t.Fatalf("operatorLoad not merged: %+v", out.OperatorLoad)
	}
	if err := validateModelProfile(out); err != nil {
		t.Fatalf("merged profile invalid: %v", err)
	}
	var clearPresence profilePresence
	if err := json.Unmarshal([]byte(`{"operatorLoad":null}`), &clearPresence); err != nil {
		t.Fatal(err)
	}
	cleared := mergeProfileUpdate(out, types.LlamaCppModelProfile{}, clearPresence)
	if cleared.OperatorLoad != nil {
		t.Fatalf("null operatorLoad must clear: %+v", cleared.OperatorLoad)
	}
	bad := types.LlamaCppModelProfile{ContextLength: 8192, OperatorLoad: &types.OperatorLoadOptions{MoECacheCPUShare: func() *float64 { v := 0.5; return &v }()}}
	if err := validateModelProfile(bad); err == nil {
		t.Fatal("share without cache must be rejected by profile validation")
	}
}
