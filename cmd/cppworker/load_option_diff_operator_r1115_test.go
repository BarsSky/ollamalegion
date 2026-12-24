package main

import (
	"strings"
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/types"
)

func TestR1115_LoadOptionDiffOperatorLoad(t *testing.T) {
	mibA, mibB, n := 128, 256, 2
	info := cppbackend.ModelInfo{OperatorLoad: &types.OperatorLoadOptions{MoECacheMib: &mibA}}
	opts := cppbackend.LoadModelOpts{OperatorLoad: &types.OperatorLoadOptions{MoECacheMib: &mibB, NCPUMoe: &n}}
	diffs := loadOptionDiffs(info, opts)
	if len(diffs) == 0 {
		t.Fatal("operatorLoad change must require reload")
	}
	found := false
	for _, d := range diffs {
		if strings.HasPrefix(d, "operatorLoad ") {
			found = true
		}
	}
	if !found {
		t.Fatalf("operatorLoad diff missing: %+v", diffs)
	}
}
