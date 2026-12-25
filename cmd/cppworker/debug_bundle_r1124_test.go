//go:build llama_stub

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
)

// R1124: диагностический архив воркера обязан содержать полный снимок
// RPC-лога (с запасом до 2000 строк), а не только 100-строчный хвост
// crash-evidence. Это позволяет разбирать серии подключений/разрывов и
// видеть счётчик вытеснения.
func TestR1124_WorkerBundleIncludesFullRPCServerLog(t *testing.T) {
	child := cppbackend.NewRPCServerChild(cppbackend.Config{
		RPCServerEnabled: true,
		RPCServerBind:    "127.0.0.1",
		RPCServerPort:    50997,
		RPCServerBin:     "/nonexistent/rpc-server-r1124",
		RPCServerRestart: false,
	})
	withRPCServerChild(t, child)

	rec := httptest.NewRecorder()
	handleDebugBundle(rec, httptest.NewRequest(http.MethodGet, "/api/v1/cppworker/debug/bundle", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
	}
	entries := bundleEntriesR476(t, rec.Body.Bytes())
	raw, ok := entries["rpc-server-log.json"]
	if !ok {
		t.Fatal("в архиве нет rpc-server-log.json (снова остался только crash-evidence)")
	}
	var snap map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		t.Fatalf("rpc-server-log.json не JSON: %v (%q)", err, raw)
	}
	if _, ok := snap["lines"].([]interface{}); !ok {
		t.Fatalf("rpc-server-log.json без массива lines: %v", snap["lines"])
	}
	if got, _ := snap["requestedLines"].(float64); int(got) != rpcServerLogMaxRequestLines {
		t.Fatalf("requestedLines=%v, want %d", snap["requestedLines"], rpcServerLogMaxRequestLines)
	}
	for _, key := range []string{"enabled", "running", "logLines", "logDropped"} {
		if _, ok := snap[key]; !ok {
			t.Errorf("в rpc-server-log.json нет поля %q", key)
		}
	}
}
