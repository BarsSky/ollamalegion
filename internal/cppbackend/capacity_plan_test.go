//go:build llama_stub

package cppbackend

import (
	"strings"
	"testing"
	"time"

	"ollama-loadbalancer/c/bridge"
)

func TestR902_PlanLeaseIsOneShotAndInvalidated(t *testing.T) {
	b := &Backend{cfg: Config{RPCEnabled: false}}
	ev, err := b.BuildCapacityPlanR902("model-a", true)
	if err != nil {
		t.Fatalf("BuildCapacityPlanR902: %v", err)
	}
	if ev.PlanID == "" || !ev.Fresh {
		t.Fatalf("plan id / fresh = %q / %v", ev.PlanID, ev.Fresh)
	}
	if err := b.ValidateAndConsumeCapacityPlanR902(ev.PlanID, "model-a"); err != nil {
		t.Fatalf("first consume rejected: %v", err)
	}
	if err := b.ValidateAndConsumeCapacityPlanR902(ev.PlanID, "model-a"); err == nil {
		t.Fatal("second consume of the same plan must fail")
	}

	ev2, err := b.BuildCapacityPlanR902("model-a", true)
	if err != nil {
		t.Fatalf("BuildCapacityPlanR902 #2: %v", err)
	}
	b.InvalidateCapacityPlansR902("test load")
	if err := b.ValidateAndConsumeCapacityPlanR902(ev2.PlanID, "model-a"); err == nil {
		t.Fatal("plan must be invalidated by a capacity change")
	}
}

func TestR902_PlanRejectsModelMismatch(t *testing.T) {
	b := &Backend{cfg: Config{RPCEnabled: false}}
	ev, err := b.BuildCapacityPlanR902("model-a", true)
	if err != nil {
		t.Fatalf("BuildCapacityPlanR902: %v", err)
	}
	if err := b.ValidateAndConsumeCapacityPlanR902(ev.PlanID, "model-b"); err == nil {
		t.Fatal("plan for model-a accepted for model-b")
	}
}

func TestR902_RegistryStaleDetected(t *testing.T) {
	b := &Backend{cfg: Config{RPCEnabled: true, RPCServers: []string{"192.0.2.10:50052"}}}
	b.rpcDevMu.Lock()
	b.rpcDevices = []bridge.DeviceInfo{{
		Name: "RPC0", IsRemote: true, Type: 1,
		MemoryFree: 7 << 30, MemoryTotal: 8 << 30,
	}}
	b.rpcDevMeta = rpcSnapshotMetaR902{
		Classification: "manifest-mismatch", Expected: 2, Actual: 1, Peers: 1, Stale: true,
	}
	b.rpcDevMu.Unlock()

	meta := b.capacityPlanSnapshotMetaR902()
	if !meta.RegistryStale || meta.RegistryExpected != 2 || meta.RegistryActual != 1 {
		t.Fatalf("stale registry not detected: %+v", meta)
	}
}

