//go:build llama_stub

// selection_order_r911_test.go — R911: действующий LB_SELECTION_ORDER виден
// оператору в API и диагностике, а не только в логе селектора.
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestR911_SelectionOrderVisibleInConfigAndDiag(t *testing.T) {
	s := newAgentCapacityServer(t)
	t.Setenv("LB_SELECTION_ORDER", "leastconn")

	rec := httptest.NewRecorder()
	s.clusterConfigHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/cluster/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET config → HTTP %d (%s)", rec.Code, rec.Body.String())
	}
	var cfg map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
		t.Fatalf("GET config не JSON: %v", err)
	}
	if cfg["selectionOrder"] != "leastconn" {
		t.Fatalf("selectionOrder = %v, ожидалось leastconn", cfg["selectionOrder"])
	}
	if cfg["effectiveAlgorithm"] != "unified-multistage" {
		t.Fatalf("effectiveAlgorithm = %v, ожидалось unified-multistage", cfg["effectiveAlgorithm"])
	}
	if got, _ := s.diagSummaryPayloadR476()["selection_order"].(string); got != "leastconn" {
		t.Fatalf("diag selection_order = %q, ожидалось leastconn", got)
	}

	t.Setenv("LB_SELECTION_ORDER", "")
	rec = httptest.NewRecorder()
	s.clusterConfigHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/cluster/config", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
		t.Fatalf("GET config (default) не JSON: %v", err)
	}
	if cfg["selectionOrder"] != "unified" {
		t.Fatalf("selectionOrder по умолчанию = %v, ожидалось unified", cfg["selectionOrder"])
	}
	if got, _ := s.diagSummaryPayloadR476()["selection_order"].(string); got != "unified" {
		t.Fatalf("diag selection_order по умолчанию = %q, ожидалось unified", got)
	}
}
