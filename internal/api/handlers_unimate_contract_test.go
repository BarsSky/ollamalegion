//go:build llama_stub

// handlers_unimate_contract_test.go — R929: machine-readable UniMate contract
// for external agents.
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestR929_UnimateContractSections(t *testing.T) {
	s := newAgentCapacityServer(t)
	s.config.LoadBalancer.Host = "0.0.0.0"
	s.config.LoadBalancer.Port = 18080
	s.config.LoadBalancer.APIPort = 18081
	s.config.Auth.Enabled = true
	s.config.Auth.HeaderName = "X-API-Token"

	rec := httptest.NewRecorder()
	s.handleUnimateContract(rec, httptest.NewRequest(http.MethodGet, "/api/v1/unimate/contract", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d (%s)", rec.Code, rec.Body.String())
	}
	var out map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("contract не JSON: %v", err)
	}
	if out["version"] == "" || out["version"] == nil {
		t.Error("в контракте нет version")
	}
	surfaces, _ := out["surfaces"].(map[string]interface{})
	client, _ := surfaces["client"].(map[string]interface{})
	admin, _ := surfaces["admin"].(map[string]interface{})
	if client["path"] != "/v1/unimate" || admin["path"] != "/api/v1/unimate" {
		t.Fatalf("surfaces.client/admin paths = %v / %v", client["path"], admin["path"])
	}
	if client["baseUrl"] != "http://localhost:18080" || admin["baseUrl"] != "http://localhost:18081" {
		t.Errorf("base URLs = %v / %v", client["baseUrl"], admin["baseUrl"])
	}
	auth, _ := out["auth"].(map[string]interface{})
	if auth["enabled"] != true || auth["header"] != "X-API-Token" {
		t.Errorf("auth = %v", auth)
	}
	limits, _ := out["limits"].(map[string]interface{})
	if limits["promptMaxChars"] != float64(300) || limits["maxRepetitions"] != float64(4) {
		t.Errorf("limits = %v", limits)
	}
	if limits["oneRig"] != true {
		t.Errorf("limits.oneRig = %v, want true", limits["oneRig"])
	}
	tools, _ := out["tools"].([]interface{})
	if len(tools) != 3 {
		t.Fatalf("tools = %d, want 3", len(tools))
	}
	names := map[string]bool{}
	var generate map[string]interface{}
	for _, raw := range tools {
		tool, _ := raw.(map[string]interface{})
		name, _ := tool["name"].(string)
		names[name] = true
		if name == "generate_animation" {
			generate = tool
		}
		if tool["inputSchema"] == nil {
			t.Errorf("у инструмента %q нет inputSchema", name)
		}
	}
	for _, want := range []string{"list_animation_rigs", "generate_animation", "get_animation_job"} {
		if !names[want] {
			t.Errorf("нет инструмента %q", want)
		}
	}
	if generate == nil {
		t.Fatal("generate_animation не найден")
	}
	schema, _ := generate["inputSchema"].(map[string]interface{})
	props, _ := schema["properties"].(map[string]interface{})
	prompt, _ := props["prompt"].(map[string]interface{})
	if prompt["maxLength"] != float64(300) {
		t.Errorf("prompt.maxLength = %v, want 300", prompt["maxLength"])
	}
	format, _ := props["format"].(map[string]interface{})
	enum, _ := format["enum"].([]interface{})
	if len(enum) != 2 || enum[0] != "glb" || enum[1] != "glb+fbx" {
		t.Errorf("format.enum = %v", enum)
	}
	checks, _ := out["endpoints"].([]interface{})
	if len(checks) == 0 {
		t.Fatal("в контракте нет endpoints")
	}
	examples, _ := out["examples"].([]interface{})
	if len(examples) == 0 {
		t.Fatal("в контракте нет examples")
	}
	artifacts, _ := out["artifacts"].(map[string]interface{})
	if artifacts["publicSignedUrls"] != false {
		t.Errorf("artifacts.publicSignedUrls = %v, want false", artifacts["publicSignedUrls"])
	}
}

func TestR929_UnimateContractRouteAndMethod(t *testing.T) {
	s := newAgentCapacityServer(t)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/unimate/contract", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("route GET: HTTP %d (%s)", rec.Code, rec.Body.String())
	}
	post := httptest.NewRecorder()
	s.mux.ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/api/v1/unimate/contract", nil))
	if post.Code != http.StatusMethodNotAllowed {
		t.Fatalf("route POST: HTTP %d, want 405 (%s)", post.Code, post.Body.String())
	}
}
