// operator_load.go — R1115 A+: перенос operator-only MoE/MTP-политики в
// bridge.ModelConfig. Здесь же жёсткие feature gates: неизвестная/выключенная
// возможность даёт явную ошибку загрузки, а не молчаливое игнорирование.
package cppbackend

import (
	"fmt"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/memfit"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// cppWorkerMoEOverridesR1115 — тот же шаблон, что LLM_FFN_EXPS_REGEX в
// common/common.h: n_cpu_moe держит экспертов первых N блоков в CPU.
func cppWorkerMoEOverridesR1115(n int) ([]string, []string) {
	if n <= 0 {
		return nil, nil
	}
	patterns := make([]string, 0, n)
	bufts := make([]string, 0, n)
	for i := 0; i < n; i++ {
		patterns = append(patterns, fmt.Sprintf(`blk\.%d\.ffn_(up|down|gate|gate_up)_(ch|)exps`, i))
		bufts = append(bufts, "CPU")
	}
	return patterns, bufts
}

// ApplyOperatorMemoryBudgetR1115 — MoE-кэш живёт в VRAM; вычитаем его из
// свободного бюджета до memfit-плана. nCpuMoe учитывается существующей
// политикой весов/mmап: при mmap эксперты file-backed, без mmap они резидентны.
func ApplyOperatorMemoryBudgetR1115(op *types.OperatorLoadOptions, budget *memfit.Budget) {
	if op == nil || budget == nil || op.MoECacheMib == nil || *op.MoECacheMib <= 0 {
		return
	}
	budget.VRAMReserve += memfit.MiBOf(int64(*op.MoECacheMib))
}

// ValidateOperatorLoadModelR1115 — проверка operator-настроек по реальным
// метаданным модели до загрузки. MoE-поля на плотной модели — явный отказ, а
// не тихий no-op; nCpuMoe не может превышать число слоёв.
func ValidateOperatorLoadModelR1115(op *types.OperatorLoadOptions, meta *GGUFModelMeta) error {
	if op == nil || op.IsZero() {
		return nil
	}
	needMoE := (op.MoECacheMib != nil && *op.MoECacheMib > 0) ||
		(op.NCPUMoe != nil && *op.NCPUMoe > 0)
	if !needMoE {
		return nil
	}
	if meta == nil || meta.ExpertCount <= 0 {
		return fmt.Errorf("operatorLoad: model has no MoE experts (expert_count is unknown/zero)")
	}
	if op.NCPUMoe != nil && meta.NLayers > 0 && *op.NCPUMoe > meta.NLayers {
		return fmt.Errorf("operatorLoad: nCpuMoe=%d exceeds model layers=%d", *op.NCPUMoe, meta.NLayers)
	}
	return nil
}

// ApplyOperatorLoadToBridge валидирует operator-блок и переносит его в
// bridge.ModelConfig. MoE cache идёт в llama_context_params; nCpuMoe
// компилируется в tensor buft overrides. MTP пока только явный отказ:
// его исполнение требует отдельного helper-слоя (см. R1115 этап 4).
func ApplyOperatorLoadToBridge(op *types.OperatorLoadOptions, cfg *bridge.ModelConfig,
	enableMoECache, enableNCPUMoe, enableMTP, shadow bool) error {
	if op == nil || op.IsZero() {
		return nil
	}
	if cfg == nil {
		return fmt.Errorf("operatorLoad: bridge config missing")
	}
	if err := op.Validate(); err != nil {
		return err
	}
	if op.MTP != nil && *op.MTP {
		if !enableMTP {
			return fmt.Errorf("operatorLoad: mtp feature is disabled (CPPWORKER_ENABLE_MTP=false)")
		}
		return fmt.Errorf("operatorLoad: mtp is not available in this worker build (R1115 design gate)")
	}
	if shadow {
		if logger.Get() != nil {
			logger.Get().Infow("operatorLoad: shadow plan validated but not applied",
				"requested", op.Clone())
		}
		return nil
	}
	if op.MoECacheMib != nil && *op.MoECacheMib > 0 {
		if !enableMoECache {
			return fmt.Errorf("operatorLoad: moeCache feature is disabled (CPPWORKER_ENABLE_MOE_CACHE=false)")
		}
		cfg.MoECacheSize = uint64(*op.MoECacheMib) * 1024 * 1024
		if op.MoECacheCPUShare != nil {
			cfg.MoECacheCPUShare = float32(*op.MoECacheCPUShare)
		}
	}
	if op.NCPUMoe != nil && *op.NCPUMoe > 0 {
		if !enableNCPUMoe {
			return fmt.Errorf("operatorLoad: nCpuMoe feature is disabled (CPPWORKER_ENABLE_N_CPU_MOE=false)")
		}
		if len(cfg.OverrideTensors) > 0 {
			return fmt.Errorf("operatorLoad: nCpuMoe conflicts with explicit overrideTensors; set one mechanism")
		}
		patterns, bufts := cppWorkerMoEOverridesR1115(*op.NCPUMoe)
		cfg.OverrideTensors = append(cfg.OverrideTensors, patterns...)
		cfg.OverrideTensorBufts = append(cfg.OverrideTensorBufts, bufts...)
	}
	return nil
}
