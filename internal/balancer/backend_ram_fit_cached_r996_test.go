package balancer

// backend_ram_fit_cached_r996_test.go — R996 (2026-12-20): R787 сначала берёт
// cached probe R900, не делая сетевую пробу при живом кэше.

import (
	"testing"
	"time"
)

func TestR996_BackendRamFreeUsesCachedProbe(t *testing.T) {
	const id = "r996cached"
	p := &Proxy{metricsMgr: NewMetricsManager()}
	workerMemoryProbeCacheR900.mu.Lock()
	prev, had := workerMemoryProbeCacheR900.m[id]
	workerMemoryProbeCacheR900.m[id] = workerMemoryProbeR900{
		at: time.Now(), ramFree: 70000, ok: true,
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

	got, ok := p.backendRamFreeMBR787(id)
	if !ok || got != 70000 {
		t.Fatalf("backendRamFreeMBR787=%d/%v, want 70000/true from cached probe", got, ok)
	}
}