func TestR902_FreshPlanUsesRemoteRAMAndManifest(t *testing.T) {
	t.Setenv("CPPWORKER_AVAILABLE_RAM_BYTES", "1048576000") // 1000 MiB локальной RAM
	oldSnap := rpcSnapshotForTest
	rpcSnapshotForTest = func(bb *Backend) []bridge.DeviceInfo {
		devs := []bridge.DeviceInfo{
			{Name: "RPC0", IsRemote: true, Type: 1, MemoryFree: 7000 << 20, MemoryTotal: 8000 << 20},
			{Name: "RPC1", IsRemote: true, Type: 0, MemoryFree: 3000 << 20, MemoryTotal: 4000 << 20},
		}
		bb.rpcDevMu.Lock()
		bb.rpcDevMeta = rpcSnapshotMetaR902{Classification: "manifest", Expected: 2, Actual: 2, Peers: 1}
		bb.setRPCSnapshotLocked(devs, "fresh")
		bb.rpcDevMu.Unlock()
		return devs
	}
	defer func() {
		rpcSnapshotForTest = oldSnap
	}()

	b := &Backend{cfg: Config{RPCEnabled: true, RPCServers: []string{"192.0.2.10:50052"}}}
	ev, err := b.BuildCapacityPlanR902("model-rpc", true)
	if err != nil {
		t.Fatalf("BuildCapacityPlanR902: %v", err)
	}
	if !ev.Fresh || ev.Source != "fresh-rpc" {
		t.Fatalf("unexpected provenance: fresh=%v source=%q", ev.Fresh, ev.Source)
	}
	if ev.RegistryStale {
		t.Fatal("fresh matching manifest reported stale registry")
	}
	if ev.DeviceClassification != "manifest" {
		t.Fatalf("classification = %q, want manifest", ev.DeviceClassification)
	}
	if ev.Layout.Nodes != 1 || ev.Layout.RemoteRAMNodes != 1 {
		t.Fatalf("layout remote nodes vram/ram = %d/%d, want 1/1", ev.Layout.Nodes, ev.Layout.RemoteRAMNodes)
	}
	if ev.Layout.RemoteFree != 7000<<20 || ev.Layout.RemoteRAMFree != 3000<<20 {
		t.Fatalf("layout remote free vram/ram = %d/%d", ev.Layout.RemoteFree, ev.Layout.RemoteRAMFree)
	}
	if ev.Budget.VRAMFree <= 0 || ev.Budget.RemoteRAMAvail != 3000<<20 || !ev.Budget.RemoteRAMKnown {
		t.Fatalf("budget did not include remote VRAM/RAM capacity: %+v", ev.Budget)
	}
	// R906: донорская RAM не подмешивается в локальную RAMAvail — иначе она
	// выглядит локальной и расходуется раньше VRAM.
	if ev.Budget.RAMAvail != 1048576000 {
		t.Fatalf("донорская RAM подмешана в локальную RAMAvail: %+v", ev.Budget)
	}

	// Снимок изменился после плана — lease обязан стать недействительным.
	b.rpcDevMu.Lock()
	b.rpcSnapshotSeq++
	b.rpcDevMu.Unlock()
	if err := b.ValidateAndConsumeCapacityPlanR902(ev.PlanID, "model-rpc"); err == nil {
		t.Fatal("plan survived a snapshot generation change")
	}
}

func TestR902_CheckRegistryReadyRejectsStale(t *testing.T) {
	b := &Backend{cfg: Config{RPCEnabled: true, RPCServers: []string{"192.0.2.10:50052"}}}
	b.rpcDevMu.Lock()
	b.rpcDevices = []bridge.DeviceInfo{{Name: "RPC0", IsRemote: true, Type: 1}}
	b.rpcDevMeta = rpcSnapshotMetaR902{Classification: "manifest-mismatch", Expected: 2, Actual: 1, Peers: 1, Stale: true}
	b.rpcDevMu.Unlock()
	if err := b.CheckRPCRegistryReadyR902(); err == nil || !IsCapacityPlanCodeR902(err, CapacityPlanCodeRegistryStale) {
		t.Fatalf("stale registry was not rejected at load gate: %v", err)
	}
}

func TestR902_PlanRejectsStaleRegistry(t *testing.T) {
	oldSnap := rpcSnapshotForTest
	rpcSnapshotForTest = func(bb *Backend) []bridge.DeviceInfo {
		devs := []bridge.DeviceInfo{{Name: "RPC0", IsRemote: true, Type: 1, MemoryFree: 7 << 30, MemoryTotal: 8 << 30}}
		bb.rpcDevMu.Lock()
		bb.rpcDevMeta = rpcSnapshotMetaR902{Classification: "manifest-mismatch", Expected: 2, Actual: 1, Peers: 1, Stale: true}
		bb.setRPCSnapshotLocked(devs, "fresh")
		bb.rpcDevMu.Unlock()
		return devs
	}
	defer func() {
		rpcSnapshotForTest = oldSnap
	}()

	b := &Backend{cfg: Config{RPCEnabled: true, RPCServers: []string{"192.0.2.10:50052"}}}
	_, err := b.BuildCapacityPlanR902("model-rpc", true)
	if err == nil || !strings.Contains(err.Error(), "RPC device registry is stale") {
		t.Fatalf("stale registry not rejected: %v", err)
	}
	if !IsCapacityPlanCodeR902(err, CapacityPlanCodeRegistryStale) {
		t.Fatalf("error code = %v, want %s", err, CapacityPlanCodeRegistryStale)
	}
}

