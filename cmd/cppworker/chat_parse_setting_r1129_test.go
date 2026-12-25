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

func TestR1129_BehaviorSettingsPrecedence(t *testing.T) {
	prev := currentConfig
	t.Cleanup(func() { currentConfig = prev })

	off := false
	modeOn := "on"
	modeOff := "off"
	limit := 7
	currentConfig = &cppbackend.Config{
		ToolsThinking:      &modeOn,
		ToolsStreamContent: &off,
		HistoryCompact:     &modeOff,
		ToolLoopLimit:      &limit,
	}
	t.Setenv("CPPWORKER_TOOLS_THINKING", "off")
	t.Setenv("CPPWORKER_TOOLS_STREAM_CONTENT", "true")
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "on")
	t.Setenv("CPPWORKER_TOOL_LOOP_LIMIT", "1")
	if !toolsThinkingEchoR470(nil) {
		t.Fatal("toolsThinking=on must win over env")
	}
	if toolsStreamContentEnabled() {
		t.Fatal("toolsStreamContent=false must win over env")
	}
	if got := historyCompactModeR838(); got != "off" {
		t.Fatalf("historyCompact override = %q, want off", got)
	}
	if got := toolLoopLimitR776(); got != 7 {
		t.Fatalf("toolLoopLimit override = %d, want 7", got)
	}
}

func TestR1129_ChatParseEnabledRuntimeOverride(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CPPWORKER_CONFIG_DIR", dir)
	path := filepath.Join(dir, "cppworker-runtime-overrides.json")
	if err := os.WriteFile(path, []byte(`{"chatParseEnabled":false,"toolsThinking":"off","toolsStreamContent":false,"historyCompact":"on","toolLoopLimit":9}`), 0o600); err != nil {
		t.Fatalf("write overrides: %v", err)
	}
	cfg := cppbackend.DefaultConfig()
	applied := applyRuntimeOverrides(&cfg)
	if cfg.ChatParseEnabled == nil || *cfg.ChatParseEnabled {
		t.Fatalf("runtime override did not set chatParseEnabled=false: %+v", cfg.ChatParseEnabled)
	}
	if cfg.ToolsThinking == nil || *cfg.ToolsThinking != "off" {
		t.Fatalf("runtime override toolsThinking = %v, want off", cfg.ToolsThinking)
	}
	if cfg.ToolsStreamContent == nil || *cfg.ToolsStreamContent {
		t.Fatalf("runtime override toolsStreamContent = %v, want false", cfg.ToolsStreamContent)
	}
	if cfg.HistoryCompact == nil || *cfg.HistoryCompact != "on" {
		t.Fatalf("runtime override historyCompact = %v, want on", cfg.HistoryCompact)
	}
	if cfg.ToolLoopLimit == nil || *cfg.ToolLoopLimit != 9 {
		t.Fatalf("runtime override toolLoopLimit = %v, want 9", cfg.ToolLoopLimit)
	}
	for _, key := range []string{"chatParseEnabled", "toolsThinking", "toolsStreamContent", "historyCompact", "toolLoopLimit"} {
		if !appliedListContains(applied, key) {
			t.Fatalf("applied list = %v, want %s", applied, key)
		}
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
		strings.NewReader(`{"chatParseEnabled":false,"toolsThinking":"off","toolsStreamContent":false,"historyCompact":"on","toolLoopLimit":7}`))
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
	if currentConfig.ToolsThinking == nil || *currentConfig.ToolsThinking != "off" {
		t.Fatalf("API toolsThinking = %v, want off", currentConfig.ToolsThinking)
	}
	if currentConfig.ToolsStreamContent == nil || *currentConfig.ToolsStreamContent {
		t.Fatalf("API toolsStreamContent = %v, want false", currentConfig.ToolsStreamContent)
	}
	if currentConfig.HistoryCompact == nil || *currentConfig.HistoryCompact != "on" {
		t.Fatalf("API historyCompact = %v, want on", currentConfig.HistoryCompact)
	}
	if currentConfig.ToolLoopLimit == nil || *currentConfig.ToolLoopLimit != 7 {
		t.Fatalf("API toolLoopLimit = %v, want 7", currentConfig.ToolLoopLimit)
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
	for _, key := range []string{"toolsThinking", "toolsStreamContent", "historyCompact", "toolLoopLimit"} {
		if _, ok := overrides[key]; !ok {
			t.Fatalf("runtime override %s not persisted: %s", key, raw)
		}
	}
}
