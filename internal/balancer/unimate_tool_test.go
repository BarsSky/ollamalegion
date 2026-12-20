package balancer

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"ollama-loadbalancer/internal/unimatetool"
	"ollama-loadbalancer/pkg/types"
)

func unimateToolTestProxy(t *testing.T, serverURL, token string, gpuIndex int) *Proxy {
	t.Helper()
	u, err := url.Parse(serverURL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	p := newProxyWithCleanup(t, &types.LoadBalancerConfig{
		Balancing: types.BalancingSettings{
			Unimate: types.ImageResourceSettings{GateDisabled: true},
		},
	})
	idx := gpuIndex
	if err := p.AddBackend(types.Backend{
		ID: "unimate-test", Host: u.Hostname(), Type: types.BackendTypeUnimate,
		UnimatePort: port, CppWorkerApiToken: token, Status: types.StatusHealthy,
		GPUIndex: &idx,
	}); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseUnimateToolArgs(t *testing.T) {
	if _, err := parseUnimateToolArgs(unimatetool.NameList, ""); err != nil {
		t.Fatalf("list без аргументов: %v", err)
	}
	args, err := parseUnimateToolArgs(unimatetool.NameGenerate,
		`{"assetId":"rig-1","prompt":"An object walks forward.","format":"glb+fbx","numRepetitions":"2","seed":42,"cfgScale":3.5}`)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if args.AssetID != "rig-1" || args.NumRepetitions != 2 || !args.HasRepetitions ||
		args.Seed == nil || *args.Seed != 42 || !args.HasCfgScaleFlag || args.CfgScale != 3.5 ||
		args.Format != "glb+fbx" {
		t.Fatalf("разобрано неверно: %+v", args)
	}
	if _, err := parseUnimateToolArgs(unimatetool.NameGenerate, `{"prompt":"x"}`); err == nil {
		t.Fatal("generate без assetId должен отклоняться")
	}
	if _, err := parseUnimateToolArgs(unimatetool.NameGenerate, `{"assetId":"a","prompt":"x","format":"mp4"}`); err == nil {
		t.Fatal("неизвестный format должен отклоняться")
	}
	if _, err := parseUnimateToolArgs(unimatetool.NameGenerate, `{"assetId":"a","prompt":"x","cfgScale":11}`); err == nil {
		t.Fatal("cfgScale > 10 должен отклоняться")
	}
	if _, err := parseUnimateToolArgs(unimatetool.NameJob, `{}`); err == nil {
		t.Fatal("job без jobId должен отклоняться")
	}
	job, err := parseUnimateToolArgs(unimatetool.NameJob, `{"jobId":"job-1"}`)
	if err != nil || job.JobID != "job-1" {
		t.Fatalf("job: args=%+v err=%v", job, err)
	}
}

func TestUnimateToolCapabilitiesAndRigs(t *testing.T) {
	maxPrompt, maxReps, ready := unimateToolCapabilities(map[string]interface{}{
		"limits": map[string]interface{}{"maxPromptChars": 123, "maxRepetitions": 3},
		"engines": []interface{}{
			map[string]interface{}{
				"id": "e1", "status": "disabled",
				"models": []interface{}{map[string]interface{}{"id": "m0", "install": map[string]interface{}{"ready": true}}},
			},
			map[string]interface{}{
				"id": "e2", "status": "ready",
				"models": []interface{}{
					map[string]interface{}{"id": "m1", "install": map[string]interface{}{"ready": false}},
					map[string]interface{}{"id": "m2"},
				},
			},
		},
	})
	if !ready || maxPrompt != 123 || maxReps != 3 {
		t.Fatalf("capabilities: ready=%v maxPrompt=%d maxReps=%d", ready, maxPrompt, maxReps)
	}
	rigs := unimateToolPreprocessedRigs(map[string]interface{}{
		"assets": []interface{}{
			map[string]interface{}{"id": "rig-1", "name": "Eagle", "status": "preprocessed", "joints": 51, "facePair": "Left/Right Thigh"},
			map[string]interface{}{"id": "rig-2", "name": "Raw", "status": "uploaded"},
		},
	})
	if len(rigs) != 1 || rigs[0].ID != "rig-1" || rigs[0].Name != "Eagle" || rigs[0].Joints != 51 {
		t.Fatalf("rigs=%+v", rigs)
	}
}

func TestUnimateToolDecisionAndExecution(t *testing.T) {
	var posted map[string]interface{}
	token := "worker-secret-token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Token") != token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/unimate/capabilities":
			_, _ = io.WriteString(w, `{"limits":{"maxPromptChars":300,"maxRepetitions":4},"engines":[{"status":"ready","models":[{"id":"m1","install":{"ready":true}}]}]}`)
		case r.URL.Path == "/api/unimate/assets":
			_, _ = io.WriteString(w, `{"assets":[{"id":"rig-1","name":"Eagle","status":"preprocessed","joints":51},{"id":"rig-2","name":"Raw","status":"uploaded"}]}`)
		case r.URL.Path == "/api/unimate/jobs" && r.Method == http.MethodPost:
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &posted)
			_, _ = io.WriteString(w, `{"id":"job-1","status":"queued"}`)
		case strings.HasPrefix(r.URL.Path, "/api/unimate/jobs/"):
			_, _ = io.WriteString(w, `{"id":"job-1","status":"done","stage":"animating","progress":100,"artifacts":[{"name":"walk.glb","format":"glb"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("LB_UNIMATE_TOOL_INJECT", "auto")
	p := unimateToolTestProxy(t, server.URL, token, 101)
	target, reason := p.unimateToolDecision(context.Background())
	if target == nil || reason != "" {
		t.Fatalf("decision: target=%+v reason=%q", target, reason)
	}
	if target.BackendID != "unimate-test" || target.Token != token || len(target.Rigs) != 1 {
		t.Fatalf("target=%+v", target)
	}
	if tools := unimateToolOpenAITools(); len(tools) != 3 {
		t.Fatalf("tools=%d, want 3", len(tools))
	}

	list := p.executeUnimateToolCall(context.Background(), target,
		imageToolCall{Name: unimatetool.NameList, Arguments: ""})
	if list["status"] != "ok" || list["total"] != 1 {
		t.Fatalf("list=%v", list)
	}
	if strings.Contains(unimateToolMustJSON(t, list), token) {
		t.Fatal("токен воркера утекёл в результат list")
	}

	job := p.executeUnimateToolCall(context.Background(), target,
		imageToolCall{Name: unimatetool.NameJob, Arguments: `{"jobId":"job-1"}`})
	if job["status"] != "ok" || job["jobStatus"] != "done" {
		t.Fatalf("job=%v", job)
	}
	if _, ok := job["artifacts"]; !ok {
		t.Fatalf("job без artifacts: %v", job)
	}

	gen := p.executeUnimateToolCall(context.Background(), target,
		imageToolCall{Name: unimatetool.NameGenerate,
			Arguments: `{"assetId":"rig-1","prompt":"An object walks forward.","format":"glb+fbx","numRepetitions":2,"seed":42,"cfgScale":3.5}`})
	if gen["status"] != "ok" || gen["jobId"] != "job-1" {
		t.Fatalf("generate=%v", gen)
	}
	if posted["assetId"] != "rig-1" || posted["prompt"] != "An object walks forward." ||
		posted["format"] != "glb+fbx" || posted["numRepetitions"] != float64(2) ||
		posted["seed"] != float64(42) || posted["cfgScale"] != 3.5 {
		t.Fatalf("тело POST /jobs не совпало: %v", posted)
	}
	if strings.Contains(unimateToolMustJSON(t, gen), token) {
		t.Fatal("токен воркера утекёл в результат generate")
	}
}

func TestUnimateToolDecision_NoBackend(t *testing.T) {
	t.Setenv("LB_UNIMATE_TOOL_INJECT", "auto")
	p := newProxyWithCleanup(t, &types.LoadBalancerConfig{})
	target, reason := p.unimateToolDecision(context.Background())
	if target != nil || reason != "no_unimate_backend" {
		t.Fatalf("decision: target=%+v reason=%q", target, reason)
	}
	t.Setenv("LB_UNIMATE_TOOL_INJECT", "off")
	target, reason = p.unimateToolDecision(context.Background())
	if target != nil || reason != "tool_disabled" {
		t.Fatalf("off: target=%+v reason=%q", target, reason)
	}
}

func TestUnimateToolInjection(t *testing.T) {
	token := "worker-secret-token"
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
	p := unimateToolTestProxy(t, server.URL, token, 102)

	base := []byte(`{"model":"m","messages":[{"role":"user","content":"animate"}],"tools":[{"type":"function","function":{"name":"web_search"}}]}`)
	out, tgt, names, reason, err := p.injectUnimateToolsOpenAI(context.Background(), base, 1)
	if err != nil || tgt == nil || reason != "" {
		t.Fatalf("inject OpenAI: tgt=%v reason=%q err=%v", tgt, reason, err)
	}
	if len(names) != 3 {
		t.Fatalf("names=%v", names)
	}
	var openaiDoc map[string]interface{}
	if err := json.Unmarshal(out, &openaiDoc); err != nil {
		t.Fatal(err)
	}
	tools, _ := openaiDoc["tools"].([]interface{})
	if len(tools) != 4 {
		t.Fatalf("tools=%d, want 4 (client + 3 unimate): %s", len(tools), out)
	}
	if strings.Contains(string(out), token) {
		t.Fatal("токен воркера попал в тело чата")
	}
	if out, tgt, _, _, _ := p.injectUnimateToolsOpenAI(context.Background(),
		[]byte(`{"model":"m","messages":[],"tools":[],"tool_choice":"none"}`), 1); tgt != nil || string(out) != `{"model":"m","messages":[],"tools":[],"tool_choice":"none"}` {
		t.Fatalf("tool_choice=none должен оставлять тело прежним: tgt=%v body=%s", tgt, out)
	}
	if _, tgt, _, _, _ := p.injectUnimateToolsOpenAI(context.Background(),
		[]byte(`{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"generate_animation"}}]}`), 1); tgt != nil {
		t.Fatal("клиентский generate_animation должен отменять UniMate-инъекцию")
	}

	ollamaBase := []byte(`{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"web_search"}}]}`)
	oout, otgt, onames, oreason, oerr := p.injectUnimateToolsOllama(context.Background(), ollamaBase, 1)
	if oerr != nil || otgt == nil || oreason != "" || len(onames) != 3 {
		t.Fatalf("inject Ollama: tgt=%v names=%v reason=%q err=%v", otgt, onames, oreason, oerr)
	}
	var ollamaDoc map[string]interface{}
	if err := json.Unmarshal(oout, &ollamaDoc); err != nil {
		t.Fatal(err)
	}
	otools, _ := ollamaDoc["tools"].([]interface{})
	if len(otools) != 4 {
		t.Fatalf("Ollama tools=%d, want 4: %s", len(otools), oout)
	}
	if _, tgt, _, _, _ := p.injectUnimateToolsOllama(context.Background(),
		[]byte(`{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"list_animation_rigs"}}]}`), 1); tgt != nil {
		t.Fatal("клиентский list_animation_rigs должен отменять UniMate-инъекцию")
	}
	router := NewLlamaCppRouter(p)
	req := httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	res := router.executeOneImageToolCallOllama(req, imageToolLoopArgsOllama{unimateTarget: otgt},
		imageToolCall{Name: unimatetool.NameList, Arguments: ""})
	if res["status"] != "ok" || res["total"] != 1 {
		t.Fatalf("Ollama-dispatch list: %v", res)
	}
	t.Setenv("LB_UNIMATE_TOOL_INJECT", "off")
	if _, tgt, _, _, _ := p.injectUnimateToolsOpenAI(context.Background(), base, 1); tgt != nil {
		t.Fatal("off не должен объявлять UniMate-инструменты")
	}
}

func TestRunImageToolLoop_UnimateCallAndFollowUp(t *testing.T) {
	t.Setenv("LB_UNIMATE_TOOL_INJECT", "auto")
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/unimate/capabilities":
			_, _ = io.WriteString(w, `{"limits":{"maxPromptChars":300,"maxRepetitions":4},"engines":[{"status":"ready","models":[{"id":"m1","install":{"ready":true}}]}]}`)
		case r.URL.Path == "/api/unimate/assets":
			_, _ = io.WriteString(w, `{"assets":[{"id":"rig-1","name":"Eagle","status":"preprocessed"}]}`)
		case r.URL.Path == "/api/unimate/jobs":
			_, _ = io.WriteString(w, `{"id":"job-9","status":"queued"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer worker.Close()
	p := unimateToolTestProxy(t, worker.URL, "unimate-token", 103)
	target, reason := p.unimateToolDecision(context.Background())
	if target == nil || reason != "" {
		t.Fatalf("target=%v reason=%q", target, reason)
	}

	var calls int
	var bodies []map[string]interface{}
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var doc map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&doc)
		calls++
		bodies = append(bodies, doc)
		w.Header().Set("Content-Type", "application/json")
		if calls == 1 {
			_, _ = io.WriteString(w, `{"id":"c1","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"call_u1","type":"function","function":{"name":"generate_animation","arguments":"{\"assetId\":\"rig-1\",\"prompt\":\"An object walks forward.\"}"}}]},"finish_reason":"tool_calls"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"c2","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"Job submitted."},"finish_reason":"stop"}]}`)
	}))
	defer modelSrv.Close()

	router := NewLlamaCppRouter(p)
	rawTools, _ := json.Marshal(unimateToolOpenAITools())
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"animate an eagle"}],"tools":` + string(rawTools) + `,"stream":false}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body)))
	req.Host = "balancer.test:18079"
	handled := router.runImageToolLoop(rec, req, imageToolLoopArgs{
		bodyBuf: body, model: "m", backendID: "llm-1", targetURL: modelSrv.URL,
		target: nil, unimateTarget: target,
	})
	if !handled {
		t.Fatal("цикл не обработал unimate-вызов")
	}
	if rec.Code != http.StatusOK || calls != 2 {
		t.Fatalf("status=%d calls=%d body=%s", rec.Code, calls, rec.Body.String())
	}
	secondTools, _ := bodies[1]["tools"].([]interface{})
	if len(secondTools) != 0 {
		t.Fatalf("на втором ходе UniMate-инструменты должны быть убраны: %v", secondTools)
	}
	msgs, _ := bodies[1]["messages"].([]interface{})
	if len(msgs) != 3 {
		t.Fatalf("messages=%d: %+v", len(msgs), msgs)
	}
	toolMsg, _ := msgs[2].(map[string]interface{})
	content, _ := toolMsg["content"].(string)
	if !strings.Contains(content, "job-9") || !strings.Contains(content, `"status":"ok"`) {
		t.Fatalf("tool result=%s", content)
	}
	if strings.Contains(content, "unimate-token") {
		t.Fatal("токен воркера попал в tool-результат")
	}
}

func TestUnimateToolShouldInject(t *testing.T) {
	if !unimateToolShouldInject(unimateToolConfig{InjectAuto: true}, 1) {
		t.Fatal("auto с tools[] должен объявлять инструменты")
	}
	if unimateToolShouldInject(unimateToolConfig{InjectAuto: true}, 0) {
		t.Fatal("auto без tools[] не должен объявлять инструменты")
	}
	if unimateToolShouldInject(unimateToolConfig{InjectOff: true}, 5) {
		t.Fatal("off не должен объявлять инструменты")
	}
	if !unimateToolShouldInject(unimateToolConfig{}, 0) {
		t.Fatal("always должен объявлять инструменты")
	}
}

func unimateToolMustJSON(t *testing.T, v interface{}) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
