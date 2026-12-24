package main

import (
	"fmt"
	"reflect"

	"ollama-loadbalancer/pkg/types"
)

// slotPlanOrCurrentR1101 — reload без плана наследует текущий; явный план
// запроса имеет приоритет. Клон нужен, чтобы LoadModelOpts не делил срезы с
// ModelInfo/профилем.
func slotPlanOrCurrentR1101(req, current *types.SlotPlan) *types.SlotPlan {
	if req != nil {
		return req.Clone()
	}
	if current != nil {
		return current.Clone()
	}
	return nil
}

// slotPlanEqualR1101 — сравнение плана для skip-проверки reload: смена классов
// или окон обязана вызвать перезагрузку, даже если contextLength/parallel те же.
func slotPlanEqualR1101(a, b *types.SlotPlan) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return reflect.DeepEqual(a, b)
}

// validateSlotPlanExplicitFieldsR1101 — R1101: явные legacy-поля запроса
// обязаны совпадать с планом (0/не задано = вывести из плана). Иначе 400, а не
// тихая подмена операторского числа.
func validateSlotPlanExplicitFieldsR1101(plan *types.SlotPlan, contextSize, parallel, contextPerSeq *int) error {
	if plan == nil {
		return nil
	}
	if contextSize != nil && *contextSize != 0 && *contextSize != plan.TotalCtx {
		return fmt.Errorf("slot plan: contextSize=%d conflicts with total_ctx=%d", *contextSize, plan.TotalCtx)
	}
	if parallel != nil && *parallel != 0 && *parallel != plan.SlotCount() {
		return fmt.Errorf("slot plan: parallel=%d conflicts with slot count=%d", *parallel, plan.SlotCount())
	}
	if contextPerSeq != nil && *contextPerSeq != 0 && *contextPerSeq != plan.MaxCtx() {
		return fmt.Errorf("slot plan: contextPerSeq=%d conflicts with max class ctx=%d", *contextPerSeq, plan.MaxCtx())
	}
	return nil
}
