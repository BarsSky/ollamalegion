//go:build llama_stub

package balancer

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ollama-loadbalancer/internal/contextopt"
	"ollama-loadbalancer/pkg/tokencount"
	"ollama-loadbalancer/pkg/types"
)

func c2SummaryResponse(w http.ResponseWriter, content string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"choices": []map[string]interface{}{{"message": map[string]string{"role": "assistant", "content": content}}},
		"usage":   map[string]int{"prompt_tokens": 11, "completion_tokens": 4},
	})
}

func c2WaitSummaryReady(t *testing.T, store *contextopt.Store, timeout time.Duration) contextopt.SessionInfo {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, s := range store.Sessions() {
			if s.SummaryState == contextopt.SummaryReady {
				return s
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("summary did not become ready; sessions=%+v", store.Sessions())
	return contextopt.SessionInfo{}
}

func c2HybridConfig(body []byte) contextopt.Config {
	cfg := contextopt.Defaults()
	cfg.Mode = contextopt.ModeOn
	cfg.Policy = contextopt.PolicyHybrid
	cfg.Summary = contextopt.SummaryAsync
	cfg.Executor = contextopt.ExecutorSameBackend
	cfg.Window = 16384
	cfg.MaxPromptTokens = tokencount.EstimateBytes(body) - 1
	cfg.TriggerPct = 100
	cfg.TargetPct = 50
	cfg.KeepRelevancePct = 80
	return cfg
}

func TestC2_AsyncSummaryIsCachedAndInjectedOnNextTurn(t *testing.T) {
	contextopt.ResetRuntimeStats()
	body := r914Body(t, r914LongHistory())
	cfg := c2HybridConfig(body)
	store := func() *contextopt.Store {
		old := contextopt.Default()
		contextopt.Init("")
		t.Cleanup(func() { contextopt.SetGlobalForTests(old) })
		s := contextopt.Default()
		if _, err := s.Update(cfg, "test"); err != nil {
			t.Fatalf("update: %v", err)
		}
		return s
	}()
	p, srv := newProxyWithCppWorkerMock(t, "b1")
	defer srv.Close()

	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	var summaryCalls int32
	summaryReq := make(chan []byte, 2)
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		atomic.AddInt32(&summaryCalls, 1)
		raw, _ := io.ReadAll(r.Body)
		summaryReq <- raw
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		c2SummaryResponse(w, "FAKE-SUMMARY")
	})

	requestCtx, cancelRequest := context.WithCancel(context.Background())
	defer cancelRequest()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req = req.WithContext(context.WithValue(requestCtx, http.LocalAddrContextKey, "local-test"))
	req.Header.Set("X-Session-Id", "c2-summary-session")
	start := time.Now()
	first, applied := p.applyContextOptimizerR914(req, "b1", "m", body)
	if !applied {
		t.Fatal("first request was not trimmed")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("summary delayed the client request by %s", elapsed)
	}
	if strings.Contains(string(first), "FAKE-SUMMARY") {
		t.Fatal("summary was injected synchronously")
	}
	if !strings.Contains(string(first), contextopt.CompactedMarker) {
		t.Fatal("marker missing on the trim-only response")
	}
	// Настоящий серверный запрос (LocalAddrContextKey) — сводка обязана ждать
	// завершения ответа, чтобы не конкурировать за слот same_backend.
	time.Sleep(150 * time.Millisecond)
	select {
	case <-summaryReq:
		t.Fatal("summary started before the client request context completed")
	default:
	}
	cancelRequest()

	var direct []byte
	select {
	case direct = <-summaryReq:
	case <-time.After(3 * time.Second):
		t.Fatal("background summary call did not start after request completion")
	}
	var summaryDoc struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(direct, &summaryDoc); err != nil {
		t.Fatal(err)
	}
	if summaryDoc.Stream || summaryDoc.Model != "m" || len(summaryDoc.Messages) != 2 {
		t.Fatalf("unexpected internal summary request: %+v", summaryDoc)
	}
	joined := ""
	for _, m := range summaryDoc.Messages {
		joined += m.Role + ":" + m.Content + "\n"
	}
	if !strings.Contains(joined, "old-user") || !strings.Contains(joined, "old-assistant") {
		t.Fatalf("summary input missed dropped messages: %.400s", joined)
	}
	if strings.Contains(joined, "recent user") || strings.Contains(joined, "latest user") {
		t.Fatal("summary input included protected recent messages")
	}
	if got := atomic.LoadInt32(&summaryCalls); got != 1 {
		t.Fatalf("direct summary calls = %d, want 1", got)
	}

	releaseOnce.Do(func() { close(release) })
	ready := c2WaitSummaryReady(t, store, 3*time.Second)
	if ready.SummaryExecutor != "same_backend" || ready.SummaryBackend != "b1" || ready.SummaryModel != "m" {
		t.Fatalf("session summary meta = %+v", ready)
	}
	if ready.ID == "" || ready.Source != "headers" {
		t.Fatalf("session identity/source = %+v", ready)
	}

	// Повторная отправка исходной истории должна взять сводку из памяти, не
	// запуская новый вызов модели.
	second, applied := p.applyContextOptimizerR914(req, "b1", "m", body)
	if !applied || !strings.Contains(string(second), "FAKE-SUMMARY") {
		t.Fatalf("cached summary was not injected:\n%s", second)
	}
	if strings.Count(string(second), "FAKE-SUMMARY") != 1 {
		t.Fatalf("summary injected more than once:\n%s", second)
	}
	if strings.Count(string(second), `"role":"system"`) > 1 {
		t.Fatalf("second system message created:\n%s", second)
	}
	if got := atomic.LoadInt32(&summaryCalls); got != 1 {
		t.Fatalf("cache hit started another summary call: %d", got)
	}
	rt := contextopt.RuntimeSnapshot()
	if rt.SummaryCalls != 1 || rt.SummarySucceeded != 1 || rt.SummaryApplied < 1 || rt.SummaryCacheHits < 1 {
		t.Fatalf("summary runtime = %+v", rt)
	}
}

