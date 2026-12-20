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
