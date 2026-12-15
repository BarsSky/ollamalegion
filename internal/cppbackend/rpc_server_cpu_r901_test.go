package cppbackend

import "testing"

// R901: explicit rpc-server device list is passed through; the CPU device lets
// donors expose RAM alongside VRAM.
func TestR901_RPCServerExplicitDevices(t *testing.T) {
	c := &RPCServerChild{devices: []string{"CUDA0", "CPU"}, includeCPU: true}
	got := c.deviceArgsR901()
	if len(got) != 2 || got[0] != "CUDA0" || got[1] != "CPU" {
		t.Fatalf("deviceArgsR901 = %v, want [CUDA0 CPU]", got)
	}
	if !sameRPCServerDevicesR901([]string{"CUDA0", "CPU"}, []string{"CUDA0", "CPU"}) {
		t.Fatal("sameRPCServerDevicesR901 must compare explicit lists")
	}
	if sameRPCServerDevicesR901([]string{"CUDA0", "CPU"}, []string{"CUDA0"}) {
		t.Fatal("different explicit lists must trigger recreate")
	}
}

func TestR901_DefaultIncludesCPU(t *testing.T) {
	if !DefaultConfig().RPCServerIncludeCPU {
		t.Fatal("donor CPU/RAM must be included by default")
	}
	if DefaultConfig().RPCPeerHTTPPort != DefaultRPCPeerHTTPPort {
		t.Fatal("master must have a default RPC peer manifest port")
	}
}

func TestR901_StatusPublishesDeviceManifest(t *testing.T) {
	c := &RPCServerChild{
		enabled:        true,
		deviceManifest: []string{"CUDA0", "CPU"},
	}
	st := c.Status()
	if len(st.Devices) != 2 || st.Devices[0] != "CUDA0" || st.Devices[1] != "CPU" {
		t.Fatalf("Devices = %v, want [CUDA0 CPU]", st.Devices)
	}
}
