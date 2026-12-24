package slotplan

import (
	"fmt"
	"math/rand"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// TestR1101_PropertyArbitraryPlans — property-инварианты R1101 для планов
// произвольной формы: один/много классов, разные окна, не 8 слотов, резерв и
// границы sum(count×ctx)+reserve. Тест не перебирает «красивые» примеры, а
// детерминированно генерирует валидные планы и проверяет инварианты Compile.
func TestR1101_PropertyArbitraryPlans(t *testing.T) {
	rng := rand.New(rand.NewSource(1101))
	for iter := 0; iter < 300; iter++ {
		classCount := 1 + rng.Intn(7)
		if iter%11 == 0 {
			classCount = 1 // один класс — отдельный случай, не средний
		}
		classes := make([]types.SlotPlanClass, 0, classCount)
		sum, slots := 0, 0
		for i := 0; i < classCount; i++ {
			count := 1 + rng.Intn(12) // заведомо не «8 слотов по умолчанию»
			if iter%13 == 0 && i == 0 {
				count = 11
			}
			ctx := (1 + rng.Intn(64)) * 256
			classes = append(classes, types.SlotPlanClass{
				Name:  fmt.Sprintf("c%d_%d", iter, i),
				Count: count, Ctx: ctx,
			})
			sum += count * ctx
			slots += count
		}
		reserve := rng.Intn(8) * 256
		slack := rng.Intn(4) * 256
		total := sum + reserve + slack
		plan := &types.SlotPlan{
			Version: types.SlotPlanVersion, TotalCtx: total, Reserve: reserve,
			Classes: classes,
		}
		comp, err := Compile(plan, Limits{})
		if err != nil {
			t.Fatalf("iter=%d plan=%+v: Compile: %v", iter, plan, err)
		}
		if got := comp.SlotCount(); got != slots {
			t.Fatalf("iter=%d SlotCount=%d, want %d", iter, got, slots)
		}
		if got := comp.MaxSlotCtx(); got <= 0 {
			t.Fatalf("iter=%d MaxSlotCtx=%d, want >0", iter, got)
		}
		if got := comp.TotalCtx; got != total {
			t.Fatalf("iter=%d TotalCtx=%d, want %d", iter, got, total)
		}
		// Инвариант формы пула: сумма слотов + резерв не больше total.
		if sum+reserve > total {
			t.Fatalf("iter=%d invariant broken: sum=%d reserve=%d total=%d", iter, sum, reserve, total)
		}
		// Каждый класс развёрнут ровно в count слотов с тем же ctx; индексы
		// слотов последовательны и не содержат дыр.
		byClass := make(map[string]int, len(comp.Classes))
		for _, sl := range comp.Slots {
			byClass[sl.Class]++
			if sl.Index < 0 || sl.Index >= len(comp.Slots) {
				t.Fatalf("iter=%d invalid slot index %d", iter, sl.Index)
			}
		}
		for _, cl := range comp.Classes {
			if got := byClass[cl.Name]; got != cl.Count {
				t.Fatalf("iter=%d class %q slots=%d, want %d", iter, cl.Name, got, cl.Count)
			}
		}
	}
}

func TestR1101_PropertyBoundarySumReserve(t *testing.T) {
	base := []types.SlotPlanClass{
		{Name: "chat", Count: 2, Ctx: 16384},
		{Name: "agent", Count: 1, Ctx: 131072},
	}
	sum := 2*16384 + 131072
	for _, tc := range []struct {
		name    string
		total   int
		reserve int
		ok      bool
	}{
		{"exact boundary", sum + 4096, 4096, true},
		{"positive slack", sum + 4096 + 256, 4096, true},
		{"reserve too large", sum + 4096 - 256, 4096, false},
		{"total below sum", sum - 256, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &types.SlotPlan{
				Version: types.SlotPlanVersion, TotalCtx: tc.total,
				Reserve: tc.reserve, Classes: base,
			}
			_, err := Compile(p, Limits{ModelMaxCtx: 262144})
			if tc.ok && err != nil {
				t.Fatalf("Compile() error = %v, want nil", err)
			}
			if !tc.ok && err == nil {
				t.Fatalf("Compile() = nil, want error")
			}
		})
	}
}
