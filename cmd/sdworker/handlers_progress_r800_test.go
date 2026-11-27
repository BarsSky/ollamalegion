// handlers_progress_r800_test.go — R800 (2026-11-27): «идёт ли загрузка и что
// сломалось» должно быть видно в СПИСКЕ моделей и в /health, а не только в
// отдельном /load/progress, который WebUI начинает опрашивать лишь по кнопке.
//
// Живой дефект: после F5 (или если загрузку запустил другой оператор/балансер)
// страница видела только state=loading; стадии, времени и ошибки движка не было,
// а панель прогресса не поднималась вовсе.
package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"ollama-loadbalancer/internal/sdbackend"
	"ollama-loadbalancer/pkg/types"
)

// TestR800_ListModelsCarriesProgressAndError — список моделей отдаёт снимок
// прогресса и последнюю ошибку движка: по ним UI рисует панель после F5.
func TestR800_ListModelsCarriesProgressAndError(t *testing.T) {
	app, _ := newTestApp(t, map[string]types.ImageModelProfile{"sd15": newTestProfile("sd15", "sd15")})

	// Загрузка «идёт»: ставим стадию тем же трекером, каким её видит /load/progress.
	app.progress.set("loading weights", sdbackend.StateLoading, "sd15", "")

	rec := doJSON(t, app.setupRouter(), http.MethodGet, "/api/image/models", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	prog, ok := resp["load_progress"].(map[string]any)
	if !ok {
		t.Fatalf("нет load_progress в /api/image/models: %v", resp["load_progress"])
	}
	if prog["state"] != sdbackend.StateLoading {
		t.Errorf("load_progress.state = %v, want %q", prog["state"], sdbackend.StateLoading)
	}
	if prog["stage"] != "loading weights" {
		t.Errorf("load_progress.stage = %v, want «loading weights»", prog["stage"])
	}
	if _, has := resp["load_error"]; !has {
		t.Error("нет load_error в /api/image/models — ошибка движка не доедет до UI")
	}
}

// TestR800_HealthCarriesLoadStage — /health тоже называет стадию и время: по нему
// панель теста показывает, что бэкенд занят загрузкой (а не «молчит»).
func TestR800_HealthCarriesLoadStage(t *testing.T) {
	app, _ := newTestApp(t, map[string]types.ImageModelProfile{"sd15": newTestProfile("sd15", "sd15")})
	app.progress.set("spawning", sdbackend.StateLoading, "sd15", "")

	rec := doJSON(t, app.setupRouter(), http.MethodGet, "/health", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if resp["load_stage"] != "spawning" {
		t.Errorf("load_stage = %v, want spawning", resp["load_stage"])
	}
	if _, has := resp["load_elapsed_ms"]; !has {
		t.Error("нет load_elapsed_ms в /health — UI не покажет, сколько уже идёт загрузка")
	}
}
