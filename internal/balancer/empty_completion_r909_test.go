//go:build llama_stub

package balancer

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestR909_WorkerStreamErrorIsPropagated — воркер при пустом выводе модели
// присылает error-чанк (finish_reason=error + error="..."). Балансер обязан
// сохранить причину в upstream_stream_error, а не отдавать общий
// empty_upstream_stream или молчаливый finish_reason=error без текста.
func TestR909_WorkerStreamErrorIsPropagated(t *testing.T) {
	a := newOpenAIStreamAccumulator("m")
	a.addChunk(`{"id":"cmpl-empty","choices":[{"index":0,"delta":{},"finish_reason":"error"}],"error":"model produced an empty response (EOG as first token)"}`)
	if !a.isEmpty() {
		t.Fatal("empty content with an error chunk must stay on the empty-stream error path")
	}
	var resp struct {
		Error struct {
			Code    string `json:"code"`
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(a.orWorkerStreamError(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Error.Code != "upstream_stream_error" || resp.Error.Type != "upstream_error" {
		t.Fatalf("error envelope = %+v", resp.Error)
	}
	if !strings.Contains(resp.Error.Message, "model produced an empty response") {
		t.Fatalf("worker reason lost: %q", resp.Error.Message)
	}
}
