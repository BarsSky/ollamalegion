package cppbackend

import (
	"fmt"
	"os"
	"strings"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/layoutplan"
	"ollama-loadbalancer/internal/memfit"
	"ollama-loadbalancer/pkg/logger"
)

const layoutPlanEnv = "CPPWORKER_LAYOUT_PLAN"

// layoutPlanMode controls use of the new pure planner. It is deliberately a
// cppworker-local switch: no HTTP/API/profile contract changes are needed.
//
//	auto   (default) — use the planner for RPC tensor splits when the memfit
//	                   tier plan is known; otherwise keep the legacy path.
//	shadow             — calculate and log the plan, keep the legacy split.
//	legacy/off         — do not use the new planner.
func layoutPlanMode() string {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(layoutPlanEnv)))
	switch raw {
	case "", "auto", "on":
		return "auto"
	case "shadow":
		return "shadow"
	case "legacy", "off":
		return "legacy"
	default:
		// No new refusal: an unknown value simply keeps the default. The
		// operator sees the value in the log and can correct it.
		if logger.Get() != nil {
			logger.Get().Warnw("unknown CPPWORKER_LAYOUT_PLAN value, using auto",
				"value", raw, "valid", "auto|shadow|legacy|off")
		}
		return "auto"
	}
}

// layoutDevices builds the bridge-order device list for the pure planner.
// Local GPUs are first (CUDA order), then remote devices in bridge order.
func (b *Backend) layoutDevices(remote []bridge.DeviceInfo) []layoutplan.Device {
	if b == nil {
		return nil
	}
	out := make([]layoutplan.Device, 0, b.gpuCount+len(remote))
	if b.gpuManager != nil {
		b.gpuManager.mu.RLock()
		for _, dev := range b.gpuManager.devices {
			used := b.gpuManager.gpuUsage[dev.Index]
			free := uint64(0)
			if dev.VRAMTotalMB > used {
				free = dev.VRAMTotalMB - used
			}
			out = append(out, layoutplan.Device{
				ID:         fmt.Sprintf("CUDA%d", dev.Index),
				Name:       dev.Name,
				Class:      layoutplan.LocalGPU,
				FreeBytes:  free * 1024 * 1024,
				TotalBytes: dev.VRAMTotalMB * 1024 * 1024,
			})
		}
		b.gpuManager.mu.RUnlock()
	}
	for _, dev := range remote {
		class := layoutplan.RemoteGPU
		if dev.Type == 0 {
			class = layoutplan.RemoteRAM
		}
		out = append(out, layoutplan.Device{
			ID:         dev.Name,
			Name:       dev.Name,
			Class:      class,
			FreeBytes:  dev.MemoryFree,
			TotalBytes: dev.MemoryTotal,
		})
	}
	return out
}

// buildLayoutPlan evaluates the full memfit verdict against the device list.
// It is used for diagnostics and shadow runs; the actual split at load time is
// built with Allocate() from the final device list, so it cannot drift if a
// donor is filtered out between planning and load.
func (b *Backend) buildLayoutPlan(v memfit.Verdict, remote []bridge.DeviceInfo) layoutplan.Plan {
	return layoutplan.FromVerdict(v, b.layoutDevices(remote))
}

func logLayoutPlan(model string, plan layoutplan.Plan) {
	if logger.Get() == nil {
		return
	}
	q := layoutplan.Assess(plan)
	logger.Get().Infow("R906 layout plan",
		"model", model,
		"source", string(plan.Source),
		"stage", string(plan.Verdict.Stage),
		"vram_units", q.VRAMUnits,
		"local_ram_units", q.LocalRAMUnits,
		"remote_ram_units", q.RemoteRAMUnits,
		"gpu_class_share", q.GPUClassShare,
		"remote_ram_share", q.RemoteRAMClassShare,
		"ratio_sum", q.RatioSum,
		"vram_fill_pct", q.VRAMUtilizationPct,
		"local_ram_fill_pct", q.LocalRAMUtilizationPct,
		"remote_ram_fill_pct", q.RemoteRAMUtilizationPct,
		"violations", len(q.Violations),
		"warnings", len(plan.Warnings))
}

func tensorSplitFromAllocation(a layoutplan.Allocation) TensorSplit {
	return TensorSplit{
		Ratios:     a.Ratios(),
		MainGPU:    a.MainGPU,
		GPUCount:   len(a.Devices),
		NGPULayers: -1,
	}
}
