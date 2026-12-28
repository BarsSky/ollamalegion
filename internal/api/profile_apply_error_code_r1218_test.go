// profile_apply_error_code_r1218_test.go — R1218 follow-up.
//
// Manual profile apply must expose the worker's stable preflight code
// (operator_gate_disabled) separately from the human-readable message. Before
// this, clients had to parse the JSON error text, so a disabled MoE/MTP gate was
// indistinguishable from a transport or reload failure.

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func backendForTestServer(t *testing.T, srv *httptest.Server) types.Backend {
	t.Helper()
	parsed, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse upstream URL: %v", err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatalf("parse upstream port: %v", err)
	}
	return types.Backend{
		ID:            "cppworker-gate-test",
		Host:          parsed.Hostname(),
		CppWorkerPort: port,
		Type:          types.BackendTypeLlamaCpp,
	}
}

func TestR1218_ReloadErrorCodeFromWorkerGate(t *testing.T) {
	const body = `{"error":"operator load: nCpuMoe feature is disabled", "code":"operator_gate_disabled"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/models/reload" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	var s Server
	_, err := s.reloadModelOnCppWorker(backendForTestServer(t, srv), "qwen4", types.LlamaCppModelProfile{ContextLength: 8192})
	if err == nil {
		t.Fatal("expected reload failure")
	}
	if got := cppWorkerErrorCode(err); got != "operator_gate_disabled" {
		t.Fatalf("worker error code = %q, want operator_gate_disabled", got)
	}
	if got := profileApplyErrorCode(err); got != "operator_gate_disabled" {
		t.Fatalf("apply error code = %q, want operator_gate_disabled", got)
	}
	if !strings.Contains(err.Error(), "cppworker reload returned 400") {
		t.Fatalf("historical message changed: %v", err)
	}
}

func TestR1218_ReloadFallsBackToLoadAndKeepsGateCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/models/reload":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"model not currently loaded"}`))
		case "/api/models/load":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"operator load: nCpuMoe feature is disabled", "code":"operator_gate_disabled"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var s Server
	_, err := s.reloadModelOnCppWorker(backendForTestServer(t, srv), "qwen4", types.LlamaCppModelProfile{ContextLength: 8192})
	if err == nil {
		t.Fatal("expected load fallback failure")
	}
	if got := profileApplyErrorCode(err); got != "operator_gate_disabled" {
		t.Fatalf("fallback error code = %q, want operator_gate_disabled", got)
	}
	if !strings.Contains(err.Error(), "cppworker load returned 400") {
		t.Fatalf("unexpected fallback message: %v", err)
	}
}

func TestR1228_ProfileApplyResponseCarriesApplyID(t *testing.T) {
	resp := modelProfileApplyResponse{
		Model:   "qwen4",
		ApplyID: "apply-123",
		Backends: []modelProfileApplyBackendResult{{
			BackendID: "b1",
			Status:    "reloaded",
		}},
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal apply response: %v", err)
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal apply response: %v", err)
	}
	if decoded["applyId"] != "apply-123" {
		t.Fatalf("applyId = %v, want apply-123; body=%s", decoded["applyId"], raw)
	}
}

func TestR1233_ProfileApplyProgressSummary(t *testing.T) {
	partial := profileApplyProgressR1233([]modelProfileApplyBackendResult{
		{BackendID: "b1", Status: "reloaded"},
		{BackendID: "b2", Status: "error"},
	})
	if partial["state"] != "partial" {
		t.Fatalf("partial state = %v", partial["state"])
	}
	backends, _ := partial["backends"].(map[string]interface{})
	if backends["b1"] != "reloaded" || backends["b2"] != "error" {
		t.Fatalf("progress backends = %+v", backends)
	}
	if allErr := profileApplyProgressR1233([]modelProfileApplyBackendResult{{BackendID: "b1", Status: "error"}}); allErr["state"] != "error" {
		t.Fatalf("all-error state = %v", allErr["state"])
	}
	if allOK := profileApplyProgressR1233([]modelProfileApplyBackendResult{{BackendID: "b1", Status: "reloaded"}}); allOK["state"] != "completed" {
		t.Fatalf("all-ok state = %v", allOK["state"])
	}
}

func TestR1218_ProfileApplyResultsCarryErrorCode(t *testing.T) {
	result := modelProfileApplyBackendResult{
		BackendID: "cppworker-gate-test",
		Status:    "error",
		Message:   "operator load: nCpuMoe feature is disabled",
		ErrorCode: "operator_gate_disabled",
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if decoded["errorCode"] != "operator_gate_disabled" {
		t.Fatalf("backends[].errorCode = %v, want operator_gate_disabled; body=%s", decoded["errorCode"], raw)
	}

	state := applyBackendState{
		Status:    "error",
		Message:   "operator load: nCpuMoe feature is disabled",
		ErrorCode: "operator_gate_disabled",
	}
	raw, err = json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal async state: %v", err)
	}
	decoded = nil
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal async state: %v", err)
	}
	if decoded["errorCode"] != "operator_gate_disabled" {
		t.Fatalf("async backends[].errorCode = %v, want operator_gate_disabled; body=%s", decoded["errorCode"], raw)
	}
}
