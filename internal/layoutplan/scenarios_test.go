package layoutplan

import (
	"fmt"
	"math"
	"testing"

	"ollama-loadbalancer/internal/memfit"
)

const gib = uint64(1 << 30)

func testModel(name string, sizeGiB uint64, layers, heads, kvHeads, embd, headDim int) memfit.ModelSpec {
	return memfit.ModelSpec{
		Name:      name,
		Arch:      "llama",
		SizeBytes: memfit.Bytes(sizeGiB * gib),
		NLayers:   layers,
		KVLayers:  layers,
		NHeads:    heads,
		NKvHeads:  kvHeads,
		NEmbd:     embd,
		KVHeadDim: headDim,
		TrainCtx:  1048576,
	}
}

func scenarioDevices(localGPUs, remoteGPUs, remoteRAM []uint64) []Device {
	out := make([]Device, 0, len(localGPUs)+len(remoteGPUs)+len(remoteRAM))
	for i, free := range localGPUs {
		out = append(out, Device{
			ID: fmt.Sprintf("cuda%d", i), Name: fmt.Sprintf("local-gpu-%d", i),
			Class: LocalGPU, FreeBytes: free * gib, TotalBytes: free * gib,
		})
	}
	// Bridge order: remote devices come after local GPUs and preserve the
	// interleaving of GPU/CPU devices from the RPC snapshot.
	for i := 0; i < len(remoteGPUs) || i < len(remoteRAM); i++ {
		if i < len(remoteGPUs) {
			out = append(out, Device{
				ID: fmt.Sprintf("rpc-gpu%d", i), Name: fmt.Sprintf("rpc-gpu-%d", i),
				Class: RemoteGPU, FreeBytes: remoteGPUs[i] * gib, TotalBytes: remoteGPUs[i] * gib,
			})
		}
		if i < len(remoteRAM) {
			out = append(out, Device{
				ID: fmt.Sprintf("rpc-cpu%d", i), Name: fmt.Sprintf("rpc-cpu-%d", i),
				Class: RemoteRAM, FreeBytes: remoteRAM[i] * gib, TotalBytes: remoteRAM[i] * gib,
			})
		}
	}
	return out
}

func scenarioBudget(devices []Device, localRAMGiB uint64) memfit.Budget {
	var vramFree, vramTotal, remoteRAMFree, remoteRAMTotal uint64
	for _, d := range devices {
		switch d.Class {
		case LocalGPU, RemoteGPU:
			vramFree += d.FreeBytes
			vramTotal += d.TotalBytes
		case RemoteRAM:
			remoteRAMFree += d.FreeBytes
			remoteRAMTotal += d.TotalBytes
		}
	}
	return memfit.Budget{
		VRAMFree:       memfit.Bytes(vramFree),
		VRAMTotal:      memfit.Bytes(vramTotal),
		VRAMKnown:      vramTotal > 0,
		RAMAvail:       memfit.Bytes(localRAMGiB * gib),
		RAMTotal:       memfit.Bytes(localRAMGiB * gib),
		RAMKnown:       true,
		RemoteRAMAvail: memfit.Bytes(remoteRAMFree),
		RemoteRAMTotal: memfit.Bytes(remoteRAMTotal),
		RemoteRAMKnown: remoteRAMTotal > 0,
	}
}

type layoutScenario struct {
	name  string
	input Input
	// exactVRAM is true when the scenario is constructed so that the model
	// should fit in VRAM without remote RAM.
	exactVRAM bool
}

