package balancer

// server_tools_r1066_test.go — T1: the shared server-tool composition builder
// yields the same model-facing count on both surfaces.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestR1066BuilderUniMateSixPlusThreeOnBothSurfaces(t *testing.T) {
	token := "r1066-worker-token"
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
	base, err := json.Marshal(map[string]interface{}{
		"model":    "Qwen3.8-9B-Distill-uncensored-heretic.Q4_K_M",
		"messages": []interface{}{},
		"tools":    clientTools,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := append(append([]string{}, clientNames...), "list_animation_rigs", "generate_animation", "get_animation_job")

	for _, surface := range []string{"/api/chat", "/v1/chat/completions"} {
		res := p.injectServerToolsR1066(context.Background(), surface, "Qwen3.8-9B-Distill-uncensored-heretic.Q4_K_M", base, false, true)
		if res.UnimateTarget == nil || len(res.UnimateNames) != 3 {
			t.Fatalf("%s: unimate target/names = %v/%v", surface, res.UnimateTarget, res.UnimateNames)
		}
		var doc struct {
			Tools []map[string]interface{} `json:"tools"`
		}
		if err := json.Unmarshal(res.Body, &doc); err != nil {
			t.Fatalf("%s: body is not JSON: %v", surface, err)
		}
		got := make([]string, 0, len(doc.Tools))
		for _, tool := range doc.Tools {
			fn, _ := tool["function"].(map[string]interface{})
			name, _ := fn["name"].(string)
			got = append(got, name)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: tools=%v, want %v", surface, got, want)
		}
	}
}
