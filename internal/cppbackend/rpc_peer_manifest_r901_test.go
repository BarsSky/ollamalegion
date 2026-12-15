package cppbackend

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"ollama-loadbalancer/c/bridge"
)

// R901: the planner snapshot must classify remote CPU devices from the donor's
// control-plane manifest, while llama.cpp still sees RPC devices as GPU.
func TestR901_ApplyRPCDeviceKindsFromManifest(t *testing.T) {
	snapshot := []bridge.DeviceInfo{
		{Name: "CUDA0", Type: 1, IsRemote: false, MemoryFree: 7 << 30},
		{Name: "RPC0", Type: 1, IsRemote: true, MemoryFree: 7 << 30, MemoryTotal: 8 << 30},
		{Name: "RPC1", Type: 1, IsRemote: true, MemoryFree: 20 << 30, MemoryTotal: 24 << 30},
	}
	endpointOf := func(name string) string {
		if strings.HasPrefix(name, "RPC") {
			return "192.0.2.10:50052"
		}
		return ""
	}
	got := applyRPCDeviceKindsR901(snapshot, map[string][]string{
		"192.0.2.10:50052": {"CUDA0", "CPU"},
	}, endpointOf)
	if got[0].Type != 1 {
		t.Fatal("local GPU changed type")
	}
	if got[1].Type != 1 {
		t.Fatalf("RPC0 type=%d, want GPU (1)", got[1].Type)
	}
	if got[2].Type != 0 {
		t.Fatalf("RPC1 type=%d, want CPU/RAM (0)", got[2].Type)
	}

	// A count mismatch must not guess: both stay GPU.
	got = applyRPCDeviceKindsR901(snapshot, map[string][]string{
		"192.0.2.10:50052": {"CPU"},
	}, endpointOf)
	if got[1].Type != 1 || got[2].Type != 1 {
		t.Fatalf("mismatched manifest changed types: %+v", got)
	}
}

func TestR901_PeerManifestHTTP(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"devices": []string{"CUDA0", "CPU"},
		})
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	_, portStr, _ := net.SplitHostPort(u.Host)
	port, _ := strconv.Atoi(portStr)

	b := &Backend{cfg: Config{RPCPeerHTTPPort: port}}
	devices, ok := b.rpcPeerManifestR901("127.0.0.1:50052")
	if !ok || len(devices) != 2 || devices[1] != "CPU" {
		t.Fatalf("manifest = %v, %v; want [CUDA0 CPU], true", devices, ok)
	}
	if gotPath != "/api/v1/cppworker/rpc-devices" {
		t.Fatalf("path=%q", gotPath)
	}
}
