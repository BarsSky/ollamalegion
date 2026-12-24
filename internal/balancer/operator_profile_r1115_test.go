package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR1115_OperatorLoadProfileAndPinned(t *testing.T) {
	mib := 256
	n := 2
	prof := types.LlamaCppModelProfile{
		OperatorLoad: &types.OperatorLoadOptions{MoECacheMib: &mib, NCPUMoe: &n},
		Pinned:       true,
	}
	req := ModelOpRequest{ModelName: "m"}
	applyProfileLoadParams(&req, prof)
	if req.OperatorLoad == nil || req.OperatorLoad.MoECacheMib == nil || *req.OperatorLoad.MoECacheMib != 256 {
		t.Fatalf("applyProfileLoadParams lost operatorLoad: %+v", req.OperatorLoad)
	}
	manual := ModelOpRequest{ModelName: "m"}
	applyPinnedProfileLoadParamsR901(&manual, prof)
	if manual.OperatorLoad == nil || manual.OperatorLoad.NCPUMoe == nil || *manual.OperatorLoad.NCPUMoe != 2 {
		t.Fatalf("pinned profile lost operatorLoad: %+v", manual.OperatorLoad)
	}
}