func TestC2_DedicatedSelectionAndFallbackReasons(t *testing.T) {
	p, srv := newProxyWithCppWorkerMock(t, "b1")
	defer srv.Close()
	b, _ := p.GetBackendSnapshot("b1")
	if b == nil {
		t.Fatal("b1 missing")
	}
	ded := *b
	ded.ID = "ded"
	ded.Labels = []string{"optimizer"}
	p.backends["ded"] = &BackendState{Backend: &ded}
	p.metricsMgr.llamaMetrics["ded"] = &types.LlamaCppMetrics{
		LoadedModels: []types.LlamaCppModel{{Name: "opt", State: "loaded", ContextLength: 4096}},
	}

	cfg := contextopt.Defaults()
	cfg.Mode = contextopt.ModeOn
	cfg.Policy = contextopt.PolicyHybrid
	cfg.Summary = contextopt.SummaryAsync
	cfg.Executor = contextopt.ExecutorDedicated
	cfg.Backend = "ded"
	cfg.Model = "opt"
	cfg.Window = 4096

	target, fallback, ok := p.resolveContextOptSummaryTarget("b1", "m", cfg)
	if !ok || fallback != "" || target.executor != "dedicated" || target.backendID != "ded" || target.model != "opt" {
		t.Fatalf("dedicated target = %+v fallback=%q ok=%v", target, fallback, ok)
	}
	if target.window != 4096 {
		t.Fatalf("dedicated window = %d", target.window)
	}

	// Без метки optimizer — деградация на backend запроса с кодом причины.
	ded.Labels = nil
	p.backends["ded"].Backend.Labels = nil
	target, fallback, ok = p.resolveContextOptSummaryTarget("b1", "m", cfg)
	if !ok || fallback != "backend_label_missing" || target.executor != "same_backend" || target.backendID != "b1" {
		t.Fatalf("fallback target = %+v fallback=%q ok=%v", target, fallback, ok)
	}

	cfg.Backend = "missing"
	target, fallback, ok = p.resolveContextOptSummaryTarget("b1", "m", cfg)
	if !ok || fallback != "backend_not_found" || target.backendID != "b1" {
		t.Fatalf("missing dedicated target = %+v fallback=%q ok=%v", target, fallback, ok)
	}
}

func TestC2_SummaryPromptUsesEnglishInstruction(t *testing.T) {
	// Живой локальный Qwen3-4B-Instruct-2507 на русской системной инструкции
	// возвращал пустой content; английская инструкция даёт непустую сводку.
	// Это регрессия, пойманная на живом прогоне r915.1.
	if !strings.Contains(contextOptSummarySystemPrompt, "You compress conversation context") {
		t.Fatalf("summary system prompt no longer starts with the English instruction: %q", contextOptSummarySystemPrompt)
	}
	if strings.Contains(contextOptSummarySystemPrompt, "Ты — модуль") {
		t.Fatal("Russian summary instruction returned empty content on local Qwen3-4B")
	}
}

