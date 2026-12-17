package layoutplan

import (
	"math"
	"testing"

	"ollama-loadbalancer/internal/memfit"
)

func testDevice(id string, class DeviceClass, freeGiB uint64) Device {
	return Device{
		ID:         id,
		Name:       id,
		Class:      class,
		FreeBytes:  freeGiB << 30,
		TotalBytes: freeGiB << 30,
	}
}

func verdictUnits(vram, remote, local int) memfit.Verdict {
	return memfit.Verdict{
		Stage:           memfit.StagePartial,
		VRAMGPULayers:   vram,
		RemoteCPULayers: remote,
		LocalCPULayers:  local,
		TotalLayers:     vram + remote + local,
		GPULayers:       vram + remote,
	}
}

func TestFromVerdict_SplitsClassesAndPreservesOrder(t *testing.T) {
	devices := []Device{
		testDevice("cuda0", LocalGPU, 5),
		testDevice("rpc0", RemoteGPU, 10),
		testDevice("rpc1", RemoteRAM, 100),
		testDevice("rpc2", RemoteGPU, 15),
		testDevice("rpc3", RemoteRAM, 20),
	}
	v := verdictUnits(8, 2, 0)
	p := FromVerdict(v, devices)
	if p.Source != SourceMemfit || !p.Usable() {
		t.Fatalf("plan not usable: %+v", p)
	}
	if len(p.Devices) != len(devices) {
		t.Fatalf("device plans = %d, want %d", len(p.Devices), len(devices))
	}
	if p.MainGPU != 0 {
		t.Fatalf("main GPU = %d, want 0 (first local GPU)", p.MainGPU)
	}
	if math.Abs(p.GPUClassShare-0.8) > 1e-9 || math.Abs(p.RemoteRAMClassShare-0.2) > 1e-9 {
		t.Fatalf("class shares = %v/%v, want .8/.2", p.GPUClassShare, p.RemoteRAMClassShare)
	}
	if math.Abs(p.RatioSum()-1) > 1e-9 {
		t.Fatalf("ratio sum = %v, want 1", p.RatioSum())
	}
	// GPU class: local 5 / remote 10+15 = 30 total. Remote RAM: 100 / 120 total.
	want := []float64{0.8 * 5.0 / 30.0, 0.8 * 10.0 / 30.0, 0.2 * 100.0 / 120.0, 0.8 * 15.0 / 30.0, 0.2 * 20.0 / 120.0}
	for i, got := range p.Ratios() {
		if math.Abs(float64(got)-want[i]) > 1e-6 {
			t.Errorf("ratio[%d] = %v, want %v", i, got, want[i])
		}
	}
	if q := Assess(p); !q.OK() || q.GPUClassBalanceErr > 1e-9 {
		t.Fatalf("quality = %+v, want OK", q)
	}
}

func TestFromVerdict_NoRemoteRAMWhenVRAMPlanIsComplete(t *testing.T) {
	devices := []Device{
		testDevice("cuda0", LocalGPU, 8),
		testDevice("rpc0", RemoteGPU, 8),
		testDevice("rpc1", RemoteRAM, 256),
	}
	p := FromVerdict(verdictUnits(10, 0, 0), devices)
	if p.Devices[2].Ratio != 0 {
		t.Fatalf("RPC CPU ratio = %v, want 0", p.Devices[2].Ratio)
	}
	if p.Devices[0].Ratio+p.Devices[1].Ratio < 0.999 {
		t.Fatalf("GPU ratios do not carry the whole plan: %+v", p.Devices)
	}
	if q := Assess(p); !q.OK() {
		t.Fatalf("quality = %+v, want OK", q)
	}
}

func TestFromVerdict_UnknownIsNotUsableAndZeroRatios(t *testing.T) {
	devices := []Device{testDevice("cuda0", LocalGPU, 8), testDevice("rpc0", RemoteRAM, 64)}
	p := FromVerdict(memfit.Verdict{Stage: memfit.StageUnknown}, devices)
	if p.Source != SourceUnknown || p.Usable() {
		t.Fatalf("unknown plan: source=%s usable=%v", p.Source, p.Usable())
	}
	if p.RatioSum() != 0 {
		t.Fatalf("unknown plan ratios = %v, want zero", p.Ratios())
	}
	q := Assess(p)
	if q.OK() || len(q.Violations) == 0 {
		t.Fatalf("unknown quality = %+v, want a violation", q)
	}
}

func TestFromVerdict_WarnsWhenRequestedClassHasNoDevices(t *testing.T) {
	p := FromVerdict(verdictUnits(4, 3, 0), []Device{testDevice("cuda0", LocalGPU, 8)})
	if len(p.Warnings) == 0 {
		t.Fatal("expected a warning for remote RAM units without RPC CPU devices")
	}
	if q := Assess(p); q.OK() {
		t.Fatalf("quality = %+v, want violation for missing RPC CPU class", q)
	}
}

func TestFromVerdict_ZeroOffloadUsesZeroRatios(t *testing.T) {
	p := FromVerdict(verdictUnits(0, 0, 4), []Device{testDevice("cuda0", LocalGPU, 8)})
	if p.Ratios()[0] != 0 {
		t.Fatalf("CPU-only plan has GPU ratio %v, want 0", p.Ratios()[0])
	}
	if q := Assess(p); !q.OK() {
		t.Fatalf("CPU-only quality = %+v, want OK", q)
	}
}

func TestFromVerdict_EqualSplitWhenFreeBytesUnknown(t *testing.T) {
	devices := []Device{
		{ID: "cuda0", Class: LocalGPU},
		{ID: "rpc0", Class: RemoteGPU},
		{ID: "rpc1", Class: RemoteRAM},
	}
	p := FromVerdict(verdictUnits(4, 2, 0), devices)
	if math.Abs(p.Devices[0].Ratio-0.5*2.0/3.0) > 1e-9 {
		t.Fatalf("local GPU ratio = %v, want 1/3", p.Devices[0].Ratio)
	}
	if math.Abs(p.Devices[1].Ratio-0.5*2.0/3.0) > 1e-9 {
		t.Fatalf("remote GPU ratio = %v, want 1/3", p.Devices[1].Ratio)
	}
	if math.Abs(p.Devices[2].Ratio-1.0/3.0) > 1e-9 {
		t.Fatalf("remote RAM ratio = %v, want 1/3", p.Devices[2].Ratio)
	}
}
