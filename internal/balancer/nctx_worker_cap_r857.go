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
