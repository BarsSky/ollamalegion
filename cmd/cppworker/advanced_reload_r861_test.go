// advanced_reload_r861_test.go — R861 (2026-12-07).
//
// Reload-путь расширенных параметров llama.cpp. Живой класс дефекта, который
// здесь закрыт: reload ради другого окна (preflight, n_ctx-координатор,
// AutoTune) строит LoadModelOpts заново; при `Advanced: req.Advanced` (как было
// в первой итерации R861) nil из запроса означал «взять дефолты llama.cpp», и
// операторские n_ubatch/load_mode/kv_unified/rope-yarn молча сбрасывались.
package main

import (
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/types"
)

func r861Int(v int) *int {
	return &v
}

func r861Str(v string) *string {
	return &v
}

// TestR861_AdvancedOrCurrent_InheritsWhenRequestSilent — запрос не задал
// advanced → наследуем фактически применённые значения инстанса.
func TestR861_AdvancedOrCurrent_InheritsWhenRequestSilent(t *testing.T) {
	info := &cppbackend.ModelInfo{
		Advanced: &types.LlamaAdvanced{NUbatch: r861Int(256), LoadMode: r861Str("mmap")},
	}
	got := advancedOrCurrent(nil, info)
	if got == nil || got.NUbatch == nil || *got.NUbatch != 256 {
		t.Fatalf("advanced не унаследован: %#v", got)
	}
	// Копия, а не тот же указатель: правка opts не должна менять ModelInfo.
	*got.NUbatch = 512
	if *info.Advanced.NUbatch != 256 {
		t.Fatalf("наследование вернуло алиас на ModelInfo: %d", *info.Advanced.NUbatch)
	}
}

// TestR861_AdvancedOrCurrent_ExplicitEmptyClears — «Применить профиль» с
// профилем без advanced присылает {} — это ЯВНОЕ снятие, а не наследование.
func TestR861_AdvancedOrCurrent_ExplicitEmptyClears(t *testing.T) {
	info := &cppbackend.ModelInfo{
		Advanced: &types.LlamaAdvanced{NUbatch: r861Int(256)},
	}
	if got := advancedOrCurrent(&types.LlamaAdvanced{}, info); got != nil {
		t.Fatalf("{} должен снимать advanced, got %#v", got)
	}
}

// TestR861_AdvancedOrCurrent_RequestWins — явные значения запроса важнее
// фактических у инстанса.
func TestR861_AdvancedOrCurrent_RequestWins(t *testing.T) {
	info := &cppbackend.ModelInfo{
		Advanced: &types.LlamaAdvanced{NUbatch: r861Int(256)},
	}
	req := &types.LlamaAdvanced{NUbatch: r861Int(1024)}
	got := advancedOrCurrent(req, info)
	if got == nil || got.NUbatch == nil || *got.NUbatch != 1024 {
		t.Fatalf("запрос не победил: %#v", got)
	}
}

// TestR861_AdvancedOrCurrent_NothingAnywhere — ни запроса, ни фактических
// настроек → nil (дефолты llama.cpp), без пустого объекта.
func TestR861_AdvancedOrCurrent_NothingAnywhere(t *testing.T) {
	if got := advancedOrCurrent(nil, &cppbackend.ModelInfo{}); got != nil {
		t.Fatalf("ожидался nil, got %#v", got)
	}
	if got := advancedOrCurrent(nil, nil); got != nil {
		t.Fatalf("ожидался nil, got %#v", got)
	}
}
