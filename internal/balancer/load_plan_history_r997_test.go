package balancer

// load_plan_history_r997_test.go — R997 (2026-12-20): короткая история планов
// загрузки для диагностики (новые первыми, не более 10).

import (
	"fmt"
	"testing"
)

func TestR997_LoadPlanHistoryNewestFirstAndLimited(t *testing.T) {
	resetLastLoadPlanR982()
	t.Cleanup(resetLastLoadPlanR982)

	if got := LoadPlanHistoryR997(); len(got) != 0 {
		t.Fatalf("до записи история не пуста: %+v", got)
	}
	for i := 0; i < loadPlanHistoryMaxR997+2; i++ {
		recordLoadPlanR982(LoadPlanDiagnosticsR982{
			Backend: "b", Model: fmt.Sprintf("m%02d", i), Mode: loadPlanFullGPU,
		})
	}
	history := LoadPlanHistoryR997()
	if len(history) != loadPlanHistoryMaxR997 {
		t.Fatalf("история=%d, want %d", len(history), loadPlanHistoryMaxR997)
	}
	if history[0].Model != "m11" || history[len(history)-1].Model != "m02" {
		t.Fatalf("порядок/окно истории неверны: first=%s last=%s",
			history[0].Model, history[len(history)-1].Model)
	}
	if last := LastLoadPlanDiagnosticsR982(); last == nil || last.Model != "m11" {
		t.Fatalf("последний план потерян: %+v", last)
	}
	// Копия: мутация ответа не меняет сохранённую историю.
	history[0].Model = "mutated"
	if again := LoadPlanHistoryR997(); again[0].Model != "m11" {
		t.Fatalf("история отдана не копией: %+v", again[0])
	}
}
