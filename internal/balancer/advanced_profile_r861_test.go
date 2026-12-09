// advanced_profile_r861_test.go — R861 (2026-12-07).
//
// Расширенные параметры llama.cpp (n_ubatch, load_mode, kv_unified, rope/yarn…)
// идут по цепочке профиль модели → applyProfileLoadParams → тело
// POST /api/models/load* → cppworker → bridge.ModelConfig. Тест держит именно
// те звенья, которые раньше терялись молча:
//
//  1. профиль с advanced применяется при обычной (авто)загрузке, а не только
//     через .../model-profiles/{name}/apply;
//  2. явные параметры запроса важнее профиля;
//  3. невалидное значение — отказ (ValidateProfile), а не тихая загрузка с
//     дефолтом;
//  4. в тело уходит объект `advanced` (контракт ключей — в
//     load_body_contract_r83_test.go).
package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func advIntPtr(v int) *int       { return &v }
func advStrPtr(v string) *string { return &v }
func advBoolPtr(v bool) *bool    { return &v }

// TestR861_ProfileAdvancedAppliedToLoadRequest — профиль без явного запроса
// отдаёт advanced в запрос загрузки.
func TestR861_ProfileAdvancedAppliedToLoadRequest(t *testing.T) {
	prof := types.LlamaCppModelProfile{
		Advanced: &types.LlamaAdvanced{
			NUbatch:   advIntPtr(256),
			LoadMode:  advStrPtr("mmap"),
			KVUnified: advBoolPtr(false),
		},
	}
	req := ModelOpRequest{ModelName: "qwen4-test"}
	applyProfileLoadParams(&req, prof)

	if req.Advanced == nil {
		t.Fatal("advanced профиля не доехал до запроса загрузки")
	}
	if req.Advanced.NUbatch == nil || *req.Advanced.NUbatch != 256 {
		t.Fatalf("n_ubatch = %#v, want 256", req.Advanced.NUbatch)
	}
	if req.Advanced.LoadMode == nil || *req.Advanced.LoadMode != "mmap" {
		t.Fatalf("load_mode = %#v, want mmap", req.Advanced.LoadMode)
	}
	if req.Advanced.KVUnified == nil || *req.Advanced.KVUnified {
		t.Fatalf("kv_unified = %#v, want false", req.Advanced.KVUnified)
	}
}

// TestR861_RequestAdvancedWinsOverProfile — явный запрос (WebUI/API) важнее
// профиля; при этом профиль не мутируется.
func TestR861_RequestAdvancedWinsOverProfile(t *testing.T) {
	prof := types.LlamaCppModelProfile{
		Advanced: &types.LlamaAdvanced{NUbatch: advIntPtr(256)},
	}
	req := ModelOpRequest{
		ModelName: "m",
		Advanced:  &types.LlamaAdvanced{NUbatch: advIntPtr(512)},
	}
	applyProfileLoadParams(&req, prof)
	if req.Advanced.NUbatch == nil || *req.Advanced.NUbatch != 512 {
		t.Fatalf("ожидался n_ubatch=512 из запроса, got %#v", req.Advanced.NUbatch)
	}
	if *prof.Advanced.NUbatch != 256 {
		t.Fatalf("профиль мутирован: %d", *prof.Advanced.NUbatch)
	}
}

// TestR861_EmptyProfileAdvancedDoesNotLeakIntoRequest — профиль без advanced
// (типичный случай) не должен добавлять пустой объект в тело загрузки.
func TestR861_EmptyProfileAdvancedDoesNotLeakIntoRequest(t *testing.T) {
	req := ModelOpRequest{ModelName: "m"}
	applyProfileLoadParams(&req, types.LlamaCppModelProfile{ContextLength: 8192})
	if req.Advanced != nil {
		t.Fatalf("advanced появился из пустого профиля: %#v", req.Advanced)
	}
	body := buildLlamaCppLoadBody(req, nil, nil, false)
	if _, ok := body["advanced"]; ok {
		t.Fatalf("пустой advanced не должен уходить в тело: %v", body)
	}
}

// TestR861_ValidateProfileRejectsBadAdvanced — ошибка сохранения профиля лучше
// отказа загрузки: оператор видит проблему сразу.
func TestR861_ValidateProfileRejectsBadAdvanced(t *testing.T) {
	cases := []struct {
		name string
		adv  *types.LlamaAdvanced
	}{
		{"n_ubatch=0", &types.LlamaAdvanced{NUbatch: advIntPtr(0)}},
		{"load_mode=bogus", &types.LlamaAdvanced{LoadMode: advStrPtr("bogus")}},
		{"rope_scaling=bogus", &types.LlamaAdvanced{RopeScaling: advStrPtr("bogus")}},
		{"pooling=bogus", &types.LlamaAdvanced{PoolingType: advStrPtr("bogus")}},
		{"ctx_type=bogus", &types.LlamaAdvanced{CtxType: advStrPtr("bogus")}},
	}
	for _, tc := range cases {
		if err := ValidateProfile(types.LlamaCppModelProfile{Advanced: tc.adv}); err == nil {
			t.Fatalf("%s: ValidateProfile вернул nil, ожидалась ошибка", tc.name)
		}
	}
	if err := ValidateProfile(types.LlamaCppModelProfile{Advanced: &types.LlamaAdvanced{
		NUbatch: advIntPtr(512), LoadMode: advStrPtr("mmap_mlock"), RopeScaling: advStrPtr("yarn"),
		PoolingType: advStrPtr("mean"), CtxType: advStrPtr("default"),
	}}); err != nil {
		t.Fatalf("валидный advanced отвергнут: %v", err)
	}
}

// TestR861_LoadBodyCarriesAdvancedObject — в теле загрузки advanced едет
// объектом (cppworker декодирует его в types.LlamaAdvanced), а не строкой.
func TestR861_LoadBodyCarriesAdvancedObject(t *testing.T) {
	req := ModelOpRequest{ModelName: "m", Advanced: &types.LlamaAdvanced{NUbatch: advIntPtr(512)}}
	body := buildLlamaCppLoadBody(req, nil, nil, false)
	adv, ok := body["advanced"]
	if !ok {
		t.Fatalf("advanced отсутствует в теле: %v", body)
	}
	typed, ok := adv.(*types.LlamaAdvanced)
	if !ok {
		t.Fatalf("advanced = %T, want *types.LlamaAdvanced", adv)
	}
	if typed.NUbatch == nil || *typed.NUbatch != 512 {
		t.Fatalf("n_ubatch = %#v", typed.NUbatch)
	}
}
