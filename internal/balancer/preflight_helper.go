// preflight_helper.go — высокоуровневая обёртка RunPreflight для роутеров.
//
// Используется llamacpp_handlers_inference.go перед проксированием запросов
// на cppworker. Что делает:
//  1. Парсит body запроса через ExtractRequestMeta (если распознан).
//  2. Получает состояние бэкенда: currentNCtx из NCtxReloadCoordinator
//     + modelMaxContext из per-model profile в config.
//  3. Вызывает RunPreflight (см. preflight_nctx.go).
//  4. Если PreflightReject — пишет HTTP 413 напрямую и возвращает (handled=true).
//  5. Если PreflightReload или NoOp — возвращает (handled=false), роутер
//     продолжает обычное проксирование.
//
// NB про MaxVRAMNCtx: на текущем этапе (2026-06-23) балансировщик не имеет
// прямого способа узнать max_vram_n_ctx бэкенда — cppworker сообщает это
// только в BRIDGE_ERR_PROMPT_TOO_LONG после ошибки инференса. В preflight
// мы используем только currentNCtx (из coordinator) и modelMaxContext (из
// профиля). Если они оба есть — preflight может Reject (по modelMaxContext)
// или Reload (по разнице currentNCtx и required). Безопасный fallback:
// если currentNCtx покрывает required → NoOp; иначе — пробуем Reload
// до required (cppworker вернёт 200 если хватило VRAM, 503 OOM если нет;
// в последнем случае существующий DecideReloadBackend отдаст 503).
package balancer

