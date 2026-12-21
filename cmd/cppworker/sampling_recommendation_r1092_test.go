package main

import (
	"encoding/json"
	"testing"

	"ollama-loadbalancer/c/bridge"
)

func floatPtrR1092(v float64) *float64 { return &v }

func TestR1092_NativeExplicitSamplingDetection(t *testing.T) {
	cases := []struct {
		name string
		req  chatRequest
		want bool
	}{
		{"omitted and zero options", chatRequest{}, false},
		{"cline zero placeholders", chatRequest{Options: generateOptions{Temperature: 0, TopP: 0, TopK: 0}}, false},
		{"top-level explicit zero", chatRequest{Temperature: floatPtrR1092(0)}, true},
		{"top-level nonzero", chatRequest{Temperature: floatPtrR1092(0.6)}, true},
		{"options nonzero temperature", chatRequest{Options: generateOptions{Temperature: 0.7}}, true},
		{"options nonzero top_p", chatRequest{Options: generateOptions{TopP: 0.95}}, true},
		{"options nonzero top_k", chatRequest{Options: generateOptions{TopK: 20}}, true},
	}
	for _, tc := range cases {
		if got := nativeChatHasExplicitSamplingR1092(tc.req); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestR1092_OpenAIExplicitSamplingDetection(t *testing.T) {
	cases := []struct {
		name string
		req  openAIChatCompletionRequest
		want bool
	}{
		{"omitted", openAIChatCompletionRequest{}, false},
		{"explicit temperature zero", openAIChatCompletionRequest{Temperature: floatPtrR1092(0)}, true},
		{"explicit top_p zero", openAIChatCompletionRequest{TopP: floatPtrR1092(0)}, true},
		{"explicit top_k zero", openAIChatCompletionRequest{TopK: floatPtrR1092(0)}, true},
		{"explicit nonzero", openAIChatCompletionRequest{Temperature: floatPtrR1092(0.6), TopP: floatPtrR1092(0.95), TopK: floatPtrR1092(20)}, true},
	}
	for _, tc := range cases {
		if got := openAIChatHasExplicitSamplingR1092(tc.req); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestR1092_R249DoesNotOverrideExplicitZero(t *testing.T) {
	msgs := []chatMessage{
		{Role: "assistant", ToolCalls: []ollamaToolCall{{ID: "c1", Function: ollamaToolCallFunction{Name: "read"}}}},
		{Role: "tool", ToolCallID: "c1", Content: "ok"},
	}
	params := bridge.GenerationParams{Temperature: 0, TopP: 0, TopK: 0}
	if applyToolFollowupDeterminism(msgs, &params, true) {
		t.Fatal("R249 не должен применять fallback при явном sampling")
	}
	if params.Temperature != 0 || params.TopP != 0 || params.TopK != 0 {
		t.Fatalf("явный нулевой sampling изменён: temp=%v top_p=%v top_k=%v", params.Temperature, params.TopP, params.TopK)
	}
}

func TestR1092_NativeRequestBuildsParameters(t *testing.T) {
	req := chatRequest{
		Model:       "m",
		Stream:      true,
		Temperature: floatPtrR1092(0.6),
		Options:     generateOptions{Temperature: 0.6, TopP: 0.95, TopK: 20},
	}
	gen := buildGenerateRequestFromChat(req, "hello")
	params := buildGenerationParams(gen)
	if params.Temperature != 0.6 || params.TopP != 0.95 || params.TopK != 20 {
		t.Fatalf("воркер не принял sampling: temp=%v top_p=%v top_k=%v", params.Temperature, params.TopP, params.TopK)
	}
}

func TestR1092_OpenAIRequestDecodesExplicitZero(t *testing.T) {
	var req openAIChatCompletionRequest
	if err := json.Unmarshal([]byte(`{"model":"m","temperature":0,"top_p":0,"top_k":0}`), &req); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if req.Temperature == nil || *req.Temperature != 0 ||
		req.TopP == nil || *req.TopP != 0 ||
		req.TopK == nil || *req.TopK != 0 {
		t.Fatalf("OpenAI explicit 0 потерян: temp=%v top_p=%v top_k=%v", req.Temperature, req.TopP, req.TopK)
	}
	if !openAIChatHasExplicitSamplingR1092(req) {
		t.Fatal("явный нулевой sampling не распознан")
	}
}
