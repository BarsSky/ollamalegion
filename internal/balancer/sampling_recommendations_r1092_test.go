package balancer

import (
	"encoding/json"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func samplingRecFloatR1092(v float64) *float64 { return &v }
func samplingRecIntR1092(v int) *int           { return &v }

func samplingRecProxyR1092(rec *types.ModelSamplingRecommendation) *Proxy {
	return &Proxy{config: &types.LoadBalancerConfig{LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{
		"m": {ContextLength: 8192, RecommendedSampling: rec},
	}}}
}

func decodeSamplingBodyR1092(t *testing.T, body []byte) map[string]json.RawMessage {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	return obj
}

func numFieldR1092(t *testing.T, obj map[string]json.RawMessage, key string) float64 {
	t.Helper()
	var v float64
	if err := json.Unmarshal(obj[key], &v); err != nil {
		t.Fatalf("field %s: %v", key, err)
	}
	return v
}

func TestR1092_NativeChatFillsZeroSampling(t *testing.T) {
	rec := &types.ModelSamplingRecommendation{
		Temperature: samplingRecFloatR1092(0.6),
		TopP:        samplingRecFloatR1092(0.95),
		TopK:        samplingRecIntR1092(20),
	}
	p := samplingRecProxyR1092(rec)
	body := []byte(`{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}],"options":{"temperature":0,"top_p":0,"top_k":0},"tools":[{"type":"function"}]}`)
	got, changed := p.applyRecommendedSamplingR1092("m", "/api/chat", body)
	if !changed {
		t.Fatal("expected native chat sampling recommendation to change body")
	}
	obj := decodeSamplingBodyR1092(t, got)
	if numFieldR1092(t, obj, "temperature") != 0.6 {
		t.Fatalf("temperature=%v, want 0.6", numFieldR1092(t, obj, "temperature"))
	}
	var opts map[string]float64
	if err := json.Unmarshal(obj["options"], &opts); err != nil {
		t.Fatalf("decode options: %v", err)
	}
	if opts["top_p"] != 0.95 || opts["top_k"] != 20 {
		t.Fatalf("options=%v, want top_p=0.95 top_k=20", opts)
	}
	// The rest of the request must be preserved.
	if _, ok := obj["tools"]; !ok {
		t.Fatal("tools lost")
	}
	if _, ok := obj["messages"]; !ok {
		t.Fatal("messages lost")
	}
}

func TestR1092_NativeChatClientExplicitWins(t *testing.T) {
	rec := &types.ModelSamplingRecommendation{
		Temperature: samplingRecFloatR1092(0.6),
		TopP:        samplingRecFloatR1092(0.95),
		TopK:        samplingRecIntR1092(20),
	}
	p := samplingRecProxyR1092(rec)
	body := []byte(`{"model":"m","temperature":0,"options":{"temperature":0.9,"top_p":0.8,"top_k":7}}`)
	got, changed := p.applyRecommendedSamplingR1092("m", "/api/chat", body)
	if changed {
		t.Fatalf("explicit client sampling must not be overwritten: %s", string(got))
	}
	obj := decodeSamplingBodyR1092(t, got)
	if numFieldR1092(t, obj, "temperature") != 0 {
		t.Fatalf("explicit top-level 0 lost: %v", numFieldR1092(t, obj, "temperature"))
	}
	var opts map[string]float64
	if err := json.Unmarshal(obj["options"], &opts); err != nil {
		t.Fatalf("decode options: %v", err)
	}
	if opts["temperature"] != 0.9 || opts["top_p"] != 0.8 || opts["top_k"] != 7 {
		t.Fatalf("client options changed: %v", opts)
	}
}

func TestR1092_OpenAIFillsOnlyMissingFields(t *testing.T) {
	rec := &types.ModelSamplingRecommendation{
		Temperature: samplingRecFloatR1092(0.6),
		TopP:        samplingRecFloatR1092(0.95),
		TopK:        samplingRecIntR1092(20),
	}
	p := samplingRecProxyR1092(rec)
	body := []byte(`{"model":"m","messages":[]}`)
	got, changed := p.applyRecommendedSamplingR1092("m", "/v1/chat/completions", body)
	if !changed {
		t.Fatal("expected OpenAI recommendation to apply")
	}
	obj := decodeSamplingBodyR1092(t, got)
	if numFieldR1092(t, obj, "temperature") != 0.6 ||
		numFieldR1092(t, obj, "top_p") != 0.95 ||
		numFieldR1092(t, obj, "top_k") != 20 {
		t.Fatalf("recommendation not injected: %s", string(got))
	}

	explicit := []byte(`{"model":"m","temperature":0,"top_p":0.7,"top_k":5}`)
	got2, changed2 := p.applyRecommendedSamplingR1092("m", "/v1/chat/completions", explicit)
	if changed2 {
		t.Fatalf("explicit OpenAI fields overwritten: %s", string(got2))
	}
	obj2 := decodeSamplingBodyR1092(t, got2)
	if numFieldR1092(t, obj2, "temperature") != 0 || numFieldR1092(t, obj2, "top_p") != 0.7 || numFieldR1092(t, obj2, "top_k") != 5 {
		t.Fatalf("explicit OpenAI fields changed: %s", string(got2))
	}
}

func TestR1092_OpenAIExplicitZeroWins(t *testing.T) {
	rec := &types.ModelSamplingRecommendation{
		Temperature: samplingRecFloatR1092(0.6),
		TopP:        samplingRecFloatR1092(0.95),
		TopK:        samplingRecIntR1092(20),
	}
	p := samplingRecProxyR1092(rec)
	body := []byte(`{"model":"m","temperature":0,"top_p":0,"top_k":0}`)
	got, changed := p.applyRecommendedSamplingR1092("m", "/v1/chat/completions", body)
	if changed {
		t.Fatalf("explicit OpenAI zeros overwritten: %s", string(got))
	}
	obj := decodeSamplingBodyR1092(t, got)
	if numFieldR1092(t, obj, "temperature") != 0 || numFieldR1092(t, obj, "top_p") != 0 || numFieldR1092(t, obj, "top_k") != 0 {
		t.Fatalf("explicit zeros lost: %s", string(got))
	}
}

func TestR1092_RecommendationExplicitZero(t *testing.T) {
	rec := &types.ModelSamplingRecommendation{Temperature: samplingRecFloatR1092(0)}
	p := samplingRecProxyR1092(rec)
	body := []byte(`{"model":"m","options":{"temperature":0}}`)
	got, changed := p.applyRecommendedSamplingR1092("m", "/api/chat", body)
	if !changed {
		t.Fatal("explicit recommendation 0 must be injected")
	}
	obj := decodeSamplingBodyR1092(t, got)
	if numFieldR1092(t, obj, "temperature") != 0 {
		t.Fatalf("recommendation 0 lost: %s", string(got))
	}
}

func TestR1092_NativeGenerateFillsTopLevel(t *testing.T) {
	rec := &types.ModelSamplingRecommendation{
		Temperature: samplingRecFloatR1092(0.6),
		TopP:        samplingRecFloatR1092(0.95),
		TopK:        samplingRecIntR1092(20),
	}
	p := samplingRecProxyR1092(rec)
	body := []byte(`{"model":"m","prompt":"hi","options":{"temperature":0,"top_p":0,"top_k":0}}`)
	got, changed := p.applyRecommendedSamplingR1092("m", "/api/generate", body)
	if !changed {
		t.Fatal("expected /api/generate recommendation to apply")
	}
	obj := decodeSamplingBodyR1092(t, got)
	if numFieldR1092(t, obj, "temperature") != 0.6 || numFieldR1092(t, obj, "topP") != 0.95 || numFieldR1092(t, obj, "topK") != 20 {
		t.Fatalf("generate recommendation not injected: %s", string(got))
	}
}

func TestR1092_NoRecommendationLeavesBody(t *testing.T) {
	p := samplingRecProxyR1092(nil)
	body := []byte(`{"model":"m","temperature":0.7}`)
	got, changed := p.applyRecommendedSamplingR1092("m", "/api/chat", body)
	if changed || string(got) != string(body) {
		t.Fatalf("body changed without recommendations: %s", string(got))
	}
}
