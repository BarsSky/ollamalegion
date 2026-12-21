package balancer

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// TestR1090_OpenAIStreamErrorPreservesToolSchema — V1 live artifact: a 422 from
// the buffered image/UnoMate loop must reach /v1 stream as tool_schema_invalid,
// not as "empty completion".
func TestR1090_OpenAIStreamErrorPreservesToolSchema(t *testing.T) {
	raw := []byte(`{"error":{"message":"Tool call arguments do not match the declared JSON Schema: run_commands: command","type":"invalid_request_error","code":"tool_schema_invalid"},"violations":["run_commands: command"]}`)
	rec := httptest.NewRecorder()
	synthesizeChatSSEErrorR1090(rec, raw, "m", 422)
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("status=%d, want 200 stream with explicit error frame", rec.Code)
	}
	for _, want := range []string{"tool_schema_invalid", "invalid_request_error", "run_commands: command", `"finish_reason":"error"`, "data: [DONE]"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in body: %s", want, body)
		}
	}
	if strings.Contains(body, "empty completion") {
		t.Fatalf("error was replaced by empty-completion: %s", body)
	}
}
