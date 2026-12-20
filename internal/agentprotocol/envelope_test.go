package agentprotocol

import (
	"encoding/json"
	"testing"
)

func TestConformanceOpenAIChatToolsAndToolCalls(t *testing.T) {
	body := []byte(`{
	  "model":"m",
	  "messages":[
	    {"role":"system","content":"sys"},
	    {"role":"user","content":"do it"},
	    {"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"run_commands","arguments":"{\"commands\":[\"echo hi\"]}"}}]},
	    {"role":"tool","tool_call_id":"call_1","name":"run_commands","content":"hi"}
	  ],
	  "tools":[{"type":"function","function":{"name":"run_commands","description":"run","parameters":{"type":"object","properties":{"commands":{"type":"array","items":{"type":"string"}},"required":["commands"]}}}}]
	}`)
	req, err := ParseRequestBody(ProtocolOpenAIChat, body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if req.Model != "m" || len(req.Messages) != 4 || len(req.Tools) != 1 {
		t.Fatalf("unexpected envelope: %+v", req)
	}
	if req.Tools[0].Name != "run_commands" || len(req.Tools[0].InputSchema) == 0 {
		t.Fatalf("tool definition lost: %+v", req.Tools[0])
	}
	call := req.Messages[2].ToolCalls
	if len(call) != 1 || call[0].ID != "call_1" || call[0].Name != "run_commands" {
		t.Fatalf("tool call lost: %+v", call)
	}
	if string(call[0].Arguments) != `"{\"commands\":[\"echo hi\"]}"` {
		t.Fatalf("arguments changed: %s", call[0].Arguments)
	}
	if req.Messages[3].ToolCallID != "call_1" || req.Messages[3].Name != "run_commands" {
		t.Fatalf("tool result association lost: %+v", req.Messages[3])
	}
}

func TestConformanceOllamaNativeTools(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"editor","description":"edit","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}]}`)
	req, err := ParseRequestBody(ProtocolOllamaNative, body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if req.Protocol != ProtocolOllamaNative || len(req.Tools) != 1 || req.Tools[0].Name != "editor" {
		t.Fatalf("ollama envelope: %+v", req)
	}
	if !json.Valid(req.Tools[0].InputSchema) {
		t.Fatalf("invalid input schema: %s", req.Tools[0].InputSchema)
	}
}

func TestConformanceOpenAIResponsesTools(t *testing.T) {
	body := []byte(`{
	  "model":"m",
	  "instructions":"sys",
	  "input":[
	    {"role":"user","content":[{"type":"input_text","text":"do it"}]},
	    {"type":"function_call","call_id":"fc_1","name":"run_commands","arguments":"{\"commands\":[\"echo hi\"]}"},
	    {"type":"function_call_output","call_id":"fc_1","output":"hi"}
	  ],
	  "tools":[{"type":"function","name":"run_commands","description":"run","parameters":{"type":"object","properties":{"commands":{"type":"array"}}}}]
	}`)
	req, err := ParseRequestBody(ProtocolOpenAIResponses, body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(req.Messages) != 4 || req.Messages[0].Role != "system" || req.Messages[0].Content != "sys" {
		t.Fatalf("messages: %+v", req.Messages)
	}
	if len(req.Tools) != 1 || req.Tools[0].Name != "run_commands" || len(req.Tools[0].InputSchema) == 0 {
		t.Fatalf("tools: %+v", req.Tools)
	}
	if len(req.Messages[2].ToolCalls) != 1 || req.Messages[2].ToolCalls[0].ID != "fc_1" {
		t.Fatalf("function_call: %+v", req.Messages[2])
	}
	if req.Messages[3].Role != "tool" || req.Messages[3].ToolCallID != "fc_1" || req.Messages[3].Content != "hi" {
		t.Fatalf("function_call_output: %+v", req.Messages[3])
	}
}

func TestConformanceAnthropicMessagesTools(t *testing.T) {
	body := []byte(`{
	  "model":"m",
	  "system":"sys",
	  "messages":[
	    {"role":"user","content":"do it"},
	    {"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"echo hi"}}]},
	    {"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"hi"}]}]}
	  ],
	  "tools":[{"name":"Bash","description":"run","input_schema":{"type":"object","properties":{"command":{"type":"string"}}}}]
	}`)
	req, err := ParseRequestBody(ProtocolAnthropicMessages, body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(req.Messages) != 4 || req.Messages[0].Role != "system" || req.Messages[0].Content != "sys" {
		t.Fatalf("system/messages: %+v", req.Messages)
	}
	if len(req.Tools) != 1 || req.Tools[0].Name != "Bash" || len(req.Tools[0].InputSchema) == 0 {
		t.Fatalf("tools: %+v", req.Tools)
	}
	call := req.Messages[2].ToolCalls
	if len(call) != 1 || call[0].ID != "toolu_1" || call[0].Name != "Bash" || string(call[0].Arguments) != `{"command":"echo hi"}` {
		t.Fatalf("tool_use: %+v", call)
	}
	if req.Messages[3].ToolCallID != "toolu_1" || req.Messages[3].Content != "hi" {
		t.Fatalf("tool_result: %+v", req.Messages[3])
	}
}
