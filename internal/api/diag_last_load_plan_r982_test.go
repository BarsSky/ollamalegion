package api

// diag_last_load_plan_r982_test.go — R982 (2026-12-20): сводка диагностики
// отдаёт последний план загрузки R900.

import "testing"

func TestR982_DiagSummaryHasLastLoadPlan(t *testing.T) {
	s, _ := d3ServerR715(t)
	payload := s.diagSummaryPayloadR476()
	if _, ok := payload["last_load_plan"]; !ok {
		t.Fatal("в сводке диагностики нет last_load_plan")
	}
}
