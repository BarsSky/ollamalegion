// Package layoutplan is an independent, pure planner that turns the
// memory-tier verdict (internal/memfit) and a list of known devices into a
// device-level layout. It has no dependency on cppbackend, bridge, HTTP or
// logger: the same code can be used by the loader and by simulation tests.
//
// The planner never decides *whether* a model fits — memfit owns that
// decision. It only maps the decided VRAM / local-RAM / remote-RAM units onto
// local GPU, remote GPU and remote RPC-CPU devices, preserving the device order
// in which llama.cpp will see them.
package layoutplan

import (
	"fmt"
	"math"

	"ollama-loadbalancer/internal/memfit"
)

// DeviceClass is the memory class of a planning device.
type DeviceClass string

const (
	// LocalGPU — a local CUDA/Metal/Vulkan GPU.
	LocalGPU DeviceClass = "local_gpu"
	// RemoteGPU — a GPU exposed through an RPC node.
	RemoteGPU DeviceClass = "remote_gpu"
	// RemoteRAM — an RPC node's CPU/RAM device (ggml backend type CPU).
	RemoteRAM DeviceClass = "remote_ram"
)

// IsGPU reports whether the device belongs to the VRAM class.
func (c DeviceClass) IsGPU() bool {
	return c == LocalGPU || c == RemoteGPU
}

// Device describes one device in the bridge's device order. Local GPUs come
// first, then remote devices in the order returned by the bridge.
type Device struct {
	ID         string
	Name       string
	Class      DeviceClass
	FreeBytes  uint64
	TotalBytes uint64
}

// Source tells where the plan came from. SourceUnknown is deliberately not an
// error: callers keep their legacy path while the geometry is being fixed.
type Source string

const (
	SourceMemfit  Source = "memfit"
	SourceUnknown Source = "unknown"
)

// Input is everything Build needs. Budget is the same memfit budget used for
// the verdict; Devices is the bridge-order device list.
type Input struct {
	Spec    memfit.ModelSpec
	Request memfit.Request
	Budget  memfit.Budget
	Policy  memfit.Policy
	Devices []Device
}

// DevicePlan is the allocation of one bridge-order device.
type DevicePlan struct {
	Device Device
	// Ratio is the fraction of n_gpu_layers assigned to this device. Ratios of
	// all devices sum to 1 when OffloadUnits() > 0.
	Ratio float64
	// ExpectedUnits is the expected number of offload units of the device's
	// own class: VRAM units for a GPU, remote-RAM units for an RPC CPU.
	ExpectedUnits float64
}

// Allocation is the device-level mapping of already-decided tier units. It is
// deliberately independent of memfit: the loader can call Allocate with the
// final units and the exact device list that will be passed to the bridge.
type Allocation struct {
	Devices             []DevicePlan
	Warnings            []string
	GPUClassShare       float64
	RemoteRAMClassShare float64
	MainGPU             int
}

// Plan is a pure result. Verdict is retained for diagnostics and quality
// checks; DevicePlans is aligned to Input.Devices.
type Plan struct {
	Verdict memfit.Verdict
	Source  Source
	Allocation
}

// Build evaluates memfit and maps the resulting verdict to device allocations.
func Build(in Input) Plan {
	v := memfit.Evaluate(in.Spec, in.Request, in.Budget, in.Policy)
	return FromVerdict(v, in.Devices)
}

// FromVerdict is the pure core of the planner. It never invokes memfit and
// never mutates its arguments.
func FromVerdict(v memfit.Verdict, devices []Device) Plan {
	p := Plan{Verdict: v, Source: SourceMemfit}
	if v.Stage == memfit.StageUnknown {
		p.Source = SourceUnknown
		p.Allocation = Allocate(0, 0, devices)
		p.Warnings = append(p.Warnings, "memfit stage is unknown; no layout plan")
		return p
	}
	p.Allocation = Allocate(v.VRAMGPULayers, v.RemoteCPULayers, devices)
	return p
}

