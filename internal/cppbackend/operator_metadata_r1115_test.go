//go:build llama_stub

package cppbackend

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func operatorLoadForTest(n int) *types.OperatorLoadOptions {
	return &types.OperatorLoadOptions{NCPUMoe: &n}
}

func TestR1115_ExpertMetadataAndMoEGate(t *testing.T) {
	dir := t.TempDir()
	path := writeGGUFR707(t, dir, "nemotron-test.gguf", map[string]interface{}{
		"general.architecture":                "nemotron_h_moe",
		"nemotron_h_moe.block_count":          uint32(52),
		"nemotron_h_moe.expert_count":         uint32(128),
		"nemotron_h_moe.expert_used_count":    uint32(8),
		"nemotron_h_moe.nextn_predict_layers": uint32(0),
	})
	hdr, err := ReadGGUFHeader(path)
	if err != nil {
		t.Fatalf("ReadGGUFHeader: %v", err)
	}
	if hdr.ExpertCount != 128 || hdr.ExpertUsedCount != 8 || hdr.NLayers != 52 {
		t.Fatalf("expert metadata: %+v", hdr)
	}
	n := 3
	if err := ValidateOperatorLoadModelR1115(operatorLoadForTest(n), &GGUFModelMeta{NLayers: 52, ExpertCount: 128}); err != nil {
		t.Fatalf("MoE model should accept nCpuMoe: %v", err)
	}
	if err := ValidateOperatorLoadModelR1115(operatorLoadForTest(n), &GGUFModelMeta{NLayers: 52, ExpertCount: 0}); err == nil {
		t.Fatal("dense model must reject MoE operator fields")
	}
	big := 99
	if err := ValidateOperatorLoadModelR1115(operatorLoadForTest(big), &GGUFModelMeta{NLayers: 52, ExpertCount: 128}); err == nil {
		t.Fatal("nCpuMoe larger than layers must be rejected")
	}
}

func TestR1115_MTPOnlyForModelsWithMTPLayer(t *testing.T) {
	on := true
	op := &types.OperatorLoadOptions{MTP: &on}
	if err := ValidateOperatorLoadModelR1115(op, &GGUFModelMeta{NLayers: 52, NextNPredictLayers: 0}); err == nil {
		t.Fatal("model without an MTP layer must reject mtp=true")
	}
	if err := ValidateOperatorLoadModelR1115(op, &GGUFModelMeta{NLayers: 52, NextNPredictLayers: 1}); err != nil {
		t.Fatalf("model with an MTP layer should pass model-level validation: %v", err)
	}
}

func TestR1139_MoECacheBoundsAndShareValidation(t *testing.T) {
	meta := &GGUFModelMeta{NLayers: 52, ExpertCount: 128, SizeBytes: 100 * 1024 * 1024}
	tooBig := 200
	if err := ValidateOperatorLoadModelR1115(&types.OperatorLoadOptions{MoECacheMib: &tooBig}, meta); err == nil {
		t.Fatal("moeCacheMib larger than model size must be rejected")
	}
	ok := 64
	if err := ValidateOperatorLoadModelR1115(&types.OperatorLoadOptions{MoECacheMib: &ok}, meta); err != nil {
		t.Fatalf("valid cache size rejected: %v", err)
	}
	share := 0.5
	if err := ValidateOperatorLoadModelR1115(&types.OperatorLoadOptions{MoECacheCPUShare: &share}, meta); err == nil {
		t.Fatal("moeCacheCpuShare without moeCacheMib must be rejected at model validation")
	}
}
