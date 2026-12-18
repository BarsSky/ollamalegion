package cppbackend

import (
	"testing"

	"ollama-loadbalancer/c/bridge"
)

func TestR909AnnotateDeviceLayersMemoryType(t *testing.T) {
	b := &Backend{}
	b.rpcDevices = []bridge.DeviceInfo{
		{Name: "CUDA0", Type: 1},
		{Name: "RPC0", Type: 1, IsRemote: true},
		{Name: "RPC2", Type: 1, IsRemote: true},
		{Name: "RPC4", Type: 1, IsRemote: true},
		{Name: "RPC1", Type: 0, IsRemote: true},
		{Name: "CPU", Type: 0},
	}
	layers := []bridge.DeviceLayerRange{
		{Device: "CUDA0", Count: 17},
		{Device: "RPC0", Count: 6},
		{Device: "RPC2", Count: 4},
		{Device: "RPC4", Count: 15},
		{Device: "RPC1", Count: 2},
		{Device: "CPU", Count: 1},
	}
	got := b.annotateDeviceLayersMemoryTypeR909(layers)
	want := []string{"VRAM", "VRAM", "VRAM", "VRAM", "RAM", "RAM"}
	for i := range want {
		if got[i].MemoryType != want[i] {
			t.Fatalf("%s memory_type = %q, want %q", got[i].Device, got[i].MemoryType, want[i])
		}
	}
	if layers[0].MemoryType != "" {
		t.Fatal("исходный срез изменён: аннотация должна возвращать копию")
	}
}

func TestR909AnnotateDeviceLayersLocalFallback(t *testing.T) {
	b := &Backend{}
	got := b.annotateDeviceLayersMemoryTypeR909([]bridge.DeviceLayerRange{
		{Device: "CUDA0", Count: 10},
		{Device: "CPU", Count: 2},
		{Device: "RPC0", Count: 3},
	})
	if got[0].MemoryType != "VRAM" || got[1].MemoryType != "RAM" {
		t.Fatalf("локальные типы: %+v", got[:2])
	}
	if got[2].MemoryType != "" {
		t.Fatalf("без снимка RPC-тип не должен выдумываться: %+v", got[2])
	}
}
