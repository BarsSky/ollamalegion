//go:build llama_stub

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
)

// R1126: GET /config must carry the derived RPC state next to the raw process
// status. WebUI uses summary.state=busy instead of treating listening=false as
// a failed node.
func TestR1126_ConfigIncludesRPCStateSummary(t *testing.T) {
	prevChild := rpcServerChild
	prevConfig := currentConfig
	t.Cleanup(func() {
		if rpcServerChild != nil {
			_ = rpcServerChild.Stop()
		}
		rpcServerChild = prevChild
		currentConfig = prevConfig
	})
	currentConfig = &cppbackend.Config{}
	rpcServerChild = cppbackend.NewRPCServerChild(cppbackend.Config{
		RPCServerEnabled: false,
		RPCServerBind:    "127.0.0.1",
		RPCServerPort:    50996,
		RPCServerBin:     "/nonexistent/rpc-server-r1126",
	})

	rec := httptest.NewRecorder()
	handleCppWorkerGetConfig(rec, httptest.NewRequest(http.MethodGet, "/api/v1/cppworker/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("тело не JSON: %v", err)
	}
	summary, ok := body["rpcServerSummary"].(map[string]interface{})
	if !ok {
		t.Fatalf("в ответе нет rpcServerSummary: %v", body)
	}
	if got, _ := summary["state"].(string); got != "disabled" {
		t.Fatalf("summary.state=%q, want disabled", got)
	}
	if _, ok := body["rpcServer"]; !ok {
		t.Fatalf("в ответе пропал rpcServer: %v", body)
	}
}
