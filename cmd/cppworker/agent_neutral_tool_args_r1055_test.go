package main

import (
	"encoding/json"
	"testing"
)

func TestR1055_UnknownToolNameIsPreserved(t *testing.T) {
	calls := ollamaToolCallsFromOpenAI([]openAIToolCall{{
		ID: "c2", Type: "function",
		Function: openAIFunctionCall{Name: "custom_unknown_tool", Arguments: `{"x":1}`},
	}})
	if len(calls) != 1 || calls[0].Function.Name != "custom_unknown_tool" {
		t.Fatalf("unknown tool was substituted: %+v", calls)
	}
}

func TestR1055_CommandArrayIsNotRewrittenByCore(t *testing.T) {
	raw := `{"commands":["cd D:\\work","python app.py"]}`
	calls := ollamaToolCallsFromOpenAI([]openAIToolCall{{
		ID: "c1", Type: "function",
		Function: openAIFunctionCall{Name: "run_commands", Arguments: raw},
	}})
	if len(calls) != 1 {
		t.Fatalf("calls=%d", len(calls))
	}
	var obj struct {
		Commands []string `json:"commands"`
	}
	if err := json.Unmarshal(calls[0].Function.Arguments, &obj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(obj.Commands) != 2 || obj.Commands[0] != `cd D:\work` || obj.Commands[1] != "python app.py" {
		t.Fatalf("core rewrote command array: %v", obj.Commands)
	}
}
