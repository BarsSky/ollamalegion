//go:build llama_stub

package main

import (
	"strings"
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
)

func moeFFNPatternR1141() []int {
	out := make([]int, 52)
	for _, i := range []int{1, 3, 6, 8, 10, 13, 15, 17, 20, 22, 24, 27, 29, 31, 33, 36, 38, 40, 43, 45, 47, 49, 51} {
		out[i] = 1856
	}
	return out
}

func adviceEnvR1141() *EnvironmentProfile {
	return &EnvironmentProfile{
		FreeVRAM:      8 << 30,
		TotalVRAM:     8 << 30,
		FreeRAM:       18 << 30,
		TotalRAM:      20 << 30,
		OverheadBytes: 1 << 30,
	}
}

func TestR1141_MoEAdviceQ2FitsLocal(t *testing.T) {
	meta := &cppbackend.GGUFModelMeta{
		NLayers: 52, SizeBytes: 9715461248, ExpertCount: 128, NKvHeads: 2, KeyLength: 128,
		FFNPerLayer: moeFFNPatternR1141(),
	}
	out := recommendOperatorLoadR1141(meta, "moe", adviceEnvR1141(), 8192,
		LoadStrategyResult{GPULayers: 52, KVCacheType: "f16"})
	if !out.MoE || out.Recommended == nil || out.Recommended.NCPUMoe == nil {
		t.Fatalf("Q2 advice incomplete: %+v", out)
	}
	if !out.LocalFit {
		t.Fatalf("Q2 advice must fit local: %+v", out)
	}
	if *out.Recommended.NCPUMoe <= 0 || out.RecommendedLoadMode != "none" {
		t.Fatalf("Q2 nCpuMoe/loadMode = %v/%q, advice=%+v", out.Recommended.NCPUMoe, out.RecommendedLoadMode, out)
	}
	foundCacheWarning := false
	for _, w := range out.Warnings {
		if strings.Contains(w, "MoE cache only caches GPU-assigned layers") {
			foundCacheWarning = true
			break
		}
	}
	if !foundCacheWarning {
		t.Fatalf("Q2 advice must warn about MoE cache eligibility: %v", out.Warnings)
	}
	t.Logf("Q2 advice: nCpuMoe=%d gpu=%v ram=%v reason=%s", *out.Recommended.NCPUMoe, out.Budget["safeVramMb"], out.Budget["safeRamMb"], out.Reason)
}

func TestR1141_MoEAdviceQ4DoesNotFitLocal(t *testing.T) {
	meta := &cppbackend.GGUFModelMeta{
		NLayers: 52, SizeBytes: 24515138016, ExpertCount: 128, NKvHeads: 2, KeyLength: 128,
		FFNPerLayer: moeFFNPatternR1141(),
	}
	out := recommendOperatorLoadR1141(meta, "moe", adviceEnvR1141(), 8192,
		LoadStrategyResult{GPULayers: 52, KVCacheType: "f16"})
	if out.LocalFit {
		t.Fatalf("Q4 with 8GiB VRAM/18GiB free RAM must not fit local: %+v", out)
	}
	if out.Recommended == nil || out.Recommended.NCPUMoe == nil {
		t.Fatalf("Q4 advice should still expose its VRAM-fit nCpuMoe: %+v", out)
	}
	if len(out.Warnings) == 0 {
		t.Fatal("Q4 local refusal must carry a warning")
	}
	t.Logf("Q4 advice: nCpuMoe=%d reason=%s warnings=%v", *out.Recommended.NCPUMoe, out.LocalFitReason, out.Warnings)
}

func TestR1141_DenseModelNeedsNoOperatorLoad(t *testing.T) {
	meta := &cppbackend.GGUFModelMeta{NLayers: 32, SizeBytes: 4 << 30}
	out := recommendOperatorLoadR1141(meta, "dense", adviceEnvR1141(), 8192,
		LoadStrategyResult{GPULayers: 32, KVCacheType: "f16"})
	if out.MoE || out.Recommended != nil || !out.LocalFit {
		t.Fatalf("dense advice = %+v", out)
	}
}
