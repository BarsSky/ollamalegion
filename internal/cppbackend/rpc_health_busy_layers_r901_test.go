package cppbackend

import (
	"testing"
	"time"

	"ollama-loadbalancer/c/bridge"
)

// R901: a loaded model with actual DeviceLayers is already holding the RPC
// sessions. A TCP probe of a busy rpc-server is not evidence of death (live
// Qwen4 archive: healthy A10/ASTRA donors were unloaded after such a probe).
func TestR901_GateSkipsBusyDonorWithActualLayers(t *testing.T) {
	const addr = "127.0.0.1:1"
	b := NewBackend(Config{ModelsDir: t.TempDir(), RPCEnabled: true, RPCServers: []string{addr}})
	defer b.Close()
	inst := &modelInstance{info: ModelInfo{
		Name: "m", State: StateLoaded, RPCServers: []string{addr},
		DeviceLayers: []bridge.DeviceLayerRange{{Device: "RPC0", Node: addr, Count: 10}},
	}}
	b.mu.Lock()
	b.models["m"] = inst
	b.mu.Unlock()

	if err := b.checkRPCNodesForInstanceR901(inst); err != nil {
		t.Fatalf("busy loaded layout must not be blocked by a TCP probe: %v", err)
	}
}

// R901: the watchdog also must not unload a model merely because its busy RPC
// port did not accept a probe.
func TestR901_WatchdogSkipsBusyLayoutWithActualLayers(t *testing.T) {
	old := rpcWatchdogInterval
	rpcWatchdogInterval = 20 * time.Millisecond
	defer func() { rpcWatchdogInterval = old }()

	const addr = "127.0.0.1:1"
	b := NewBackend(Config{ModelsDir: t.TempDir(), RPCEnabled: true, RPCServers: []string{addr}})
	defer b.Close()
	const name = "busy-layout-model"
	inst := &modelInstance{info: ModelInfo{
		Name: name, State: StateLoaded, RPCServers: []string{addr},
		DeviceLayers: []bridge.DeviceLayerRange{{Device: "RPC0", Node: addr, Count: 10}},
	}}
	b.mu.Lock()
	b.models[name] = inst
	b.mu.Unlock()

	stop := b.startRPCWatchdog(name, []string{addr})
	defer stop()
	time.Sleep(120 * time.Millisecond)
	if _, exists := b.ModelState(name); !exists {
		t.Fatal("watchdog unloaded a model with a busy but proven layout")
	}
}
