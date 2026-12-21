package balancer

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func samplingRecHandlerProxyR1092(t *testing.T, upstreamPort int) *Proxy {
	t.Helper()
	cfg := &types.LoadBalancerConfig{
		LoadBalancer: types.LoadBalancerSettings{Host: "localhost", Port: 8080, APIPort: 8081},
		Backends: []types.Backend{{
			ID:            "llama_r1092",
			Name:          "R1092 llama.cpp",
			Host:          "127.0.0.1",
			OllamaPort:    11434,
			AgentPort:     9090,
			CppWorkerPort: upstreamPort,
			Type:          types.BackendTypeLlamaCpp,
			Weight:        1,
			Status:        types.StatusHealthy,
		}},
		Balancing: types.BalancingSettings{
			ModelAffinity:        false,
			HealthCheckInterval:  60,
			MetricsInterval:      60,
			StreamingIdleTimeout: 30,
			AdvancedTiming:       types.AdvancedTimingConfig{HeartbeatIntervalSec: 5},
		},
		API:  types.APISettings{RateLimit: 100, RateBurst: 200},
		Auth: types.AuthConfig{Enabled: false},
	}
	p := newProxyWithCleanup(t, cfg)
	p.SetModelProfile("m", types.LlamaCppModelProfile{
		ContextLength: 32768,
		RecommendedSampling: &types.ModelSamplingRecommendation{
			Temperature: samplingRecFloatR1092(0.6),
			TopP:        samplingRecFloatR1092(0.95),
			TopK:        samplingRecIntR1092(20),
		},
	})
	return p
}

func TestR1092_GenericMixedPathAppliesRecommendation(t *testing.T) {
	var mu sync.Mutex
	var received []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/models" || r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"count":1,"models":[{"name":"m","path":"/app/models/m.gguf","state":"loaded","context_length":65536,"max_slots":1}]}`))
			return
		}
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/api/chat" {
			mu.Lock()
			received = body
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"m","message":{"role":"assistant","content":"ok"},"done":true,"done_reason":"stop"}`))
	}))
	defer upstream.Close()

	// t2Proxy uses a standard mixed-mode proxy; /api/chat goes through the
	// generic flow (not LlamaCppRouter.handleChat) when allowed text types > 1.
	p := t2Proxy(t, upstream, true)
	p.SetModelProfile("m", types.LlamaCppModelProfile{
		ContextLength: 8192,
		RecommendedSampling: &types.ModelSamplingRecommendation{
			Temperature: samplingRecFloatR1092(0.6),
			TopP:        samplingRecFloatR1092(0.95),
			TopK:        samplingRecIntR1092(20),
		},
	})
	body := `{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}],"options":{"temperature":0,"top_p":0,"top_k":0}}`
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("generic path status=%d body=%s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	got := append([]byte(nil), received...)
	mu.Unlock()
	if len(got) == 0 {
		t.Fatal("generic path sent no body to backend")
	}
	obj := decodeSamplingBodyR1092(t, got)
	if numFieldR1092(t, obj, "temperature") != 0.6 {
		t.Fatalf("generic path temperature=%v, want 0.6; body=%s", numFieldR1092(t, obj, "temperature"), string(got))
	}
	var opts map[string]float64
	if err := json.Unmarshal(obj["options"], &opts); err != nil {
		t.Fatalf("generic path options: %v", err)
	}
	if opts["top_p"] != 0.95 || opts["top_k"] != 20 {
		t.Fatalf("generic path options=%v", opts)
	}
}

func TestR1092_HandlersSendRecommendationToBackend(t *testing.T) {
	cases := []struct {
		name  string
		path  string
		body  string
		check func(t *testing.T, body map[string]json.RawMessage)
	}{
		{
			name: "native chat",
			path: "/api/chat",
			body: `{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}],"options":{"temperature":0,"top_p":0,"top_k":0}}`,
			check: func(t *testing.T, obj map[string]json.RawMessage) {
				if numFieldR1092(t, obj, "temperature") != 0.6 {
					t.Fatalf("native temperature=%v, want 0.6", numFieldR1092(t, obj, "temperature"))
				}
				var opts map[string]float64
				if err := json.Unmarshal(obj["options"], &opts); err != nil {
					t.Fatalf("options: %v", err)
				}
				if opts["top_p"] != 0.95 || opts["top_k"] != 20 {
					t.Fatalf("native options=%v", opts)
				}
			},
		},
		{
			name: "openai chat",
			path: "/v1/chat/completions",
			body: `{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}]}`,
			check: func(t *testing.T, obj map[string]json.RawMessage) {
				if numFieldR1092(t, obj, "temperature") != 0.6 ||
					numFieldR1092(t, obj, "top_p") != 0.95 ||
					numFieldR1092(t, obj, "top_k") != 20 {
					t.Fatalf("openai sampling not forwarded: %v", obj)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var received []byte
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/models" && r.Method == http.MethodGet {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"count":1,"models":[{"name":"m","path":"m.gguf","state":"loaded"}]}`))
					return
				}
				if r.URL.Path == "/api/models/load" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"success":true,"message":"loaded"}`))
					return
				}
				if r.URL.Path == "/api/chat" || strings.HasPrefix(r.URL.Path, "/v1/chat/completions") {
					body, _ := io.ReadAll(r.Body)
					mu.Lock()
					received = body
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					if r.URL.Path == "/api/chat" {
						_, _ = w.Write([]byte(`{"model":"m","message":{"role":"assistant","content":"ok"},"done":true,"done_reason":"stop"}`))
					} else {
						_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
					}
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":"ok"}`))
			}))
			defer upstream.Close()

			p := samplingRecHandlerProxyR1092(t, extractPort(upstream.URL))
			router := NewLlamaCppRouter(p)
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			if handled := router.Route(rec, req); !handled {
				t.Fatalf("router did not handle %s: status=%d body=%s", tc.path, rec.Code, rec.Body.String())
			}
			if rec.Code == http.StatusBadRequest || rec.Code == http.StatusServiceUnavailable {
				t.Fatalf("handler failed: status=%d body=%s", rec.Code, rec.Body.String())
			}
			mu.Lock()
			body := append([]byte(nil), received...)
			mu.Unlock()
			if len(body) == 0 {
				t.Fatalf("upstream received no inference body; router status=%d body=%s", rec.Code, rec.Body.String())
			}
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(body, &obj); err != nil {
				t.Fatalf("upstream body not JSON: %v body=%s", err, string(body))
			}
			tc.check(t, obj)
		})
	}
}
