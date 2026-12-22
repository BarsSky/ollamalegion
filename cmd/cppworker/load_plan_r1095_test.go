//go:build llama_stub

package main

import (
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
)

func TestR1095LoadPlanErrorClassificationAndDiagnostics(t *testing.T) {
	err := &cppbackend.LoadPlanErrorR1095{
		Code:   cppbackend.LoadPlanCodeRPCLoadFailedLocalInsufficient,
		Model:  "nemotron",
		Detail: "local fallback is insufficient",
		Details: map[string]interface{}{
			"local_vram_mb": 22502,
			"local_ram_mb":  5434,
			"remote_ram_mb": 191403,
		},
	}
	if got := classifyLoadFailureReason(err, err.Error()); got != LoadFailureRPCLoadFailedLocalInsufficient {
		t.Fatalf("reason = %q, want %s", got, LoadFailureRPCLoadFailedLocalInsufficient)
	}
	if !isLoadFailureReason(LoadFailureRPCLoadFailedLocalInsufficient) ||
		!isLoadFailureReason(LoadFailureUnknownGeometryNoLocalFit) ||
		!isLoadFailureReason(LoadFailureInsufficientLocalMemory) {
		t.Fatal("new R1095 reasons are not valid")
	}
	recordLoadFailureR697("nemotron-r1095-test", err)
	fe, ok := loadFailures.get("nemotron-r1095-test")
	if !ok {
		t.Fatal("load failure record missing")
	}
	if fe.Reason != LoadFailureRPCLoadFailedLocalInsufficient {
		t.Fatalf("record reason = %q", fe.Reason)
	}
	if fe.Diagnostics["local_vram_mb"] != 22502 || fe.Diagnostics["remote_ram_mb"] != 191403 {
		t.Fatalf("diagnostics lost: %+v", fe.Diagnostics)
	}
	loadFailures.clear("nemotron-r1095-test")
}
