// slot_plan_r1101.go — адаптер плана слотов разных размеров к воркеру.
//
// План не меняет C-мост: при нём kv_unified=true, n_ctx=total_ctx, n_seq_max=
// число слотов. Go-воркер выдаёт seq_id через slotplan.Manager и передаёт в
// мост NCtxOverride=cap выбранного слота; это не даёт запросу выйти за предел
// своего логического слота, хотя физический KV-пул один.
package cppbackend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/slotplan"
	"ollama-loadbalancer/pkg/types"
)

// slotPlanMaxNctxEnvR1101 — тот же CPPWORKER_MAX_N_CTX, что применяет
// cmd/cppworker/nctx_cap.go. Для плана это жёсткий отказ, а не обрезка total.
func slotPlanMaxNctxEnvR1101() int {
	raw := strings.TrimSpace(os.Getenv("CPPWORKER_MAX_N_CTX"))
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// NormalizeSlotPlanLoadOptsR1101 — проверяет план и приводит LoadModelOpts к
// его значениям. Вызывается до autoEnableBatchedParallel и до memfit/гейта,
// чтобы план был единственным источником n_ctx/n_seq_max.
func NormalizeSlotPlanLoadOptsR1101(opts *LoadModelOpts) error {
	if opts == nil || opts.SlotPlan == nil {
		return nil
	}
	if opts.SlotPlan.Version != types.SlotPlanVersion {
		return fmt.Errorf("slot plan: unsupported version %d", opts.SlotPlan.Version)
	}
	// R1157: MTP MVP is single-sequence; multi-dimensional slotPlan assumes
	// BatchedScheduler (n_parallel>=2 for multi-slot plans), while the MTP helper
	// has no per-slot speculative state yet. Fail closed instead of silently
	// loading a plan whose slots cannot use MTP safely.
	if opts.OperatorLoad != nil && opts.OperatorLoad.MTP != nil && *opts.OperatorLoad.MTP &&
		!MTPParallelEnabledR1177() {
		return errors.New("slot plan: MTP is not supported with slotPlan/multi-dimensional slots until CPPWORKER_ENABLE_MTP_PARALLEL is enabled")
	}
	compiled, err := slotplan.Compile(opts.SlotPlan, slotplan.Limits{
		MaxTotalCtx: slotPlanMaxNctxEnvR1101(),
	})
	if err != nil {
		return err
	}
	if compiled.SlotCount() > 1 {
		if opts.EnableBatchedParallel != nil && !*opts.EnableBatchedParallel {
			return errors.New("slot plan with multiple slots requires enableBatchedParallel=true")
		}
		if opts.EnableBatchedParallel == nil {
			v := true
			opts.EnableBatchedParallel = &v
		}
	}
	if opts.Advanced != nil && opts.Advanced.KVUnified != nil && !*opts.Advanced.KVUnified {
		return errors.New("slot plan requires kv_unified=true")
	}
	plan := opts.SlotPlan.Clone()
	plan.Policy = compiled.Policy
	opts.SlotPlan = plan
	// llama.cpp's n_ctx_seq is n_ctx / n_seq_max (with kv_unified too, the
	// per-sequence window is capped by that division). A plan whose slots have
	// different windows needs the LARGEST window on every seq, otherwise the
	// large class cannot prefill up to its declared Ctx. Allocate max*slots;
	// the plan's TotalCtx remains the logical KV budget used for admission.
	per := padContext(compiled.MaxSlotCtx())
	opts.ContextPerSeq = per
	opts.ContextSize = per * compiled.SlotCount()
	opts.Parallel = compiled.SlotCount()
	if opts.Advanced == nil {
		opts.Advanced = &types.LlamaAdvanced{}
	} else {
		opts.Advanced = opts.Advanced.Clone()
	}
	kv := true
	opts.Advanced.KVUnified = &kv
	return nil
}

// NewSlotPlanManagerR1101 — собрать менеджер слотов по плану модели.
func NewSlotPlanManagerR1101(plan *types.SlotPlan, modelMaxCtx int) (*slotplan.Manager, *slotplan.Compiled, error) {
	compiled, err := slotplan.Compile(plan, slotplan.Limits{
		ModelMaxCtx: modelMaxCtx,
		MaxTotalCtx: slotPlanMaxNctxEnvR1101(),
	})
	if err != nil {
		return nil, nil, err
	}
	return slotplan.NewManager(compiled), compiled, nil
}

// slotPlanNeedR1101 — требуемое окно запроса (prompt + budget), а при явном
// num_ctx — не меньше него. Для vision-запроса точное число токенов картинок
// неизвестно до mtmd, поэтому безопасно требуем максимальный класс.
func slotPlanNeedR1101(inst *modelInstance, prompt string, params bridge.GenerationParams, hasImages bool) (int, error) {
	if inst == nil || inst.slotPlan == nil {
		return 0, nil
	}
	need := params.NCtxOverride
	if need < 0 {
		need = 0
	}
	if hasImages {
		if max := inst.slotPlan.Plan().MaxSlotCtx(); max > need {
			need = max
		}
		return need, nil
	}
	budget := params.NPredict
	if budget <= 0 {
		budget = bridge.DefaultGenerationParams().NPredict
	}
	tokens := 0
	if prompt != "" {
		// Токенизатор использует неизменяемый словарь под tokenMu; это не
		// inst.mu, поэтому вызов не ждёт чужую генерацию (R714).
		inst.tokenMu.RLock()
		tokens = inst.handle.CountTokens(prompt)
		inst.tokenMu.RUnlock()
	}
	estimate := tokens + budget + 1
	if estimate > need {
		need = estimate
	}
	if need <= 0 {
		need = 1
	}
	if !hasImages {
		inst.recordDemandR1114(tokens, budget, need)
	}
	return need, nil
}

// slotPlanNeedTokensR1101 — тот же расчёт need, когда prompt уже токенизирован
// (batched-путь). Явный num_ctx и budget учитываются как нижняя граница.
func slotPlanNeedTokensR1101(inst *modelInstance, tokens int, params bridge.GenerationParams) int {
	if inst == nil || inst.slotPlan == nil {
		return 0
	}
	budget := params.NPredict
	if budget <= 0 {
		budget = bridge.DefaultGenerationParams().NPredict
	}
	need := tokens + budget + 1
	if params.NCtxOverride > need {
		need = params.NCtxOverride
	}
	if need <= 0 {
		need = 1
	}
	return need
}

// acquireSlotR1101 — общая точка получения seq_id. Без плана сохраняет
// прежний SlotManager; с планом — best-fit/no-spill через slotplan.Manager.
func (inst *modelInstance) acquireSlotR1101(ctx context.Context, need int, classHint string) (slot, cap int, release func(), err error) {
	if inst == nil {
		return -1, 0, nil, errors.New("model instance is nil")
	}
	if inst.slotPlan != nil {
		lease, err := inst.slotPlan.Acquire(ctx, need, classHint)
		if err != nil {
			return -1, 0, nil, err
		}
		return lease.Slot, lease.Cap, lease.Release, nil
	}
	if inst.slots == nil {
		return -1, 0, nil, errors.New("slot manager is not initialized")
	}
	slot, rel, err := inst.slots.Acquire(ctx)
	if err != nil {
		return -1, 0, nil, err
	}
	return slot, 0, rel, nil
}

// ActiveSlotCountR1101 / MaxSlotCountR1101 — для метрик без обхода плана.
func (inst *modelInstance) activeSlotCountR1101() int {
	if inst != nil && inst.slotPlan != nil {
		return inst.slotPlan.ActiveCount()
	}
	if inst != nil && inst.slots != nil {
		return inst.slots.ActiveCount()
	}
	return 0
}

func (inst *modelInstance) maxSlotCountR1101() int {
	if inst != nil && inst.slotPlan != nil {
		return inst.slotPlan.MaxSlots()
	}
	if inst != nil && inst.slots != nil {
		return inst.slots.MaxSlots()
	}
	return 0
}

// SlotClassesR1101 — снимок занятости классов для API/UI.
func (inst *modelInstance) SlotClassesR1101() []types.SlotClassStatus {
	if inst == nil || inst.slotPlan == nil {
		return nil
	}
	return inst.slotPlan.Status()
}

// fillModelInfoSlotClassesR1101 — добавляет живую занятость классов к снимку
// ModelInfo. Вызывается в ListModels/GetModel, чтобы /api/models не показывал
// устаревшую occupancy.
func fillModelInfoSlotClassesR1101(inst *modelInstance, info *ModelInfo) {
	if inst == nil || info == nil || inst.slotPlan == nil {
		return
	}
	info.SlotClasses = inst.slotPlan.Status()
	if info.SlotPlan == nil {
		info.SlotPlan = inst.info.SlotPlan
	}
}

// PlanInfoR1101 — фактические параметры плана для ModelInfo.
func (inst *modelInstance) planInfoR1101() (parallel, contextPerSeq int, plan *types.SlotPlan, active bool) {
	if inst == nil || inst.slotPlan == nil || inst.slotPlan.Plan() == nil {
		return 0, 0, nil, false
	}
	comp := inst.slotPlan.Plan()
	return comp.SlotCount(), comp.MaxSlotCtx(), inst.info.SlotPlan, true
}
