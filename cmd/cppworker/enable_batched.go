package main

import "ollama-loadbalancer/internal/cppbackend"

// autoEnableBatchedParallelR901 — R901: parallel>1 из WebUI должен работать
// без перезапуска воркера. Явный false остаётся выбором оператора; nil при
// parallel>1 включает batched-путь для этой загрузки.
func autoEnableBatchedParallelR901(opts *cppbackend.LoadModelOpts) {
	if opts == nil || opts.EnableBatchedParallel != nil || opts.Parallel <= 1 {
		return
	}
	v := true
	opts.EnableBatchedParallel = &v
}
