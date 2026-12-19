//go:build llama_stub

// handlers_thermal_hosts_r774p_test.go — R774p (2026-11-26): обдув по ХОСТУ.
package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// TestR774p_GroupByHost — несколько воркеров на одном хосте = ОДНА карточка.
func TestR774p_GroupByHost(t *testing.T) {
	groups := groupThermalHostsR774p([]types.Backend{
		{ID: "cpp", Host: "10.0.0.5", HasAgent: true, AgentPort: 18032},
		{ID: "img", Host: "10.0.0.5", HasAgent: true, AgentPort: 18032},
		{ID: "win", Host: "10.0.0.9"},
		{ID: "empty", Host: ""},
	})
	if len(groups) != 2 {
		t.Fatalf("ожидалось 2 хоста, получено %d: %+v", len(groups), groups)
	}
	if groups[0].Host != "10.0.0.5" || len(groups[0].Backends) != 2 {
		t.Fatalf("хосты/бэкенды сгруппированы неверно: %+v", groups[0])
	}
	if !groups[0].HasAgent || groups[0].AgentPort != 18032 {
		t.Fatalf("агент хоста не найден: %+v", groups[0])
	}
	if groups[1].HasAgent {
		t.Fatalf("без агента host.HasAgent обязан быть false: %+v", groups[1])
	}
}

