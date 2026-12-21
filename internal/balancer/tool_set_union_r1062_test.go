package balancer

// tool_set_union_r1062_test.go — the model-facing tool set must be exactly
// client tools + eligible balancer-owned tools. Six client tools plus the
// three UniMate tools must be nine unique, unchanged entries on both
// surfaces; an 8 or 10 would be a defect.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestR1062ClientSixPlusUniMateThreeExact(t *testing.T) {
	token := "r1062-worker-token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/unimate/capabilities":
			_, _ = io.WriteString(w, `{"limits":{"maxPromptChars":300,"maxRepetitions":4},"engines":[{"status":"ready","models":[{"id":"m1","install":{"ready":true}}]}]}`)
		case "/api/unimate/assets":
			_, _ = io.WriteString(w, `{"assets":[{"id":"rig-1","name":"Eagle","status":"preprocessed","joints":51}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	t.Setenv("LB_UNIMATE_TOOL_INJECT", "auto")
	p := unimateToolTestProxy(t, server.URL, token, 110)

	clientNames := []string{
		"read_files", "search_codebase", "fetch_web_content",
		"editor", "ask_question", "run_commands",
	}
	clientTools := make([]map[string]interface{}, 0, len(clientNames))
	for _, name := range clientNames {
		clientTools = append(clientTools, map[string]interface{}{
			"type": "function",
			"function": map[string]interface{}{
				"name":        name,
				"description": "client tool " + name,
				"parameters":  map[string]interface{}{"type": "object", "properties": map[string]interface{}{}},
			},
		})
	}
	baseDoc := map[string]interface{}{
		"model":    "Qwen3.8-9B-Distill-uncensored-heretic.Q4_K_M",
		"messages": []interface{}{},
		"tools":    clientTools,
	}
	base, err := json.Marshal(baseDoc)
	if err != nil {
		t.Fatal(err)
	}
	want := append([]string{}, clientNames...)
	want = append(want, "list_animation_rigs", "generate_animation", "get_animation_job")

	check := func(label string, body []byte) {
		t.Helper()
		var doc struct {
			Tools []map[string]interface{} `json:"tools"`
		}
		if err := json.Unmarshal(body, &doc); err != nil {
			t.Fatalf("%s: body is not JSON: %v", label, err)
		}
		if len(doc.Tools) != 9 {
			t.Fatalf("%s: model-facing tools=%d, want 9 (6 client + 3 UniMate)", label, len(doc.Tools))
		}
		got := make([]string, 0, len(doc.Tools))
		seen := map[string]bool{}
		for _, tool := range doc.Tools {
			fn, _ := tool["function"].(map[string]interface{})
			name, _ := fn["name"].(string)
			if name == "" {
				t.Fatalf("%s: tool without function name: %v", label, tool)
			}
			if seen[name] {
				t.Fatalf("%s: duplicate tool name %q", label, name)
			}
			seen[name] = true
			got = append(got, name)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: model-facing tools=%v, want %v", label, got, want)
		}
	}

	outOpenAI, tgtOpenAI, namesOpenAI, reasonOpenAI, err := p.injectUnimateToolsOpenAI(context.Background(), base, len(clientTools))
	if err != nil || tgtOpenAI == nil || reasonOpenAI != "" {
		t.Fatalf("OpenAI inject: target=%v reason=%q err=%v", tgtOpenAI, reasonOpenAI, err)
	}
	if len(namesOpenAI) != 3 {
		t.Fatalf("OpenAI injected names=%v, want 3", namesOpenAI)
	}
	check("openai", outOpenAI)

	outOllama, tgtOllama, namesOllama, reasonOllama, err := p.injectUnimateToolsOllama(context.Background(), base, len(clientTools))
	if err != nil || tgtOllama == nil || reasonOllama != "" {
		t.Fatalf("Ollama inject: target=%v reason=%q err=%v", tgtOllama, reasonOllama, err)
	}
	if len(namesOllama) != 3 {
		t.Fatalf("Ollama injected names=%v, want 3", namesOllama)
	}
	check("ollama", outOllama)
}
