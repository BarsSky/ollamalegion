//go:build llama_stub

package balancer

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// TestR910_LegacyPreflightRefusesNonOwnerWindowReload — транспортный
// preflightNCtxReloadIfNeeded не должен перезагружать копию чужого чата.
func TestR910_LegacyPreflightRefusesNonOwnerWindowReload(t *testing.T) {
	modelName := "test-model"
	cppWorker, _, reloadCalls := makeMockCppWorkerWithReload(t, modelName, 4096)
	defer cppWorker.Close()
	p := buildProxyWithMockInitialCtx(t, cppWorker.URL, modelName, 4096)
	p.claimModelOwnershipR910("test-backend", modelName, ChatIdentityR910{
		ID: "owner-chat", Key: "chat:owner", Source: "test",
	})
	body := []byte(`{"model":"` + modelName + `","messages":[{"role":"user","content":"grow"}],"options":{"num_ctx":16384}}`)
	r := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(string(body)))
	r = withChatScopeR910(r)
	setChatIdentityInContextR910(r.Context(), ChatIdentityR910{
		ID: "other-chat", Key: "chat:other", Source: "test",
	})
	_, ok, msg, status := p.preflightNCtxReloadIfNeeded(r.Context(), "test-backend", modelName, body, "/api/chat")
	if ok {
		t.Fatal("legacy preflight unexpectedly allowed the request")
	}
	if status != http.StatusConflict {
		t.Fatalf("status = %d, want 409: %s", status, msg)
	}
	var resp struct {
		Reason   string              `json:"reason"`
		Blocking []blockingParamR910 `json:"blocking"`
	}
	if err := json.Unmarshal([]byte(msg), &resp); err != nil {
		t.Fatalf("refusal is not JSON: %v (msg=%q)", err, msg)
	}
	if resp.Reason != "owner_window_locked" || len(resp.Blocking) == 0 {
		t.Fatalf("structured owner refusal missing: %+v", resp)
	}
	time.Sleep(50 * time.Millisecond)
	if reloadCalls.len() != 0 {
		t.Fatalf("reload was started for an owner window: %d", reloadCalls.len())
	}
}

// TestR910_LegacySyncPreflightDoesNotWaitOnOwnerConflict — sync-обёртка должна
// вернуть терминальный 409 сразу, а не ждать таймаут «reload launched».
func TestR910_LegacySyncPreflightDoesNotWaitOnOwnerConflict(t *testing.T) {
	modelName := "test-model"
	cppWorker, _, reloadCalls := makeMockCppWorkerWithReload(t, modelName, 4096)
	defer cppWorker.Close()
	p := buildProxyWithMockInitialCtx(t, cppWorker.URL, modelName, 4096)
	p.config = &types.LoadBalancerConfig{}
	p.claimModelOwnershipR910("test-backend", modelName, ChatIdentityR910{
		ID: "owner-chat", Key: "chat:owner", Source: "test",
	})
	body := []byte(`{"model":"` + modelName + `","messages":[{"role":"user","content":"grow"}],"options":{"num_ctx":16384}}`)
	r := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(string(body)))
	r = withChatScopeR910(r)
	setChatIdentityInContextR910(r.Context(), ChatIdentityR910{
		ID: "other-chat", Key: "chat:other", Source: "test",
	})
	_, needsProxy, msg, status, retryAfter := p.preflightNCtxReloadIfNeededSync(
		r.Context(), "test-backend", modelName, body, "/api/chat")
	if needsProxy || status != http.StatusConflict {
		t.Fatalf("needsProxy=%v status=%d msg=%s, want terminal 409", needsProxy, status, msg)
	}
	if retryAfter != 0 {
		t.Fatalf("retryAfter=%d, want 0 for terminal refusal", retryAfter)
	}
	if reloadCalls.len() != 0 {
		t.Fatalf("reload was started: %d", reloadCalls.len())
	}
}
