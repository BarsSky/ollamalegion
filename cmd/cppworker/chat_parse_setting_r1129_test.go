//go:build llama_stub

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
)

func TestR1129_ChatParseEnabledPrecedence(t *testing.T) {
	prev := currentConfig
	t.Cleanup(func() { currentConfig = prev })

	t.Setenv("CPPWORKER_CHAT_PARSE", "0")
	currentConfig = &cppbackend.Config{}
	if chatParseEnabledR867() {
		t.Fatal("env CPPWORKER_CHAT_PARSE=0 must disable parsing without an explicit setting")
	}

	on := true
	currentConfig = &cppbackend.Config{ChatParseEnabled: &on}
	t.Setenv("CPPWORKER_CHAT_PARSE", "0")
	if !chatParseEnabledR867() {
		t.Fatal("explicit chatParseEnabled=true must win over env")
	}

	off := false
	currentConfig = &cppbackend.Config{ChatParseEnabled: &off}
	t.Setenv("CPPWORKER_CHAT_PARSE", "1")
	if chatParseEnabledR867() {
		t.Fatal("explicit chatParseEnabled=false must win over env")
	}
}

func TestR1129_ChatParseEnabledRuntimeOverride(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CPPWORKER_CONFIG_DIR", dir)
	path := filepath.Join(dir, "cppworker-runtime-overrides.json")
	if err := os.WriteFile(path, []byte(`{"chatParseEnabled":false}`), 0o600); err != nil {
		t.Fatalf("write overrides: %v", err)
	}
	cfg := cppbackend.DefaultConfig()
	applied := applyRuntimeOverrides(&cfg)
	if cfg.ChatParseEnabled == nil || *cfg.ChatParseEnabled {
		t.Fatalf("runtime override did not set chatParseEnabled=false: %+v", cfg.ChatParseEnabled)
	}
	if !appliedListContains(applied, "chatParseEnabled") {
		t.Fatalf("applied list = %v, want chatParseEnabled", applied)
	}
}

func TestR1129_ChatParseSettingAPIRoundTrip(t *testing.T) {
	prev := currentConfig
	t.Cleanup(func() { currentConfig = prev })
	dir := t.TempDir()
	t.Setenv("CPPWORKER_CONFIG_DIR", dir)
	on := true
	currentConfig = &cppbackend.Config{ChatParseEnabled: &on}

	req := httptest.NewRequest(http.MethodPut, "/api/v1/cppworker/config/update",
		strings.NewReader(`{"chatParseEnabled":false}`))
	rec := httptest.NewRecorder()
	handleCppWorkerUpdateConfig(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Applied          []string `json:"applied"`
		ValidationErrors []string `json:"validation_errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v body=%s", err, rec.Body.String())
	}
	if !appliedListContains(resp.Applied, "chatParseEnabled") {
		t.Fatalf("applied=%v, want chatParseEnabled; body=%s", resp.Applied, rec.Body.String())
	}
	if currentConfig.ChatParseEnabled == nil || *currentConfig.ChatParseEnabled {
		t.Fatal("API update did not apply chatParseEnabled=false to currentConfig")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "cppworker-runtime-overrides.json"))
	if err != nil {
		t.Fatalf("read runtime overrides: %v", err)
	}
	var overrides map[string]json.RawMessage
	if err := json.Unmarshal(raw, &overrides); err != nil {
		t.Fatalf("parse runtime overrides: %v", err)
	}
	var savedChatParse bool
	if err := json.Unmarshal(overrides["chatParseEnabled"], &savedChatParse); err != nil {
		t.Fatalf("chatParseEnabled not persisted: %s", raw)
	}
	if savedChatParse {
		t.Fatalf("chatParseEnabled persisted as true: %s", raw)
	}
}
