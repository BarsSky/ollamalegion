package api

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// R1145: «Применить профиль» обязано донести operatorLoad (включая MTP) до
// cppworker /api/models/reload, иначе WebUI-профиль с MTP не включит helper.
func TestR1145_ReloadProfileCarriesMTP(t *testing.T) {
	var got map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/models/reload" {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"reloaded"}`))
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}

	mtp := true
	profile := types.LlamaCppModelProfile{
		ContextLength: 4096,
		OperatorLoad:  &types.OperatorLoadOptions{MTP: &mtp},
	}
	s := &Server{}
	status, err := s.reloadModelOnCppWorker(types.Backend{Host: host, CppWorkerPort: port}, "qwen3.8", profile)
	if err != nil {
		t.Fatalf("reloadModelOnCppWorker: %v", err)
	}
	if status != "reloaded" {
		t.Fatalf("status = %q, want reloaded", status)
	}
	op, ok := got["operatorLoad"].(map[string]interface{})
	if !ok || op["mtp"] != true {
		t.Fatalf("operatorLoad not sent to reload: %#v", got)
	}
}
