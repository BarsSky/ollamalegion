package balancer

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// TestR910_ModelRequestDiagnosticsCapturesClientFields — то, ради чего этап 0:
// увидеть явные load/reasoning-поля и identity-кандидаты до любых изменений
// маршрутизации.
func TestR910_ModelRequestDiagnosticsCapturesClientFields(t *testing.T) {
	body := []byte(`{
		"model":"qwen4",
		"stream":true,
		"think":false,
		"parallel":2,
		"num_batch":512,
		"options":{"num_ctx":131072},
		"metadata":{"chat_id":"chat-from-body"}
	}`)
	req := httptest.NewRequest(http.MethodPost, "/api/chat", bytes.NewReader(body))
	req.Header.Set("X-User-Id", "user-1")
	req.Header.Set("X-Client-ID", "cline-instance-1")
	req.Header.Set("X-Client-Name", "Cline")

	p := &Proxy{config: &types.LoadBalancerConfig{}}
	parsed := &parsedRequest{
		Model:   "qwen4",
		Stream:  true,
		RawBody: body,
		NumCtx:  ExtractNumCtxFromBody(body),
	}
	d := newModelRequestDiagR910(p, req, parsed, "rid-diag")
	if d == nil {
		t.Fatal("diagnostic record is nil")
	}
	if d.RequestID != "rid-diag" || d.Surface != "ollama" {
		t.Fatalf("unexpected record header: %+v", d)
	}
	if !d.Requested.Parallel.Present || d.Requested.Parallel.Value != 2 {
		t.Errorf("parallel not captured: %+v", d.Requested.Parallel)
	}
	if !d.Requested.NumCtx.Present || d.Requested.NumCtx.Value != 131072 {
		t.Errorf("num_ctx not captured: %+v", d.Requested.NumCtx)
	}
	if !d.Requested.BatchSize.Present || d.Requested.BatchSize.Value != 512 {
		t.Errorf("batch size not captured: %+v", d.Requested.BatchSize)
	}
	if d.Reasoning.Effective == nil || *d.Reasoning.Effective {
		t.Fatalf("think:false must be effective=false: %+v", d.Reasoning)
	}
	if d.Reasoning.Source != "think" {
		t.Errorf("reasoning source = %q, want think", d.Reasoning.Source)
	}
	if !d.Identity.XClientIDPresent || d.Identity.XClientID != "cline-instance-1" {
		t.Errorf("X-Client-ID not captured: %+v", d.Identity)
	}
	if d.Identity.UserID != "user-1" {
		t.Errorf("user id = %q, want user-1", d.Identity.UserID)
	}
	if d.Identity.ChatID != "chat-from-body" {
		t.Errorf("chat id = %q, want chat-from-body", d.Identity.ChatID)
	}
}

func TestR910_ReasoningSourcesAndPrecedence(t *testing.T) {
	tests := []struct {
		name   string
		body   string
		want   bool
		source string
	}{
		{
			name:   "think wins over template",
			body:   `{"think":false,"chat_template_kwargs":{"enable_thinking":true}}`,
			want:   false,
			source: "think",
		},
		{
			name:   "chat template when think absent",
			body:   `{"chat_template_kwargs":{"enable_thinking":false}}`,
			want:   false,
			source: "chat_template_kwargs.enable_thinking",
		},
		{
			name:   "reasoning effort low means on",
			body:   `{"reasoning_effort":"low"}`,
			want:   true,
			source: "reasoning_effort",
		},
		{
			name:   "reasoning effort minimal means off",
			body:   `{"reasoning_effort":"minimal"}`,
			want:   false,
			source: "reasoning_effort",
		},
		{
			name:   "string think off",
			body:   `{"think":"off"}`,
			want:   false,
			source: "think",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := diagReasoningR910([]byte(tc.body))
			if got.Effective == nil || *got.Effective != tc.want {
				t.Fatalf("effective = %v, want %v (rec=%+v)", got.Effective, tc.want, got)
			}
			if got.Source != tc.source {
				t.Errorf("source = %q, want %q", got.Source, tc.source)
			}
		})
	}
}

func TestR910_ModelRequestDiagnosticsRingIsBoundedAndCopied(t *testing.T) {
	ResetModelRequestDiagnosticsR910()
	t.Cleanup(ResetModelRequestDiagnosticsR910)

	for i := 0; i < modelRequestDiagRingCapR910+2; i++ {
		recordModelRequestDiagR910(&ModelRequestDiagR910{
			RequestID: "rid",
			Requested: modelRequestedDiagR910{
				Parallel: diagFieldR910{Present: true, Value: i},
			},
		})
	}
	got := ModelRequestDiagnosticsR910(100)
	if len(got) != modelRequestDiagRingCapR910 {
		t.Fatalf("ring length = %d, want %d", len(got), modelRequestDiagRingCapR910)
	}
	if got[0].Requested.Parallel.Value == got[len(got)-1].Requested.Parallel.Value {
		t.Fatal("ring did not retain the newest window")
	}
	raw, err := json.Marshal(got[0])
	if err != nil {
		t.Fatalf("diagnostic record is not JSON-serializable: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"parallel"`)) {
		t.Errorf("serialized record lost requested fields: %s", raw)
	}
}

// TestR910_HolderSurvivesContextDerivation — finishTrace замкнут на исходный r,
// а parsed body приходит в производном контексте. Запись обязана быть видна
// финишу, иначе диагностика молча теряет каждый запрос.
func TestR910_HolderSurvivesContextDerivation(t *testing.T) {
	ResetModelRequestDiagnosticsR910()
	t.Cleanup(ResetModelRequestDiagnosticsR910)

	req := httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	req = withModelRequestDiagHolderR910(req)
	req = withParsedRequest(req, &parsedRequest{})
	req = withModelRequestDiagHolderR910(req) // вложенный holder не должен ломать запись
	h := modelRequestDiagHolderFromContextR910(req.Context())
	if h == nil {
		t.Fatal("holder missing")
	}
	h.mu.Lock()
	h.d = &ModelRequestDiagR910{RequestID: "rid-holder"}
	h.mu.Unlock()
	finishModelRequestDiagR910(req, http.StatusOK, "backend-1", "stream", "done", 0)
	got := ModelRequestDiagnosticsR910(1)
	if len(got) != 1 || got[0].RequestID != "rid-holder" || got[0].Backend != "backend-1" {
		t.Fatalf("finish did not record holder payload: %+v", got)
	}
}
