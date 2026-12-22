// load_plan_r1095.go — R1095: structured load-plan failures and the explicit
// local fallback plan used when RPC planning/loading is unavailable.
package cppbackend

import (
	"strings"

	"ollama-loadbalancer/internal/memfit"
	"ollama-loadbalancer/pkg/logger"
)

const (
	// LoadPlanCodeUnresolved — after planning the worker still has AUTO (-2),
	// which would be interpreted by llama.cpp as "all layers on GPU".
	LoadPlanCodeUnresolved = "load_plan_unresolved"
	// LoadPlanCodeUnknownGeometry — the GGUF header did not give enough
	// geometry to plan a local load safely.
	LoadPlanCodeUnknownGeometry = "unknown_geometry_no_local_fit"
	// LoadPlanCodeInsufficientLocal — local VRAM+RAM (resident, no remote RAM)
	// cannot hold the model with the requested window.
	LoadPlanCodeInsufficientLocal = "insufficient_local_memory"
	// LoadPlanCodeInsufficientMemory — even the RPC-aware plan does not fit.
	LoadPlanCodeInsufficientMemory = "insufficient_memory"
	// LoadPlanCodeRPCLoadFailedLocalInsufficient — RPC was part of the plan,
	// the bridge load failed, and no verified local fallback was available.
	LoadPlanCodeRPCLoadFailedLocalInsufficient = "rpc_load_failed_local_insufficient"
)

// LoadPlanErrorR1095 is a typed, machine-classifiable load failure. The
// Details map carries the exact numbers an operator needs (model size, local
// VRAM/RAM, remote RAM, RPC servers and plan source), so API/WebUI can show
// why a fallback did not happen instead of a bare CUDA OOM.
type LoadPlanErrorR1095 struct {
	Code    string
	Model   string
	Detail  string
	Details map[string]interface{}
	Cause   error
}

func (e *LoadPlanErrorR1095) Error() string {
	if e == nil {
		return "<nil>"
	}
	msg := "load plan " + e.Code
	if e.Model != "" {
		msg += ": " + e.Model
	}
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	if e.Cause != nil && !strings.Contains(msg, e.Cause.Error()) {
		msg += " (" + e.Cause.Error() + ")"
	}
	return msg
}

func (e *LoadPlanErrorR1095) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// LocalFallbackPlanR1095 is a precomputed local-only plan. It is filled by
// checkVRAMForModel and consumed by LoadModelWithOpts without re-planning
// with RPC capacity. Ready is true only when local VRAM+RAM can hold the
// resident CPU part. Precomputing it is what lets a failed RPC bridge load do
// exactly one local retry, or fail fast with rpc_load_failed_local_insufficient.
type LocalFallbackPlanR1095 struct {
	Ready             bool
	Stage             string
	Suggestion        string
	GPULayers         int
	VRAMGPULayers     int
	UseMmap           bool
	RPCPlanUsed       bool
	RPCBridgeUsed     bool
	GeometryKnown     bool
	ModelSizeMB       int64
	LocalVRAMMB       int64
	LocalRAMMB        int64
	LocalVRAMUsableMB int64
	LocalRAMUsableMB  int64
	RemoteRAMMB       int64
	RPCServers        []string
}

func localFallbackFromVerdictR1095(v memfit.Verdict, local, all memfit.Budget, policy memfit.Policy, rpcServers []string) *LocalFallbackPlanR1095 {
	return &LocalFallbackPlanR1095{
		Ready:             v.Fits(),
		Stage:             string(v.Stage),
		Suggestion:        v.Suggestion,
		GPULayers:         v.GPULayers,
		VRAMGPULayers:     v.VRAMGPULayers,
		UseMmap:           v.Stage != memfit.StageExactFit,
		ModelSizeMB:       v.Weights.MiB(),
		LocalVRAMMB:       local.VRAMFree.MiB(),
		LocalRAMMB:        local.RAMAvail.MiB(),
		LocalVRAMUsableMB: local.UsableVRAM(policy).MiB(),
		LocalRAMUsableMB:  local.UsableRAM(policy).MiB(),
		RemoteRAMMB:       all.UsableRemoteRAM(policy).MiB(),
		RPCServers:        append([]string(nil), rpcServers...),
	}
}

// applyLocalFallbackPlanR1095 switches a load's options to the precomputed
// local plan. It returns false if no verified local plan exists.
func applyLocalFallbackPlanR1095(opts *LoadModelOpts, p *LocalFallbackPlanR1095) bool {
	if opts == nil || p == nil || !p.Ready {
		return false
	}
	opts.GPULayers = p.GPULayers
	opts.VRAMGPULayers = p.VRAMGPULayers
	opts.RemoteCPULayers = 0
	opts.UseMmap = p.UseMmap
	opts.TierPlanSet = true
	opts.LocalOnlyR1095 = true
	opts.PlanSourceR1095 = "local_fallback"
	opts.FallbackReasonR1095 = "rpc_unavailable"
	return true
}

