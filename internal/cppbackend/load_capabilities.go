package cppbackend

import "ollama-loadbalancer/pkg/types"

// LoadCapabilitiesForR1115 — честная матрица возможностей для UI/диагностики.
// MTP доступен только у модели с nextn>0 и только при явном feature gate;
// без MTP-слоя operatorLoad.mtp отклоняется ещё до загрузки.
func LoadCapabilitiesForR1115(cfg Config, expertCount, nextn int) *types.LoadCapabilities {
	caps := &types.LoadCapabilities{
		MoE:        expertCount > 0,
		MTPModel:   nextn > 0,
		MTPFeature: cfg.EnableMTP,
		MTP:        nextn > 0 && cfg.EnableMTP,
		Source:     "model+worker",
		Mode:       "off",
	}
	if cfg.OperatorLoadShadow {
		caps.Mode = "shadow"
	} else if cfg.EnableMoECache || cfg.EnableNCPUMoe || cfg.EnableMTP {
		caps.Mode = "on"
	}
	caps.MoECache = caps.MoE && cfg.EnableMoECache
	caps.NCPUMoe = caps.MoE && cfg.EnableNCPUMoe
	switch {
	case !caps.MTPModel:
		caps.Reason = "model has no MTP layer"
	case !caps.MTPFeature:
		caps.Reason = "mtp feature is disabled (CPPWORKER_ENABLE_MTP=false)"
	default:
		if MTPParallelEnabledR1177() {
			caps.Reason = "mtp helper available (parallel BatchedScheduler path; greedy and sampled verify; draft reserve 256 MiB/slot)"
		} else {
			caps.Reason = "mtp helper available (single sequence, n_parallel=1, no slotPlan; draft reserve 256 MiB in fit)"
		}
	}
	return caps
}
