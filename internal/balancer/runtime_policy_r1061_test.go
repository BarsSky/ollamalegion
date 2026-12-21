package balancer

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

func runtimePolicyTestProxyR1061(t *testing.T) *Proxy {
	t.Helper()
	return &Proxy{
		backends: map[string]*BackendState{
			"b1": {Backend: &types.Backend{ID: "b1", Name: "b1", Host: "h1", Status: types.StatusHealthy}},
		},
		statePath: filepath.Join(t.TempDir(), "state.json"),
	}
}

func TestR1061RuntimePolicyHeaderAndMirror(t *testing.T) {
	p := runtimePolicyTestProxyR1061(t)
	limit := 5
	policy := types.RuntimePolicy{
		AssistantPolicy: types.AssistantPolicyStrict,
		ToolLoopGuard:   &types.ToolLoopGuardPolicy{Mode: types.ToolLoopGuardModeShadow, Limit: &limit},
		ClientGuidance:  types.ClientGuidanceModeOff,
	}
	if !p.SetBackendRuntimePolicyR1061("b1", policy, time.Now().UTC(), "admin") {
		t.Fatal("SetBackendRuntimePolicyR1061 failed")
	}
	b, ok := p.GetBackendSnapshot("b1")
	if !ok || b.AssistantPolicy != types.AssistantPolicyStrict || b.RuntimePolicy == nil ||
		b.RuntimePolicy.ToolLoopGuard == nil || b.RuntimePolicy.ToolLoopGuard.Limit == nil || *b.RuntimePolicy.ToolLoopGuard.Limit != 5 {
		t.Fatalf("backend policy not mirrored: %+v", b)
	}
	info := p.RuntimePolicySnapshotR1061("b1")
	if info == nil || info.Policy.AssistantPolicy != types.AssistantPolicyStrict || info.Policy.ClientGuidance != types.ClientGuidanceModeOff {
		t.Fatalf("snapshot = %+v", info)
	}

	r := httptest.NewRequest("POST", "/api/chat", strings.NewReader(`{"tools":[{"type":"function","function":{"name":"editor"}}],"messages":[]}`))
	p.prepareAssistantPolicyR1049(r, "b1", []byte(`{"tools":[{"type":"function","function":{"name":"editor"}}],"messages":[]}`))
	if got := r.Header.Get(types.AssistantPolicyHeader); got != types.AssistantPolicyStrict {
		t.Fatalf("assistant header = %q", got)
	}
	raw := r.Header.Get(types.RuntimePolicyHeader)
	decoded, err := types.DecodeRuntimePolicyHeader(raw)
	if err != nil || decoded == nil {
		t.Fatalf("runtime header decode: %v raw=%q", err, raw)
	}
	if decoded.ToolLoopGuard == nil || decoded.ToolLoopGuard.Mode != types.ToolLoopGuardModeShadow ||
		decoded.ClientGuidance != types.ClientGuidanceModeOff {
		t.Fatalf("decoded policy = %+v", decoded)
	}
}

func TestR1061LegacyAssistantSyncsRuntimePolicy(t *testing.T) {
	p := runtimePolicyTestProxyR1061(t)
	if !p.SetBackendAssistantPolicyR1049("b1", types.AssistantPolicyStrict, time.Now().UTC(), "admin") {
		t.Fatal("SetBackendAssistantPolicyR1049 failed")
	}
	info := p.RuntimePolicySnapshotR1061("b1")
	if info == nil || info.Policy.AssistantPolicy != types.AssistantPolicyStrict {
		t.Fatalf("legacy assistant not visible in runtime policy: %+v", info)
	}
}