func scenarios() []layoutScenario {
	small := testModel("small", 4, 32, 32, 8, 4096, 128)
	smallInput := Input{
		Spec:    small,
		Request: memfit.Request{Ctx: 8192, KVType: memfit.KVQ8},
		Devices: scenarioDevices([]uint64{8}, nil, nil),
	}
	smallInput.Budget = scenarioBudget(smallInput.Devices, 32)
	smallInput.Policy = memfit.DefaultPolicy()

	smallRPC := testModel("small-rpc", 12, 40, 32, 8, 4096, 128)
	smallRPCInput := Input{
		Spec:    smallRPC,
		Request: memfit.Request{Ctx: 8192, KVType: memfit.KVQ8},
		Devices: scenarioDevices([]uint64{8}, []uint64{8}, []uint64{32}),
	}
	smallRPCInput.Budget = scenarioBudget(smallRPCInput.Devices, 16)
	smallRPCInput.Policy = memfit.DefaultPolicy()

	// Qwen4-like stand from the diagnostic archive: a compact master RAM,
	// A10-class local GPU, several RPC GPUs and much more RPC RAM.
	qwen4 := memfit.ModelSpec{
		Name:            "qwen4-like",
		Arch:            "qwen4exp",
		SizeBytes:       memfit.Bytes(35184587040),
		NLayers:         40,
		KVLayers:        10,
		NHeads:          16,
		NKvHeads:        2,
		NEmbd:           2048,
		KVHeadDim:       256,
		TrainCtx:        1048576,
		IndexerLayers:   10,
		IndexerHeadDim:  128,
		IndexerRowSlots: 3,
	}
	qwen4Input := Input{
		Spec:    qwen4,
		Request: memfit.Request{Ctx: 262144, KVType: memfit.KVQ8},
		Devices: scenarioDevices([]uint64{22}, []uint64{17, 10, 5}, []uint64{98, 42, 27}),
	}
	qwen4Input.Budget = scenarioBudget(qwen4Input.Devices, 5)
	qwen4Input.Policy = memfit.DefaultPolicy()

	hybrid := testModel("hybrid-ram", 40, 64, 32, 8, 4096, 128)
	hybridInput := Input{
		Spec:    hybrid,
		Request: memfit.Request{Ctx: 8192, KVType: memfit.KVQ8},
		Devices: scenarioDevices([]uint64{8}, []uint64{8}, []uint64{64}),
	}
	hybridInput.Budget = scenarioBudget(hybridInput.Devices, 16)
	hybridInput.Policy = memfit.DefaultPolicy()

	medium := testModel("medium-stand", 60, 80, 64, 8, 8192, 128)
	mediumInput := Input{
		Spec:    medium,
		Request: memfit.Request{Ctx: 8192, KVType: memfit.KVQ8},
		Devices: scenarioDevices([]uint64{24}, []uint64{24, 24}, []uint64{128, 128}),
	}
	mediumInput.Budget = scenarioBudget(mediumInput.Devices, 32)
	mediumInput.Policy = memfit.DefaultPolicy()

	giant := testModel("giant-cluster", 400, 128, 64, 8, 8192, 128)
	giantInput := Input{
		Spec:    giant,
		Request: memfit.Request{Ctx: 8192, KVType: memfit.KVQ8},
		Devices: scenarioDevices(
			[]uint64{80, 80, 80, 80},
			[]uint64{80, 80, 80, 80, 80, 80, 80, 80},
			[]uint64{512, 512, 1024, 1024, 1024, 2048, 2048, 2048},
		),
	}
	giantInput.Budget = scenarioBudget(giantInput.Devices, 512)
	giantInput.Policy = memfit.DefaultPolicy()

	giantShort := testModel("giant-shortage", 1500, 128, 64, 8, 8192, 128)
	giantShortInput := Input{
		Spec:    giantShort,
		Request: memfit.Request{Ctx: 8192, KVType: memfit.KVQ8},
		Devices: scenarioDevices(
			[]uint64{80, 80, 80, 80},
			[]uint64{80, 80, 80, 80, 80, 80, 80, 80},
			[]uint64{512, 512, 1024, 1024, 1024, 2048, 2048, 2048},
		),
	}
	giantShortInput.Budget = scenarioBudget(giantShortInput.Devices, 512)
	giantShortInput.Policy = memfit.DefaultPolicy()

	return []layoutScenario{
		{name: "small_single_gpu", input: smallInput, exactVRAM: true},
		{name: "small_rpc_gpu", input: smallRPCInput, exactVRAM: true},
		{name: "qwen4_like", input: qwen4Input, exactVRAM: true},
		{name: "hybrid_ram", input: hybridInput, exactVRAM: false},
		{name: "medium_stand", input: mediumInput, exactVRAM: false},
		{name: "giant_cluster", input: giantInput, exactVRAM: true},
		{name: "giant_shortage", input: giantShortInput, exactVRAM: false},
	}
}

