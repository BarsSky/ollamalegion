// prefix_state_metrics_r860_test.go — R860: метрики полного снимка состояния
// должны быть видны на /metrics даже без реальной модели.
package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestR860_PrometheusPrefixStateMetrics(t *testing.T) {
	oldBackend := backend
	defer func() { backend = oldBackend }()
	backend = newTestBackend()

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rr := httptest.NewRecorder()
	handlePrometheusMetrics(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	for _, want := range []string{
		"cppworker_prefix_state_saves_total",
		"cppworker_prefix_state_restore_hits_total",
		"cppworker_prefix_state_restore_errors_total",
		"cppworker_prefix_state_bytes",
		"cppworker_prefix_state_enabled",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics body does not contain %q", want)
		}
	}
}

func TestR860_InferMetricsPrefixStateJSON(t *testing.T) {
	oldBackend := backend
	defer func() { backend = oldBackend }()
	backend = newTestBackend()

	req := httptest.NewRequest(http.MethodGet, "/api/infer/metrics", nil)
	rr := httptest.NewRecorder()
	handleInferMetrics(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"prefix_state"`) {
		t.Errorf("infer metrics body does not contain prefix_state: %s", rr.Body.String())
	}
}
