package balancer

// context_optimizer_generic_r1123_test.go — R1123: OpenWebUI ходит на generic
// /api/chat (mixed-режим), а контекст-оптимизатор R914 был подключён только в
// handler-путях. Из-за этого включённый оптимизатор не спасал OpenWebUI от 413
// client_context_window_exceeded. Здесь проверяем, что generic-путь меняет тело
// ДО preflight/отправки и сохраняет исходное тело для context_guard.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"ollama-loadbalancer/internal/contextopt"
	"ollama-loadbalancer/pkg/types"
)

func TestR1123_GenericOllamaChatAppliesContextOptimizer(t *testing.T) {
	rawBody := r914Body(t, r914LongHistory())
	var doc map[string]interface{}
	if err := json.Unmarshal(rawBody, &doc); err != nil {
		t.Fatal(err)
	}
	doc["stream"] = false
	body, _ := json.Marshal(doc)
	cfg := r914ProactiveConfig()
	cfg.MaxPromptTokens = 1 // заведомо меньше исходного тела
	r914SetConfig(t, cfg)

	var mu sync.Mutex
	var gotBody []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/version", "/api/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"count":1,"models":[{"name":"m","state":"loaded","context_size":32768,"context_per_seq":32768}]}`))
		case "/api/chat":
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			gotBody = append([]byte(nil), raw...)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"model":"m","message":{"role":"assistant","content":"ok"},"done":true,"prompt_eval_count":777,"eval_count":33}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		}
	}))
	defer upstream.Close()
	host, port := hostPort(upstream.URL)

	proxy := newProxyWithCleanup(t, &types.LoadBalancerConfig{
		LoadBalancer: types.LoadBalancerSettings{Host: "127.0.0.1", Port: 18080, APIPort: 18081},
		Backends: []types.Backend{{
			ID: "bk", Name: "test", Host: host, CppWorkerPort: port,
			Type: types.BackendTypeLlamaCpp, Status: types.StatusHealthy, MaxConcurrentReqs: 2,
		}},
		Balancing: types.BalancingSettings{
			OperatingMode: "standard", SessionStickiness: true,
			RequestTimeout: 10, FirstByteTimeout: 10, StreamingIdleTimeout: 10,
		},
	})

	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "OpenWebUI/0.12")
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("generic /api/chat: HTTP %d, body=%s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	got := append([]byte(nil), gotBody...)
	mu.Unlock()
	if len(got) == 0 {
		t.Fatal("upstream /api/chat получил пустое тело")
	}
	if len(got) >= len(body) {
		t.Fatalf("optimizer не сократил тело: было %d байт, стало %d", len(body), len(got))
	}
	if !strings.Contains(string(got), contextopt.CompactedMarker) {
		t.Fatalf("в теле нет маркера компакции: %s", string(got))
	}
	// R1123: после ответа вызов должен быть в recentCalls со статусом и
	// ненулевым prompt-потреблением (источник — tokenizer/estimate, не пусто).
	recent := proxy.GetRecentCallsR1123()
	if len(recent) == 0 {
		t.Fatal("recentCalls пуст после generic /api/chat")
	}
	last := recent[len(recent)-1]
	if last.Status != http.StatusOK || last.PromptTokens <= 0 || last.PromptTokensSource == "" {
		t.Fatalf("recentCall не содержит usage/status: %+v", last)
	}
	if last.PromptTokens != 777 || last.CompletionTokens != 33 || last.PromptTokensSource != "worker" {
		t.Fatalf("worker usage не доехал до recentCall: %+v", last)
	}
}
