// background_growth.go — R664 (2026-11-20): рост окна ПО ЗАЯВКЕ КЛИЕНТА, но
// без блокировки его запроса.
//
// ЖИВОЙ ФАКТ (двухузловой стенд). Клиент заявил окно 16384 при загруженных 8192
// и промпте в 15 токенов — балансер перезагружал модель и держал запрос 59.7 с
// (для 27B это минуты), хотя данные влезали в текущее окно с большим запасом.
// Проактивная просьба агента («мне понадобится окно 131072») должна исполняться,
// но её цена — перезагрузка — не должна ложиться на текущий ход клиента.
//
// ПРАВИЛО R664. Если данные влезают в загруженное окно, а клиент заявил больше —
// запрос обслуживается СРАЗУ, а окно поднимается между ходами. Модель
// перезагружается только когда её не читает ни один клиент:
//   - идут активные стримы или идёт ход клиента — рост откладывается (перезагрузка
//     поверх живого ответа оборвала бы его, R271/R292);
//   - уже идёт перезагрузка — второй не запускаем (dedup координатора);
//   - заявленное окно не больше загруженного — расти некуда.
//
// ИСПРАВЛЕНО ПО ЖИВОМУ ПРОГОНУ `balancer:r261120-r679` (2026-11-20). Раньше эта
// функция вызывалась СИНХРОННО из preflight, и проверки занятости были неполны:
// текущий запрос стримом ещё не учтён (beginClientStreamR271 — в транспорте,
// после ответа апстрима), поэтому счётчик показывал 0, и unload+load запускался
// под обслуживаемым запросом. Живая цена: первый байт 46.9 с,
// `load_duration=46.925 s` — при логе «запрос обслуживается сейчас, окно растим в
// фоне». Теперь заявку в очередь ставит growth_deferral.go, а исполняет её ЭТА
// функция — только с завершения хода, когда на бэкенде нет ни одного хода.
//
// ЦЕЛЬ РОСТА — РОВНО ЗАЯВЛЕННОЕ КЛИЕНТОМ ОКНО. Не оценка промпта, не профиль и не
// физический потолок: иначе окно уползало бы к числу, которого клиент не просил.
// Физику проверяет существующий путь перезагрузки (при невозможности он отвечает
// числами), а не этот вызов.
package balancer

import (
	"ollama-loadbalancer/pkg/logger"
)

// triggerBackgroundGrowthR664 — исполнить отложенную заявку на окно,
// заявленное клиентом.
//
// Вызывается ТОЛЬКО из drainDeferredGrowthR664 (growth_deferral.go) — то есть с
// завершения хода клиента. Прямых вызовов из preflight у неё быть не должно:
// именно синхронный вызов из preflight и запускал перезагрузку под текущим
// запросом (живой дефект r679).
func (p *Proxy) triggerBackgroundGrowthR664(e queuedGrowthR664) growthRunR664 {
	if p == nil || e.backendID == "" || e.model == "" || e.target <= 0 {
		return growthNotNeededR664
	}
	if p.manualSlotPlanR1101(e.backendID, e.model) != nil {
		logger.Get().Infow("R1111: фоновый рост окна отменён — действует ручной slotPlan оператора",
			"backend", e.backendID, "model", e.model, "requested_n_ctx", e.target)
		return growthNotNeededR664
	}
	// Выключатель роста окна на стриминге (R385/R472) действует и на отложенное
	// исполнение: оператор выключил рост — значит его нет ни в preflight, ни
	// после хода.
	if e.streaming && !streamGrowthEnabledR385() {
		logger.Get().Infow("R664: отложенный рост отменён — рост окна на стриминге выключен (LB_NCTX_GROW_FOR_STREAM=0)",
			"backend", e.backendID, "model", e.model, "requested_n_ctx", e.target)
		return growthNotNeededR664
	}
	// R856 (2026-12-04): цель выше применённого воркером потолка не planning'ится.
	// Живой факт: клиент заявлял 65356, CPPWORKER_MAX_N_CTX=32768 — каждый ход
	// планировался «рост», воркер отвечал already_loaded. Урезаем цель до
	// потолка; если она не больше загруженного окна — заявка больше не нужна.
	target := e.target
	// R857 (2026-12-04): сначала потолок воркера из /api/models. Он не зависит
	// от того, успел ли балансер выучить потолок по факту загрузки (R856), и
	// действует с первого запроса после старта.
	if cap := p.workerMaxNCtxFor(e.backendID); cap > 0 && target > cap {
		logger.Get().Infow("R857: заявка на рост окна урезана до потолка воркера (CPPWORKER_MAX_N_CTX)",
			"backend", e.backendID, "model", e.model,
			"requested_n_ctx", target, "ceiling_n_ctx", cap)
		target = cap
	}
	if cap, ok := p.nctxCappedFor(e.backendID, e.model); ok && cap > 0 && target > cap {
		logger.Get().Infow("R856: заявка на рост окна урезана до потолка воркера",
			"backend", e.backendID, "model", e.model,
			"requested_n_ctx", target, "ceiling_n_ctx", cap)
		target = cap
	}
	loaded := p.loadedPerSeqNCtx(e.backendID, e.model)
	if loaded > 0 && target <= loaded {
		// Расти некуда (или клиент заявил не больше загруженного) — это не ошибка:
		// решение принимал вызывающий по числам, здесь только защита от лишней
		// перезагрузки.
		logger.Get().Debugw("R664: фоновый рост не требуется — заявленное окно не больше загруженного",
			"backend", e.backendID, "model", e.model,
			"requested_n_ctx", e.target, "effective_target_n_ctx", target, "loaded_per_seq_n_ctx", loaded)
		return growthNotNeededR664
	}
	if active, pending := growthBlockersR288(p, e.backendID, e.model); active > 0 || pending {
		logger.Get().Infow("R664: фоновый рост отложен — перезагрузка поверх живого стрима недопустима",
			"backend", e.backendID, "model", e.model,
			"active_streams", active, "reload_pending", pending,
			"requested_n_ctx", e.target, "effective_target_n_ctx", target, "loaded_per_seq_n_ctx", loaded)
		return growthDeferredR664
	}
	logger.Get().Infow("R664: проактивная заявка клиента — поднимаем окно после его хода",
		"backend", e.backendID, "model", e.model,
		"requested_n_ctx", e.target, "effective_target_n_ctx", target, "loaded_per_seq_n_ctx", loaded,
		"queued_for", e.since.Format("15:04:05.000"),
		"effect", "текущий ход клиента уже обслужен; перезагрузка идёт между ходами")
	// needed = цель: triggerStreamGrowthR385 пересчитает «на клиента» в
	// суммарное по слотам и запустит асинхронную перезагрузку.
	p.triggerStreamGrowthR385(e.backendID, e.model, target, target)
	return growthStartedR664
}
