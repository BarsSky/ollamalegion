package balancer

// backend_ram_fit_r983_test.go — R983 (2026-12-20): последний known RAM
// используется после сбоя свежего probe, но не дольше TTL.

import (
	"testing"
	"time"
)

func TestR983_WorkerMemoryStaleFallback(t *testing.T) {
	workerMemoryProbeCacheR900.mu.Lock()
	prev := workerMemoryProbeCacheR900.m
	workerMemoryProbeCacheR900.m = map[string]workerMemoryProbeR900{}
	workerMemoryProbeCacheR900.mu.Unlock()
	t.Cleanup(func() {
		workerMemoryProbeCacheR900.mu.Lock()
		workerMemoryProbeCacheR900.m = prev
		workerMemoryProbeCacheR900.mu.Unlock()
	})

	now := time.Now()
	workerMemoryProbeCacheR900.mu.Lock()
	workerMemoryProbeCacheR900.m["b1"] = workerMemoryProbeR900{
		at: now.Add(-30 * time.Second), ramFree: 40000, ok: true,
	}
	workerMemoryProbeCacheR900.mu.Unlock()
	if got, ok := workerMemoryStaleR900("b1", now); !ok || got.ramFree != 40000 {
		t.Fatalf("свежий known RAM потерян: got=%+v ok=%v", got, ok)
	}

	workerMemoryProbeCacheR900.mu.Lock()
	workerMemoryProbeCacheR900.m["b1"] = workerMemoryProbeR900{
		at: now.Add(-61 * time.Second), ramFree: 40000, ok: true,
	}
	workerMemoryProbeCacheR900.mu.Unlock()
	if _, ok := workerMemoryStaleR900("b1", now); ok {
		t.Fatal("known RAM старше TTL не должен использоваться")
	}

	workerMemoryProbeCacheR900.mu.Lock()
	workerMemoryProbeCacheR900.m["b1"] = workerMemoryProbeR900{
		at: now.Add(-30 * time.Second), ramFree: 40000, ok: false,
	}
	workerMemoryProbeCacheR900.mu.Unlock()
	if _, ok := workerMemoryStaleR900("b1", now); ok {
		t.Fatal("неуспешный probe не должен быть known RAM")
	}
}
