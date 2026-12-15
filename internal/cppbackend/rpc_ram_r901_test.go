package cppbackend

import (
	"testing"
	"time"

	"ollama-loadbalancer/c/bridge"
)

// R901: remote CPU device is donor RAM, never VRAM; cached capacity must keep
// the two pools separate. This is the accounting side of donor-RAM support.
func TestR901_CachedRPCVRAMAndRAMAreSeparate(t *testing.T) {
	b := &Backend{
		rpcDevices: []bridge.DeviceInfo{
			{Name: "RPC0", Type: 1, IsRemote: true, MemoryFree: 6 << 30, MemoryTotal: 8 << 30},
			{Name: "RPC0", Type: 0, IsRemote: true, MemoryFree: 40 << 30, MemoryTotal: 64 << 30},
			{Name: "CUDA0", Type: 1, IsRemote: false, MemoryFree: 20 << 30, MemoryTotal: 24 << 30},
		},
		rpcDevAt: time.Now(),
	}
	free, total, n, fresh := b.cachedRemoteVRAM()
	if !fresh || n != 1 || free != 6<<30 || total != 8<<30 {
		t.Fatalf("cachedRemoteVRAM = (%d,%d,%d,%v), want one 8 GiB GPU", free, total, n, fresh)
	}
	free, total, n, fresh = b.cachedRemoteRAM()
	if !fresh || n != 1 || free != 40<<30 || total != 64<<30 {
		t.Fatalf("cachedRemoteRAM = (%d,%d,%d,%v), want one 64 GiB CPU pool", free, total, n, fresh)
	}
}
