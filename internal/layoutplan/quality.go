package layoutplan

import (
	"math"

	"ollama-loadbalancer/internal/memfit"
)

// Quality is a read-only assessment of a plan. It is intentionally separate
// from Plan: the loader may use a plan even when a metric is imperfect, while
// tests and the benchmark can fail on structural violations.
type Quality struct {
	Source Source
	Stage  memfit.Stage

	VRAMUnits      int
	LocalRAMUnits  int
	RemoteRAMUnits int
	// OffloadUnits is what llama.cpp offloads: VRAM + remote RPC CPU. Local CPU
	// layers are reported separately because they are not a tensor-split device.
	OffloadUnits int

	GPUClassShare       float64
	RemoteRAMClassShare float64
	RatioSum            float64
	GPUClassBalanceErr  float64

	VRAMUtilizationPct      float64
	LocalRAMUtilizationPct  float64
	RemoteRAMUtilizationPct float64

	Warnings   []string
	Violations []string
}

// OK means the plan is structurally valid and came from a real memfit verdict.
func (q Quality) OK() bool {
	return len(q.Violations) == 0 && q.Source == SourceMemfit
}

// Assess checks the invariants a layout plan must satisfy. It does not judge
// whether a model *should* fit on a particular cluster: that is memfit's job.
func Assess(p Plan) Quality {
	q := Quality{
		Source:              p.Source,
		Stage:               p.Verdict.Stage,
		VRAMUnits:           clampUnits(p.Verdict.VRAMGPULayers),
		LocalRAMUnits:       clampUnits(p.Verdict.LocalCPULayers),
		RemoteRAMUnits:      clampUnits(p.Verdict.RemoteCPULayers),
		OffloadUnits:        clampUnits(p.Verdict.VRAMGPULayers) + clampUnits(p.Verdict.RemoteCPULayers),
		GPUClassShare:       p.GPUClassShare,
		RemoteRAMClassShare: p.RemoteRAMClassShare,
		RatioSum:            p.RatioSum(),
		Warnings:            append([]string(nil), p.Warnings...),
	}
	q.VRAMUtilizationPct = pctOf(p.Verdict.GPUWeights+p.Verdict.GPUKV, p.Verdict.UsableVRAM)
	q.LocalRAMUtilizationPct = pctOf(p.Verdict.LocalCPUWeights+p.Verdict.LocalCPUKV, p.Verdict.UsableRAM)
	q.RemoteRAMUtilizationPct = pctOf(p.Verdict.RemoteCPUWeights+p.Verdict.RemoteCPUKV, p.Verdict.UsableRemoteRAM)

	if p.Source == SourceUnknown {
		q.Violations = append(q.Violations, "memfit verdict is unknown")
	}
	if q.OffloadUnits > 0 && len(p.Devices) > 0 {
		if math.Abs(q.RatioSum-1) > 1e-6 || !IsFinite(q.RatioSum) {
			q.Violations = append(q.Violations, "tensor-split ratios do not sum to 1")
		}
	}
	if q.VRAMUnits > 0 && classDeviceCount(p, true) == 0 {
		q.Violations = append(q.Violations, "VRAM units requested without GPU devices")
	}
	if q.RemoteRAMUnits > 0 && classDeviceCount(p, false) == 0 {
		q.Violations = append(q.Violations, "remote-RAM units requested without RPC CPU/RAM devices")
	}
	if p.Verdict.Stage == memfit.StageExactFit && (q.LocalRAMUnits > 0 || q.RemoteRAMUnits > 0) {
		q.Violations = append(q.Violations, "exact_fit verdict still uses CPU layers")
	}
	if p.Verdict.Stage == memfit.StageUnknown && len(p.Devices) > 0 && q.RatioSum != 0 {
		q.Violations = append(q.Violations, "unknown verdict produced non-zero ratios")
	}
	q.GPUClassBalanceErr = gpuBalanceError(p, q)
	return q
}

func classDeviceCount(p Plan, gpu bool) int {
	n := 0
	for _, d := range p.Devices {
		if gpu && d.Device.Class.IsGPU() {
			n++
		}
		if !gpu && d.Device.Class == RemoteRAM {
			n++
		}
	}
	return n
}

func gpuBalanceError(p Plan, q Quality) float64 {
	// Compare each GPU ratio against the class share multiplied by its
	// free-memory weight. A large error means the class was split unevenly.
	var total uint64
	for _, d := range p.Devices {
		if d.Device.Class.IsGPU() {
			total += d.Device.FreeBytes
		}
	}
	if total == 0 || q.GPUClassShare == 0 {
		return 0
	}
	var worst float64
	for _, d := range p.Devices {
		if !d.Device.Class.IsGPU() {
			continue
		}
		want := q.GPUClassShare * float64(d.Device.FreeBytes) / float64(total)
		if diff := math.Abs(d.Ratio - want); diff > worst {
			worst = diff
		}
	}
	return worst
}

func pctOf(used, total memfit.Bytes) float64 {
	if total <= 0 {
		return 0
	}
	return float64(used) / float64(total) * 100
}
