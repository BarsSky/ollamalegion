// nctx_worker_cap_r857.go — R857 (2026-12-04): жёсткий потолок окна воркера
// (CPPWORKER_MAX_N_CTX) как вход решения балансера.
//
// ЗАЧЕМ. R833 ввёл на воркере потолок окна: загрузка выше него не поднимает
// частичный offload, а просто урезает окно. Балансер об этом не знал и
// планировал рост до num_ctx клиента. Живой факт: Cline просит 65356, воркер
// применяет 32768; балансер ждёт 85 с полной перезагрузки 5.38 ГиБ, получает
// already_loaded, и запрос всё равно получает 413, потому что промпт 32751 +
// минимальный вывод 512 не влезает в 32768.
//
// ЧТО ЗДЕСЬ. Один геттер: потолок из /api/models (поллер кладёт его в
// LlamaCppMetrics.MaxNCtx). 0 = поллер ещё не видел воркер или потолок не задан;
// тогда решения работают по прежним правилам (reload, R856 запомнит факт).
package balancer

import "ollama-loadbalancer/pkg/logger"

// workerMaxNCtxFor — потолок окна воркера из последнего опроса /api/models.
// 0 = неизвестен (не путать с «потолка нет» — при 0 решает прежняя логика).
func (p *Proxy) workerMaxNCtxFor(backendID string) int {
	if p == nil || backendID == "" {
		return 0
	}
	mm := p.GetMetricsManager()
	if mm == nil {
		return 0
	}
	lm, ok := mm.SnapshotLlamaCppMetrics(backendID)
	if !ok || lm == nil {
		return 0
	}
	return lm.MaxNCtx
}

// clampRequestBodyToWorkerCapR857 — привести num_ctx в теле запроса к потолку
// воркера ДО проксирования.
//
// ЗАЧЕМ. Preflight уже решает по потолку, но тело запроса уходит в воркер
// отдельно. Живой дефект: клиент прислал num_ctx=65536, модель загружена на
// 32768, preflight дал NoOp (R857), а cppworker на инференсе увидел 65536 и
// запустил AutoTuneNCtx: `requested_n_ctx=65536` → abort активного запроса →
// клиент получил `empty_upstream_stream` вместо ответа. Приведение тела
// оставляет запрос в РЕАЛЬНО загруженном окне: короткий промпт обслуживается,
// длинный получает честный 413 от воркера.
//
// Возвращает исходное тело, если потолок неизвестен, num_ctx не задан или
// тело не удалось разобрать: молча менять запрос нельзя.
func (p *Proxy) clampRequestBodyToWorkerCapR857(body []byte, backendID string, meta *RequestMeta, ceiling int) []byte {
	if p == nil || meta == nil || len(body) == 0 || ceiling <= 0 {
		return body
	}
	if meta.RequestedNCtxOverride <= 0 || meta.RequestedNCtxOverride <= ceiling {
		return body
	}
	patched := patchNumCtxInBody(body, ceiling)
	if patched == nil {
		return body
	}
	logger.Get().Infow("R857: num_ctx в теле запроса приведён к потолку воркера",
		"backend", backendID,
		"model", meta.ModelName,
		"requested_per_client", meta.RequestedNCtxOverride,
		"worker_max_n_ctx", ceiling,
		"why", "иначе воркер на инференсе запускает свой auto-tune и обрывает ход вместо ответа в загруженном окне")
	meta.RequestedNCtxOverride = ceiling
	return patched
}
