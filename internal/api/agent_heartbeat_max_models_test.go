package api

// Agent heartbeat must not overwrite an operator-set maxModels limit.
//
// Live defect: PUT /api/v1/backends/{id}/limits set maxModels=7; the backend
// list immediately returned 7, but the next agent heartbeat (~3 s) reset
// RuntimeMaxModels to the agent local value (1/4). The backend-scoped heartbeat
// response also always returned config.maxModels=-1, so the agent never learned
// the operator value. WebUI was not at fault.

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func heartbeatMaxModels(t *testing.T, resp map[string]interface{}) float64 {
	t.Helper()
	cfg, ok := resp["config"].(map[string]interface{})
	if !ok {
		t.Fatalf("response has no config object: %v", resp)
	}
	raw, ok := cfg["maxModels"]
	if !ok {
		t.Fatalf("config has no maxModels: %v", cfg)
	}
	v, ok := raw.(float64)
	if !ok {
		t.Fatalf("maxModels is not a number: %T", raw)
	}
	return v
}

func TestAgentHeartbeatMaxModels_OperatorLimitWins(t *testing.T) {
	for _, path := range []string{
		"/api/v1/agents/heartbeat",
		"/api/v1/backends/cppworker-gpu-bundled-agent/agent/heartbeat",
	} {
		t.Run(path, func(t *testing.T) {
			s, cleanup := setupTestServerWithBackends(t, []types.Backend{nodeOwnedBackend()})
			defer cleanup()
			s.proxy.AttachAgentToBackend("cppworker-gpu-bundled-agent", "cppworker-gpu-bundled-agent", 18032)
			if err := s.proxy.UpdateBackendLimits("cppworker-gpu-bundled-agent", 7, 1); err != nil {
				t.Fatalf("UpdateBackendLimits: %v", err)
			}

			resp := postHeartbeat(t, s, path, map[string]interface{}{
				"type":                  "heartbeat",
				"agentId":               "cppworker-gpu-bundled-agent",
				"status":                "healthy",
				"maxModels":             1, // локальный дефолт/эхо агента
				"maxConcurrentRequests": 9,
			})
			got := s.proxy.GetBackend("cppworker-gpu-bundled-agent")
			if got.RuntimeMaxModels != 7 {
				t.Errorf("RuntimeMaxModels = %d, want 7 (лимит оператора)", got.RuntimeMaxModels)
			}
			if got.RuntimeMaxConcurrentRequests != 1 {
				t.Errorf("RuntimeMaxConcurrentRequests = %d, want 1 (лимит оператора)", got.RuntimeMaxConcurrentRequests)
			}
			if v := heartbeatMaxModels(t, resp); v != 7 {
				t.Errorf("response config.maxModels = %v, want 7 (эффективный лимит)", v)
			}
		})
	}
}

func TestAgentHeartbeatMaxModels_InitializesEmptyLimit(t *testing.T) {
	backend := nodeOwnedBackend()
	backend.RuntimeMaxModels = 0
	backend.MaxModels = 0
	s, cleanup := setupTestServerWithBackends(t, []types.Backend{backend})
	defer cleanup()
	s.proxy.AttachAgentToBackend("cppworker-gpu-bundled-agent", "cppworker-gpu-bundled-agent", 18032)

	resp := postHeartbeat(t, s, "/api/v1/backends/cppworker-gpu-bundled-agent/agent/heartbeat", map[string]interface{}{
		"type":      "heartbeat",
		"agentId":   "cppworker-gpu-bundled-agent",
		"status":    "healthy",
		"maxModels": 4,
	})
	got := s.proxy.GetBackend("cppworker-gpu-bundled-agent")
	if got.RuntimeMaxModels != 4 {
		t.Errorf("RuntimeMaxModels = %d, want 4 (пустой лимит заполняется агентом)", got.RuntimeMaxModels)
	}
	if v := heartbeatMaxModels(t, resp); v != 4 {
		t.Errorf("response config.maxModels = %v, want 4", v)
	}
}

func TestAgentHeartbeatMaxModels_StaticLimitNotOverwritten(t *testing.T) {
	backend := nodeOwnedBackend()
	backend.MaxModels = 3
	backend.RuntimeMaxModels = 0
	s, cleanup := setupTestServerWithBackends(t, []types.Backend{backend})
	defer cleanup()
	s.proxy.AttachAgentToBackend("cppworker-gpu-bundled-agent", "cppworker-gpu-bundled-agent", 18032)

	resp := postHeartbeat(t, s, "/api/v1/agents/heartbeat", map[string]interface{}{
		"type":      "heartbeat",
		"agentId":   "cppworker-gpu-bundled-agent",
		"status":    "healthy",
		"maxModels": 4,
	})
	got := s.proxy.GetBackend("cppworker-gpu-bundled-agent")
	if got.RuntimeMaxModels != 0 {
		t.Errorf("RuntimeMaxModels = %d, want 0 (статический лимит уже задан)", got.RuntimeMaxModels)
	}
	if v := heartbeatMaxModels(t, resp); v != 3 {
		t.Errorf("response config.maxModels = %v, want 3 (статический лимит)", v)
	}
}
