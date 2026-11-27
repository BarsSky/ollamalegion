package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestMediaGPUKey(t *testing.T) {
	if got := mediaGPUKey(nil); got != "" {
		t.Fatalf("nil backend: %q", got)
	}
	noIdx := &types.Backend{Host: "h1"}
	if got := mediaGPUKey(noIdx); got != "h1" {
		t.Fatalf("без gpuIndex ожидался хост, получено %q", got)
	}
	idx := 1
	withIdx := &types.Backend{Host: "h1", GPUIndex: types.GPUIndexPtr(idx)}
	if got := mediaGPUKey(withIdx); got != "h1#gpu1" {
		t.Fatalf("ключ карты = %q, want h1#gpu1", got)
	}
}

func TestTryAcquireMediaGPU(t *testing.T) {
	if !tryAcquireMediaGPU("", 0) {
		t.Fatal("пустой ключ должен пропускать (лок не нужен)")
	}
	if !tryAcquireMediaGPU("host-a#gpu0", 0) {
		t.Fatal("первый захват должен удаться")
	}
	if tryAcquireMediaGPU("host-a#gpu0", 0) {
		t.Fatal("второй захват того же ключа обязан упереться в лок")
	}
	if !tryAcquireMediaGPU("host-a#gpu1", 0) {
		t.Fatal("другая карта того же хоста должна быть свободна")
	}
}