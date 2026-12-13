//go:build llama_stub

// temperature_path_native_r891_test.go — R891 (2026-12-12): проверка того,
// доходит ли temperature=0 из Cline до нативного /api/chat.
//
// ЖИВОЙ ЗАПРОС Cline (сохранён): верхнего поля temperature НЕТ, в options
// лежит "temperature":0. Нативный путь (/api/chat) не применяет
// applyToolFollowupDeterminism и в normalizeGenerateRequest трактует
// options.temperature=0 как «не задано» → действует default 0.7. Это
// единственный тест, который фиксирует текущее (дефектное) поведение, чтобы
// решение не потерялось.
package main

import (
	"testing"

	"ollama-loadbalancer/c/bridge"
)

func TestR891_ClineOptionsZeroTemperatureFallsBackToDefault(t *testing.T) {
	// Cline шлёт именно options.temperature=0, top-level поля нет.
	req := generateRequest{
		Model:   "m",
		Stream:  true,
		Options: generateOptions{Temperature: 0},
	}
	normalizeGenerateRequest(&req)
	if req.Temperature != nil {
		t.Fatalf("normalize заполнил Temperature из options=0: %v", *req.Temperature)
	}
	params := buildGenerationParams(req)
	def := bridge.DefaultGenerationParams()
	if params.Temperature != def.Temperature {
		t.Fatalf("текущее поведение изменилось: temperature=%v, default=%v; "+
			"тест фиксирует дефект «Cline options.temperature=0 не доходит как greedy»",
			params.Temperature, def.Temperature)
	}
	if def.Temperature == 0 {
		t.Fatal("default temperature неожиданно 0 — тест больше не про дефект")
	}
}

func TestR891_ExplicitTopLevelZeroIsGreedy(t *testing.T) {
	zero := 0.0
	req := generateRequest{
		Model:       "m",
		Stream:      true,
		Temperature: &zero,
		Options:     generateOptions{Temperature: 0.9},
	}
	normalizeGenerateRequest(&req)
	if req.Temperature == nil || *req.Temperature != 0 {
		t.Fatalf("explicit top-level 0 потерян: %v", req.Temperature)
	}
	params := buildGenerationParams(req)
	if params.Temperature != 0 {
		t.Fatalf("temperature=%v, want 0 (greedy)", params.Temperature)
	}
}
