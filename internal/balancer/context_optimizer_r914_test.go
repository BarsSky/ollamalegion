package balancer

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ollama-loadbalancer/internal/contextopt"
	"ollama-loadbalancer/pkg/tokencount"
)

func r914SetConfig(t *testing.T, cfg contextopt.Config) {
	t.Helper()
	old := contextopt.Default()
	contextopt.Init("")
	t.Cleanup(func() { contextopt.SetGlobalForTests(old) })
	if _, err := contextopt.Default().Update(cfg, "test"); err != nil {
		t.Fatalf("contextopt update: %v", err)
	}
}

func r914Body(t *testing.T, msgs []map[string]interface{}) []byte {
	t.Helper()
	body := map[string]interface{}{"model": "m", "messages": msgs}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func r914Msg(role, content string) map[string]interface{} {
	return map[string]interface{}{"role": role, "content": content}
}

func r914LongHistory() []map[string]interface{} {
	return []map[string]interface{}{
		r914Msg("system", strings.Repeat("system ", 50)),
		r914Msg("user", strings.Repeat("old-user ", 300)),
		r914Msg("assistant", strings.Repeat("old-assistant ", 300)),
		r914Msg("user", "recent user"),
		r914Msg("assistant", "recent answer"),
		r914Msg("user", "latest user"),
		r914Msg("assistant", "latest answer"),
	}
}

func r914ProactiveConfig() contextopt.Config {
	cfg := contextopt.Defaults()
	cfg.Mode = contextopt.ModeOn
	cfg.Window = 131072
	cfg.MaxPromptTokens = 4096
	cfg.TriggerPct = 100
	cfg.TargetPct = 50
	return cfg
}

func TestR914_ApplyProactiveTrimAndRuntime(t *testing.T) {
	contextopt.ResetRuntimeStats()
	cfg := r914ProactiveConfig()
	body := r914Body(t, r914LongHistory())
	cfg.MaxPromptTokens = tokencount.EstimateBytes(body) - 1
	r914SetConfig(t, cfg)

	p := &Proxy{}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("User-Agent", "Cline/1.0")
	got, applied := p.applyContextOptimizerR914(req, "b1", "m", body)
	if !applied {
		t.Fatal("proactive budget should have trimmed the request")
	}
	if string(got) == string(body) {
		t.Fatal("applied=true, but body unchanged")
	}
	if !strings.Contains(string(got), contextopt.CompactedMarker) {
		t.Fatalf("marker missing after trim:\n%s", got)
	}
	rt := contextopt.RuntimeSnapshot()
	if rt.Applied != 1 || rt.Calls < 1 || rt.TokensSaved <= 0 || rt.Changed < 1 {
		t.Fatalf("runtime = %+v", rt)
	}
}

func TestR914_ModeShadowAndOffDoNotChangeBody(t *testing.T) {
	cfg := r914ProactiveConfig()
	body := r914Body(t, r914LongHistory())
	cfg.MaxPromptTokens = tokencount.EstimateBytes(body) - 1

	cfg.Mode = contextopt.ModeShadow
	contextopt.ResetRuntimeStats()
	r914SetConfig(t, cfg)
	p := &Proxy{}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	got, applied := p.applyContextOptimizerR914(req, "b1", "m", body)
	if applied || string(got) != string(body) {
		t.Fatal("shadow changed the body")
	}
	if rt := contextopt.RuntimeSnapshot(); rt.Shadow < 1 || rt.Applied != 0 || rt.TokensSaved != 0 {
		t.Fatalf("shadow runtime = %+v", rt)
	}

	cfg.Mode = contextopt.ModeOff
	contextopt.ResetRuntimeStats()
	r914SetConfig(t, cfg)
	got, applied = p.applyContextOptimizerR914(req, "b1", "m", body)
	if applied || string(got) != string(body) {
		t.Fatal("mode=off changed the body")
	}
	if rt := contextopt.RuntimeSnapshot(); rt.Calls != 0 {
		t.Fatalf("mode=off counted calls: %+v", rt)
	}
}

func TestR914_FallbackOnlyWhenGrowthBlocked(t *testing.T) {
	// Окно 8192, потолок 131072: рост возможен, пока нет занятости. Без
	// клиентской заявки num_ctx длинный промпт получает R664-отказ, и только
	// тогда включается оптимизатор (рост первым).
	model := "m"
	large := []map[string]interface{}{
		r914Msg("system", strings.Repeat("system ", 100)),
		r914Msg("user", strings.Repeat("old-user ", 1000)),
		r914Msg("assistant", strings.Repeat("old-assistant ", 1000)),
		r914Msg("user", "recent user"),
		r914Msg("assistant", "recent answer"),
		r914Msg("user", "latest user"),
		r914Msg("assistant", "latest answer"),
	}
	body := r914Body(t, large)
	cfg := contextopt.Defaults()
	cfg.Mode = contextopt.ModeOn
	cfg.MaxPromptTokens = 0
	cfg.TriggerPct = 100
	cfg.TargetPct = 50
	r914SetConfig(t, cfg)

	p := windowTestProxyR493(t, model, 8192, 131072, 1)
	req := httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	got, applied := p.applyContextOptimizerR914(req, "b1", model, body)
	if !applied || string(got) == string(body) {
		t.Fatalf("fallback trim was not applied (applied=%v)", applied)
	}

	// А с заявкой num_ctx рост возможен — оптимизатор обязан молчать.
	bodyWithCtx := map[string]interface{}{
		"model":    model,
		"messages": large,
		"options":  map[string]interface{}{"num_ctx": 131072},
	}
	raw, _ := json.Marshal(bodyWithCtx)
	r914SetConfig(t, cfg)
	got, applied = p.applyContextOptimizerR914(req, "b1", model, raw)
	if applied || string(got) != string(raw) {
		t.Fatal("optimizer ran while window growth was possible")
	}
}

func TestR914_GuardUsesOriginalBodyFromRequestContext(t *testing.T) {
	model := "guard-orig-model"
	sessionHeader := "r914-guard-orig-session"
	original := r914Body(t, []map[string]interface{}{r914Msg("system", "sys"), r914Msg("user", "original question")})
	optimized := r914Body(t, []map[string]interface{}{r914Msg("system", "sys"), r914Msg("user", "different optimized question")})
	req := httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	req.Header.Set("X-Session-Id", sessionHeader)
	req = withContextOptOriginalBodyR914(req, original)
	rec := httptest.NewRecorder()
	p := &Proxy{}
	if !p.guardContextBeforeForwardR765(rec, req, "b1", model, optimized) {
		t.Fatalf("guard unexpectedly refused: %s", rec.Body.String())
	}
	sessionKey := RequestSessionKey(req, original)
	key := contextGuardKey(sessionKey, model)
	contextGuardMu.Lock()
	entry, ok := contextGuardBook[key]
	contextGuardMu.Unlock()
	if !ok {
		t.Fatalf("guard did not record entry for %q", sessionKey)
	}
	defer func() {
		contextGuardMu.Lock()
		delete(contextGuardBook, key)
		contextGuardMu.Unlock()
	}()
	want := contextGuardTurnID(sessionKey, model, "/api/chat", original)
	if entry.TurnID != want {
		t.Fatalf("guard recorded an entry from the optimized body: got %s want %s", entry.TurnID, want)
	}
}

func TestR914_TrimKeepsContextGuardHappyOnAgentToolTurn(t *testing.T) {
	model := "m"
	session := "r914-guard-session"
	// Предыдущий ход: пользователь спросил, модель ответила tool_call.
	previous := r914Body(t, []map[string]interface{}{
		r914Msg("system", strings.Repeat("system ", 50)),
		r914Msg("user", strings.Repeat("old-user ", 300)),
		r914Msg("assistant", strings.Repeat("old-assistant ", 300)),
		r914Msg("user", "recent user"),
		r914Msg("assistant", "recent answer"),
		r914Msg("user", "task user"),
	})
	toolCalls := `[{"id":"call-2","type":"function","function":{"name":"read_file","arguments":"{}"}}]`
	recordContextTurnR765(session, model, "/api/chat", previous, "", toolCalls, true)

	// Следующий ход клиента: та же история + tool_call и tool-результат.
	current := r914Body(t, []map[string]interface{}{
		r914Msg("system", strings.Repeat("system ", 50)),
		r914Msg("user", strings.Repeat("old-user ", 300)),
		r914Msg("assistant", strings.Repeat("old-assistant ", 300)),
		r914Msg("user", "recent user"),
		r914Msg("assistant", "recent answer"),
		r914Msg("user", "task user"),
		map[string]interface{}{
			"role": "assistant", "content": "",
			"tool_calls": []map[string]interface{}{
				{"id": "call-2", "type": "function", "function": map[string]interface{}{"name": "read_file", "arguments": "{}"}},
			},
		},
		map[string]interface{}{"role": "tool", "tool_call_id": "call-2", "content": strings.Repeat("tool result ", 300)},
	})

	cfg := r914ProactiveConfig()
	cfg.MaxPromptTokens = tokencount.EstimateBytes(current) - 1
	r914SetConfig(t, cfg)
	p := &Proxy{}
	req := httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	optimized, applied := p.applyContextOptimizerR914(req, "b1", model, current)
	if !applied {
		t.Fatalf("expected compaction, cfg=%+v", cfg)
	}
	v := checkContextGuardR765(session, model, "/api/chat", optimized, "")
	if v.Refuse {
		t.Fatalf("trim caused a false context-guard refusal: %+v", v)
	}
	if !strings.Contains(string(optimized), "tool result") || !strings.Contains(string(optimized), "call-2") {
		t.Fatalf("tool pair was broken:\n%s", optimized)
	}
}