import (
	"fmt"
	"net/http"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// runInferencePreflightArgs — параметры для runInferencePreflight.
// Выделено в struct, чтобы вызывающий код (роутеры) не зависел от деталей
// internal proxy-методов.
type runInferencePreflightArgs struct {
	w          http.ResponseWriter
	r          *http.Request
	body       []byte
	model      string
	backendID  string
	backendURL string // полный http(s)://host:port для POST /api/models/reload
	// bodyOut — R857: сюда возвращается тело, приведённое к потолку окна
	// воркера (CPPWORKER_MAX_N_CTX). Без этого клиентский num_ctx=65536
	// оставался в теле, и cppworker на инференсе запускал свой auto-tune:
	// просил 65536 при загруженных 32768, обрывал запрос
	// («empty_upstream_stream») вместо ответа в загруженном окне.
	// nil = вызывающий не просит подмену (старые тесты).
	bodyOut *[]byte
}

// runInferencePreflight — единая точка входа для роутеров. Возвращает:
//
//   - (handled=false, decision=PreflightNoOp): preflight не сработал или успешен, роутер продолжает.
//   - (handled=false, decision=PreflightReload): sync reload успешен, роутер продолжает.
//   - (handled=true, decision=PreflightReject): 413, ответ уже записан в w.
//   - (handled=true, decision=PreflightAsyncReload): либо 503+Retry-After (non-streaming),
//     либо stream dialog с keepalives (streaming clients, Round 34 Phase 1).
func (lr *LlamaCppRouter) runInferencePreflight(args runInferencePreflightArgs) (bool, *PreflightResult) {
	if lr == nil || lr.proxy == nil {
		return false, nil
	}
	coord := lr.proxy.nctxReload
	if coord == nil {
		return false, nil
	}
	cfg := coord.Config()
	if !cfg.PreflightEnabled {
		return false, nil
	}
	if args.r == nil || args.backendURL == "" {
		return false, nil
	}

	path := args.r.URL.Path
	meta := lr.proxy.extractRequestMeta(args.body, path)
	if meta != nil {
		meta.RequestID = RequestIDFromContext(args.r.Context())
		lr.proxy.observePromptMetaR1123(args.r.Context(), meta)
	}
	if meta == nil {
		// Не смогли распарсить body (например, нестандартный формат).
		// Пропускаем preflight — пусть роутер проксирует как обычно.
		return false, nil
	}

	state := lr.collectPreflightState(args.backendID, args.model)
	if state == nil {
		// R858: модель ещё не загружена. Клиентское окно всё равно должно быть
		// видно в ответе, а воркер загрузит модель ровно с requested num_ctx.
		if meta.RequestedNCtxOverride > 0 {
			meta.ClientWindowNCtx = meta.RequestedNCtxOverride
			setClientWindowHeaderR858(args.w, meta)
		}
		return false, nil
	}

	// R858: даже если preflight не дойдёт до решения (ошибка/NoOp), заголовок
	// должен показать действующее окно клиента: requested, а не loaded physical.
	if meta.ClientWindowNCtx == 0 {
		if meta.RequestedNCtxOverride > 0 {
			meta.ClientWindowNCtx = meta.RequestedNCtxOverride
			if cap := state.WorkerMaxNCtx; cap > 0 && meta.ClientWindowNCtx > cap {
				meta.ClientWindowNCtx = cap
			}
		} else {
			meta.ClientWindowNCtx = state.effectivePerSeqNCtx()
		}
	}
	setClientWindowHeaderR858(args.w, meta)

	// R857 (2026-12-04): тело запроса не должно нести num_ctx выше потолка
	// воркера. Клиенты вроде Cline всегда присылают 65536; preflight урезает
	// решение до CPPWORKER_MAX_N_CTX, но БЕЗ этой правки воркер получал
	// num_ctx=65536 при загруженных 32768 и на инференсе запускал свой
	// AutoTuneNCtx, который обрывал ход (`empty_upstream_stream`), вместо того
	// чтобы обслужить в загруженном окне. Правим тело ЗДЕСЬ, до RunPreflight,
	// и возвращаем его вызывающему через bodyOut.
	if patched := lr.proxy.clampRequestBodyToWorkerCapR857(
		args.body, args.backendID, meta, state.WorkerMaxNCtx); len(patched) > 0 {
		args.body = patched
		if args.bodyOut != nil {
			*args.bodyOut = patched
		}
	}

	// R83 (2026-09-29): PRIMARY — политика администратора решает судьбу запроса
	// РАНЬШЕ координатора reload.
	//
	// R401 (2026-11-05): ветка НЕДОСТИЖИМА — isPrimaryModel всегда false, флаг
	// primary отключён (см. primary_model_policy.go). Оставлена как место, где
	// раньше стояла фиксация окна, и чтобы откат политики был одной строкой.
	//
	// Почему здесь, а не в preflightNCtxReloadIfNeeded: координатор успевает
	// сработать первым и, если запрос превышает потолок auto-reload, отдаёт
	// ОБЕЗЛИЧЕННЫЙ отказ вида «requested n_ctx=32768 exceeds configured
	// auto_reload_max_n_ctx=16384». Клиент не понимает, что настройки
	// зафиксированы администратором, — а именно это требуется по требованиям
	// эксплуатации. Поэтому при primary=true отвечаем своим сообщением (с
	// цифрами и указанием «править через администратора»), и только если
	// политика не вмешалась — идём обычным путём.
	if lr.proxy != nil && lr.proxy.isPrimaryModel(args.model) {
		outBody, needsProxy, rejectMsg, status := lr.proxy.applyPrimaryModelPolicy(
			args.backendID, args.model, args.body, path)
		if !needsProxy {
			// При отказе политика возвращает nil-тело и текст причины отдельно —
			// нельзя передавать тело запроса как сообщение об ошибке.
			writePrimaryRejection(args.w, outBody, rejectMsg, status, args.model, lr.proxy, args.backendID)
			return true, &PreflightResult{Decision: PreflightReject}
		}
		// Политика пропустила запрос: подменённое тело (num_ctx = зафиксированный)
		// должно уйти на бэкенд вместо клиентского.
		if len(outBody) > 0 && string(outBody) != string(args.body) {
			args.body = outBody
		}
	}

	backendURL := args.backendURL
	if backendURL == "" && lr.proxy != nil {
		backendURL = lr.proxy.backendHTTPAddrByID(args.backendID)
	}
	if backendURL == "" {
		return false, nil
	}

	// R299 (2026-10-29): ОКНО МАЛО И РОСТ НЕВОЗМОЖЕН — отвечаем ДО RunPreflight.
	//
	// Живой факт (стенд 793db393): при чужом активном стриме запрос с num_ctx
	// больше загруженного окна простоял 88.2 с ВНУТРИ RunPreflight и только потом
	// получил 503 телом старого формата и с `active streams=0` в тексте. Решение
	// было известно сразу: окно меньше нужного, а guard R271 всё равно отложит
	// перезагрузку. Поэтому проверка R288 стоит здесь — до сетевого reload'а,
	// а не после того, как он потратил полторы минуты.
	//
	// Проверка НЕ мешает обычному росту: если стримов нет и перезагрузка не идёт,
	// growthDeferR299 возвращает false, и preflight работает как раньше.
	if args.w != nil {
		if deferNow, estimated, loaded, needed, active, pending := lr.proxy.growthDeferR299(
			args.backendID, meta.ModelName, args.body, path); deferNow {
			// R869: если мешает ТОЛЬКО идущая перезагрузка — ждём её и обслуживаем
			// ТОТ ЖЕ запрос, а не отправляем клиента повторять.
			//
			// ЖИВОЙ ДЕФЕКТ (A10-126, OpenAI-поверхность). Рост уже запущен первым
			// клиентом (250 мс), а второй и третий получали 503 «окно не вырастет» —
			// хотя через доли секунды окно уже было нужным. Для агента 503 означает
			// повтор хода, и повторы снова попадали в окно перезагрузки.
			if active == 0 && pending {
				if lr.proxy.waitReloadThenServeR771(args.r.Context(), args.backendID, meta.ModelName, needed) {
					served := removeNumCtxFromBody(args.body)
					if args.bodyOut != nil {
						*args.bodyOut = served
					}
					logger.Get().Infow("R869: дождались идущей перезагрузки — обслуживаем тот же запрос",
						"backend", args.backendID, "model", meta.ModelName,
						"required_tokens", needed, "loaded_before", loaded)
					return false, &PreflightResult{Decision: PreflightReload, TargetNCtx: needed}
				}
			}
			logger.Get().Infow("preflight helper: context growth deferred before RunPreflight (R299)",
				"backend", args.backendID, "model", meta.ModelName,
				"estimated_prompt_tokens", estimated, "required_tokens", needed,
				"loaded_window_tokens", loaded, "active_streams", active,
				"reload_pending", pending)
			writeContextGrowthDeferred(args.w, meta.ModelName, needed, loaded, active, pending)
			return true, &PreflightResult{Decision: PreflightAsyncReload}
		}
	}

	// R323 (2026-10-30): preflight судит о потолке окна ТЕМ ЖЕ значением, что и
	// решатель перезагрузки (max(env, заявленное в профиле)). Proxy здесь есть,
	// поэтому считаем один раз и кладём в meta — DecidePreflight остаётся чистой
	// функцией без Proxy (см. RequestMeta.EffectiveCeiling).
	if meta != nil && lr.proxy != nil {
		meta.EffectiveCeiling = lr.proxy.effectiveAutoReloadCeiling(meta.ModelName, coord.Config().AutoReloadMaxNCtx)
	}
	// R910: если окно принадлежит другому чату, preflight не имеет права
	// перезагружать чужую копию. Вместо этого пытаемся поднять новую копию с
	// нужным окном (R659); при отсутствии места — структурированный отказ.
	if handled, res := lr.proxy.interceptNonOwnerWindowReloadR910(args, meta, state, coord.Config()); handled {
		return true, res
	}
	res, err := coord.RunPreflight(
		args.r.Context(),
		args.backendID,
		backendURL,
		meta,
		state,
		lr.proxy.newNCtxReloadHTTPClient(),
	)
	if err != nil {
		// Reload-инфраструктура упала (например, network error). Не блокируем
		// запрос — пусть роутер проксирует и вернёт code 3/2, на который
		// существующий DecideReloadBackend среагирует.
		logger.Get().Warnw("preflight helper: RunPreflight failed (continuing without preflight)",
			"backend", args.backendID, "error", err)
		return false, nil
	}
	if name := preflightDecisionNameR910(res.Decision); name != "" {
		setModelRequestDiagDecisionR910(args.r.Context(), name)
	}
	switch res.Decision {
	case PreflightReject:
		logger.Get().Warnw("preflight: HTTP 413 returned to client",
			"backend", args.backendID, "model", meta.ModelName,
			"target_n_ctx", res.TargetNCtx, "status", res.RejectStatus)
		args.w.Header().Set("Content-Type", "application/json")
		args.w.WriteHeader(res.RejectStatus)
		_, _ = args.w.Write([]byte(res.RejectBody))
		return true, res
	case PreflightReload:
		logger.Get().Infow("preflight: model reloaded before proxy (round-trip one)",
			"backend", args.backendID, "model", meta.ModelName,
			"new_n_ctx", res.TargetNCtx, "has_tools", meta.HasTools)
		// R253 (2026-10-28): отдельная строка для агентского роста окна — оператор
		// должен видеть ПРИЧИНУ («промпт перестал влезать в загруженное окно»), а не
		// только факт перезагрузки модели.
		if res.AgentDerivedWindow {
			logger.Get().Infow("n_ctx grown for agent turn",
				"backend", args.backendID, "model", meta.ModelName,
				"before_n_ctx", state.effectivePerSeqNCtx(),
				"after_n_ctx", res.TargetNCtx,
				"estimated_prompt_tokens", meta.EstimatedPromptTokens,
				"reason", "client sent no num_ctx and prompt no longer fits the loaded window")
		}
		// R68 (2026-09-23): обновляем кэш n_ctx загруженной модели СРАЗУ, иначе
		// следующий (transport-level) preflight-чек до обновления metrics poller
		// (~30 c) увидит старый n_ctx и запустит ВТОРОЙ reload — клиент получит
		// 503 уже после того, как дождался первого (в т.ч. в новом wait-режиме).
		// R505 / аудит N-7: TargetNCtx — окно НА КЛИЕНТА, а старый вызов писал его
		// в ContextLength (СУММАРНОЕ) и оставлял ContextPerSeq от прошлой загрузки:
		// резолвер и preflight читали старое окно слота и снова решали «не влезает».
		// cacheLoadedWindowActualR327 (R327) пишет три поля согласованно.
		lr.proxy.cacheLoadedWindowActualR327(args.backendID, meta.ModelName, res.TargetNCtx)
		return false, res
	case PreflightAsyncReload:
		// Round 34 (2026-08-12) Phase 1: stream dialog с keepalives для streaming
		// клиентов (Cline/OpenWebUI). Держим connection open пока async reload
		// в фоне завершается, шлём heartbeats каждые 5 сек. Клиент не таймаутится.
		if lr.runInferencePreflightStreamDialog(args, res.Decision, res) {
			return true, res
		}
		// Round 31 #2 (2026-08-09): async mode — non-streaming fallback.
		// Модель reload'ится в фоне, клиенту сразу отдаём 503 + Retry-After.
		//
		// R60.6 (2026-09-07): используем res.EstimatedRetryAfter (из cppworker
		// estimateLoadTimeMs или local EstimateReloadTimeMs heuristic) вместо
		// hardcoded cfg.effectiveAsyncRetryAfter(). Так client (OpenWebUI) retry-ит
		// не раньше чем реально закончится reload, и не триггерит cascading
		// reload requests пока первая ещё в процессе.
		// R115: СНАЧАЛА ЖДЁМ ГОТОВНОСТИ, И ТОЛЬКО ПОТОМ 503.
		//
		// Живой случай (Ollama-поверхность балансера :18080, клиент OpenWebUI):
		// модель не загружена → клиент сразу получал 503 + Retry-After: 30, хотя
		// модель в этот момент грузилась. Для 27B на раскладке загрузка занимает
		// 256-485 с, то есть совет «повторите через 30» заведомо не работал, а
		// OpenWebUI, в отличие от Cline, 503 не повторяет — пользователь видел
		// ошибку.
		//
		// Инструмент ожидания УЖЕ БЫЛ и заведён ровно под этот случай
		// (autoload_wait.go: waitForBackendNCtx — «Cline/OpenWebUI показывали
		// ошибку, хотя reload занимал десятки секунд; теперь запрос ждёт
		// готовности»), но на этой ветке он не вызывался. Теперь вызывается:
		// бюджет берётся из LB_AUTO_LOAD_WAIT_SEC (autoLoadWaitTimeoutForModel).
		// 503 остаётся страховкой — когда ожидание исчерпано или запрос отменён.
		if args.r != nil {
			wait := lr.proxy.autoLoadWaitTimeoutForModel(meta.ModelName)
			if lr.proxy.waitForBackendNCtx(args.r.Context(), args.backendID, meta.ModelName,
				res.TargetNCtx, wait) {
				// Кэш обновляем СРАЗУ: иначе следующий (transport-level) чек до
				// обновления metrics poller увидит старый n_ctx и запустит второй
				// reload уже после того, как клиент дождался первого.
				//
				// R327 (2026-10-30): здесь окно ПОДТВЕРЖДЕНО (waitForBackendNCtx
				// только что вернул true), поэтому пишем ВСЕ три поля — включая
				// окно слота, которое резолвер читает первым. До этого правки
				// ContextPerSeq оставался от прошлой загрузки, и клиент до
				// следующего тика поллера видел устаревшее окно.
				lr.proxy.cacheLoadedWindowActualR327(args.backendID, meta.ModelName, res.TargetNCtx)
				logger.Get().Infow(i18n.T("balancer.preflight_helper.model_ready_after_reload_info"),
					"backend", args.backendID, "model", meta.ModelName,
					"target_n_ctx", res.TargetNCtx, "waited_sec", int(wait.Seconds()))
				return false, res
			}
		}

		retryAfter := res.EstimatedRetryAfter
		if retryAfter <= 0 {
			retryAfter = coord.Config().effectiveAsyncRetryAfter()
		}
		logger.Get().Infow("preflight: HTTP 503 + Retry-After (async reload in progress)",
			"backend", args.backendID, "model", meta.ModelName,
			"target_n_ctx", res.TargetNCtx, "retry_after_sec", retryAfter,
			"source", map[bool]string{true: "estimated", false: "config"}[res.EstimatedRetryAfter > 0])
		args.w.Header().Set("Content-Type", "application/json")
		args.w.Header().Set("Retry-After", fmt.Sprintf("%d", retryAfter))
		args.w.WriteHeader(http.StatusServiceUnavailable)
		body := fmt.Sprintf(`{"error":"model n_ctx reload in progress, retry after %d seconds","model":%q,"target_n_ctx":%d,"retry_after":%d}`,
			retryAfter, meta.ModelName, res.TargetNCtx, retryAfter)
		_, _ = args.w.Write([]byte(body))
		return true, res
	default: // PreflightNoOp
		return false, res
	}
}

// collectPreflightState собирает NCtxBackendState для бэкенда:
// currentNCtx из NCtxReloadCoordinator; modelMaxContext из per-model
// profile в config. Возвращает nil, если currentNCtx неизвестен
// и preflight вырождается в NoOp.
//
// Round 34 (2026-08-12) Phase 2: также читает currentKvCacheType /
// currentFlashAttnType / currentUseMmap из llamaMetrics.LoadedModels
// (заполняется cppworker callback'ом UpdateLlamaCppModelLoaded).
func (lr *LlamaCppRouter) collectPreflightState(backendID, model string) *NCtxBackendState {
	if lr == nil || lr.proxy == nil {
		return nil
	}
	currentNCtx := lr.proxy.nctxReload.LastKnownNCtxForModel(backendID, model)
	if currentNCtx <= 0 {
		// Fallback: LastKnownNCtx не установлен (первичный запрос).
		// Пытаемся получить n_ctx из metrics poller.
		currentNCtx = lr.proxy.getLoadedNCtxFromMetrics(backendID, model)
		if currentNCtx > 0 {
			lr.proxy.nctxReload.SetLastKnownNCtxForModel(backendID, model, currentNCtx)
			logger.Get().Debugw("collectPreflightState: fallback to metrics",
				"backend", backendID, "model", model,
				"current_n_ctx", currentNCtx, "source", "metrics")
		}
	}
	if currentNCtx <= 0 {
		return nil
	}
	// Round 37 (2026-08-18) + Round 43 (2026-08-19): per-model profile (3-tier).
	// Сначала читаем profile, потом применяем resolveModelMaxContext v3
	// (profile.contextLengthAuto → min(ggufMax, contextLengthMax, feasible).
	//  feasible — HINT в auto mode (current state), не cap.
	var profileMaxContext int
	var profileContextLengthAuto bool
	var profileContextLengthMax int
	if lr.proxy != nil {
		// R423: снимок карты профилей — админка может писать профиль
		// одновременно с этим запросом (model_profiles_guard.go).
		if mp, ok := lr.proxy.profilesSnapshotR423()[model]; ok {
			if mp.ContextLength > 0 {
				profileMaxContext = mp.ContextLength
			}
			// contextLengthAuto — opt-in (default false для backward compat).
			// Round 37 schema extension: config profiles get
			// contextLengthAuto + contextLengthMax. См. config.bundled.json.
			profileContextLengthAuto = mp.ContextLengthAuto
			// R43 (2026-08-19): contextLengthMax теперь пробрасывается в resolver.
			// Pre-R43: schema field был, но resolver его ИГНОРИРОВАЛ → silent bug.
			//
			// R265: само поле больше не читается здесь — единая точка чтения
			// profileCapCtx (fold=false: точный ключ, как было в preflight).
		}
	}
	if lr.proxy != nil {
		profileContextLengthMax = lr.proxy.profileCapCtx(model, false)
	}
	// Round 37: per-model feasible (приоритетнее top-level metrics).
	// Сначала заглядываем в LoadedModels, чтобы достать per-model feasible.
	var perModelFeasible int
	if mm := lr.proxy.GetMetricsManager(); mm != nil {
		// R245: СНАПШОТ, а не живой указатель. GetLlamaCppMetrics отдаёт его
		// без блокировки, а поллер в это же время переписывает поля под Lock —
		// -race в CI (tests/llamacpp_proxy).
		if lm, ok := mm.SnapshotLlamaCppMetrics(backendID); ok && lm != nil {
			for _, m := range lm.LoadedModels {
				if m.Name == model || containsFold(m.Name, model) || containsFold(model, m.Name) {
					perModelFeasible = m.FeasibleMaxContext
					break
				}
			}
		}
	}
	// 3-tier resolution: profile (auto или hard) → ggufMax (R43) → metrics fallback.
	modelMaxContext := lr.proxy.resolveModelMaxContext(backendID, model, profileMaxContext, profileContextLengthAuto, profileContextLengthMax, perModelFeasible)
	// Round 34 Phase 2: current runtime params (kv_cache_type/flash_attn/use_mmap)
	// из llamaMetrics.LoadedModels. cppworker callback'ом UpdateLlamaCppModelLoaded
	// заполняет эти поля; poller'ы их тоже читают из /api/models.
	state := &NCtxBackendState{
		BackendID:       backendID,
		CurrentNCtx:     currentNCtx,
		MaxVRAMNCtx:     lr.proxy.getMaxVRAMNCtxFromMetrics(backendID), // из /api/models poller (ранее было 0 — не доступен)
		ModelMaxContext: modelMaxContext,
		// R68 (2026-09-23): profile.contextLength — HINT для первичной загрузки,
		// а не потолок для клиента. Клиентский потолок = min(GGUF, operator cap).
		ProfileHintNCtx:   profileMaxContext,
		AutoReloadMaxNCtx: preflightAutoReloadMaxNCtx(lr.proxy),
	}
	// Round 37 (2026-08-18): заполняем feasible + GGUF из metrics (cppworker Round 37).
	if mm := lr.proxy.GetMetricsManager(); mm != nil {
		// R245: снапшот под RLock (см. комментарий выше).
		if lm, ok := mm.SnapshotLlamaCppMetrics(backendID); ok && lm != nil {
			state.MaxFeasibleContext = lm.MaxFeasibleContext
			state.GGUFMaxContext = lm.GGUFMaxContext
			// R872: различение «нет данных» / «частично» / «не влезает» —
			// с верхнего уровня, ниже per-model уточняет.
			state.FeasibleExactMaxContext = lm.MaxFeasibleExactContext
			state.FeasiblePartialOnly = lm.FeasiblePartialOnly
			state.FeasibleKnown = lm.FeasibleKnown
			state.FeasibleDoesNotFit = lm.FeasibleDoesNotFit
			// R857: жёсткий потолок окна воркера (CPPWORKER_MAX_N_CTX).
			state.WorkerMaxNCtx = lm.MaxNCtx
			// R83 §9.2: различать «VRAM неизвестна» и «веса не влезают».
			state.VRAMKnown = lm.VramKnown
			state.AvailableVRAMMB = lm.AvailableVRAMMB
			// Заполняем current runtime params из LoadedModels (Round 34 Phase 2).
			for _, m := range lm.LoadedModels {
				if m.Name == model || containsFold(m.Name, model) || containsFold(model, m.Name) {
					state.CurrentKvCacheType = m.KvCacheType
					state.CurrentFlashAttnType = m.FlashAttnType
					state.CurrentUseMmap = m.UseMmap
					// R83-политика (2026-10-01): режим reasoning загруженной
					// модели. nil = cppworker не сообщил — тогда расхождение
					// с требованием клиента (think) не объявляем.
					if m.ReasoningEnabled != nil {
						v := *m.ReasoningEnabled
						state.CurrentReasoningEnabled = &v
					}
					// Round 37: per-model feasible/GGUF (приоритетнее top-level)
					if m.FeasibleMaxContext > 0 {
						state.MaxFeasibleContext = m.FeasibleMaxContext
					}
					if m.GGUFMaxContext > 0 {
						state.GGUFMaxContext = m.GGUFMaxContext
					}
					// R872: per-model различение окна — приоритетнее top-level,
					// он относится именно к этой модели.
					state.FeasibleExactMaxContext = m.FeasibleExactMaxContext
					state.FeasiblePartialOnly = m.FeasiblePartialOnly
					state.FeasibleKnown = m.FeasibleKnown
					state.FeasibleDoesNotFit = m.FeasibleDoesNotFit
					// R60.6 (2026-09-07): model size для EstimateReloadTimeMs.
					// Из cppworker metrics (Round 60.4 уже заполняет Size).
					if m.Size > 0 {
						state.ModelSizeBytes = int64(m.Size)
					}
					// R83 §9.2: per-model vram_known приоритетнее top-level:
					// он относится именно к этой модели.
					if m.VramKnown {
						state.VRAMKnown = true
					}
					// R83-fix (2026-09-30): окно ОДНОГО слота. Клиентский запрос
					// обслуживает один слот, поэтому «влезает ли промпт» надо
					// сравнивать с ним, а не с суммарным окном модели: при
					// parallel=2 суммарные 65536 дают клиенту только 32768.
					if m.ContextPerSeq > 0 {
						state.CurrentContextPerSeq = m.ContextPerSeq
					} else if m.MaxSlots > 1 {
						state.CurrentContextPerSeq = cppbackend.ContextPerSlot(m.ContextLength, m.MaxSlots)
					}
					if m.MaxSlots > 1 {
						state.CurrentSlots = m.MaxSlots
					} else if m.Parallel > 1 {
						state.CurrentSlots = m.Parallel
					}
					break
				}
			}
		}
	}
	// R869: фактический потолок, который применил воркер (R856), — часть физики.
	if cap, ok := lr.proxy.nctxCappedFor(backendID, model); ok && cap > 0 {
		state.WorkerAppliedCeiling = cap
	}
	// Round 37 (2026-08-18): diagnostic log для 3-tier resolution.
	// Помогает оператору понять почему preflight выбрал именно этот n_ctx.
	if state.MaxFeasibleContext > 0 || state.GGUFMaxContext > 0 {
		logger.Get().Debugw("collectPreflightState: Round 37 3-tier resolution",
			"backend", backendID, "model", model,
			"profile_n_ctx", profileMaxContext,
			"context_length_auto", profileContextLengthAuto,
			"feasible_n_ctx", state.MaxFeasibleContext,
			"gguf_max_n_ctx", state.GGUFMaxContext,
			"resolved_model_max_n_ctx", state.ModelMaxContext,
			"current_n_ctx", state.CurrentNCtx,
		)
	}
	// R68: физический потолок для клиентских запросов (GGUF / operator cap).
	// profile.contextLength в него НЕ входит — иначе Cline с 65K получал 413 на
	// модели, которая держит 131072 (жалоба R68).
	state.PhysicalMaxContext = resolvePhysicalMaxContext(state.GGUFMaxContext, profileContextLengthMax, state.AutoReloadMaxNCtx)
	if state.PhysicalMaxContext > 0 && state.PhysicalMaxContext < state.ModelMaxContext {
		logger.Get().Infow("collectPreflightState: profile hint below physical ceiling — reload allowed",
			"backend", backendID, "model", model,
			"profile_hint_n_ctx", profileMaxContext,
			"resolved_model_max_n_ctx", state.ModelMaxContext,
			"physical_max_n_ctx", state.PhysicalMaxContext,
			"gguf_max_n_ctx", state.GGUFMaxContext)
	}
	return state
}

// resolvePhysicalMaxContext — R68: потолок n_ctx, выше которого запрос клиента
// удовлетворить нельзя (min из GGUF training context и operator cap'ов).
// 0 = неизвестно (preflight fallback'ится на ModelMaxContext).
//
// R265 (2026-10-28): ЭТО ЕДИНСТВЕННОЕ место, где считается физический потолок.
// Обе прежние «реализации» (physicalNumCtxCeiling в num_ctx_resolver.go и
// state.PhysicalMaxContext в этом файле) сводятся сюда; различались они только
// сборкой входов, не формулой. См. profileCapCtx рядом — тоже единственная
// точка чтения operator-cap'а из профиля.
func resolvePhysicalMaxContext(ggufMax, contextLengthMax, autoReloadMaxNCtx int) int {
	// R323 (2026-10-30): env-потолок больше НЕ может опустить предел ниже
	// заявленного оператором окна. R255/R267 установили правило
	// max(env, declared) для решателя перезагрузки, но физический потолок
	// продолжал брать min(profile, gguf) и тем самым возвращал 413 «модель
	// поддерживает N» на окно, которое профиль разрешает (живая жалоба: профиль
	// 131072, env 32768, запрос 65536 отвергнут по 32768).
	cap := contextLengthMax
	if autoReloadMaxNCtx > cap {
		cap = autoReloadMaxNCtx
	}
	switch {
	case ggufMax > 0 && cap > 0:
		if cap < ggufMax {
			return cap
		}
		return ggufMax
	case ggufMax > 0:
		return ggufMax
	default:
		return cap
	}
}

// profileCapCtx — R265: operator cap на окно из per-model профиля
// (contextLengthMax). Единственная точка этого чтения: до R265 оно было
// скопировано в двух местах.
//
// ПОЧЕМУ ПАРАМЕТР fold, А НЕ ОДНО ПРАВИЛО. Два потребителя исторически
// сопоставляют имя профиля по-разному, и это НЕ случайность:
//   - физический потолок КЛИЕНТСКИХ запросов (physicalNumCtxCeiling) обязан
//     находить профиль и тогда, когда он заведён под коротким именем
//     («gemma-4» против «gemma-4-E4B-it-Q4_K_M»), иначе клиент получал 413 на
//     модели, у которой оператор как раз поднял потолок (живой дефект R68);
//   - preflight читает профиль по ТОЧНОМУ ключу и на этом построены его
//     решения о reload (смена сопоставления сдвинула бы пороги и могла бы
//     запустить перезагрузку там, где её не было).
//
// Сводить эти правила в одно в R265 было бы изменением поведения, а не
// устранением дублирования, поэтому различие вынесено в ЯВНЫЙ параметр и
// закреплено характеризационными тестами (nctx_ceiling_r265_test.go).
//
// R400 (2026-11-05): ЗАЯВЛЕННОЕ ОКНО — ТОЖЕ ПОЛИТИКА ОПЕРАТОРА.
//
// ЖИВАЯ ЖАЛОБА. Оператор поднял окно в карточке модели (contextLength=262144),
// но поле «максимальный контекст» (contextLengthMax) осталось 131072 — и
// балансер отвечал отказом «модель поддерживает 131072» на окно, которое
// заявил сам профиль. Потолок брался ТОЛЬКО из максимума, хотя максимум по
// смыслу ограничивает АВТО-рост, а не урезает явно заявленное окно. Формула
// теперь: max(contextLengthMax, contextLength) — заявленное окно нельзя
// опустить ниже него самого. Максимум при этом продолжает поднимать потолок
// для авто-роста, как и раньше.
func (p *Proxy) profileCapCtx(modelName string, fold bool) int {
	// R423: работаем со снимком (см. model_profiles_guard.go).
	profiles := p.profilesSnapshotR423()
	if len(profiles) == 0 {
		return 0
	}
	if mp, ok := profiles[modelName]; ok {
		return profileWindowCapCtx(mp)
	}
	if !fold {
		return 0
	}
	for name, mp := range profiles {
		if containsFold(name, modelName) || containsFold(modelName, name) {
			return profileWindowCapCtx(mp)
		}
	}
	return 0
}

// profileWindowCapCtx — R400: потолок окна из профиля.
//
// Правило: contextLengthMax, если он задан (0 = потолка нет; тогда решают
// env и GGUF, и заявленное окно НЕ становится пределом клиентских запросов —
// это контракт R68: profile.contextLength — подсказка загрузки, а не предел).
// Если максимум задан, но НИЖЕ заявленного окна — он устарел (окно поднимали,
// максимум забыли), и потолок поднимается до окна: иначе балансер отвечал бы
// «модель поддерживает 131072» на окно 262144 из той же карточки.
func profileWindowCapCtx(mp types.LlamaCppModelProfile) int {
	cap := mp.ContextLengthMax
	if cap > 0 && mp.ContextLength > cap {
		cap = mp.ContextLength
	}
	return cap
}

// reloadHintsFor — R70 (2026-09-24): хинты для reload'а модели.
//
// Приоритет:
//  1. kvCacheType из профиля модели (намерение оператора; для gemma-4 на 8 GB
//     это q4_0 — с ним 65K влезает в VRAM);
//  2. фактический kv_cache_type уже загруженной модели (cppworker /api/models);
//  3. "" — неизвестно (стратегия посчитает как раньше, по f16).
func (p *Proxy) reloadHintsFor(backendID, modelName string) ReloadHints {
	if p == nil || p.config == nil {
		return ReloadHints{}
	}
	// R83-fix (2026-09-30): kv-хинт и число GPU-слоёв собираются НЕЗАВИСИМО.
	// Раньше функция возвращала ReloadHints только с kvCacheType, и рано
	// выходила по профилю модели — из-за этого «сколько слоёв сейчас на GPU»
	// не доезжало до reload'а, и он мог понизить раскладку (см. ReloadHints.GPULayers).
	hints := ReloadHints{}
	ignoreDefaults := false
	var slotPlan *types.SlotPlan
	var operatorLoad *types.OperatorLoadOptions
	if prof, ok := profileForReloadHints(p.profilesSnapshotR423(), modelName); ok {
		ignoreDefaults = prof.IgnoreDefaults
		if prof.SlotPlan != nil {
			slotPlan = prof.SlotPlan.Clone()
		}
		if prof.OperatorLoad != nil {
			operatorLoad = prof.OperatorLoad.Clone()
		}
		hints.KVCacheType = prof.KVCacheType
		// R119 (2026-10-15): параллельность и размышления из профиля — раньше
		// тело reload собиралось с нуля, и эти настройки оператора до cppworker
		// не доезжали (модель возвращалась к CPPWORKER_N_PARALLEL и теряла
		// включённые размышления).
		hints.Parallel = prof.Parallel
		hints.EnableReasoning = prof.EnableReasoning
		// R856: flashAttn/mmap из профиля — те же параметры, с которыми модель
		// подняла ПЕРВИЧНАЯ загрузка (applyProfileLoadParams). Без них reload
		// уходил в дефолты cppworker (-1/true) и сравнение параметров воркера
		// давало `flashAttnType 1→-1` → полная выгрузка/загрузка модели.
		if prof.FlashAttn != nil {
			fa := 0
			if *prof.FlashAttn {
				fa = 1
			}
			hints.FlashAttn = &fa
		}
		if prof.UseMmap != nil {
			um := *prof.UseMmap
			hints.UseMmap = &um
		}
	}
	if p.metricsMgr != nil && backendID != "" {
		p.metricsMgr.mu.RLock()
		defer p.metricsMgr.mu.RUnlock()
		if lm := p.metricsMgr.llamaMetrics[backendID]; lm != nil {
			for _, m := range lm.LoadedModels {
				if m.Name == modelName || containsFold(m.Name, modelName) || containsFold(modelName, m.Name) {
					if hints.KVCacheType == "" && m.KvCacheType != "" {
						hints.KVCacheType = m.KvCacheType
					}
					hints.GPULayers = m.NumGPULayers
					// R119: если в профиле параллельность не задана, берём
					// фактическую у загруженной модели — перезагрузка не имеет
					// права менять число слотов «по умолчанию окружения».
					if hints.Parallel <= 0 {
						hints.Parallel = m.Parallel
					}
					if operatorLoad == nil && m.OperatorLoad != nil {
						operatorLoad = m.OperatorLoad.Clone()
					}
					// R83-политика (2026-10-01): суммарное окно загруженной
					// модели — по нему DoReload отсекает «пустые» перезагрузки.
					hints.WindowNCtx = m.ContextLength
					// R872: факты памяти — решение об окне принимает балансер,
					// а числа даёт воркер (единый предикат memfit.WindowCeilings).
					hints.MemoryFeasible = m.FeasibleMaxContext
					hints.MemoryExact = m.FeasibleExactMaxContext
					hints.MemoryKnown = m.FeasibleKnown
					hints.MemoryNotFits = m.FeasibleDoesNotFit
					hints.WorkerMaxNCtx = lm.MaxNCtx
					// R856: профиля может не быть — берём ФАКТИЧЕСКИЙ flashAttn
					// загруженной модели. 0 считаем «неизвестно» (cppworker
					// отдаёт omitempty, и «поле не пришло» неотличимо от off);
					// -1/1 — однозначны и именно они давали расхождение 1→-1.
					if hints.FlashAttn == nil && m.FlashAttnType != 0 {
						fa := m.FlashAttnType
						hints.FlashAttn = &fa
					}
					break
				}
			}
		}
	}
	// R1100: новая модель без собственного parallel и без фактической копии
	// наследует default-профиль так же, как при обычной загрузке. Уже
	// загруженная копия сохраняет фактический parallel (R119) — default не
	// должен менять слоты существующей модели при reload.
	if hints.Parallel <= 0 && !ignoreDefaults {
		if dp, ok := p.GetDefaultModelProfile(); ok && dp.Parallel > 0 {
			hints.Parallel = dp.Parallel
		}
	}
	if !ignoreDefaults {
		if slotPlan == nil {
			if dp, ok := p.GetDefaultModelProfile(); ok && dp.SlotPlan != nil {
				slotPlan = dp.SlotPlan.Clone()
			}
		}
	}
	// R1101: план важнее legacy parallel/contextPerSeq; для reload/прогрева
	// число слотов и пул выводятся из него.
	if slotPlan != nil {
		hints.SlotPlan = slotPlan
		hints.Parallel = slotPlan.SlotCount()
	}
	if operatorLoad != nil && !operatorLoad.IsZero() {
		hints.OperatorLoad = operatorLoad
	}
	return hints
}

// profileForReloadHints — R119 (2026-10-15): профиль модели для хинтов reload'а.
//
// Точное совпадение имени важнее частичного (та же логика, что была у
// kvCacheType-хинта): профиль "gemma-4" подходит модели
// "gemma-4-E4B-it-Q4_K_M" — иначе на стенде с такими именами хинты не находятся
// вовсе.
func profileForReloadHints(profiles map[string]types.LlamaCppModelProfile, modelName string) (types.LlamaCppModelProfile, bool) {
	if len(profiles) == 0 || modelName == "" {
		return types.LlamaCppModelProfile{}, false
	}
	if mp, ok := profiles[modelName]; ok {
		return mp, true
	}
	for name, mp := range profiles {
		if containsFold(name, modelName) || containsFold(modelName, name) {
			return mp, true
		}
	}
	return types.LlamaCppModelProfile{}, false
}

// preflightAutoReloadMaxNCtx — operator cap (LB_NCTX_RELOAD_MAX_N_CTX) из
// конфигурации координатора reload'а. 0 = не задан.
func preflightAutoReloadMaxNCtx(p *Proxy) int {
	if p == nil || p.nctxReload == nil {
		return 0
	}
	return p.nctxReload.Config().AutoReloadMaxNCtx
}
