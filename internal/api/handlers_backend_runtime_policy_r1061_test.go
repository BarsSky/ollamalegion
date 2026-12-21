package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ollama-loadbalancer/internal/runtimeoverrides"
)

func runtimePolicyAPIServerR1061(t *testing.T) (*Server, string) {
	t.Helper()
	testServer, s, _ := createTestServer(t)
	t.Cleanup(testServer.Close)
	s.overridesStore = runtimeoverrides.New(t.TempDir())
	return s, "backend1"
}

func TestR1061RuntimePolicyAPISetsPolicyAndPersists(t *testing.T) {
	s, id := runtimePolicyAPIServerR1061(t)
	body := `{"assistantPolicy":"strict","toolLoopGuard":{"mode":"shadow","limit":5},"clientGuidance":"off"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/backends/"+id+"/runtime-policy", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.backendRuntimePolicy(rec, req, id)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	info := s.proxy.RuntimePolicySnapshotR1061(id)
	if info == nil || info.Policy.AssistantPolicy != "strict" ||
		info.Policy.ToolLoopGuard == nil || info.Policy.ToolLoopGuard.Mode != "shadow" ||
		info.Policy.ToolLoopGuard.Limit == nil || *info.Policy.ToolLoopGuard.Limit != 5 ||
		info.Policy.ClientGuidance != "off" {
		t.Fatalf("snapshot=%+v", info)
	}
	s.backendAssistantPolicyMu.Lock()
	recSaved, ok := s.backendAssistantPolicyMap[id]
	s.backendAssistantPolicyMu.Unlock()
	if !ok || recSaved.Mode != "strict" || recSaved.ToolLoopGuard == nil || recSaved.ClientGuidance != "off" {
		t.Fatalf("saved record=%+v ok=%v", recSaved, ok)
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("response json: %v", err)
	}
}

func TestR1061RuntimePolicyAPIRejectsInvalidLimit(t *testing.T) {
	s, id := runtimePolicyAPIServerR1061(t)
	body := `{"assistantPolicy":"off","toolLoopGuard":{"mode":"on","limit":0}}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/backends/"+id+"/runtime-policy", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.backendRuntimePolicy(rec, req, id)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestR1061BackendsListIncludesRuntimePolicy(t *testing.T) {
	s, id := runtimePolicyAPIServerR1061(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/backends/"+id+"/runtime-policy",
		strings.NewReader(`{"assistantPolicy":"off","toolLoopGuard":{"mode":"on","limit":4},"clientGuidance":"on"}`))
	rec := httptest.NewRecorder()
	s.backendRuntimePolicy(rec, req, id)
	if rec.Code != http.StatusOK {
		t.Fatalf("policy status=%d body=%s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/api/v1/backends", nil)
	rec = httptest.NewRecorder()
	s.listBackends(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"runtimePolicy"`) {
		t.Fatalf("backends list missing runtimePolicy: status=%d", rec.Code)
	}
}

func TestR1061LegacyAssistantEndpointPreservesGuardFields(t *testing.T) {
	s, id := runtimePolicyAPIServerR1061(t)
	body := `{"assistantPolicy":"strict","toolLoopGuard":{"mode":"on","limit":4},"clientGuidance":"off"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/backends/"+id+"/runtime-policy", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.backendRuntimePolicy(rec, req, id)
	if rec.Code != http.StatusOK {
		t.Fatalf("runtime status=%d body=%s", rec.Code, rec.Body.String())
	}
	legacy := httptest.NewRequest(http.MethodPost, "/api/v1/backends/"+id+"/assistant-policy", strings.NewReader(`{"mode":"off"}`))
	rec = httptest.NewRecorder()
	s.backendAssistantPolicy(rec, legacy, id)
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy status=%d body=%s", rec.Code, rec.Body.String())
	}
	info := s.proxy.RuntimePolicySnapshotR1061(id)
	if info == nil || info.Policy.AssistantPolicy != "off" ||
		info.Policy.ToolLoopGuard == nil || info.Policy.ToolLoopGuard.Mode != "on" ||
		info.Policy.ClientGuidance != "off" {
		t.Fatalf("guard fields were not preserved: %+v", info)
	}
}
