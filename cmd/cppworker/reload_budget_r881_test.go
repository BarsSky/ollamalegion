package main

// reload_budget_r881_test.go — R881: бюджет reload возвращает память заменяемой копии.

import (
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/internal/memfit"
)

const gbR881 = int64(1) << 30

func TestR881_BudgetRestoresLoadedCopyWeights(t *testing.T) {
	b := memfit.Budget{VRAMFree: memfit.Bytes(17 * gbR881 / 10), VRAMKnown: true, Source: "nvml"} // 1.7 ГБ свободно
	m := cppbackend.ModelInfo{
		Name: "Ternary-Bonsai", State: cppbackend.StateLoaded,
		SizeBytes: uint64(7673194848), NLayers: 64, GPULayers: 64, // вся модель на GPU
	}
	got := budgetWithCurrentCopyR881(b, m)
	wantFree := int64(17*gbR881/10) + int64(7673194848)
	if int64(got.VRAMFree) != wantFree {
		t.Fatalf("VRAMFree = %d, want %d (free + веса загруженной копии)", got.VRAMFree, wantFree)
	}
	if got.Source != "nvml+reload_restore" {
		t.Fatalf("Source = %q, want nvml+reload_restore (видно, что бюджет восстановлен)", got.Source)
	}
}

func TestR881_BudgetRestoresOnlyOffloadedShare(t *testing.T) {
	b := memfit.Budget{VRAMFree: memfit.Bytes(gbR881), VRAMKnown: true}
	m := cppbackend.ModelInfo{
		Name: "m", State: cppbackend.StateLoaded,
		SizeBytes: uint64(4 * gbR881), NLayers: 64, GPULayers: 32, // половина слоёв на GPU
	}
	if got := budgetWithCurrentCopyR881(b, m); int64(got.VRAMFree) != 3*gbR881 {
		t.Fatalf("VRAMFree = %d, want %d (1 ГБ + половина 4 ГБ)", got.VRAMFree, 3*gbR881)
	}
}

func TestR881_BudgetUnchangedForNotLoaded(t *testing.T) {
	b := memfit.Budget{VRAMFree: memfit.Bytes(gbR881), VRAMKnown: true, Source: "nvml"}
	for _, st := range []cppbackend.LoadState{cppbackend.StateUnloaded, cppbackend.StateLoading} {
		m := cppbackend.ModelInfo{State: st, SizeBytes: uint64(4 * gbR881), NLayers: 64, GPULayers: 64}
		if got := budgetWithCurrentCopyR881(b, m); got.VRAMFree != b.VRAMFree || got.Source != "nvml" {
			t.Fatalf("state=%s: бюджет изменён (%v/%q), want без изменений", st, got.VRAMFree, got.Source)
		}
	}
}
