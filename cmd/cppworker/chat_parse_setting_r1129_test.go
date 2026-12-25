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
	defaultPredict := 12000
	minPredict := 2048
	fallback := false
	maxPredict := 32768
	tokenBudget := 512
	maxCtx := 65536
	budgetMessage := "custom budget hint"
	currentConfig = &cppbackend.Config{
		ToolsThinking:                    &modeOn,
		ToolsStreamContent:               &off,
		HistoryCompact:                   &modeOff,
		ToolLoopLimit:                    &limit,
		DefaultNPredictReasoning:         &defaultPredict,
		ReasoningMinNPredict:             &minPredict,
		ReasoningFallbackWithoutThinking: &fallback,
		MaxNPredict:                      &maxPredict,
		ReasoningTokenBudget:             &tokenBudget,
		MaxNCtx:                          &maxCtx,
		ReasoningBudgetMessage:           &budgetMessage,
	}
	t.Setenv("CPPWORKER_TOOLS_THINKING", "off")
	t.Setenv("CPPWORKER_TOOLS_STREAM_CONTENT", "true")
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "on")
	t.Setenv("CPPWORKER_TOOL_LOOP_LIMIT", "1")
	t.Setenv("CPPWORKER_DEFAULT_N_PREDICT_REASONING", "16384")
	t.Setenv("CPPWORKER_REASONING_MIN_N_PREDICT", "4096")
	t.Setenv("CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING", "1")
	t.Setenv("CPPWORKER_MAX_N_PREDICT", "16384")
	t.Setenv("CPPWORKER_REASONING_TOKEN_BUDGET", "64")
	t.Setenv("CPPWORKER_MAX_N_CTX", "32768")
	t.Setenv("CPPWORKER_REASONING_BUDGET_MESSAGE", "env hint")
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
	if got := ResolveNPredict(0, "qwen3.5-72b"); got != 12000 {
		t.Fatalf("ResolveNPredict override = %d, want 12000", got)
	}
	if view := outputBudgetViewR465(); view["reasoningDefault"] != 12000 || view["reasoningDefaultSource"] != "config" {
		t.Fatalf("outputBudget view = %v/%v, want 12000/config", view["reasoningDefault"], view["reasoningDefaultSource"])
	}
	if got := reasoningMinNPredictR783(); got != 2048 {
		t.Fatalf("reasoningMinNPredict override = %d, want 2048", got)
	}
	if reasoningFallbackWithoutThinkingR783() {
		t.Fatal("reasoningFallbackWithoutThinking=false must win over env")
	}
	if got := maxNPredictCeilingR463(); got != 32768 {
		t.Fatalf("maxNPredict override = %d, want 32768", got)
	}
	if got := reasoningBudgetEnvR784(); got != 512 {
		t.Fatalf("reasoningTokenBudget override = %d, want 512", got)
	}
	if got := maxNCtxCapR833(); got != 65536 {
		t.Fatalf("maxNCtx override = %d, want 65536", got)
	}
	if got := reasoningBudgetMessageR784(); got != "custom budget hint" {
		t.Fatalf("reasoningBudgetMessage override = %q", got)
	}
}

