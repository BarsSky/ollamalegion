//go:build llama_stub

package balancer

import (
	"encoding/json"
	"testing"
)

// TestR909_EmptyCompletionWithFinishReasonIsValid — воркер может завершить
// ответ нулём токенов (finish_reason=stop, EOG первым токеном). Это не обрыв
// потока: балансер обязан вернуть пустой assistant-ответ, а не ошибку
// empty_upstream_stream. R220-ошибка остаётся для потока без finish_reason.
func TestR909_EmptyCompletionWithFinishReasonIsValid(t *testing.T) {
	a := newOpenAIStreamAccumulator("m")
	a.addChunk(`{"id":"cmpl-empty","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":"stop"}]}`)
	if a.isEmpty() {
		t.Fatal("finish_reason=stop without content must not be treated as an empty upstream stream")
	}
	var resp struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(a.toNonStreamResponse(false), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Choices) != 1 || resp.Choices[0].FinishReason != "stop" ||
		resp.Choices[0].Message.Role != "assistant" || resp.Choices[0].Message.Content != "" {
		t.Fatalf("empty completion changed: %+v", resp)
	}
}