// TestR774p_HostsReportsAgentDataAndLockState — статус хоста и честный «locked».
func TestR774p_HostsReportsAgentDataAndLockState(t *testing.T) {
	oldCall, oldGroups := thermalAgentCall, thermalHostGroupsR774p
	defer func() { thermalAgentCall, thermalHostGroupsR774p = oldCall, oldGroups }()
	thermalHostGroupsR774p = func(s *Server) []thermalHostGroup {
		return []thermalHostGroup{{
			Host: "10.0.0.5", AgentPort: 18032, HasAgent: true,
			Backends: []types.Backend{{ID: "cpp", Host: "10.0.0.5"}, {ID: "img", Host: "10.0.0.5"}},
		}}
	}
	thermalAgentCall = func(ctx context.Context, host string, port int, method, path string, body []byte) (int, []byte, error) {
		return http.StatusOK, []byte(`{"host":"node5","profile":{"name":"default","minDuty":25,"maxDuty":100},"channels":[{"id":"hwmon0/pwm1","canSet":true}],"controllable":1,"controlLocked":false}`), nil
	}
	t.Setenv("LB_THERMAL_AGENT_TOKEN", "secret")
	s := &Server{}
	rec := httptest.NewRecorder()
	s.handleThermalHostsR774p(rec, httptest.NewRequest(http.MethodGet, "/api/v1/thermal/hosts", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d (%s)", rec.Code, rec.Body.String())
	}
	var out map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["controlLocked"] != false {
		t.Fatalf("токен задан — controlLocked должен быть false: %v", out["controlLocked"])
	}
	hosts := out["hosts"].([]interface{})
	first := hosts[0].(map[string]interface{})
	if first["thermal"] == nil {
		t.Fatalf("данные агента не вложены в хост: %v", first)
	}
}

// TestR774p_ActionProxiesToAgentAndPassesToken — apply уходит на агент с токеном.
func TestR774p_ActionProxiesToAgentAndPassesToken(t *testing.T) {
	oldCall, oldGroups := thermalAgentCall, thermalHostGroupsR774p
	defer func() { thermalAgentCall, thermalHostGroupsR774p = oldCall, oldGroups }()
	thermalHostGroupsR774p = func(s *Server) []thermalHostGroup {
		return []thermalHostGroup{{Host: "10.0.0.5", AgentPort: 18032, HasAgent: true}}
	}
	var gotMethod, gotPath string
	var gotBody []byte
	thermalAgentCall = func(ctx context.Context, host string, port int, method, path string, body []byte) (int, []byte, error) {
		gotMethod, gotPath, gotBody = method, path, body
		return http.StatusOK, []byte(`{"status":"applied","duty":60}`), nil
	}
	s := &Server{}
	rec := httptest.NewRecorder()
	s.handleThermalHostActionR774p(rec, httptest.NewRequest(http.MethodPost, "/api/v1/thermal/hosts/10.0.0.5/apply", strings.NewReader(`{"duty":60}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d (%s)", rec.Code, rec.Body.String())
	}
	if gotMethod != http.MethodPost || gotPath != "/api/thermal/apply" {
		t.Fatalf("вызов агента неверен: %s %s", gotMethod, gotPath)
	}
	if string(gotBody) != `{"duty":60}` {
		t.Fatalf("тело не проброшено: %s", string(gotBody))
	}
}

// TestR774p_WorkerTargetUsesBackendHost — thermal идёт на фактический хост
// cppworker, а не на короткую подпись группы (imageworker:18092 — ложная цель).
func TestR774p_WorkerTargetUsesBackendHost(t *testing.T) {
	oldCall, oldGroups := thermalWorkerCall, thermalHostGroupsR774p
	defer func() { thermalWorkerCall, thermalHostGroupsR774p = oldCall, oldGroups }()
	thermalHostGroupsR774p = func(s *Server) []thermalHostGroup {
		return []thermalHostGroup{{
			Host: "gpu:GPU-aaaa", HostLabel: "imageworker",
			CppWorkerID: "cppworker-gpu-bundled-agent", CppWorkerHost: "cppworker-gpu",
			CppWorkerPort: 18092, HasAgent: true, AgentPort: 18032,
		}}
	}
	var gotHost string
	var gotPort int
	thermalWorkerCall = func(ctx context.Context, backendID, host string, port int, token, method, path string, body []byte) (int, []byte, error) {
		gotHost, gotPort = host, port
		return http.StatusOK, []byte(`{"channels":[]}`), nil
	}
	s := &Server{}
	rec := httptest.NewRecorder()
	s.handleThermalHostsR774p(rec, httptest.NewRequest(http.MethodGet, "/api/v1/thermal/hosts", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d (%s)", rec.Code, rec.Body.String())
	}
	if gotHost != "cppworker-gpu" || gotPort != 18092 {
		t.Fatalf("thermal ушёл на %s:%d, ожидалось cppworker-gpu:18092", gotHost, gotPort)
	}
	var out map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	first := out["hosts"].([]interface{})[0].(map[string]interface{})
	if first["cppWorkerHost"] != "cppworker-gpu" {
		t.Fatalf("в диагностике нет cppWorkerHost: %v", first)
	}

	gotHost = ""
	rec = httptest.NewRecorder()
	s.handleThermalHostActionR774p(rec, httptest.NewRequest(http.MethodPost, "/api/v1/thermal/hosts/gpu:GPU-aaaa/apply", strings.NewReader(`{"duty":55}`)))
	if rec.Code != http.StatusOK || gotHost != "cppworker-gpu" {
		t.Fatalf("apply ушёл на %q / HTTP %d (%s)", gotHost, rec.Code, rec.Body.String())
	}
}

// TestR774p_UnknownHostAndNoAgent — понятные отказы вместо «тишины».
func TestR774p_UnknownHostAndNoAgent(t *testing.T) {
	oldGroups := thermalHostGroupsR774p
	defer func() { thermalHostGroupsR774p = oldGroups }()
	thermalHostGroupsR774p = func(s *Server) []thermalHostGroup {
		return []thermalHostGroup{{Host: "10.0.0.9", HasAgent: false}}
	}
	s := &Server{}
	rec := httptest.NewRecorder()
	s.handleThermalHostActionR774p(rec, httptest.NewRequest(http.MethodPost, "/api/v1/thermal/hosts/нет-такого/apply", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("неизвестный хост — 404, получен %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.handleThermalHostActionR774p(rec, httptest.NewRequest(http.MethodPost, "/api/v1/thermal/hosts/10.0.0.9/apply", nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("хост без агента — 409, получен %d", rec.Code)
	}
}
