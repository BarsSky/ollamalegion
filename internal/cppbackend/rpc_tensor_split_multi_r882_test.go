//go:build llama_stub

// rpc_tensor_split_multi_r882_test.go — R882 (2026-12-12): раскладка при
// НЕСКОЛЬКИХ донорах РАЗНОГО размера VRAM.
//
// ЖИВОЙ ВОПРОС (стенд 2): там бывает 2×A10 (24 ГБ) и 2×RTX 4000 (8 ГБ). Раскладка
// обязана считаться по свободной памяти КАЖДОГО устройства, без предположения
// «один донор» или «все одинаковые». Проверяем 5 устройств: локальная 8 ГБ
// (свободно 6) + доноры 24, 24, 8, 8 ГБ.
package cppbackend

import (
	"math"
	"testing"

	"ollama-loadbalancer/c/bridge"
)

const gbR882 = uint64(1024) * 1024 * 1024

func TestR882_TensorSplitHeterogeneousDonors(t *testing.T) {
	m := newTestGPUManager(8192)
	m.ReserveGPUMemory(0, 2048) // локально свободно 6 ГБ из 8

	remote := []bridge.DeviceInfo{
		{Name: "RPC0", Type: 1, IsRemote: true, MemoryFree: 24 * gbR882, MemoryTotal: 24 * gbR882},
		{Name: "RPC1", Type: 1, IsRemote: true, MemoryFree: 24 * gbR882, MemoryTotal: 24 * gbR882},
		{Name: "RPC2", Type: 1, IsRemote: true, MemoryFree: 8 * gbR882, MemoryTotal: 8 * gbR882},
		{Name: "RPC3", Type: 1, IsRemote: true, MemoryFree: 8 * gbR882, MemoryTotal: 8 * gbR882},
	}
	ts := m.CalculateTensorSplitWithRPC(remote)

	if ts.GPUCount != 5 || len(ts.Ratios) != 5 {
		t.Fatalf("GPUCount=%d ratios=%v, ожидалось 5 устройств (локальная + 4 донора)", ts.GPUCount, ts.Ratios)
	}
	if ts.MainGPU != 0 {
		t.Errorf("MainGPU=%d, мастер обязан остаться на локальной карте", ts.MainGPU)
	}
	// Всего свободно 6+24+24+8+8 = 70 ГБ. Доли: 6/70, 24/70, 24/70, 8/70, 8/70.
	want := []float64{6.0 / 70, 24.0 / 70, 24.0 / 70, 8.0 / 70, 8.0 / 70}
	sum := float32(0)
	for i, r := range ts.Ratios {
		if math.Abs(float64(r)-want[i]) > 0.02 {
			t.Errorf("доля устройства %d = %.3f, ожидалось ~%.3f (по свободной VRAM, без хардкода «все равны»)", i, r, want[i])
		}
		sum += r
	}
	if math.Abs(float64(sum)-1.0) > 0.001 {
		t.Errorf("сумма долей = %.4f, ожидалась 1.0", sum)
	}
	// Донор 24 ГБ обязан получить строго больше, чем донор 8 ГБ: проверка, что
	// размеры не усредняются.
	if !(ts.Ratios[1] > ts.Ratios[3]) {
		t.Errorf("доля 24-ГБ донора (%.3f) не больше доли 8-ГБ (%.3f) — размеры VRAM не учитываются",
			ts.Ratios[1], ts.Ratios[3])
	}
}
