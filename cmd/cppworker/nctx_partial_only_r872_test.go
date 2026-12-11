package main

// nctx_partial_only_r872_test.go — R872: «влезает целиком в VRAM» и «влезает
// частично» — разные числа, их нельзя смешивать.
//
// ЖИВОЙ АРХИВ diag-a1af3c1e (стенд 2, ASTRA-I9): в логе R83 одновременно
//   max_vram_n_ctx=0  feasible_max_context=262144
// — потолок VRAM нулевой (веса+KV не влезают целиком), а feasible взят из
// частичной раскладки и выглядит как обещание окна 262144. Именно это число
// уходило в решения о загрузке (в /load видели 200944 и 237771).

import (
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
)

func TestR872_PartialOnlyWhenNoVRAMCeiling(t *testing.T) {
	f := evaluateNCtxFeasibility("Ternary-Bonsai-2.5-27B-Q2_0", cppbackend.ResourceLimits{
		VRAMKnown:       true,
		MaxVRAMNCtx:     0, // целиком в VRAM не влезает
		MaxRAMNCtx:      262144,
		ModelMaxContext: 262144,
	}, 200960)
	if !f.PartialOnly {
		t.Fatalf("feasible=%d при max_vram=0 обязан быть помечен partial_only", f.FeasibleMaxNCtx)
	}
	if f.FeasibleMaxNCtx != 262144 {
		t.Fatalf("feasible=%d, want 262144 (из частичной раскладки) — тест про различение, не про смену числа", f.FeasibleMaxNCtx)
	}
	if f.HardMaxNCtx != 262144 {
		t.Fatalf("hard=%d, want 262144", f.HardMaxNCtx)
	}
}

func TestR872_NotPartialWhenVRAMCeilingKnown(t *testing.T) {
	f := evaluateNCtxFeasibility("Ternary-Bonsai-2.5-27B-Q2_0", cppbackend.ResourceLimits{
		VRAMKnown:       true,
		MaxVRAMNCtx:     125508, // живой потолок q8_0 с донором
		MaxRAMNCtx:      262144,
		ModelMaxContext: 262144,
	}, 131072)
	if f.PartialOnly {
		t.Fatal("есть VRAM-потолок — partial_only не выставляется")
	}
	if f.FeasibleMaxNCtx != 125508 {
		t.Fatalf("feasible=%d, want 125508 (min VRAM/RAM/GGUF)", f.FeasibleMaxNCtx)
	}
	if f.Stage != nctxStageDegraded {
		t.Fatalf("stage=%q, want degraded (запрос 131072 выше VRAM-потолка 125508)", f.Stage)
	}
}