func TestLayoutPlanScenarios(t *testing.T) {
	for _, sc := range scenarios() {
		t.Run(sc.name, func(t *testing.T) {
			plan := Build(sc.input)
			q := Assess(plan)
			if !plan.Usable() || !q.OK() {
				t.Fatalf("plan source=%s stage=%s quality=%+v warnings=%v", plan.Source, plan.Verdict.Stage, q, plan.Warnings)
			}
			if q.OffloadUnits > 0 && math.Abs(q.RatioSum-1) > 1e-6 {
				t.Fatalf("ratio sum = %.8f, want 1", q.RatioSum)
			}
			if sc.exactVRAM && q.RemoteRAMUnits != 0 {
				t.Fatalf("VRAM-rich scenario uses remote RAM: %+v", q)
			}
			// The class shares must be carried by the devices of that class;
			// this catches a planner that put remote-RAM ratio into a GPU.
			var gpuSum, cpuSum float64
			for _, d := range plan.Devices {
				if d.Device.Class.IsGPU() {
					gpuSum += d.Ratio
				} else {
					cpuSum += d.Ratio
				}
			}
			if math.Abs(gpuSum-q.GPUClassShare) > 1e-6 || math.Abs(cpuSum-q.RemoteRAMClassShare) > 1e-6 {
				t.Fatalf("class ratio sum gpu=%.6f cpu=%.6f, want %.6f/%.6f", gpuSum, cpuSum, q.GPUClassShare, q.RemoteRAMClassShare)
			}
			t.Logf("%-20s stage=%-13s vram=%d local=%d remote=%d vram_fill=%.1f%% remote_fill=%.1f%% ratio_sum=%.6f",
				sc.name, plan.Verdict.Stage, q.VRAMUnits, q.LocalRAMUnits, q.RemoteRAMUnits,
				q.VRAMUtilizationPct, q.RemoteRAMUtilizationPct, q.RatioSum)
		})
	}
}

func TestLayoutPlanScenarios_RemoteRAMOnlyAfterLocalRAM(t *testing.T) {
	var hybrid layoutScenario
	for _, sc := range scenarios() {
		if sc.name == "hybrid_ram" {
			hybrid = sc
			break
		}
	}
	if hybrid.name == "" {
		t.Fatal("hybrid_ram scenario not found")
	}
	plan := Build(hybrid.input)
	if plan.Verdict.RemoteCPULayers == 0 {
		t.Fatalf("hybrid scenario did not use remote RAM: %+v", plan.Verdict)
	}
	if plan.Verdict.LocalCPULayers == 0 {
		t.Fatalf("hybrid scenario skipped local RAM: %+v", plan.Verdict)
	}
	if q := Assess(plan); !q.OK() {
		t.Fatalf("hybrid quality = %+v", q)
	}
}

func TestLayoutPlanScenarios_UnknownGeometryDoesNotPanic(t *testing.T) {
	input := Input{
		Spec:    memfit.ModelSpec{Name: "unknown"},
		Request: memfit.Request{Ctx: 8192, KVType: memfit.KVQ8},
		Devices: scenarioDevices([]uint64{8}, []uint64{8}, []uint64{32}),
		Budget:  scenarioBudget([]Device{{ID: "gpu", Class: LocalGPU, FreeBytes: 8 * gib, TotalBytes: 8 * gib}}, 16),
		Policy:  memfit.DefaultPolicy(),
	}
	plan := Build(input)
	q := Assess(plan)
	if plan.Source != SourceUnknown || q.OK() {
		t.Fatalf("unknown plan = source=%s quality=%+v", plan.Source, q)
	}
	if len(plan.Devices) != len(input.Devices) || plan.RatioSum() != 0 {
		t.Fatalf("unknown plan must still describe devices with zero ratios: %+v", plan)
	}
}

// BenchmarkLayoutPlanScenarios benchmarks the pure planner on a spectrum of
// synthetic stands and reports the distribution quality as benchmark metrics.
func BenchmarkLayoutPlanScenarios(b *testing.B) {
	for _, sc := range scenarios() {
		b.Run(sc.name, func(b *testing.B) {
			plan := Build(sc.input)
			q := Assess(plan)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_ = Build(sc.input)
			}
			b.ReportMetric(float64(q.VRAMUnits), "vram_units")
			b.ReportMetric(float64(q.LocalRAMUnits), "local_ram_units")
			b.ReportMetric(float64(q.RemoteRAMUnits), "remote_ram_units")
			b.ReportMetric(q.VRAMUtilizationPct, "vram_fill_pct")
			b.ReportMetric(q.LocalRAMUtilizationPct, "local_ram_fill_pct")
			b.ReportMetric(q.RemoteRAMUtilizationPct, "remote_ram_fill_pct")
			b.ReportMetric(q.GPUClassShare*100, "gpu_class_pct")
			b.ReportMetric(q.RemoteRAMClassShare*100, "remote_ram_class_pct")
			b.ReportMetric(q.GPUClassBalanceErr, "gpu_balance_err")
			b.ReportMetric(q.RatioSum, "ratio_sum")
			b.ReportMetric(float64(len(q.Violations)), "violations")
		})
	}
}
