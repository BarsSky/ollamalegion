package balancer

// ram_fallback_cold_start_r994_test.go — R994 (2026-12-20): холодный старт 3c
// использует тот же RAM-fallback (mmap + shortfall + 2 GB), что placementFit.

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR994_RamFallbackFromMetrics(t *testing.T) {
	if ok, shortfall := ramFallbackAllowsFromMetricsR994(1000, 200, 3000, true); !ok || shortfall != 800 {
		t.Fatalf("ok=%v shortfall=%d, want true/800", ok, shortfall)
	}
	if ok, _ := ramFallbackAllowsFromMetricsR994(1000, 200, 2500, true); ok {
		t.Fatal("RAM 2500 MB не хватает на shortfall 800 + 2048 MB")
	}
	if ok, _ := ramFallbackAllowsFromMetricsR994(1000, 200, 3000, false); ok {
		t.Fatal("без mmap RAM-fallback запрещён")
	}
	if ok, _ := ramFallbackAllowsFromMetricsR994(1000, 1000, 3000, true); ok {
		t.Fatal("без shortfall RAM-fallback не нужен")
	}
}

func TestR994_ColdStartUsesRamFallback(t *testing.T) {
	restore := setModelSizeBytesForTest(func(name string) int64 {
		if name == "m12b" {
			return int64(12) << 30
		}
		return 0
	})
	defer restore()

	p := availProxyR493(t, map[string]int{"aaa": 1})
	setMetricsR493(p, "aaa", nil, 3000)
	catalogStoreR552(p, "aaa", []string{"m12b.gguf"}, "")
	setGpuR493(p, "aaa", 0, 23000, 3000, 0)
	types1 := p.getAllowedTypesList(types.BackendTypeLlamaCpp)

	if got := p.findLeastLoadedBackendWithModelOnDiskForColdStart("m12b", types1); got != "" {
		t.Fatalf("без RAM метрики узел не должен выбираться, got %q", got)
	}

	p.metricsMgr.mu.Lock()
	p.metricsMgr.metrics["aaa"].System.MemoryFree = 100000
	p.metricsMgr.mu.Unlock()

	if got := p.findLeastLoadedBackendWithModelOnDiskForColdStart("m12b", types1); got != "aaa" {
		t.Fatalf("с RAM-fallback ожидался aaa, got %q", got)
	}
}
