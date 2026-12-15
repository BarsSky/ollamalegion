package main

import (
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
)

func TestR901_AutoEnableBatchedForParallel(t *testing.T) {
	opts := &cppbackend.LoadModelOpts{Parallel: 2}
	autoEnableBatchedParallelR901(opts)
	if opts.EnableBatchedParallel == nil || !*opts.EnableBatchedParallel {
		t.Fatal("parallel=2 without explicit batched choice must enable batched path")
	}

	explicitFalse := false
	opts = &cppbackend.LoadModelOpts{Parallel: 2, EnableBatchedParallel: &explicitFalse}
	autoEnableBatchedParallelR901(opts)
	if opts.EnableBatchedParallel == nil || *opts.EnableBatchedParallel {
		t.Fatal("explicit enableBatchedParallel=false must be preserved")
	}

	opts = &cppbackend.LoadModelOpts{Parallel: 1}
	autoEnableBatchedParallelR901(opts)
	if opts.EnableBatchedParallel != nil {
		t.Fatal("parallel=1 must not enable batched path")
	}
}
