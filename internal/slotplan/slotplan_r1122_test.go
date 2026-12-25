package slotplan

// slotplan_r1122_test.go — R1122 (2026-12-25): сколько «разработочных»
// подагентов Qwen4 реально обслуживает одновременно при профиле второго стенда.
//
// Профиль из архива 2026-12-25 (Qwen4-35B-A3B-UD-Q4_K_M, pinned):
//   agent1 1×98304, agent2 1×98304, chat1..chat4 4×16384, total_ctx=262144.
// DSH-подагент несёт system (~6.3 КБ), AGENTS.md (~12 КБ), task и набор схем
// инструментов. В архивном запросе Qwen4 prompt был 20–52k токенов; поэтому
// 16k-chat под тяжёлого подагента не подходит, а agent-слотов всего два.
//
// Это НЕ дефект нового кода: slotplan ведёт себя по контракту (best_fit_no_spill).
// Тест фиксирует мощность, чтобы не обещать оператору больше параллельных
// подагентов, чем реально влезает в закреплённый профиль.

import (
	"context"
	"errors"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

func qwen4PlanR1122() *types.SlotPlan {
	return &types.SlotPlan{
		Version:  types.SlotPlanVersion,
		TotalCtx: 262144,
		Policy:   types.SlotPlanPolicyBestFitNoSpill,
		Classes: []types.SlotPlanClass{
			{Name: "agent1", Count: 1, Ctx: 98304},
			{Name: "agent2", Count: 1, Ctx: 98304},
			{Name: "chat1", Count: 1, Ctx: 16384},
			{Name: "chat2", Count: 1, Ctx: 16384},
			{Name: "chat3", Count: 1, Ctx: 16384},
			{Name: "chat4", Count: 1, Ctx: 16384},
		},
	}
}

func TestR1122_Qwen4SlotPlanSubagentCapacity(t *testing.T) {
	comp, err := Compile(qwen4PlanR1122(), Limits{MaxSlots: 6})
	if err != nil {
		t.Fatalf("Compile(Qwen4 plan): %v", err)
	}
	mgr := NewManager(comp)
	ctx := context.Background()

	// Тяжёлый подагент: 20k токенов (system+tools+AGENTS+task) не влезает в 16k.
	l1, err := mgr.Acquire(ctx, 20000, "")
	if err != nil {
		t.Fatalf("первый тяжёлый подагент не получил слот: %v", err)
	}
	l2, err := mgr.Acquire(ctx, 20000, "")
	if err != nil {
		t.Fatalf("второй тяжёлый подагент не получил слот: %v", err)
	}
	if l1.Cap != 98304 || l2.Cap != 98304 {
		t.Fatalf("тяжёлые подагенты должны занять agent-слоты 98304, got %d/%d", l1.Cap, l2.Cap)
	}

	// Третий тяжёлый подагент при занятых agent-слотах ждёт: 16k-chat не подходит,
	// spill вверх не разрешён. Это мощность профиля, а не отказ балансера.
	ctx3, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
	defer cancel()
	if _, err := mgr.Acquire(ctx3, 20000, ""); !errors.Is(err, ErrAllSlotsBusy) {
		t.Fatalf("третий тяжёлый подагент: ожидалось ожидание слота (ErrAllSlotsBusy), got %v", err)
	}

	// Лёгкий чат (12k) при этом занимает 16k-chat-слот — классы не смешиваются.
	lSmall, err := mgr.Acquire(ctx, 12000, "")
	if err != nil {
		t.Fatalf("лёгкий чат не получил chat-слот: %v", err)
	}
	if lSmall.Cap != 16384 {
		t.Fatalf("лёгкий чат получил слот %d, ожидался chat 16384", lSmall.Cap)
	}

	// Освобождение одного agent-слота пускает третьего тяжёлого подагента.
	l1.Release()
	ctx4, cancel4 := context.WithTimeout(ctx, 2*time.Second)
	defer cancel4()
	l3, err := mgr.Acquire(ctx4, 20000, "")
	if err != nil {
		t.Fatalf("после освобождения agent-слота третий подагент не пущен: %v", err)
	}
	if l3.Cap != 98304 {
		t.Fatalf("третий подагент получил слот %d, ожидался 98304", l3.Cap)
	}
	l2.Release()
	lSmall.Release()
	l3.Release()
}
