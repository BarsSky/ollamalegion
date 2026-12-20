package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestR1051MergesSeparateCDCommand(t *testing.T) {
	raw := json.RawMessage(`{"commands":["cd D:\\docker_view_reg\\hub-server","python -c \"open('app.py','w').write('x')\""]}`)
	got := repairCommandToolArgsR1051("run_commands", raw)
	var obj struct {
		Commands []string `json:"commands"`
	}
	if err := json.Unmarshal(got, &obj); err != nil {
		t.Fatalf("unmarshal: %v (%s)", err, got)
	}
	if len(obj.Commands) != 1 {
		t.Fatalf("commands=%v, want one merged item", obj.Commands)
	}
	if !strings.HasPrefix(obj.Commands[0], "cd D:\\docker_view_reg\\hub-server; python ") {
		t.Fatalf("merged=%q", obj.Commands[0])
	}
}

func TestR1051SetLocationAndPosixCD(t *testing.T) {
	for _, raw := range []string{
		`{"commands":["Set-Location D:\\work","python app.py"]}`,
		`{"commands":["cd /tmp","python app.py"]}`,
	} {
		got := repairCommandToolArgsR1051("run_commands", json.RawMessage(raw))
		var obj struct {
			Commands []string `json:"commands"`
		}
		if err := json.Unmarshal(got, &obj); err != nil {
			t.Fatalf("unmarshal %q: %v", raw, err)
		}
		if len(obj.Commands) != 1 || !strings.Contains(obj.Commands[0], "; ") {
			t.Fatalf("raw=%q got=%v, want merged", raw, obj.Commands)
		}
	}
}

func TestR1051LeavesIndependentCommandsAndOtherTools(t *testing.T) {
	raw := json.RawMessage(`{"commands":["git status","npm test"]}`)
	if got := repairCommandToolArgsR1051("run_commands", raw); string(got) != string(raw) {
		t.Fatalf("independent commands changed: %s", got)
	}
	rawEditor := json.RawMessage(`{"path":"a.py","new_text":"x"}`)
	if got := repairCommandToolArgsR1051("editor", rawEditor); string(got) != string(rawEditor) {
		t.Fatalf("editor changed: %s", got)
	}
	rawSingle := json.RawMessage(`{"commands":["cd D:\\work; python app.py"]}`)
	if got := repairCommandToolArgsR1051("run_commands", rawSingle); string(got) != string(rawSingle) {
		t.Fatalf("single already-sequenced command changed: %s", got)
	}
}

func TestR1051AppliesOnNativeOutgoingConversion(t *testing.T) {
	raw := `{"commands":["cd D:\\work","python app.py"]}`
	calls := ollamaToolCallsFromOpenAI([]openAIToolCall{{
		ID: "c1", Type: "function",
		Function: openAIFunctionCall{Name: "run_commands", Arguments: raw},
	}})
	if len(calls) != 1 {
		t.Fatalf("calls=%d", len(calls))
	}
	if strings.Contains(string(calls[0].Function.Arguments), `"commands":["cd D:\\\\work","python`) {
		t.Fatalf("not repaired: %s", calls[0].Function.Arguments)
	}
}