func TestR902_BusyPlanReturnsBusyNotStale(t *testing.T) {
	b := &Backend{
		cfg:     Config{RPCEnabled: true, RPCServers: []string{"192.0.2.10:50052"}},
		loading: map[string]chan struct{}{"m": make(chan struct{})},
	}
	_, err := b.BuildCapacityPlanR902("m", true)
	if err == nil {
		t.Fatal("busy backend returned a plan instead of busy")
	}
	if !IsCapacityPlanCodeR902(err, CapacityPlanCodeBusy) {
		t.Fatalf("error = %v, want %s", err, CapacityPlanCodeBusy)
	}
	if _, err := b.BuildReclaimCapacityPlanR902("m"); !IsCapacityPlanCodeR902(err, CapacityPlanCodeBusy) {
		t.Fatalf("reclaim without last-known must still reject busy: %v", err)
	}
}

func TestR902_LoadedIdleModelCountsAsBusy(t *testing.T) {
	b := &Backend{
		cfg: Config{RPCEnabled: true, RPCServers: []string{"192.0.2.10:50052"}},
		models: map[string]*modelInstance{
			"m": {info: ModelInfo{Name: "m", State: StateLoaded}},
		},
	}
	busy, why := b.layoutBusy()
	if !busy {
		t.Fatalf("loaded idle model must keep RPC layout busy, why=%q", why)
	}
	if _, err := b.BuildCapacityPlanR902("new-model", true); !IsCapacityPlanCodeR902(err, CapacityPlanCodeBusy) {
		t.Fatalf("plan with loaded idle model = %v, want busy", err)
	}
}

func TestR902_AllowLastKnownForReclaimWhileBusy(t *testing.T) {
	servers := []string{"192.0.2.10:50052"}
	b := &Backend{
		cfg:     Config{RPCEnabled: true, RPCServers: servers},
		loading: map[string]chan struct{}{"m": make(chan struct{})},
	}
	b.rpcDevMu.Lock()
	b.rpcDevGood = []bridge.DeviceInfo{
		{Name: "RPC0", IsRemote: true, Type: 1, MemoryFree: 7000 << 20, MemoryTotal: 8000 << 20},
		{Name: "RPC1", IsRemote: true, Type: 0, MemoryFree: 3000 << 20, MemoryTotal: 4000 << 20},
	}
	b.rpcDevGoodAt = time.Now()
	b.rpcDevGoodKey = servers[0]
	b.rpcGoodMeta = rpcSnapshotMetaR902{Classification: "manifest", Expected: 2, Actual: 2, Peers: 1}
	b.rpcDevMu.Unlock()

	ev, err := b.BuildReclaimCapacityPlanR902("new-model")
	if err != nil {
		t.Fatalf("reclaim plan with allow_last_known: %v", err)
	}
	if ev.Fresh || ev.Source != "last-known" || !ev.RPCReady {
		t.Fatalf("reclaim plan must be explicitly last-known: fresh=%v source=%q rpc_ready=%v",
			ev.Fresh, ev.Source, ev.RPCReady)
	}
	if ev.Layout.Nodes != 1 || ev.Layout.RemoteRAMNodes != 1 {
		t.Fatalf("reclaim plan remote nodes = %d/%d", ev.Layout.Nodes, ev.Layout.RemoteRAMNodes)
	}
}

func TestR1138_RPCExcludedServersEvidence(t *testing.T) {
	nodeStubWithBuild(t, "deadbeef")
	b := &Backend{cfg: Config{
		RPCEnabled: true,
		RPCServers: []string{"127.0.0.1:50052"},
		LlamaBuild: "1d2869c6e",
	}}
	ex := b.rpcExcludedServersR1138(b.ActiveRPCServers())
	if len(ex) != 1 {
		t.Fatalf("excluded map = %v, want one mismatched endpoint", ex)
	}
	reason := ex["127.0.0.1:50052"]
	if !strings.Contains(reason, "version_mismatch") {
		t.Fatalf("reason = %q, want version_mismatch", reason)
	}
}

func TestR902_LeaseExpires(t *testing.T) {
	b := &Backend{cfg: Config{RPCEnabled: false}}
	ev, err := b.BuildCapacityPlanR902("model-a", true)
	if err != nil {
		t.Fatalf("BuildCapacityPlanR902: %v", err)
	}
	b.capacityPlanMu.Lock()
	b.activeCapacityPlan.ExpiresAt = time.Now().Add(-time.Second)
	b.capacityPlanMu.Unlock()
	if err := b.ValidateAndConsumeCapacityPlanR902(ev.PlanID, "model-a"); err == nil {
		t.Fatal("expired plan accepted")
	}
}
