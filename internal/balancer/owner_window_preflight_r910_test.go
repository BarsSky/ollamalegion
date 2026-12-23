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

func ownerWindowRequestR910(t *testing.T, chatKey, model string, window int) (*http.Request, []byte) {
	t.Helper()
	body := []byte(`{"model":"` + model + `","messages":[{"role":"user","content":"grow the window"}],"options":{"num_ctx":131072}}`)
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body)))
	r = withChatScopeR910(r)
	setChatIdentityInContextR910(r.Context(), ChatIdentityR910{
		ID: "req-chat", Key: chatKey, Source: "test",
	})
	return r, body
}

func ownerWindowStateR910() *NCtxBackendState {
	return &NCtxBackendState{
		BackendID:            "master",
		CurrentNCtx:          65536,
		CurrentContextPerSeq: 65536,
		CurrentSlots:         1,
		ModelMaxContext:      262144,
		MaxVRAMNCtx:          262144,
		VRAMKnown:            true,
	}
}

// TestR910_NonOwnerWindowReloadStartsNewCopy — владелец master-копии — другой
// чат. Preflight не имеет права перезагружать его модель; вместо reload
// запускается новая копия с нужным окном (R659), а клиент получает 503 с
// причиной и должен повторить запрос.
func TestR910_NonOwnerWindowReloadStartsNewCopy(t *testing.T) {
	p, worker := r659MasterAndFree(t, 8*r659GiB)
	p.claimModelOwnershipR910("master", r659Model, ChatIdentityR910{
		ID: "owner-chat", Key: "chat:owner", Source: "test",
	})
	cfg := DefaultNCtxReloadConfig()
	meta := &RequestMeta{
		ModelName: r659Model, RequestedNCtxOverride: 131072,
		EstimatedPromptTokens: 4096, RequestedNPredict: 512,
	}
	state := ownerWindowStateR910()
	if got := DecidePreflight(meta, state, cfg); got.Decision != PreflightReload {
		t.Fatalf("precondition: DecidePreflight = %v, want Reload", got.Decision)
	}
	r, body := ownerWindowRequestR910(t, "chat:other", r659Model, 131072)
	w := httptest.NewRecorder()
	handled, _ := p.interceptNonOwnerWindowReloadR910(runInferencePreflightArgs{
		w: w, r: r, body: body, model: r659Model, backendID: "master",
	}, meta, state, cfg)
	if !handled {
		t.Fatal("non-owner preflight was not intercepted")
	}
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", w.Code, w.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("response is not JSON: %v", err)
	}
	if resp["reason"] != "owner_window_new_copy_loading" {
		t.Fatalf("reason = %v, want owner_window_new_copy_loading (body=%s)", resp["reason"], w.Body.String())
	}
	if plan, _ := resp["new_copy_backend"].(string); plan != "a10" {
		t.Fatalf("new_copy_backend = %v, want a10 (body=%s)", resp["new_copy_backend"], w.Body.String())
	}
	// Работа мастера не перезагружалась, а новая копия принадлежит
	// инициировавшему её чату.
	if got := p.activeStreamsOnModel("master", r659Model); got != 0 {
		t.Fatalf("unexpected streams on owner backend: %d", got)
	}
	// R1109: новая копия асинхронна. Владелец появляется только после
	// подтверждённой загрузки, а не в момент ответа 503/202.
	worker.waitLoads(t, 1)
	owner, ok := waitOwnershipR1109Test(p, "a10", r659Model, 3*time.Second)
	if !ok || owner.ChatKey != "chat:other" {
		t.Fatalf("new copy ownership = %+v (ok=%v), want chat:other", owner, ok)
	}
	old, ok := p.ModelOwnershipR910("master", r659Model)
	if !ok || old.ChatKey != "chat:owner" {
		t.Fatalf("owner copy ownership changed: %+v (ok=%v)", old, ok)
	}
}

// TestR910_OwnerWindowReloadIsNotIntercepted — владелец своей копии проходит
// штатный preflight/reload; перехвата нет.
func TestR910_OwnerWindowReloadIsNotIntercepted(t *testing.T) {
	p, _ := r659MasterAndFree(t, 8*r659GiB)
	p.claimModelOwnershipR910("master", r659Model, ChatIdentityR910{
		ID: "owner-chat", Key: "chat:owner", Source: "test",
	})
	meta := &RequestMeta{
		ModelName: r659Model, RequestedNCtxOverride: 131072,
		EstimatedPromptTokens: 4096, RequestedNPredict: 512,
	}
	r, body := ownerWindowRequestR910(t, "chat:owner", r659Model, 131072)
	w := httptest.NewRecorder()
	handled, _ := p.interceptNonOwnerWindowReloadR910(runInferencePreflightArgs{
		w: w, r: r, body: body, model: r659Model, backendID: "master",
	}, meta, ownerWindowStateR910(), DefaultNCtxReloadConfig())
	if handled {
		t.Fatalf("owner request intercepted: %d %s", w.Code, w.Body.String())
	}
}

// TestR910_NonOwnerWindowReloadWithoutCapacityIsStructured — если новую копию
// поднять некуда, не-владелец получает 503 с blocking[] и preferred, а чужая
// модель остаётся нетронутой.
func TestR910_NonOwnerWindowReloadWithoutCapacityIsStructured(t *testing.T) {
	p, _ := r659Proxy(t, r659Node{
		id: "master", port: 1, slots: 1, active: 1,
		totalMB: 23028, freeMB: 2471,
		loaded: []types.LlamaCppModel{r659LoadedModel(8*r659GiB, 8, 2, 64, 65536)},
	})
	p.claimModelOwnershipR910("master", r659Model, ChatIdentityR910{
		ID: "owner-chat", Key: "chat:owner", Source: "test",
	})
	meta := &RequestMeta{
		ModelName: r659Model, RequestedNCtxOverride: 131072,
		EstimatedPromptTokens: 4096, RequestedNPredict: 512,
	}
	r, body := ownerWindowRequestR910(t, "chat:other", r659Model, 131072)
	w := httptest.NewRecorder()
	handled, _ := p.interceptNonOwnerWindowReloadR910(runInferencePreflightArgs{
		w: w, r: r, body: body, model: r659Model, backendID: "master",
	}, meta, ownerWindowStateR910(), DefaultNCtxReloadConfig())
	if !handled {
		t.Fatal("non-owner preflight without capacity was not intercepted")
	}
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Reason   string              `json:"reason"`
		Blocking []blockingParamR910 `json:"blocking"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("response is not JSON: %v", err)
	}
	if resp.Reason != "owner_window_locked" {
		t.Fatalf("reason = %q, want owner_window_locked (body=%s)", resp.Reason, w.Body.String())
	}
	if len(resp.Blocking) == 0 || resp.Blocking[0].Param != "num_ctx" || resp.Blocking[0].Preferred == nil {
		t.Fatalf("blocking params missing: %+v (body=%s)", resp.Blocking, w.Body.String())
	}
	if old, ok := p.ModelOwnershipR910("master", r659Model); !ok || old.ChatKey != "chat:owner" {
		t.Fatalf("owner copy changed: %+v (ok=%v)", old, ok)
	}
}
