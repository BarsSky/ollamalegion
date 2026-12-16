package main

import "net/http"

// handleListModels ? GET /api/models.
//
// Расширен 2026-06-26: теперь возвращает top-level поля с лимитами VRAM/RAM
// и max n_ctx для балансировщика (preflight_nctx). До этой фичи балансер
// видел max_vram_n_ctx=0 и model_max_context=0 для всех моделей
// (env_log.txt строки 121, 133) и не мог расчитать целевой n_ctx.
//
// Лимиты считаются для первой загруженной модели. Если моделей несколько,
// берём минимальный MaxVRAMNCtx (т.к. лимиты VRAM делятся между моделями).
// Если моделей нет — лимиты возвращаются для дефолтной модели из ModelManager.
//
// NB: эти поля — ресурсы cppworker'а, а не конкретной модели. Для каждой
// модели балансер может запросить /api/v1/cluster/models/{name}/reload с
// явным contextSize — в этом случае он сам подберёт n_ctx.
func handleGetModel(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "name query parameter is required")
		return
	}
	model, err := backend.GetModel(name)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, model)
}