func TestC2_DedicatedFallbackRecordsEventAndUsesSameBackend(t *testing.T) {
	contextopt.ResetRuntimeStats()
	cfg := contextopt.Defaults()
	cfg.Mode = contextopt.ModeOn
	cfg.Policy = contextopt.PolicyHybrid
	cfg.Summary = contextopt.SummaryAsync
	cfg.Executor = contextopt.ExecutorDedicated
	cfg.Backend = "missing"
	cfg.Model = "opt"
	cfg.Window = 4096
	r914SetConfig(t, cfg)
	store := contextopt.Default()
	if _, ok := store.SessionTouch("fallback-session", "headers", "m", "Cline"); !ok {
		t.Fatal("touch failed")
	}

	p, srv := newProxyWithCppWorkerMock(t, "b1")
	defer srv.Close()
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		c2SummaryResponse(w, "FALLBACK-SUMMARY")
	})
	dropped := []json.RawMessage{
		json.RawMessage(`{"role":"user","content":"dropped old content"}`),
		json.RawMessage(`{"role":"assistant","content":"dropped answer"}`),
	}
	if !p.startContextOptSummary(store, "fallback-session", "fallback-hash", cfg, "b1", "m", dropped, 2, 0, nil) {
		t.Fatal("fallback summary did not start")
	}
	ready := c2WaitSummaryReady(t, store, 3*time.Second)
	if ready.SummaryExecutor != "same_backend" || ready.SummaryBackend != "b1" {
		t.Fatalf("fallback summary meta = %+v", ready)
	}
	rt := contextopt.RuntimeSnapshot()
	if rt.SummaryFallbacks != 1 || rt.LastSummaryFallback != "backend_not_found" {
		t.Fatalf("fallback runtime = %+v", rt)
	}
}

func TestC2_MaxCompactionsPerTurnBlocksSameTurn(t *testing.T) {
	contextopt.ResetRuntimeStats()
	body := r914Body(t, r914LongHistory())
	cfg := r914ProactiveConfig()
	cfg.MaxPromptTokens = tokencount.EstimateBytes(body) - 1
	cfg.MaxCompactionsPerTurn = 1
	cfg.Policy = contextopt.PolicyTrim
	cfg.Summary = contextopt.SummaryOff
	r914SetConfig(t, cfg)

	p := &Proxy{}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("X-Session-Id", "c2-limit-session")
	first, applied := p.applyContextOptimizerR914(req, "b1", "m", body)
	if !applied || string(first) == string(body) {
		t.Fatal("first compaction should apply")
	}
	second, applied := p.applyContextOptimizerR914(req, "b1", "m", body)
	if applied || string(second) != string(body) {
		t.Fatal("second compaction in the same turn should be blocked")
	}
	if rt := contextopt.RuntimeSnapshot(); rt.CompactionLimitHits != 1 {
		t.Fatalf("compaction limit hits = %d, want 1", rt.CompactionLimitHits)
	}
}

func TestC2_SessionSourceDistinguishesHeadersAndConvHash(t *testing.T) {
	body := r914Body(t, []map[string]interface{}{r914Msg("user", "a long enough conversation opening for fingerprinting")})
	r := httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	if key, source := RequestSessionKeyWithSource(r, body); !strings.HasPrefix(key, "conv:") || source != "conv-hash" {
		t.Fatalf("conv source = %q / %q", key, source)
	}
	r.Header.Set("X-User-Id", "alice")
	if key, source := RequestSessionKeyWithSource(r, body); key != "X-User-Id:alice" || source != "headers" {
		t.Fatalf("header source = %q / %q", key, source)
	}
	body2 := r914Body(t, []map[string]interface{}{r914Msg("user", "hello")})
	body2 = []byte(`{"user":"bob","messages":[{"role":"user","content":"x"}]}`)
	r2 := httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	if key, source := RequestSessionKeyWithSource(r2, body2); key != "user:bob" || source != "body" {
		t.Fatalf("body source = %q / %q", key, source)
	}
}
