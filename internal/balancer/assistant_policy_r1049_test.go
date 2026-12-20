package balancer

import (
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR1049FactsFromRequest(t *testing.T) {
	req := map[string]interface{}{
		"tools": []interface{}{map[string]interface{}{"type": "function"}, map[string]interface{}{"type": "function"}},
		"messages": []interface{}{
			map[string]interface{}{
				"role": "assistant",
				"tool_calls": []interface{}{
					map[string]interface{}{
						"function": map[string]interface{}{"name": "run_commands", "arguments": strings.Repeat("x", 5000)},
					},
					map[string]interface{}{
						"function": map[string]interface{}{"name": "editor", "arguments": `{"path":"a.py","new_text":"x"}`},
					},
				},
			},
		},
	}
	hasTools, calls, maxArg := assistantFactsFromRequestR1049(req)
	if !hasTools || calls != 2 || maxArg != 5000 {
		t.Fatalf("facts = (%v,%d,%d), want (true,2,5000)", hasTools, calls, maxArg)
	}
}

func TestR1049RecommendWeakStandWithTools(t *testing.T) {
	p := &types.BackendPotential{Known: true, Level: "C", Score: 37.1, Confidence: 0.8}
	rec := recommendAssistantR1049(p, types.AssistantTelemetry{ToolRequests: 4, ToolCalls: 9, LargeToolCalls: 2})
	if !rec.Recommended || rec.Level != "recommended" {
		t.Fatalf("recommendation = %+v, want recommended", rec)
	}
	joined := strings.Join(rec.Reasons, ",")
	for _, want := range []string{"low_potential", "tool_workload", "large_tool_calls"} {
		if !strings.Contains(joined, want) {
			t.Errorf("reasons %q missing %q", joined, want)
		}
	}
}

func TestR1049RecommendStrongStandOrNoTools(t *testing.T) {
	strong := &types.BackendPotential{Known: true, Level: "A", Score: 77, Confidence: 0.9}
	if rec := recommendAssistantR1049(strong, types.AssistantTelemetry{ToolRequests: 2}); rec.Recommended || rec.Level != "optional" {
		t.Fatalf("strong+tools = %+v, want optional", rec)
	}
	weak := &types.BackendPotential{Known: true, Level: "C", Score: 37, Confidence: 0.8}
	if rec := recommendAssistantR1049(weak, types.AssistantTelemetry{}); rec.Recommended {
		t.Fatalf("weak without tools must not recommend: %+v", rec)
	}
	unknown := &types.BackendPotential{Known: false}
	if rec := recommendAssistantR1049(unknown, types.AssistantTelemetry{ToolRequests: 2}); rec.Recommended || rec.Level != "insufficient" {
		t.Fatalf("unknown = %+v, want insufficient", rec)
	}
}

func TestR1049TelemetrySnapshot(t *testing.T) {
	p := &Proxy{}
	p.recordAssistantTelemetryR1049("b1", &parsedRequest{HasTools: true, ToolCalls: 2, MaxToolArgBytes: 10000})
	p.recordAssistantTelemetryR1049("b1", &parsedRequest{HasTools: true, ToolCalls: 1, MaxToolArgBytes: 1200})
	got := p.AssistantTelemetrySnapshotR1049("b1")
	if got.ToolRequests != 2 || got.ToolCalls != 3 || got.LargeToolCalls != 1 || got.MaxToolArgBytes != 10000 {
		t.Fatalf("snapshot = %+v", got)
	}
}
