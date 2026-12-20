package api

// diag_load_plan_history_r997_test.go — R997 (2026-12-20): сводка диагностики
// отдаёт историю планов загрузки рядом с last_load_plan.

import "testing"

func TestR997_DiagSummaryHasLoadPlanHistory(t *testing.T) {
	s, _ := d3ServerR715(t)
	payload := s.diagSummaryPayloadR476()
	if _, ok := payload["load_plan_history"]; !ok {
		t.Fatal("в сводке диагностики нет load_plan_history")
	}
}
