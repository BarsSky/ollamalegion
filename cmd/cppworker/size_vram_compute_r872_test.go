package main

// size_vram_compute_r872_test.go — R872 (2026-12-11): size_vram обязан включать
// CUDA-контекст и compute/графовые буферы.
//
// ЖИВОЙ АРХИВ diag-a1af3c1e (стенд 2, Ternary-Bonsai-2.5-27B-Q2_0, окно 131072):
// оценка size_vram = 11 669 МБ, факт NVML = 14 335 МБ — занижение ~2.6 ГБ.
// Число уезжает в балансер как VRAMUsage → бюджет AutoTune, поэтому занижение
// означало систематическое «свободно больше, чем есть».

import (
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
)

func TestR872_SizeVRAMIncludesComputeReserve(t *testing.T) {
	const sizeBytes = uint64(4) << 30 // 4 GiB весов, вся модель на GPU
	for _, ctx := range []int{8192, 32768, 131072} {
		m := cppbackend.ModelInfo{
			Name: "m", State: cppbackend.StateLoaded,
			NLayers: 32, NHeads: 32, NKvHeads: 8, NEmbd: 4096,
			HeadDimK: 128, HeadDimV: 128,
			ContextSize: ctx, KVCacheType: "q8_0", GPULayers: 32,
		}
		got := estimateVRAMSizeForModel(&m, sizeBytes)
		reserve := uint64(cppbackend.ComputeBufferReserveMB(ctx)) << 20
		if got < sizeBytes+reserve {
			t.Errorf("ctx=%d: size_vram=%d МБ, ожидалось не меньше весов+резерва = %d МБ "+
				"(веса %d + резерв %d)",
				ctx, got>>20, (sizeBytes+reserve)>>20, sizeBytes>>20, reserve>>20)
		}
	}
}

func TestR872_SizeVRAMReserveGrowsWithWindow(t *testing.T) {
	const sizeBytes = uint64(1) << 30
	mk := func(ctx int) uint64 {
		m := cppbackend.ModelInfo{
			NLayers: 32, NHeads: 32, NKvHeads: 8, NEmbd: 4096,
			HeadDimK: 128, HeadDimV: 128,
			ContextSize: ctx, KVCacheType: "q8_0", GPULayers: 32,
		}
		return estimateVRAMSizeForModel(&m, sizeBytes)
	}
	if got32, got131 := mk(32768), mk(131072); got131 <= got32 {
		t.Fatalf("size_vram(131072)=%d не больше size_vram(32768)=%d: резерв не растёт с окном",
			got131, got32)
	}
}