// planDiagnosticsR1095 builds the structured fields shared by logs and errors.
func planDiagnosticsR1095(model string, spec memfit.ModelSpec, opts LoadModelOpts,
	local, all memfit.Budget, policy memfit.Policy) map[string]interface{} {
	details := map[string]interface{}{
		"model":                model,
		"geometry_known":       spec.Complete(),
		"plan_source":          opts.PlanSourceR1095,
		"fallback_reason":      opts.FallbackReasonR1095,
		"rpc_servers":          append([]string(nil), opts.RPCPlanServersR1095...),
		"gpu_layers":           opts.GPULayers,
		"model_size_mb":        spec.SizeBytes.MiB(),
		"local_vram_mb":        local.VRAMFree.MiB(),
		"local_vram_usable_mb": local.UsableVRAM(policy).MiB(),
		"local_ram_mb":         local.RAMAvail.MiB(),
		"local_ram_usable_mb":  local.UsableRAM(policy).MiB(),
		"remote_ram_mb":        all.UsableRemoteRAM(policy).MiB(),
	}
	if len(opts.RPCUnavailableServersR1095) > 0 {
		details["rpc_servers_dropped"] = append([]string(nil), opts.RPCUnavailableServersR1095...)
	}
	return details
}

// nonRetryableBridgeErrorR1095 keeps a local retry from hiding a concrete
// model/file/disk verdict behind rpc_load_failed_local_insufficient. OOM and
// transport errors remain retryable; an unsupported architecture or a missing
// tensor cannot be fixed by dropping RPC.
func nonRetryableBridgeErrorR1095(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	for _, marker := range []string{
		"unknown model architecture",
		"unsupported model architecture",
		"check_tensor_dims",
		"invalid gguf magic",
		"failed to open gguf file",
		"no space left on device",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

func loadPlanErrorR1095(code, model, detail string, details map[string]interface{}, cause error) *LoadPlanErrorR1095 {
	return &LoadPlanErrorR1095{Code: code, Model: model, Detail: detail, Details: details, Cause: cause}
}

func fallbackPlanDetailsR1095(model string, p *LocalFallbackPlanR1095) map[string]interface{} {
	details := map[string]interface{}{
		"model":           model,
		"plan_source":     "local_fallback",
		"fallback_reason": "rpc_load_failed",
		"geometry_known":  false,
		"gpu_layers":      0,
	}
	if p == nil {
		return details
	}
	details["geometry_known"] = p.GeometryKnown
	details["gpu_layers"] = p.GPULayers
	details["fallback_ready"] = p.Ready
	details["fallback_stage"] = p.Stage
	details["model_size_mb"] = p.ModelSizeMB
	details["local_vram_mb"] = p.LocalVRAMMB
	details["local_vram_usable_mb"] = p.LocalVRAMUsableMB
	details["local_ram_mb"] = p.LocalRAMMB
	details["local_ram_usable_mb"] = p.LocalRAMUsableMB
	details["remote_ram_mb"] = p.RemoteRAMMB
	if len(p.RPCServers) > 0 {
		details["rpc_servers_dropped"] = append([]string(nil), p.RPCServers...)
	}
	return details
}

// logLoadPlanR1095 emits the one structured line answering: which plan,
// whether geometry was known, which RPC nodes were used, and the local/remote
// memory numbers. It uses the precomputed fallback snapshot so logging does
// not trigger another RPC capacity probe.
func logLoadPlanR1095(name string, opts LoadModelOpts, rpcServers []string) {
	if logger.Get() == nil {
		return
	}
	fb := opts.FallbackR1095
	localVRAM, localRAM, remoteRAM := int64(0), int64(0), int64(0)
	if fb != nil {
		localVRAM, localRAM, remoteRAM = fb.LocalVRAMMB, fb.LocalRAMMB, fb.RemoteRAMMB
	}
	logger.Get().Infow("R1095: load plan",
		"model", name,
		"plan_source", opts.PlanSourceR1095,
		"geometry_known", opts.GeometryKnownR1095,
		"rpc_servers", append([]string(nil), rpcServers...),
		"rpc_servers_dropped", append([]string(nil), opts.RPCUnavailableServersR1095...),
		"fallback_reason", opts.FallbackReasonR1095,
		"gpu_layers", opts.GPULayers,
		"local_vram_mb", localVRAM,
		"local_ram_mb", localRAM,
		"remote_ram_mb", remoteRAM,
		"tier_plan_set", opts.TierPlanSet,
		"local_only", opts.LocalOnlyR1095)
}
