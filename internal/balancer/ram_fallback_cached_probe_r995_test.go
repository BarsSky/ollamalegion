package balancer

// ram_fallback_cached_probe_r995_test.go — R995 (2026-12-20): fit-решения без
// сетевой пробы могут опираться на последний cached worker-probe RAM (R983).

import (
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

func TestR995_ColdStartUsesCachedWorkerRam(t *testing.T) {
	restore := setModelSizeBytesForTest(func(name string) int64 {
		if name == "m12b" {
			return int64(12) << 30
		}
		return 0
	})
	defer restore()

	const id = "cachedram"
	p := availProxyR493(t, map[string]int{id: 1})
	setMetricsR493(p, id, nil, 3000)
	catalogStoreR552(p, id, []string{"m12b.gguf"}, "")
	setGpuR493(p, id, 0, 23000, 3000, 0)
	types1 := p.getAllowedTypesList(types.BackendTypeLlamaCpp)

	if got := p.findLeastLoadedBackendWithModelOnDiskForColdStart("m12b", types1); got != "" {
		t.Fatalf("без RAM агента/probe узел не должен выбираться, got %q", got)
	}

	workerMemoryProbeCacheR900.mu.Lock()
	prev, had := workerMemoryProbeCacheR900.m[id]
	workerMemoryProbeCacheR900.m[id] = workerMemoryProbeR900{
		at: time.Now(), ramFree: 100000, ok: true,
	}
	workerMemoryProbeCacheR900.mu.Unlock()
	defer func() {
		workerMemoryProbeCacheR900.mu.Lock()
		if had {
			workerMemoryProbeCacheR900.m[id] = prev
		} else {
			delete(workerMemoryProbeCacheR900.m, id)
		}
		workerMemoryProbeCacheR900.mu.Unlock()
	}()

	if got := p.findLeastLoadedBackendWithModelOnDiskForColdStart("m12b", types1); got != id {
		t.Fatalf("с cached RAM probe ожидался %s, got %q", id, got)
	}
	if got, ok := p.backendRamFreeCachedR995(id); !ok || got != 100000 {
		t.Fatalf("backendRamFreeCachedR995=%d/%v, want 100000/true", got, ok)
	}
}
