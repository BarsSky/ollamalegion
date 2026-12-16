//go:build llama_stub

// rpc_tensor_priority_r906_test.go — R906: приоритет VRAM при раскладке.
//
// Живой дефект (diag-685f9cc4c9f0): донорские CPU/RAM-устройства получали
// большую часть слоёв Qwen4, потому что tensor_split считался по свободной
// памяти ВСЕХ устройств, а RAM донора в десятки раз больше VRAM. R906 задаёт
// классы явно: GPU-устройства получают VRAM-единицы, RPC CPU — только остаток.
package cppbackend

import (
	"math"
	"testing"

	"ollama-loadbalancer/c/bridge"
)

func TestR906_TensorSplitVRAMFirstZeroRemoteCPU(t *testing.T) {
	m := newTestGPUManager(8192)
	m.ReserveGPUMemory(0, 3072) // локально свободно 5 GiB
	remote := []bridge.DeviceInfo{
		{Name: "RPC0", Type: 1, IsRemote: true, MemoryFree: 10 * gbR882, MemoryTotal: 12 * gbR882},
		{Name: "RPC1", Type: 0, IsRemote: true, MemoryFree: 100 * gbR882, MemoryTotal: 100 * gbR882},
	}
	ts := m.CalculateTensorSplitWithRPCPriority(remote, 8, 0)
	if len(ts.Ratios) != 3 || ts.GPUCount != 3 {
		t.Fatalf("раскладка не на все устройства: %+v", ts)
	}
	if ts.Ratios[2] != 0 {
		t.Fatalf("RPC CPU получил долю %v при полностью VRAM-плане", ts.Ratios[2])
	}
	if math.Abs(float64(ts.Ratios[0])-8.0/8.0*5.0/15.0) > 0.001 {
		t.Errorf("доля локального GPU = %v, want 5/15 (VRAM-класс)", ts.Ratios[0])
	}
	if math.Abs(float64(ts.Ratios[1])-8.0/8.0*10.0/15.0) > 0.001 {
		t.Errorf("доля RPC GPU = %v, want 10/15 (VRAM-класс)", ts.Ratios[1])
	}
	if sum := ts.Ratios[0] + ts.Ratios[1]; math.Abs(float64(sum)-1.0) > 0.001 {
		t.Errorf("сумма GPU-долей = %v, want 1", sum)
	}
}

func TestR906_TensorSplitRemoteCPUOnlyHardware(t *testing.T) {
	m := newTestGPUManager(8192)
	m.ReserveGPUMemory(0, 2048) // локально свободно 6 GiB
	remote := []bridge.DeviceInfo{
		{Name: "RPC0", Type: 0, IsRemote: true, MemoryFree: 64 * gbR882, MemoryTotal: 64 * gbR882},
		{Name: "RPC1", Type: 1, IsRemote: true, MemoryFree: 24 * gbR882, MemoryTotal: 24 * gbR882},
		{Name: "RPC2", Type: 0, IsRemote: true, MemoryFree: 16 * gbR882, MemoryTotal: 16 * gbR882},
	}
	// 8 единиц в VRAM и 2 в RPC CPU. GPU-класс = 8/10, CPU-класс = 2/10.
	ts := m.CalculateTensorSplitWithRPCPriority(remote, 8, 2)
	if len(ts.Ratios) != 4 {
		t.Fatalf("len(ratios)=%d, want 4", len(ts.Ratios))
	}
	gpuSum := ts.Ratios[0] + ts.Ratios[2]
	cpuSum := ts.Ratios[1] + ts.Ratios[3]
	if math.Abs(float64(gpuSum)-0.8) > 0.001 {
		t.Errorf("GPU-класс = %.4f, want 0.8", gpuSum)
	}
	if math.Abs(float64(cpuSum)-0.2) > 0.001 {
		t.Errorf("CPU-класс = %.4f, want 0.2", cpuSum)
	}
	// RPC CPU делят только свой класс по RAM, а не всю таблицу tensor_split.
	if ts.Ratios[1] <= ts.Ratios[3] {
		t.Errorf("64-GiB донор (%.4f) должен получить больше 16-GiB (%.4f)", ts.Ratios[1], ts.Ratios[3])
	}
	// GPU-класс делится по VRAM: RPC1 (24GiB) больше локального (6GiB).
	if ts.Ratios[2] <= ts.Ratios[0] {
		t.Errorf("RPC GPU (%.4f) должен получить больше локального GPU (%.4f)", ts.Ratios[2], ts.Ratios[0])
	}
	if sum := gpuSum + cpuSum; math.Abs(float64(sum)-1.0) > 0.001 {
		t.Errorf("сумма всех долей = %.4f, want 1", sum)
	}
}

func TestR906_TensorSplitAllRPC_CPU(t *testing.T) {
	m := newTestGPUManager(8192)
	remote := []bridge.DeviceInfo{
		{Name: "RPC0", Type: 0, IsRemote: true, MemoryFree: 32 * gbR882, MemoryTotal: 32 * gbR882},
		{Name: "RPC1", Type: 0, IsRemote: true, MemoryFree: 64 * gbR882, MemoryTotal: 64 * gbR882},
	}
	ts := m.CalculateTensorSplitWithRPCPriority(remote, 0, 3)
	if len(ts.Ratios) != 3 {
		t.Fatalf("len(ratios)=%d, want 3", len(ts.Ratios))
	}
	if ts.Ratios[0] != 0 {
		t.Fatalf("локальный GPU получил долю %v при GPU-классе 0", ts.Ratios[0])
	}
	if ts.Ratios[1] == 0 || ts.Ratios[2] == 0 {
		t.Fatalf("RPC CPU не получили доли: %v", ts.Ratios)
	}
	if sum := ts.Ratios[1] + ts.Ratios[2]; math.Abs(float64(sum)-1.0) > 0.001 {
		t.Errorf("сумма CPU-долей = %v, want 1", sum)
	}
	if ts.Ratios[1] >= ts.Ratios[2] {
		t.Errorf("32-GiB RAM-донор получил не меньшую долю, чем 64-GiB: %v", ts.Ratios)
	}
}