func TestR1129_ChatParseEnabledRuntimeOverride(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CPPWORKER_CONFIG_DIR", dir)
	path := filepath.Join(dir, "cppworker-runtime-overrides.json")
	if err := os.WriteFile(path, []byte(`{"chatParseEnabled":false,"toolsThinking":"off","toolsStreamContent":false,"historyCompact":"on","toolLoopLimit":9,"defaultNPredictReasoning":12000,"reasoningMinNPredict":2048,"reasoningFallbackWithoutThinking":false,"maxNPredict":24576,"reasoningTokenBudget":256,"maxNCtx":65536,"reasoningBudgetMessage":"runtime hint","enableMoECache":true,"enableNCPUMoe":true,"enableMTP":true,"operatorLoadShadow":true}`), 0o600); err != nil {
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
	if cfg.DefaultNPredictReasoning == nil || *cfg.DefaultNPredictReasoning != 12000 {
		t.Fatalf("runtime override defaultNPredictReasoning = %v, want 12000", cfg.DefaultNPredictReasoning)
	}
	if cfg.ReasoningMinNPredict == nil || *cfg.ReasoningMinNPredict != 2048 {
		t.Fatalf("runtime override reasoningMinNPredict = %v, want 2048", cfg.ReasoningMinNPredict)
	}
	if cfg.ReasoningFallbackWithoutThinking == nil || *cfg.ReasoningFallbackWithoutThinking {
		t.Fatalf("runtime override reasoningFallbackWithoutThinking = %v, want false", cfg.ReasoningFallbackWithoutThinking)
	}
	if cfg.MaxNPredict == nil || *cfg.MaxNPredict != 24576 {
		t.Fatalf("runtime override maxNPredict = %v, want 24576", cfg.MaxNPredict)
	}
	if cfg.ReasoningTokenBudget == nil || *cfg.ReasoningTokenBudget != 256 {
		t.Fatalf("runtime override reasoningTokenBudget = %v, want 256", cfg.ReasoningTokenBudget)
	}
	if cfg.MaxNCtx == nil || *cfg.MaxNCtx != 65536 {
		t.Fatalf("runtime override maxNCtx = %v, want 65536", cfg.MaxNCtx)
	}
	if cfg.ReasoningBudgetMessage == nil || *cfg.ReasoningBudgetMessage != "runtime hint" {
		t.Fatalf("runtime override reasoningBudgetMessage = %v", cfg.ReasoningBudgetMessage)
	}
	if !cfg.EnableMoECache || !cfg.EnableNCPUMoe || !cfg.EnableMTP || !cfg.OperatorLoadShadow {
		t.Fatalf("runtime override gates = %v/%v/%v/%v, want all true",
			cfg.EnableMoECache, cfg.EnableNCPUMoe, cfg.EnableMTP, cfg.OperatorLoadShadow)
	}
	for _, key := range []string{"chatParseEnabled", "toolsThinking", "toolsStreamContent", "historyCompact", "toolLoopLimit", "defaultNPredictReasoning", "reasoningMinNPredict", "reasoningFallbackWithoutThinking", "maxNPredict", "reasoningTokenBudget", "maxNCtx", "reasoningBudgetMessage", "enableMoECache", "enableNCPUMoe", "enableMTP", "operatorLoadShadow"} {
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
		strings.NewReader(`{"chatParseEnabled":false,"toolsThinking":"off","toolsStreamContent":false,"historyCompact":"on","toolLoopLimit":7,"defaultNPredictReasoning":12000,"reasoningMinNPredict":2048,"reasoningFallbackWithoutThinking":false,"maxNPredict":32768,"reasoningTokenBudget":512,"maxNCtx":65536,"reasoningBudgetMessage":"api hint","enableMoECache":true,"enableNCPUMoe":true,"enableMTP":false,"operatorLoadShadow":true}`))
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
	if currentConfig.DefaultNPredictReasoning == nil || *currentConfig.DefaultNPredictReasoning != 12000 {
		t.Fatalf("API defaultNPredictReasoning = %v, want 12000", currentConfig.DefaultNPredictReasoning)
	}
	if currentConfig.ReasoningMinNPredict == nil || *currentConfig.ReasoningMinNPredict != 2048 {
		t.Fatalf("API reasoningMinNPredict = %v, want 2048", currentConfig.ReasoningMinNPredict)
	}
	if currentConfig.ReasoningFallbackWithoutThinking == nil || *currentConfig.ReasoningFallbackWithoutThinking {
		t.Fatalf("API reasoningFallbackWithoutThinking = %v, want false", currentConfig.ReasoningFallbackWithoutThinking)
	}
	if currentConfig.MaxNPredict == nil || *currentConfig.MaxNPredict != 32768 {
		t.Fatalf("API maxNPredict = %v, want 32768", currentConfig.MaxNPredict)
	}
	if currentConfig.ReasoningTokenBudget == nil || *currentConfig.ReasoningTokenBudget != 512 {
		t.Fatalf("API reasoningTokenBudget = %v, want 512", currentConfig.ReasoningTokenBudget)
	}
	if currentConfig.MaxNCtx == nil || *currentConfig.MaxNCtx != 65536 {
		t.Fatalf("API maxNCtx = %v, want 65536", currentConfig.MaxNCtx)
	}
	if currentConfig.ReasoningBudgetMessage == nil || *currentConfig.ReasoningBudgetMessage != "api hint" {
		t.Fatalf("API reasoningBudgetMessage = %v", currentConfig.ReasoningBudgetMessage)
	}
	if !currentConfig.EnableMoECache || !currentConfig.EnableNCPUMoe || currentConfig.EnableMTP || !currentConfig.OperatorLoadShadow {
		t.Fatalf("API feature gates = %v/%v/%v/%v, want true/true/false/true",
			currentConfig.EnableMoECache, currentConfig.EnableNCPUMoe, currentConfig.EnableMTP, currentConfig.OperatorLoadShadow)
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
	for _, key := range []string{"toolsThinking", "toolsStreamContent", "historyCompact", "toolLoopLimit", "defaultNPredictReasoning", "reasoningMinNPredict", "reasoningFallbackWithoutThinking", "maxNPredict", "reasoningTokenBudget", "maxNCtx", "reasoningBudgetMessage", "enableMoECache", "enableNCPUMoe", "enableMTP", "operatorLoadShadow"} {
		if _, ok := overrides[key]; !ok {
			t.Fatalf("runtime override %s not persisted: %s", key, raw)
		}
	}
}
