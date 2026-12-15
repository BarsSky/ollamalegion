package cppbackend

import (
	"testing"

	"ollama-loadbalancer/c/bridge"
)

// R901: AUTO + RPC reports n_gpu_layers=0 in the bridge, but device_layers is
// the actual layout. Qwen4: 18 local + 24 remote = 42 ranges, NLayers=40.
func TestR901_GPULayersFromDeviceLayers(t *testing.T) {
	layers := []bridge.DeviceLayerRange{
		{Device: "CUDA0", From: 0, To: 17, Count: 18},
		{Device: "RPC0", From: 18, To: 22, Count: 5},
		{Device: "RPC1", From: 23, To: 26, Count: 4},
		{Device: "RPC2", From: 27, To: 41, Count: 15},
	}
	if got := gpuLayersFromDeviceLayersR901(layers, 40); got != 40 {
		t.Fatalf("gpu layers = %d, want 40", got)
	}
	partial := []bridge.DeviceLayerRange{
		{Device: "CPU", From: 0, To: 11, Count: 12},
		{Device: "CUDA0", From: 12, To: 41, Count: 30},
	}
	if got := gpuLayersFromDeviceLayersR901(partial, 40); got != 30 {
		t.Fatalf("partial gpu layers = %d, want 30", got)
	}
}
