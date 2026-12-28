// operator_load.go — R1115 A+: перенос operator-only MoE/MTP-политики в
// bridge.ModelConfig. Здесь же жёсткие feature gates: неизвестная/выключенная
// возможность даёт явную ошибку загрузки, а не молчаливое игнорирование.
package cppbackend

import (
	"fmt"
	"os"
	"strings"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/memfit"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// OperatorGateErrorR1218 — типизированная ошибка выключенного operator-гейта.
// Код нужен API/WebUI, чтобы отличить «гейт выключен» от OOM или битой модели;
// сообщение сохраняет прежний текст, по нему уже проверяют логи и тесты.
type OperatorGateErrorR1218 struct {
	Field string
	Env   string
}

func (e *OperatorGateErrorR1218) Error() string {
	return fmt.Sprintf("operatorLoad: %s feature is disabled (%s=false)", e.Field, e.Env)
}

func (e *OperatorGateErrorR1218) Code() string { return "operator_gate_disabled" }

// ValidateOperatorLoadGatesR1218 — ранняя проверка feature-гейтов до входа в
// тяжёлую загрузку/выгрузку. Shadow-режим валидирует MoE-план без применения,
// поэтому MoE-гейты в нём не блокируют; MTP-гейт проверяется всегда, как и в
// ApplyOperatorLoadToBridge.
func ValidateOperatorLoadGatesR1218(op *types.OperatorLoadOptions, cfg Config, shadow bool) error {
	if op == nil || op.IsZero() {
		return nil
	}
	if op.MTP != nil && *op.MTP && !cfg.EnableMTP {
		return &OperatorGateErrorR1218{Field: "mtp", Env: "CPPWORKER_ENABLE_MTP"}
	}
	if shadow {
		return nil
	}
	if op.MoECacheMib != nil && *op.MoECacheMib > 0 && !cfg.EnableMoECache {
		return &OperatorGateErrorR1218{Field: "moeCache", Env: "CPPWORKER_ENABLE_MOE_CACHE"}
	}
	if op.NCPUMoe != nil && *op.NCPUMoe > 0 && !cfg.EnableNCPUMoe {
		return &OperatorGateErrorR1218{Field: "nCpuMoe", Env: "CPPWORKER_ENABLE_N_CPU_MOE"}
	}
	return nil
}

// MTPParallelEnabledR1177 — gate for the BatchedScheduler per-seq MTP path.
// R1189: parallel MTP is the default for MTP models; an operator can still
// explicitly opt out for one worker with CPPWORKER_ENABLE_MTP_PARALLEL=0.
func MTPParallelEnabledR1177() bool {
	v, ok := os.LookupEnv("CPPWORKER_ENABLE_MTP_PARALLEL")
	if !ok {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "0", "false", "no", "off":
		return false
	}
	return true
}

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

// R1155: замеренные по allocation-логам Qwen4 MTP-on контекстов draft/MTP
// накладные расходы: draft KV/rotation/RS + h_nextn укладываются в ~200 MiB
// на устройство; берём консервативный резерв 256 MiB VRAM + 256 MiB RAM,
// чтобы MTP-load не выбирал раскладку впритык. Это дополнение к общим
// резервам CUDA/системы, а не их замена.
const (
	mtpDraftVRAMReserveMib = 256
	mtpDraftRAMReserveMib  = 256
)

// ApplyOperatorMemoryBudgetR1115 — MoE-кэш живёт в VRAM; вычитаем его из
// свободного бюджета до memfit-плана. nCpuMoe учитывается существующей
// политикой весов/mmап: при mmap эксперты file-backed, без mmap они резидентны.
// R1155: MTP дополнительно резервирует draft-контекст (KV/rotation/RS).
func ApplyOperatorMemoryBudgetR1115(op *types.OperatorLoadOptions, budget *memfit.Budget) {
	ApplyOperatorMemoryBudgetForSlotsR1166(op, budget, 1)
}

// ApplyOperatorMemoryBudgetForSlotsR1166 — R1155 reserve is per MTP helper
// context. A future parallel MTP load creates one target/draft context per
// slot, so the fit must reserve N × (VRAM+RAM), not once. The current bridge
// still rejects MTP with n_parallel>1; scaling is already applied so the
// eventual enable cannot accidentally under-reserve.
func ApplyOperatorMemoryBudgetForSlotsR1166(op *types.OperatorLoadOptions, budget *memfit.Budget, slots int) {
	if op == nil || budget == nil {
		return
	}
	if slots < 1 {
		slots = 1
	}
	if op.MoECacheMib != nil && *op.MoECacheMib > 0 {
		budget.VRAMReserve += memfit.MiBOf(int64(*op.MoECacheMib))
	}
	if op.MTP != nil && *op.MTP {
		budget.VRAMReserve += memfit.MiBOf(int64(mtpDraftVRAMReserveMib * slots))
		budget.RAMReserve += memfit.MiBOf(int64(mtpDraftRAMReserveMib * slots))
	}
}

// ValidateMTPParallelR1164 — MTP MVP is single-sequence. Resolve the effective
// n_parallel before async load/reload so an explicit parallel request fails 400
// immediately instead of surfacing only from bridge_load_model in the
// background. The bridge keeps the same hard guard.
func ValidateMTPParallelR1164(op *types.OperatorLoadOptions, perModelParallel, cfgDefaultParallel int) error {
	if op == nil || op.MTP == nil || !*op.MTP {
		return nil
	}
	n := resolveNParallel(perModelParallel, cfgDefaultParallel)
	if n > 1 && !MTPParallelEnabledR1177() {
		return fmt.Errorf("operatorLoad: MTP parallel path is disabled by CPPWORKER_ENABLE_MTP_PARALLEL=0 (effective n_parallel=%d)", n)
	}
	return nil
}

// ValidateOperatorLoadModelR1115 — проверка operator-настроек по реальным
// метаданным модели до загрузки. MoE-поля на плотной модели — явный отказ, а
// не тихий no-op; nCpuMoe не может превышать число слоёв.
func ValidateOperatorLoadModelR1115(op *types.OperatorLoadOptions, meta *GGUFModelMeta) error {
	if op == nil || op.IsZero() {
		return nil
	}
	if err := op.Validate(); err != nil {
		return err
	}
	// MTP включается только для модели с фактическим MTP-слоем (nextn > 0).
	// Для остальных моделей поле не должно доходить до загрузчика: иначе
	// оператор получает ложную «MTP-кнопку» на модели, которая его не умеет.
	if op.MTP != nil && *op.MTP {
		if meta == nil || meta.NextNPredictLayers <= 0 {
			return fmt.Errorf("operatorLoad: model has no MTP layer (nextn_predict_layers=0)")
		}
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
	// Кэш экспертов не может быть больше самого файла модели: такое значение
	// гарантированно не поместится и маскирует ошибку единиц/опечатку. При
	// неизвестном размере (0) не судим.
	if op.MoECacheMib != nil && meta.SizeBytes > 0 {
		maxMib := meta.SizeBytes / (1024 * 1024)
		if maxMib > 0 && int64(*op.MoECacheMib) > maxMib {
			return fmt.Errorf("operatorLoad: moeCacheMib=%d exceeds model size=%d MiB", *op.MoECacheMib, maxMib)
		}
	}
	return nil
}

// AppliedOperatorLoadR1115 — что из operator-блока было применено (для
// requested/applied диагностики). В shadow ничего не применяется; MTP пока
// всегда отсутствует. nil = применённых полей нет.
func AppliedOperatorLoadR1115(op *types.OperatorLoadOptions, enableMoECache, enableNCPUMoe, enableMTP, shadow bool) *types.OperatorLoadOptions {
	if op == nil || op.IsZero() || shadow {
		return nil
	}
	out := &types.OperatorLoadOptions{}
	if op.MoECacheMib != nil && *op.MoECacheMib > 0 && enableMoECache {
		v := *op.MoECacheMib
		out.MoECacheMib = &v
		if op.MoECacheCPUShare != nil {
			s := *op.MoECacheCPUShare
			out.MoECacheCPUShare = &s
		}
	}
	if op.NCPUMoe != nil && *op.NCPUMoe > 0 && enableNCPUMoe {
		v := *op.NCPUMoe
		out.NCPUMoe = &v
	}
	if op.MTP != nil && *op.MTP && enableMTP {
		v := true
		out.MTP = &v
		if op.MTPMaxDraft != nil {
			d := *op.MTPMaxDraft
			out.MTPMaxDraft = &d
		}
	}
	if out.IsZero() {
		return nil
	}
	return out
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
	if op.MTP != nil && *op.MTP {
		cfg.LoadMTP = true
		if op.MTPMaxDraft != nil {
			cfg.MTPMaxDraft = *op.MTPMaxDraft
		}
		if cfg.MTPMaxDraft <= 0 {
			cfg.MTPMaxDraft = 3
		}
	}
	return nil
}