// Allocate maps already-decided tier units onto devices. vramUnits are units
// for local+RPC GPU devices; remoteUnits are units for RPC CPU/RAM devices.
// Local-CPU units are not tensor-split devices and are intentionally absent.
func Allocate(vramUnits, remoteUnits int, devices []Device) Allocation {
	a := Allocation{
		Devices: make([]DevicePlan, len(devices)),
		MainGPU: firstGPUIndex(devices),
	}
	for i, d := range devices {
		a.Devices[i] = DevicePlan{Device: d}
	}
	vramUnits = clampUnits(vramUnits)
	remoteUnits = clampUnits(remoteUnits)
	totalUnits := vramUnits + remoteUnits
	if totalUnits == 0 {
		return a
	}
	a.GPUClassShare = float64(vramUnits) / float64(totalUnits)
	a.RemoteRAMClassShare = float64(remoteUnits) / float64(totalUnits)

	gpuWeights := make([]uint64, 0, len(devices))
	gpuIndices := make([]int, 0, len(devices))
	var gpuTotal uint64
	for i, d := range devices {
		if !d.Class.IsGPU() {
			continue
		}
		w := d.FreeBytes
		gpuWeights = append(gpuWeights, w)
		gpuIndices = append(gpuIndices, i)
		gpuTotal += w
	}
	ramWeights := make([]uint64, 0, len(devices))
	ramIndices := make([]int, 0, len(devices))
	var ramTotal uint64
	for i, d := range devices {
		if d.Class != RemoteRAM {
			continue
		}
		w := d.FreeBytes
		ramWeights = append(ramWeights, w)
		ramIndices = append(ramIndices, i)
		ramTotal += w
	}

	if vramUnits > 0 && len(gpuIndices) == 0 {
		a.Warnings = append(a.Warnings, "VRAM units requested but no GPU devices are present")
	}
	if remoteUnits > 0 && len(ramIndices) == 0 {
		a.Warnings = append(a.Warnings, "remote-RAM units requested but no RPC CPU/RAM devices are present")
	}

	assign := func(indices []int, weights []uint64, total uint64, units int) {
		if len(indices) == 0 || units <= 0 {
			return
		}
		n := float64(len(indices))
		for k, idx := range indices {
			share := 1.0 / n
			if total > 0 {
				share = float64(weights[k]) / float64(total)
			}
			a.Devices[idx].Ratio += float64(units) / float64(totalUnits) * share
			a.Devices[idx].ExpectedUnits = float64(units) * share
		}
	}
	assign(gpuIndices, gpuWeights, gpuTotal, vramUnits)
	assign(ramIndices, ramWeights, ramTotal, remoteUnits)
	return a
}

// Usable reports whether the plan can replace the legacy tensor-split path.
// SourceUnknown means memfit could not decide, so the caller must keep the old
// behavior instead of treating zero ratios as a real layout.
func (p Plan) Usable() bool {
	return p.Source == SourceMemfit && len(p.Devices) > 0
}

// OffloadUnits is the number of units llama.cpp will offload (VRAM + remote
// RPC CPU), i.e. the denominator of the tensor-split ratios.
func (p Plan) OffloadUnits() int {
	return clampUnits(p.Verdict.VRAMGPULayers) + clampUnits(p.Verdict.RemoteCPULayers)
}

// Ratios returns the tensor-split ratios in bridge order.
func (a Allocation) Ratios() []float32 {
	out := make([]float32, len(a.Devices))
	for i, d := range a.Devices {
		out[i] = float32(d.Ratio)
	}
	return out
}

// RatioSum is a quick invariant helper for callers and tests.
func (a Allocation) RatioSum() float64 {
	var sum float64
	for _, d := range a.Devices {
		sum += d.Ratio
	}
	return sum
}

func firstGPUIndex(devices []Device) int {
	for i, d := range devices {
		if d.Class == LocalGPU {
			return i
		}
	}
	for i, d := range devices {
		if d.Class == RemoteGPU {
			return i
		}
	}
	return 0
}

func clampUnits(v int) int {
	if v < 0 {
		return 0
	}
	return v
}

// FormatDevicePlan is used by diagnostics and benchmarks.
func FormatDevicePlan(d DevicePlan) string {
	return fmt.Sprintf("%s:%s=%.4f(%.2fu)", d.Device.Class, d.Device.ID, d.Ratio, d.ExpectedUnits)
}

// IsFinite is a guard used by integration tests for malformed device data.
func IsFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}
