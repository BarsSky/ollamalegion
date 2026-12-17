//go:build llama_stub

package cppbackend

import (
	"math"
	"testing"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/layoutplan"
)

func TestR9062_LayoutPlanMatchesPrioritySplit(t *testing.T) {
	m := newTestGPUManager(8192)
	m.ReserveGPUMemory(0, 3072) // 5 GiB free locally
	remote := []bridge.DeviceInfo{
		{Name: "RPC0", Type: 1, IsRemote: true, MemoryFree: 10 * gbR882, MemoryTotal: 12 * gbR882},
		{Name: "RPC1", Type: 0, IsRemote: true, MemoryFree: 100 * gbR882, MemoryTotal: 100 * gbR882},
		{Name: "RPC2", Type: 1, IsRemote: true, MemoryFree: 4 * gbR882, MemoryTotal: 4 * gbR882},
		{Name: "RPC3", Type: 0, IsRemote: true, MemoryFree: 40 * gbR882, MemoryTotal: 40 * gbR882},
	}
	b := &Backend{gpuManager: m, gpuCount: 1}
	devices := b.layoutDevices(remote)
	if len(devices) != 5 {
		t.Fatalf("layout devices = %d, want 5 (local + 4 RPC)", len(devices))
	}
	if devices[0].Class != layoutplan.LocalGPU || devices[2].Class != layoutplan.RemoteRAM || devices[3].Class != layoutplan.RemoteGPU {
		t.Fatalf("unexpected class order: %+v", devices)
	}
	alloc := layoutplan.Allocate(8, 2, devices)
	old := m.CalculateTensorSplitWithRPCPriority(remote, 8, 2)
	if len(alloc.Ratios()) != len(old.Ratios) {
		t.Fatalf("ratio lengths differ: plan=%d old=%d", len(alloc.Ratios()), len(old.Ratios))
	}
	for i := range old.Ratios {
		if math.Abs(float64(alloc.Ratios()[i]-old.Ratios[i])) > 1e-6 {
			t.Errorf("ratio[%d] plan=%v old=%v", i, alloc.Ratios()[i], old.Ratios[i])
		}
	}
	if alloc.MainGPU != old.MainGPU {
		t.Errorf("main GPU plan=%d old=%d", alloc.MainGPU, old.MainGPU)
	}
}

func TestR9062_LayoutPlanModeRollback(t *testing.T) {
	t.Setenv("CPPWORKER_LAYOUT_PLAN", "shadow")
	if got := layoutPlanMode(); got != "shadow" {
		t.Fatalf("mode = %q, want shadow", got)
	}
	t.Setenv("CPPWORKER_LAYOUT_PLAN", "off")
	if got := layoutPlanMode(); got != "legacy" {
		t.Fatalf("mode = %q, want legacy", got)
	}
	t.Setenv("CPPWORKER_LAYOUT_PLAN", "unexpected")
	if got := layoutPlanMode(); got != "auto" {
		t.Fatalf("unknown mode = %q, want auto (no refusal)", got)
	}
}
