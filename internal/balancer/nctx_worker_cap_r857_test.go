// nctx_worker_cap_r857_test.go — R857 (2026-12-04): заявка выше потолка окна
// воркера (CPPWORKER_MAX_N_CTX) урезается, а не превращается в перезагрузку.
//
// Живой дефект: Cline прислал num_ctx=65356, балансер планировал reload до
// 65536 и ждал 85 с, воркер применил 32768 (already_loaded), и запрос всё
// равно получил 413 (промпт 32751 + минимальный вывод 512 > 32768).
package balancer

import (
	"strings"
	"testing"
)

// TestR857_DecidePreflight_ClampsRequestToWorkerCap — клиент просит больше
// потолка, но загруженное окно уже равно потолку: рост не нужен, reload не
// запускается (запрос обслуживается загруженным окном; если промпт не влезает,
// воркер ответит 413 сам, без unload+load).
func TestR857_DecidePreflight_ClampsRequestToWorkerCap(t *testing.T) {
	meta := &RequestMeta{
		RequestedNCtxOverride: 65536,
		EstimatedPromptTokens: 100,
		RequestedNPredict:     256,
	}
	state := &NCtxBackendState{
		BackendID:       "cppworker-1",
		CurrentNCtx:     32768,
		WorkerMaxNCtx:   32768,
		MaxVRAMNCtx:     32105,
		ModelMaxContext: 131072,
	}
	res := DecidePreflight(meta, state, DefaultNCtxReloadConfig())
	if res.Decision != PreflightNoOp {
		t.Fatalf("R857: ожидался NoOp (загруженное окно = потолок воркера), got %v (target=%d, reject=%s)",
			res.Decision, res.TargetNCtx, res.RejectBody)
	}
}

// TestR857_DecidePreflight_GrowsOnlyToWorkerCap — загруженное окно меньше
// потолка: растим до потолка, а не до num_ctx клиента.
func TestR857_DecidePreflight_GrowsOnlyToWorkerCap(t *testing.T) {
	meta := &RequestMeta{
		RequestedNCtxOverride: 65536,
		EstimatedPromptTokens: 100,
		RequestedNPredict:     256,
	}
	state := &NCtxBackendState{
		BackendID:       "cppworker-1",
		CurrentNCtx:     16384,
		WorkerMaxNCtx:   32768,
		MaxVRAMNCtx:     32105,
		ModelMaxContext: 131072,
	}
	res := DecidePreflight(meta, state, DefaultNCtxReloadConfig())
	if res.Decision != PreflightReload {
		t.Fatalf("R857: ожидался Reload до потолка, got %v (reject=%s)", res.Decision, res.RejectBody)
	}
	if res.TargetNCtx != 32768 {
		t.Fatalf("R857: target = %d, want 32768 (потолок воркера, не num_ctx клиента)", res.TargetNCtx)
	}
}

// TestR857_DecidePreflight_NoCapKeepsOldBehavior — поллер ещё не видел потолок
// (WorkerMaxNCtx=0): прежнее поведение, рост до заявленного окна. Потолок
// выяснится по факту загрузки и запомнится R856.
func TestR857_DecidePreflight_NoCapKeepsOldBehavior(t *testing.T) {
	meta := &RequestMeta{
		RequestedNCtxOverride: 65536,
		EstimatedPromptTokens: 100,
		RequestedNPredict:     256,
	}
	state := &NCtxBackendState{
		BackendID:       "cppworker-1",
		CurrentNCtx:     16384,
		MaxVRAMNCtx:     65536,
		ModelMaxContext: 131072,
	}
	res := DecidePreflight(meta, state, DefaultNCtxReloadConfig())
	if res.Decision != PreflightReload {
		t.Fatalf("R857: без потолка ожидался Reload, got %v", res.Decision)
	}
	if res.TargetNCtx != 65536 {
		t.Fatalf("R857: target = %d, want 65536 (прежнее поведение)", res.TargetNCtx)
	}
}

// TestR857_ClampRequestBody — тело запроса тоже приводится к потолку: иначе
// воркер на инференсе видит num_ctx=65536 при загруженных 32768 и запускает
// AutoTuneNCtx, обрывая ход (живой `empty_upstream_stream`).
func TestR857_ClampRequestBody(t *testing.T) {
	p := &Proxy{}
	meta := &RequestMeta{ModelName: "m", RequestedNCtxOverride: 65536}
	body := []byte(`{"model":"m","options":{"num_ctx":65536},"messages":[]}`)
	out := p.clampRequestBodyToWorkerCapR857(body, "b1", meta, 32768)
	if strings.Contains(string(out), "65536") {
		t.Fatalf("R857: в теле остался num_ctx=65536: %s", out)
	}
	if !strings.Contains(string(out), "32768") {
		t.Fatalf("R857: в теле нет num_ctx=32768: %s", out)
	}
	if meta.RequestedNCtxOverride != 32768 {
		t.Fatalf("R857: meta.RequestedNCtxOverride = %d, want 32768", meta.RequestedNCtxOverride)
	}
}

// TestR857_ClampRequestBody_NoCap — без потолка/без num_ctx тело не меняется.
func TestR857_ClampRequestBody_NoCap(t *testing.T) {
	p := &Proxy{}
	body := []byte(`{"model":"m","options":{"num_ctx":65536}}`)
	meta := &RequestMeta{RequestedNCtxOverride: 65536}
	if got := p.clampRequestBodyToWorkerCapR857(body, "b1", meta, 0); string(got) != string(body) {
		t.Fatalf("R857: тело изменено без потолка: %s", got)
	}
	if meta.RequestedNCtxOverride != 65536 {
		t.Fatalf("R857: meta изменена без потолка: %d", meta.RequestedNCtxOverride)
	}
}
