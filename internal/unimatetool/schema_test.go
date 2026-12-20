package unimatetool

import (
	"encoding/json"
	"strings"
	"testing"

	"ollama-loadbalancer/internal/unimate"
)

func TestTools_NamesAndEndpoints(t *testing.T) {
	tools := Tools()
	if len(tools) != 3 {
		t.Fatalf("tools=%d, want 3", len(tools))
	}
	want := map[string]string{
		NameList:     "/v1/unimate/assets",
		NameGenerate: "/v1/unimate/jobs",
		NameJob:      "/v1/unimate/jobs/{jobId}",
	}
	for _, tool := range tools {
		if want[tool.Name] != tool.Endpoint {
			t.Errorf("%s endpoint=%q, want %q", tool.Name, tool.Endpoint, want[tool.Name])
		}
		if tool.Description == "" {
			t.Errorf("%s: пустое описание", tool.Name)
		}
		if tool.InputSchema["type"] != "object" {
			t.Errorf("%s: type=%v, want object", tool.Name, tool.InputSchema["type"])
		}
		if tool.InputSchema["additionalProperties"] != false {
			t.Errorf("%s: additionalProperties должен быть false", tool.Name)
		}
	}
}

func TestGenerateSchema_Bounds(t *testing.T) {
	var generate Tool
	found := false
	for _, tool := range Tools() {
		if tool.Name == NameGenerate {
			generate = tool
			found = true
			break
		}
	}
	if !found {
		t.Fatal("нет generate_animation")
	}
	props := generate.InputSchema["properties"].(map[string]any)
	prompt := props["prompt"].(map[string]any)
	if prompt["maxLength"] != unimate.DefaultMaxPromptChars {
		t.Errorf("prompt.maxLength=%v, want %d", prompt["maxLength"], unimate.DefaultMaxPromptChars)
	}
	reps := props["numRepetitions"].(map[string]any)
	if reps["maximum"] != unimate.DefaultMaxRepetitions {
		t.Errorf("numRepetitions.maximum=%v, want %d", reps["maximum"], unimate.DefaultMaxRepetitions)
	}
	cfg := props["cfgScale"].(map[string]any)
	if cfg["minimum"] != 1 || cfg["maximum"] != 10 {
		t.Errorf("cfgScale bounds=%v..%v, want 1..10", cfg["minimum"], cfg["maximum"])
	}
	required := generate.InputSchema["required"].([]string)
	if len(required) != 2 || required[0] != "assetId" || required[1] != "prompt" {
		t.Errorf("required=%v, want [assetId prompt]", required)
	}
}

func TestOpenAITools_WireShape(t *testing.T) {
	raw, err := json.Marshal(OpenAITools())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var doc []map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(doc) != 3 {
		t.Fatalf("OpenAI tools=%d, want 3", len(doc))
	}
	for _, entry := range doc {
		if entry["type"] != "function" {
			t.Errorf("type=%v, want function", entry["type"])
		}
		fn, ok := entry["function"].(map[string]any)
		if !ok {
			t.Fatalf("нет function: %v", entry)
		}
		if _, ok := fn["parameters"].(map[string]any); !ok {
			t.Errorf("function.parameters отсутствует: %v", fn)
		}
	}
	joined := string(raw)
	for _, name := range Names() {
		if !strings.Contains(joined, `"`+name+`"`) {
			t.Errorf("в OpenAI tools нет имени %s", name)
		}
		if !strings.Contains(joined, name) {
			t.Errorf("имя %s потеряно", name)
		}
	}
}
