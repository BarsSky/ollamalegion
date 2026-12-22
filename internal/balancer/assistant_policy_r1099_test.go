package balancer

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

func TestR1099ClineStrictGetsAdapterHint(t *testing.T) {
	p := runtimePolicyTestProxyR1061(t)
	if !p.SetBackendAssistantPolicyR1049("b1", types.AssistantPolicyStrict, time.Now().UTC(), "admin") {
		t.Fatal("SetBackendAssistantPolicyR1049 failed")
	}
	body := []byte(`{"model":"m","messages":[{"role":"system","content":"You are Cline, an AI coding agent."},{"role":"user","content":"Write app.py"}],"tools":[{"type":"function","function":{"name":"editor"}}]}`)
	r := httptest.NewRequest("POST", "/api/chat", nil)
	p.prepareAssistantPolicyR1049(r, "b1", body)
	raw := r.Header.Get(types.AdapterHintHeader)
	if raw == "" {
		t.Fatal("Cline strict request did not carry adapter hint")
	}
	h, err := types.DecodeAdapterHintHeader(raw)
	if err != nil || h == nil || h.Agent != types.AdapterAgentCline || h.StrictAssistant == "" {
		t.Fatalf("adapter hint = %+v err=%v", h, err)
	}
	if !strings.Contains(h.StrictAssistant, "here-string") {
		t.Fatalf("Cline hint text lost: %q", h.StrictAssistant)
	}

	otherBody := []byte(`{"model":"m","messages":[{"role":"system","content":"You are a generic assistant."},{"role":"user","content":"Write app.py"}],"tools":[{"type":"function","function":{"name":"editor"}}]}`)
	other := httptest.NewRequest("POST", "/api/chat", nil)
	p.prepareAssistantPolicyR1049(other, "b1", otherBody)
	if got := other.Header.Get(types.AdapterHintHeader); got != "" {
		t.Fatalf("non-Cline request got adapter hint: %q", got)
	}
}

func TestR1099AdapterHintIsClearedForNonStrict(t *testing.T) {
	p := runtimePolicyTestProxyR1061(t)
	body := []byte(`{"model":"m","messages":[{"role":"system","content":"You are Cline, an AI coding agent."},{"role":"user","content":"x"}],"tools":[{"type":"function","function":{"name":"editor"}}]}`)
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.Header.Set(types.AdapterHintHeader, "spoofed")
	p.prepareAssistantPolicyR1049(r, "b1", body)
	if got := r.Header.Get(types.AdapterHintHeader); got != "" {
		t.Fatalf("spoofed/non-strict adapter hint survived: %q", got)
	}
}
