package main

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR1115_ResolveLoadParamsOperatorLoad(t *testing.T) {
	cache := 256
	n := 2
	reqOp := &types.OperatorLoadOptions{MoECacheMib: &cache}
	seedOp := &types.OperatorLoadOptions{NCPUMoe: &n}
	out := resolveLoadParamsR364(loadModelRequest{OperatorLoad: reqOp}, loadProfileSeedR364{OperatorLoad: seedOp}, loadDefaultsR364{})
	if out.OperatorLoad == nil || out.OperatorLoad.MoECacheMib == nil || *out.OperatorLoad.MoECacheMib != 256 {
		t.Fatalf("explicit operatorLoad lost: %+v", out.OperatorLoad)
	}
	if out.OperatorLoad.NCPUMoe != nil {
		t.Fatalf("explicit operatorLoad must replace profile block as a whole: %+v", out.OperatorLoad)
	}
	out2 := resolveLoadParamsR364(loadModelRequest{}, loadProfileSeedR364{OperatorLoad: seedOp}, loadDefaultsR364{})
	if out2.OperatorLoad == nil || out2.OperatorLoad.NCPUMoe == nil || *out2.OperatorLoad.NCPUMoe != 2 {
		t.Fatalf("profile operatorLoad lost: %+v", out2.OperatorLoad)
	}
}
