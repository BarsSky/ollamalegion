package balancer

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func requestWithChat(t *testing.T, path, body, chatKey string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader([]byte(body)))
	r = withChatScopeR910(r)
	setChatIdentityInContextR910(r.Context(), ChatIdentityR910{
		ID: "chat-1", Key: chatKey, Source: "test", ClientKey: "user:u", ClientSource: "user",
	})
	return r
}

// TestR910_OwnerReasoningPersistsAndInjects — think владельца сохраняется в
// состоянии копии и подмешивается в следующие запросы без перезагрузки.
func TestR910_OwnerReasoningPersistsAndInjects(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{}}
	chatKey := "chat:test-owner-1"
	p.claimModelOwnershipR910("bk", "m", ChatIdentityR910{ID: "chat-1", Key: chatKey, Source: "test"})

	// 1) Явный think=false владельца обновляет состояние и НЕ подменяется.
	ownerReq := requestWithChat(t, "/v1/chat/completions", `{"model":"m","messages":[],"think":false}`, chatKey)
	gotBody := p.applyOwnerReasoningR910(ownerReq, "bk", "m", []byte(`{"model":"m","messages":[],"think":false}`))
	var parsed map[string]interface{}
	if err := json.Unmarshal(gotBody, &parsed); err != nil {
		t.Fatalf("bad body after owner explicit think: %v", err)
	}
	if v, _ := parsed["think"].(bool); v {
		if _, ok := parsed["think"]; !ok || v {
			t.Fatalf("owner explicit think=false was replaced: %s", gotBody)
		}
	}
	rec, ok := p.ModelOwnershipR910("bk", "m")
	if !ok || rec.ReasoningOverride == nil || *rec.ReasoningOverride {
		t.Fatalf("owner reasoning state not saved: %+v", rec)
	}

	// 2) Следующий запрос без reasoning получает owner-default false.
	nextReq := requestWithChat(t, "/v1/chat/completions", `{"model":"m","messages":[]}`, chatKey)
	nextBody := []byte(`{"model":"m","messages":[]}`)
	gotBody = p.applyOwnerReasoningR910(nextReq, "bk", "m", nextBody)
	parsed = nil
	if err := json.Unmarshal(gotBody, &parsed); err != nil {
		t.Fatalf("bad body after injection: %v", err)
	}
	if v, ok := parsed["think"].(bool); !ok || v {
		t.Fatalf("owner-default think=false not injected: %s", gotBody)
	}
	// Остальные поля не потеряны.
	if _, ok := parsed["messages"]; !ok {
		t.Fatalf("messages lost after injection: %s", gotBody)
	}

	// 3) Запрос другого чата (не владельца) без think тоже получает состояние
	// модели, но своим явным think=true владелец не меняется.
	otherReq := requestWithChat(t, "/v1/chat/completions", `{"model":"m","messages":[],"think":true}`, "chat:other")
	otherBody := []byte(`{"model":"m","messages":[],"think":true}`)
	_ = p.applyOwnerReasoningR910(otherReq, "bk", "m", otherBody)
	rec, _ = p.ModelOwnershipR910("bk", "m")
	if rec.ReasoningOverride == nil || *rec.ReasoningOverride {
		t.Fatalf("non-owner request changed owner state: %+v", rec)
	}

	// 4) Владелец снова явно включает think — состояние обновляется.
	toggleReq := requestWithChat(t, "/api/chat", `{"model":"m","messages":[],"think":true}`, chatKey)
	toggleBody := []byte(`{"model":"m","messages":[],"think":true}`)
	_ = p.applyOwnerReasoningR910(toggleReq, "bk", "m", toggleBody)
	rec, _ = p.ModelOwnershipR910("bk", "m")
	if rec.ReasoningOverride == nil || !*rec.ReasoningOverride {
		t.Fatalf("owner think=true did not update state: %+v", rec)
	}
}

// TestR910_NativeSurfaceUsesOnlyThink — на Ollama /api/chat значим только
// top-level think; OpenAI-алиасы не должны считаться явным сигналом.
func TestR910_NativeSurfaceUsesOnlyThink(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{}}
	chatKey := "chat:native-1"
	p.claimModelOwnershipR910("bk", "m", ChatIdentityR910{ID: "chat-1", Key: chatKey})
	p.modelOwnersMu.Lock()
	rec := p.modelOwners[modelOwnershipKeyR910("bk", "m")]
	off := false
	rec.ReasoningOverride = &off
	p.modelOwners[modelOwnershipKeyR910("bk", "m")] = rec
	p.modelOwnersMu.Unlock()

	body := []byte(`{"model":"m","messages":[],"reasoning_effort":"high"}`)
	req := requestWithChat(t, "/api/chat", string(body), chatKey)
	got := p.applyOwnerReasoningR910(req, "bk", "m", body)
	var parsed map[string]interface{}
	if err := json.Unmarshal(got, &parsed); err != nil {
		t.Fatalf("bad body: %v", err)
	}
	if v, ok := parsed["think"].(bool); !ok || v {
		t.Fatalf("native surface must inject owner-default think=false when think is absent: %s", got)
	}
}

// TestR910_ParseReasoningMatchesWorker — крайние формы, которые важны для
// совместимости с worker R777/R778.
func TestR910_ParseReasoningMatchesWorker(t *testing.T) {
	cases := []struct {
		name, body, surface string
		want                *bool
		source              string
	}{
		{"think false", `{"think":false}`, "openai", boolPtrR910(false), "think"},
		{"think empty string false", `{"think":""}`, "openai", boolPtrR910(false), "think"},
		{"think null absent", `{"think":null}`, "openai", nil, ""},
		{"think no is on (worker semantics)", `{"think":"no"}`, "openai", boolPtrR910(true), "think"},
		{"chat kwargs string 0 false", `{"chat_template_kwargs":{"enable_thinking":"0"}}`, "openai", boolPtrR910(false), "chat_template_kwargs.enable_thinking"},
		{"chat kwargs ignored on native", `{"chat_template_kwargs":{"enable_thinking":true}}`, "ollama", nil, ""},
		{"reasoning effort minimal", `{"reasoning_effort":"minimal"}`, "openai", boolPtrR910(false), "reasoning_effort"},
		{"reasoning effort high", `{"reasoning_effort":"high"}`, "openai", boolPtrR910(true), "reasoning_effort"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, src := clientReasoningR910([]byte(tc.body), tc.surface)
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("override = %v, want %v", got, tc.want)
			}
			if src != tc.source {
				t.Fatalf("source = %q, want %q", src, tc.source)
			}
		})
	}
}

func TestR910_ReasoningInjectionPreservesJSONTypes(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"options":{"num_ctx":8192}}`)
	got, ok := injectTopLevelThinkR910(body, true)
	if !ok {
		t.Fatal("injection failed")
	}
	var parsed struct {
		Think    bool                     `json:"think"`
		Options  map[string]int           `json:"options"`
		Messages []map[string]interface{} `json:"messages"`
	}
	if err := json.Unmarshal(got, &parsed); err != nil {
		t.Fatalf("bad injected JSON: %v", err)
	}
	if !parsed.Think || parsed.Options["num_ctx"] != 8192 || len(parsed.Messages) != 1 {
		t.Fatalf("injection lost fields/types: %s", got)
	}
	if bytes.Equal(got, body) {
		t.Fatal("body unchanged despite injection")
	}
}
