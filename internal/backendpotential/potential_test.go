package backendpotential

import (
	"math"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func metricGB(v uint64) uint64 { return v * 1024 }

func fullGPU(metrics types.BackendMetrics, vramMB uint64, ramGB, threads int, gpuClock, memClock, busWidth int, gpuCount int) types.BackendMetrics {
	metrics.GPU.MemoryTotal = vramMB
	metrics.GPU.GPUClock = gpuClock
	metrics.GPU.MemClock = memClock
	metrics.GPU.MemoryBusWidthBits = busWidth
	metrics.GPU.Count = gpuCount
	metrics.System.MemoryTotal = metricGB(uint64(ramGB))
	metrics.System.CPU.ThreadCount = threads
	metrics.HasAgent = true
	return metrics
}

func component(t *testing.T, p types.BackendPotential, key string) types.BackendPotentialComponent {
	t.Helper()
	for _, c := range p.Components {
		if c.Key == key {
			return c
		}
	}
	t.Fatalf("component %q not found in %+v", key, p.Components)
	return types.BackendPotentialComponent{}
}

// TestR908v2_A10WithCoresMatchesDocs — пример A10 в документации v2: 9216
// ядер поднимают эффективную частоту до 2542.5 МГц, GPU-компонент — 12/15,
// итог 64.8.
func TestR908v2_A10WithCoresMatchesDocs(t *testing.T) {
	m := fullGPU(types.BackendMetrics{}, 24*1024, 64, 32, 1695, 6250, 384, 1)
	m.GPU.GPUClockMax = 1695
	m.GPU.MemClockMax = 6250
	m.GPU.Cores = 9216
	m.GPU.ComputeCapability = "8.6"
	p := Evaluate(m)
	if p.Score != 64.8 {
		t.Fatalf("score = %.1f, want docs example 64.8", p.Score)
	}
	gpu := component(t, p, "gpu_compute")
	if gpu.Points != 12 || math.Abs(gpu.Value-2542.5) > 0.1 || gpu.Unit != "MHz-eq" {
		t.Fatalf("gpu component = %+v, want 12 points / 2542.5 MHz-eq", gpu)
	}
	if p.Inputs.GPUComputeMHz != 2542.5 {
		t.Fatalf("gpuComputeMHz = %.1f, want 2542.5", p.Inputs.GPUComputeMHz)
	}
}

func TestR908_A10IsA(t *testing.T) {
	// A10 от СТАРОГО агента (без gpu.cores): fallback на физическую частоту.
	// 24 GiB, GDDR6 384 bit x 6250 MHz -> 600 ГБ/с; пример v2 с cores даёт
	// 64.8 (TestR908v2_A10WithCoresMatchesDocs).
	m := fullGPU(types.BackendMetrics{}, 24*1024, 64, 32, 1695, 6250, 384, 1)
	p := Evaluate(m)

	if !p.Known || !p.Provisional {
		t.Fatalf("known/provisional = %v/%v", p.Known, p.Provisional)
	}
	if p.Level != "A" {
		t.Fatalf("level = %q (score %.1f), want A", p.Level, p.Score)
	}
	if math.Abs(p.Score-63.7) > 0.05 {
		t.Fatalf("score = %.1f, want 63.7 (example in docs must match the formula)", p.Score)
	}
	if got := component(t, p, "vram").Points; math.Abs(got-25.9) > 0.2 {
		t.Errorf("vram points = %.1f, want ~25.9", got)
	}
	if got := component(t, p, "memory_speed").Value; math.Abs(got-600) > 0.5 {
		t.Errorf("memory bandwidth = %.1f GB/s, want 600", got)
	}
	if p.Confidence != 1 {
		t.Errorf("confidence = %.2f, want 1", p.Confidence)
	}
	if p.Inputs.GPUCount != 1 || p.Inputs.MemoryBusWidthBits != 384 {
		t.Errorf("inputs = %+v", p.Inputs)
	}
}

func TestR908_LowEndIsBelowHighEnd(t *testing.T) {
	low := Evaluate(fullGPU(types.BackendMetrics{}, 8*1024, 32, 16, 1755, 7000, 256, 1))
	high := Evaluate(fullGPU(types.BackendMetrics{}, 80*1024, 256, 64, 1410, 1215, 5120, 1))

	if low.Level != "B" {
		t.Errorf("RTX 3070-like level = %q (score %.1f), want B", low.Level, low.Score)
	}
	if high.Level != "S" {
		t.Errorf("A100-like level = %q (score %.1f), want S", high.Level, high.Score)
	}
	if !(high.Score > low.Score) || !(high.Score > 80) {
		t.Errorf("expected A100 score above 80 and above low-end, got high=%.1f low=%.1f", high.Score, low.Score)
	}
}

func TestR908_UnknownBusWidthDoesNotInventMemorySpeed(t *testing.T) {
	m := fullGPU(types.BackendMetrics{}, 24*1024, 64, 32, 1695, 6250, 0, 1)
	p := Evaluate(m)
	mem := component(t, p, "memory_speed")
	if mem.Known {
		t.Fatal("memory_speed must be unknown without bus width: frequency alone is not comparable across GDDR/HBM")
	}
	if mem.Points != 0 || mem.Value != 0 {
		t.Fatalf("unknown memory component must stay zero: %+v", mem)
	}
	if p.Confidence >= 1 {
		t.Fatalf("confidence should drop without bus width, got %.2f", p.Confidence)
	}
	if p.Level == "" {
		t.Fatal("the other components are still known, level must be shown")
	}
}

func TestR908_CPUOnlyIsLow(t *testing.T) {
	m := types.BackendMetrics{
		HasAgent: true,
		System: types.SystemMetrics{
			MemoryTotal: metricGB(64),
			CPU:         types.CPUMetrics{ThreadCount: 32, CoreCount: 16},
		},
	}
	p := Evaluate(m)
	if !p.Known {
		t.Fatal("CPU-only backend with agent data must be known")
	}
	if p.Level != "D" {
		t.Fatalf("CPU-only level = %q (score %.1f), want D", p.Level, p.Score)
	}
	if vram := component(t, p, "vram"); vram.Points != 0 || vram.Value != 0 {
		t.Fatalf("CPU-only backend must have zero VRAM contribution, got %+v", vram)
	}
	if p.Inputs.GPUCount != 0 {
		t.Fatalf("gpu count = %d, want 0", p.Inputs.GPUCount)
	}
}

func TestR908_NoDataIsNotZeroScore(t *testing.T) {
	p := Evaluate(types.BackendMetrics{})
	if p.Known {
		t.Fatal("empty snapshot must not be known")
	}
	if p.Level != "" {
		t.Fatalf("empty snapshot level = %q, want empty", p.Level)
	}
	if p.Confidence != 0 {
		t.Fatalf("confidence = %.2f, want 0", p.Confidence)
	}
}

func TestR908_LevelBoundaries(t *testing.T) {
	cases := []struct {
		score float64
		want  string
	}{
		{80, "S"}, {79.9, "A"},
		{55, "A"}, {54.9, "B"},
		{40, "B"}, {39.9, "C"},
		{25, "C"}, {24.9, "D"},
	}
	for _, tc := range cases {
		if got := levelForScore(tc.score); got != tc.want {
			t.Errorf("levelForScore(%.1f) = %q, want %q", tc.score, got, tc.want)
		}
	}
}

// TestR9081_CapabilityClocksNotIdleP8 — потенциал описывает железо, а не
// текущее состояние. На холостом ходу RTX 3070 отдаёт 210/405 МГц; оценка
// обязана использовать max-частоты 2100/7001, если агент их сообщил.
// TestR908v2_GPUCoresBreakTheTie — v2 использует cores*maxClock. Обе карты
// выше потолка по физической частоте, но RTX 3070 (5888 ядер) получает больше
// баллов, чем RTX 5060 Laptop (3328 ядер), и компонент перестаёт быть
// замороженным.
func TestR908v2_GPUCoresBreakTheTie(t *testing.T) {
	local := fullGPU(types.BackendMetrics{}, 8*1024, 32, 16, 2100, 7001, 256, 1)
	local.GPU.GPUClockMax = 2100
	local.GPU.MemClockMax = 7001
	local.GPU.Cores = 5888
	local.GPU.ComputeCapability = "8.6"
	remote := fullGPU(types.BackendMetrics{}, 8*1024, 32, 16, 3090, 12001, 128, 1)
	remote.GPU.GPUClockMax = 3090
	remote.GPU.MemClockMax = 12001
	remote.GPU.Cores = 3328
	remote.GPU.ComputeCapability = "12.0"

	pl := Evaluate(local)
	pr := Evaluate(remote)
	gl := component(t, pl, "gpu_compute")
	gr := component(t, pr, "gpu_compute")
	if !(gl.Points > gr.Points) {
		t.Fatalf("gpu points local=%.1f remote=%.1f, want local > remote", gl.Points, gr.Points)
	}
	if math.Abs(gl.Value-2012.5) > 0.2 || math.Abs(gr.Value-1673.9) > 0.2 {
		t.Fatalf("gpu effective MHz = %.1f / %.1f, want 2012.5 / 1673.9", gl.Value, gr.Value)
	}
	if pl.Inputs.GPUCores != 5888 || pl.Inputs.ComputeCapability != "8.6" || pl.Inputs.GPUComputeMHz != 2012.5 {
		t.Fatalf("inputs = %+v", pl.Inputs)
	}
	if pr.Inputs.GPUCores != 3328 || pr.Inputs.ComputeCapability != "12.0" {
		t.Fatalf("remote inputs = %+v", pr.Inputs)
	}
}

func TestR9081_CapabilityClocksNotIdleP8(t *testing.T) {
	m := fullGPU(types.BackendMetrics{}, 8*1024, 32, 16, 210, 405, 256, 1)
	m.GPU.GPUClockMax = 2100
	m.GPU.MemClockMax = 7001
	p := Evaluate(m)

	if p.Inputs.GPUClockMHz != 2100 || p.Inputs.GPUClockCurrentMHz != 210 {
		t.Fatalf("gpu clock inputs = %+v, want capability 2100 / current 210", p.Inputs)
	}
	if p.Inputs.MemClockMHz != 7001 || p.Inputs.MemClockCurrentMHz != 405 {
		t.Fatalf("mem clock inputs = %+v, want capability 7001 / current 405", p.Inputs)
	}
	if got := component(t, p, "gpu_compute").Value; got != 2100 {
		t.Fatalf("gpu_compute value = %.0f MHz, want capability 2100", got)
	}
	if got := component(t, p, "memory_speed").Value; math.Abs(got-448.06) > 0.2 {
		t.Fatalf("memory bandwidth = %.2f GB/s, want ~448.06 from max mem clock", got)
	}
}

func TestR908_CodeVersionIsExplicit(t *testing.T) {
	if Version == "" {
		t.Fatal("version must be non-empty")
	}
	if Version != "v2-provisional" {
		t.Fatalf("version = %q, want v2-provisional after GPU cores change", Version)
	}
}
