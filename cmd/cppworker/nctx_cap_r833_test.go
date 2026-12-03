// nctx_cap_r833_test.go — R833 (2026-12-03): потолок окна загрузки.
//
// Числа — из живого замера стенда 8 ГБ (см. шапку nctx_cap_r833.go):
// 65536 → 30/34 слоёв и 169 с до первого контента; 32768 → 34/34 и 5.8 с.
package main

import (
	"os"
	"strings"
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
)

// Потолок применён к суммарному окну.
func TestR833_ContextSizeCapped(t *testing.T) {
	t.Setenv("CPPWORKER_MAX_N_CTX", "32768")
	opts := &cppbackend.LoadModelOpts{ContextSize: 65356}
	requested, capped := applyNCtxCapR833(opts, "qwen")
	if !capped || opts.ContextSize != 32768 || requested != 65356 {
		t.Fatalf("capped=%v ctx=%d requested=%d, ожидалось 32768 из 65356", capped, opts.ContextSize, requested)
	}
}

// Окно «на клиента» важнее суммарного: режем его.
func TestR833_ContextPerSeqCapped(t *testing.T) {
	t.Setenv("CPPWORKER_MAX_N_CTX", "32768")
	opts := &cppbackend.LoadModelOpts{ContextPerSeq: 65536, ContextSize: 0}
	requested, capped := applyNCtxCapR833(opts, "qwen")
	if !capped || opts.ContextPerSeq != 32768 || requested != 65536 {
		t.Fatalf("capped=%v perSeq=%d requested=%d", capped, opts.ContextPerSeq, requested)
	}
}

// Окно ниже потолка не трогаем.
func TestR833_BelowCapUnchanged(t *testing.T) {
	t.Setenv("CPPWORKER_MAX_N_CTX", "32768")
	opts := &cppbackend.LoadModelOpts{ContextSize: 16384}
	if _, capped := applyNCtxCapR833(opts, "qwen"); capped || opts.ContextSize != 16384 {
		t.Fatalf("окно ниже потолка изменено: capped=%v ctx=%d", capped, opts.ContextSize)
	}
}

// Рубильник: пусто / 0 / мусор = без потолка (прежнее поведение).
func TestR833_CapDisabled(t *testing.T) {
	for _, v := range []string{"", "0", "-1", "abc"} {
		t.Setenv("CPPWORKER_MAX_N_CTX", v)
		opts := &cppbackend.LoadModelOpts{ContextSize: 65356}
		if _, capped := applyNCtxCapR833(opts, "qwen"); capped || opts.ContextSize != 65356 {
			t.Fatalf("значение %q выключило не потолок: capped=%v ctx=%d", v, capped, opts.ContextSize)
		}
	}
}

// nil-опции не паникуют (auto-load без параметров).
func TestR833_NilOptsSafe(t *testing.T) {
	t.Setenv("CPPWORKER_MAX_N_CTX", "32768")
	if _, capped := applyNCtxCapR833(nil, "qwen"); capped {
		t.Fatal("nil-опции дали capped")
	}
}

// Проводка: потолок применяется ДО гейта R522 во всех трёх точках загрузки
// (load / reload / load-with-params). Порядок важен: гейт обязан проверять то
// окно, которое реально уйдёт в llama.cpp.
func TestR833_WiringBeforeGate(t *testing.T) {
	for _, file := range []string{"handlers_model.go", "handlers_model_load_params.go"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("чтение %s: %v", file, err)
		}
		src := string(raw)
		count := strings.Count(src, "applyNCtxCapR833(&opts,")
		if file == "handlers_model.go" && count < 2 {
			t.Fatalf("%s: вызовов %d, ожидалось 2 (load + reload)", file, count)
		}
		if count == 0 {
			t.Fatalf("%s: потолок не применён", file)
		}
		capIdx := strings.Index(src, "applyNCtxCapR833(&opts,")
		gateIdx := strings.Index(src, "loadWindowForGate(opts)")
		if capIdx < 0 || gateIdx < 0 || capIdx > gateIdx {
			t.Fatalf("%s: потолок стоит ПОСЛЕ гейта R522", file)
		}
	}
}
