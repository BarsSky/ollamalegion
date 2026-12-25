// client_window_r858_test.go — R858: окно клиента отдельно от загруженного и
// максимального окна модели.
package balancer

import (
	"encoding/json"
	"strings"
	"testing"
)

func clientWindowStateR858(loadedPerSeq, loadedTotal int, slots int) *NCtxBackendState {
	return &NCtxBackendState{
		BackendID:            "b1",
		CurrentNCtx:          loadedTotal,
		CurrentContextPerSeq: loadedPerSeq,
		CurrentSlots:         slots,
		ModelMaxContext:      262144,
		PhysicalMaxContext:   262144,
		MaxVRAMNCtx:          205402,
	}
}

func clientWindowMetaR858(requested, prompt int) *RequestMeta {
	return &RequestMeta{
		ModelName:             "Qwen3.8-27B-UD-Q4_K_M",
		RequestedNCtxOverride: requested,
		EstimatedPromptTokens: prompt,
		RequestedNPredict:     8,
		PromptTokensSource:    "tokenizer",
	}
}

// TestR858_LoadedLarger_PromptFitsClientWindow — модель загружена на 131072,
// клиент заявил 65356, промпт 60000: reload не нужен, заявка клиента остаётся
// действующим окном, физические 131072 — только capacity.
func TestR858_LoadedLarger_PromptFitsClientWindow(t *testing.T) {
	meta := clientWindowMetaR858(65356, 60000)
	state := clientWindowStateR858(131072, 131072, 1)
	res := DecidePreflight(meta, state, DefaultNCtxReloadConfig())
	if res.Decision != PreflightNoOp {
		t.Fatalf("R858: ожидался NoOp (60000 влезает в клиентские 65356), got %v: %s",
			res.Decision, res.RejectBody)
	}
	if meta.ClientWindowNCtx != 65356 {
		t.Fatalf("R858: ClientWindowNCtx = %d, want 65356", meta.ClientWindowNCtx)
	}
}

// TestR858_LoadedLarger_PromptExceedsClientWindow — 70000 не влезает в 65356,
// хотя физически влезает в 131072. Отказ обязан быть на границе клиента, а не
// на 131072 и не под кодом «окно не заявлено».
func TestR858_LoadedLarger_PromptExceedsClientWindow(t *testing.T) {
	meta := clientWindowMetaR858(65356, 70000)
	state := clientWindowStateR858(131072, 131072, 1)
	res := DecidePreflight(meta, state, DefaultNCtxReloadConfig())
	if res.Decision != PreflightReject {
		t.Fatalf("R858: ожидался 413, got %v", res.Decision)
	}
	if res.RejectStatus != 413 {
		t.Fatalf("R858: status = %d, want 413", res.RejectStatus)
	}
	var body map[string]interface{}
	if err := json.Unmarshal([]byte(res.RejectBody), &body); err != nil {
		t.Fatalf("R858: reject body не JSON: %v", err)
	}
	if got := body["code"]; got != clientContextWindowExceededR858 {
		t.Fatalf("R858: code = %v, want %s (body=%s)", got, clientContextWindowExceededR858, res.RejectBody)
	}
	if msg, _ := body["error"].(string); msg == "" || msg == clientContextWindowExceededR858 ||
		(!strings.Contains(msg, "Окно контекста") && !strings.Contains(msg, "Context window")) {
		t.Fatalf("R858: error = %v, want человекочитаемый текст про окно контекста (body=%s)", body["error"], res.RejectBody)
	}
	if got := int(body["requested_n_ctx"].(float64)); got != 65356 {
		t.Fatalf("R858: requested_n_ctx = %d, want 65356", got)
	}
	if got := int(body["loaded_window_tokens"].(float64)); got != 131072 {
		t.Fatalf("R858: loaded_window_tokens = %d, want 131072", got)
	}
	if got := int(body["model_max_context"].(float64)); got != 262144 {
		t.Fatalf("R858: model_max_context = %d, want 262144", got)
	}
}

// TestR858_LoadedSmaller_GrowsToClientWindow — модель загружена на 32768,
// клиент просит 65356: это обычный рост до заявленного окна.
func TestR858_LoadedSmaller_GrowsToClientWindow(t *testing.T) {
	meta := clientWindowMetaR858(65356, 10000)
	state := clientWindowStateR858(32768, 32768, 1)
	res := DecidePreflight(meta, state, DefaultNCtxReloadConfig())
	if res.Decision != PreflightReload {
		t.Fatalf("R858: ожидался Reload до 65356, got %v: %s", res.Decision, res.RejectBody)
	}
	if res.TargetNCtx != 65356 {
		t.Fatalf("R858: TargetNCtx = %d, want 65356", res.TargetNCtx)
	}
}

// TestR858_NoPreloadedModel_NoReject — модели ещё нет: Decision NoOp, грузит
// воркер окном клиента; preflight не должен отказывать только из-за CurrentNCtx=0.
func TestR858_NoPreloadedModel_NoReject(t *testing.T) {
	meta := clientWindowMetaR858(65356, 10000)
	state := &NCtxBackendState{
		BackendID:          "b1",
		ModelMaxContext:    262144,
		PhysicalMaxContext: 262144,
	}
	res := DecidePreflight(meta, state, DefaultNCtxReloadConfig())
	if res.Decision != PreflightNoOp {
		t.Fatalf("R858: без загруженной модели ожидался NoOp (load by client window), got %v: %s",
			res.Decision, res.RejectBody)
	}
}

// TestR858_NoClientWindow_UsesLoaded — клиент не заявил окно: действует
// загруженное 131072, отказ только если в него не влезает.
func TestR858_NoClientWindow_UsesLoaded(t *testing.T) {
	meta := clientWindowMetaR858(0, 70000)
	state := clientWindowStateR858(131072, 131072, 1)
	res := DecidePreflight(meta, state, DefaultNCtxReloadConfig())
	if res.Decision != PreflightNoOp {
		t.Fatalf("R858: без num_ctx 70000 должно влезать в 131072, got %v: %s",
			res.Decision, res.RejectBody)
	}
}

// TestR858_Parallel_PerSlotAndTotal — parallel=2, 65536 на слот, клиент просит
// 100000: одна заявка не влезает в слот, нужен рост total до 200000.
func TestR858_Parallel_PerSlotAndTotal(t *testing.T) {
	meta := clientWindowMetaR858(100000, 10000)
	state := clientWindowStateR858(65536, 131072, 2)
	res := DecidePreflight(meta, state, DefaultNCtxReloadConfig())
	if res.Decision != PreflightReload {
		t.Fatalf("R858: parallel=2, 100k на клиента должен требовать роста, got %v: %s",
			res.Decision, res.RejectBody)
	}
	if res.TargetNCtx != 100000 {
		t.Fatalf("R858: TargetNCtx (на клиента) = %d, want 100000", res.TargetNCtx)
	}
}

// TestR858_Parallel_BeyondTotalCeiling — 140000 на клиента при 2 слотах и
// физическом потолке 262144 невыполнимо (280000 total) — отказ.
func TestR858_Parallel_BeyondTotalCeiling(t *testing.T) {
	meta := clientWindowMetaR858(140000, 10000)
	state := clientWindowStateR858(65536, 131072, 2)
	res := DecidePreflight(meta, state, DefaultNCtxReloadConfig())
	if res.Decision != PreflightReject {
		t.Fatalf("R858: 140000×2 > 262144 должен быть отказ, got %v", res.Decision)
	}
}
