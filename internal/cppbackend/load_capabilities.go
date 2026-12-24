package cppbackend

import "ollama-loadbalancer/pkg/types"

// LoadCapabilitiesForR1115 — честная матрица возможностей для UI/диагностики.
// MTP здесь всегда false до появления helper-слоя: модель может иметь MTP-слой,
// но загрузка с MTP сейчас явно отклоняется в operator_load.go.
func LoadCapabilitiesForR1115(cfg Config, expertCount, nextn int) *types.LoadCapabilities {
	caps := &types.LoadCapabilities{
		MoE:        expertCount > 0,
		MTPModel:   nextn > 0,
		MTPFeature: cfg.EnableMTP,
		MTP:        false,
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
		caps.Reason = "mtp helper is not implemented in this worker build"
	}
	return caps
}
