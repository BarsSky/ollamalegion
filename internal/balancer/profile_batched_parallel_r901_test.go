package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR901_ProfileParallelEnablesBatchedInLoadBody(t *testing.T) {
	prof := types.LlamaCppModelProfile{Parallel: 2}
	req := ModelOpRequest{ModelName: "qwen4"}
	applyProfileLoadParams(&req, prof)
	if req.EnableBatchedParallel == nil || !*req.EnableBatchedParallel {
		t.Fatal("profile parallel=2 must make true-parallel path effective")
	}
	body := buildLlamaCppLoadBody(req, nil, nil, false)
	if got, ok := body["enableBatchedParallel"].(bool); !ok || !got {
		t.Fatalf("load body enableBatchedParallel = %#v, want true", body["enableBatchedParallel"])
	}
}

func TestR901_ProfileBatchedFalseIsHonored(t *testing.T) {
	off := false
	prof := types.LlamaCppModelProfile{Parallel: 2, EnableBatchedParallel: &off}
	req := ModelOpRequest{ModelName: "qwen4"}
	applyProfileLoadParams(&req, prof)
	if req.EnableBatchedParallel == nil || *req.EnableBatchedParallel {
		t.Fatal("explicit profile enableBatchedParallel=false must be preserved")
	}
}
