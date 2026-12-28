package balancer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/observability"
	"ollama-loadbalancer/pkg/types"
)

// ServeHTTP - обработка HTTP запросов.
//
// R873 (2026-12-11): каждый ответ со статусом >= 400 логируется одной записью
// client_error_emitted (request_id, путь, стадия, бэкенд, тело, инициатор).
// Обёртка покрывает ВСЕ ветки балансера, включая будущие; раньше источник
// ошибки («своя ветка» или passthrough воркера) искался по косвенным строкам.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// observability start-time нужен только для elapsed_ms в записи об ошибке:
	// собственный трекер балансера (R493) ставит время позже, после ожиданий.
	r = r.WithContext(observability.WithStartTime(r.Context(), time.Now()))
	observability.ErrorResponseMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.serveHTTP(w, r)
	}), logClientErrorR873).ServeHTTP(w, r)
}

// serveHTTP — тело ServeHTTP (прежнее поведение, без изменений).
func (p *Proxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	// R253.1: служебный маркер preflight-диалога принимается ТОЛЬКО от нашего
	// self-proxy (loopback + пер-процессный токен). Внешний клиент, приславший
	// такой заголовок, не должен ни отключать рост окна, ни притворяться
	// внутренним запросом — вырезаем до любой обработки.
	stripExternalDialogMarker(r)
	// R1049: право включать строгий режим даёт только настройка бэкенда;
	// внешний заголовок не должен обходить её.
	r.Header.Del("X-OllamaLegion-Assistant-Policy")
	// R1061: внешний клиент не должен подделывать per-backend runtime policy.
	r.Header.Del(types.RuntimePolicyHeader)
	// R479 (2026-11-09): алиасы поверхностей (/ollama/api/*, /openai/v1/*)
	// снимаем ДО определения типа и диспетчеризации. Раньше префикс /ollama
	// понимал только LlamaCppRouter, и на кластере без cppworker эти пути
	// отдавали пустоту/503, хотя /api/* работал.
	if normalized, aliased := normalizeSurfaceAliasPathR479(r.URL.Path); aliased {
		logger.Get().Debugw("surface alias normalized",
			"from", r.URL.Path, "to", normalized, "method", r.Method)
		r.URL.Path = normalized
		r.URL.RawPath = ""
		w.Header().Set("X-LB-Surface-Alias", "1")
	}
	// R479: «последние клиенты» для монитора. recordRecentClient существовал, но
	// не вызывался ниоткуда: cluster_state читал пустую карту, панель показывала
	// пустоту. Возвращаем вызов (и он же использует peekBodyR479 — чтение тела
	// без второй копии).
	p.recordRecentClient(r)
	startTime := time.Now()
	// R493-12a: момент приёма запроса уезжает в контекст — от него считается
	// «сколько клиент ждал» (очередь, авто-загрузка, preflight). Внутри
	// proxyRequestLlamaCpp своё время старта ставится ПОЗЖЕ всех ожиданий, и
	// построенные от него окна статистики показывали 0 там, где клиент ждал
	// десятки секунд.
	r = r.WithContext(withRequestStartR493(r.Context(), startTime))

	// ==== Correlation ID ====
	// Генерируем (или берём из заголовка X-Request-ID) уникальный id для этого
	// запроса и кладём его в контекст. Все downstream-логи (handleOpenAIChat
	// Completions, ensureModelLoadedOnBackend, queryCppWorkerModels, ModelManager
	// .ExecuteOperation, etc.) подхватывают его через RequestIDFromContext()
	// и автоматически добавляют в log-запись как поле request_id. Это позволяет
	// проследить всю цепочку Cline → balancer → cppworker по одному grep'у.
	rid, ctxWithRID := getOrGenerateRequestID(r)
	r = r.WithContext(ctxWithRID)
	w.Header().Set(requestIDHeader, rid) // echo в response для удобства curl-проверки
	// R873 (2026-12-11): ТОТ ЖЕ id уходит ВОРКЕРУ.
	//
	// До этой правки балансер генерировал свой request_id, а воркер — свой: две
	// стороны одного хода нельзя было склеить в логе (у воркера id появлялся
	// только если клиент прислал заголовок сам). Теперь транзитные транспорты
	// копируют X-Request-Id из запроса, и id совпадает на всём пути
	// Cline → балансер → воркер.
	r.Header.Set(requestIDHeader, rid)
	// R910: держатель диагностической записи ставится ДО request trace: её
	// finishTrace замыкает исходный r, а parsed body появится только ниже.
	r = withChatScopeR910(r)
	r = withModelRequestDiagHolderR910(r)
	// R477 (2026-11-09): стадия хода. Без неё по логу нельзя было сказать, ГДЕ
	// запрос умер (выбор бэкенда, очередь, preflight, апстрим, стрим).
	tracker := newStageTrackerR477()
	r = withStageTrackerR477(r, tracker)
	// R484: трекер ФАКТИЧЕСКОГО транспорта (stream/json) — для request trace и
	// прокси-логов. Флаг stream в запросе и транспорт не одно и то же.
	r = withTransportTrackerR484(r)
	// R1218: holder must exist before request trace/diagnostics close over r.
	r = withRequestIdentityR1218(r)
	SetStageR477(r.Context(), stageSelectR477)
	// R477: паника в обработчике не должна убивать запрос молча — фиксируем
	// стадию и отвечаем 500, если ещё ничего не отправлено.
	defer func() {
		if rec := recover(); rec != nil {
			stage, _ := CurrentStageR477(r.Context())
			recordFailureR477(diagFailureR477{
				RequestID: rid, Method: r.Method, Path: r.URL.Path,
				Stage: stage, Status: http.StatusInternalServerError,
				Reason: "panic: " + panicTextR477(rec),
			})
			logger.Get().Errorw("ServeHTTP: panic recovered",
				"request_id", rid, "stage", stage, "path", r.URL.Path, "panic", rec)
			func() {
				defer func() { _ = recover() }() // заголовки могли быть отправлены
				http.Error(w, "internal error (request_id: "+rid+")", http.StatusInternalServerError)
			}()
		}
	}()
	// R476 (2026-11-07): одна строка INFO на запрос с длительностью, кодом и
	// бэкендом — по ней ход находится в логе обеих сторон (id тот же у воркера).
	// LB_REQUEST_TRACE=off отключает строку, заголовок остаётся.

	w, finishTrace := startRequestTraceR476(w, r, rid)
	defer finishTrace()
	logger.Get().Debugw("ServeHTTP: request received",
		"request_id", rid,
		"method", r.Method,
		"path", r.URL.Path,
		"remote", r.RemoteAddr,
	)

	// CORS headers и preflight OPTIONS вынесены в proxy_cors.go (R628: proxy.go
	// держим ниже порога 1500 непустых строк).
	if applyCORSHeaders(w, r) {
		return
	}

	// R229 (2026-10-22): явная ОТМЕНА генерации клиентом (Ollama POST /api/cancel).
	// Живой дефект: балансер маршрутизировал отмену как обычную генерацию, не
	// отвечал (таймаут 15 с), а стрим доходил до конца (380 чанков, 62 с).
	// Отмена — служебный приказ воркерам, а не генерация: обрабатываем сразу.
	if isClientCancelPath(r.URL.Path) {
		p.handleClientCancel(w, r)
		return
	}

	// D4.2 (2026-11-25): СЧИТАЕМ ПОПЫТКИ, А НЕ ТОЛЬКО УСПЕХИ.
	//
	// Живой замер: `cluster.totalRequests=0` при `recentClients.requestCount=6`
	// — запросы были (и получали 503), но totalRequests инкрементится только
	// после успешного ответа апстрима. Панель читала 0 как «запросов не было».
	// Теперь попытка считается ДО диспетчеризации, для инференс-путей (чтение и
	// админ-ручки не считаем — иначе число перестанет означать нагрузку).
	if !isReadOnlyOrMgmtEndpoint(r.URL.Path) {
		atomic.AddInt64(&p.totalAttempts, 1)
	}

	// R628: RPC-coordinator и virtual-router (включая pool по placement policy)
	// вынесены в proxy_interceptors.go, порядок обработки не меняется.
	if p.tryInterceptRPCCoordinatorR628(w, r) {
		return
	}
	if p.tryInterceptVirtualRouterR628(w, r) {
		return
	}

	// Единый разбор тела запроса (избегаем повторного чтения в recordRecentClient + proxyRequest)
	parsed := p.parseRequestBody(r)
	if parsed.TooLarge {
		sendBodyTooLarge(w, r)
		return
	}
	model := parsed.Model
	isStream := parsed.Stream
	// Кладём разобранное тело в контекст: determineRequestBackendType и
	// slot-handler'ы переиспользуют его без повторного парсинга body.
	r = withParsedRequest(r, parsed)
	// R910: ранняя identity чата (для generic-путей, которые не зовут
	// resolveInferenceKeysR378) и факты запроса в кольцо диагностики.
	p.captureChatIdentityR910(r)
	r = p.captureModelRequestDiagR910(r, parsed, rid)
	// R493 (этап 1): единое решение о запросе — и в контекст, явным ключом.
	r = withRequestPlanR493(r, parsed.Plan)

	// Определяем требуемый тип бэкенда из URL запроса
	bt := p.determineRequestBackendType(r)
	allowedTypes := p.getAllowedTypesList(bt)

	// Трекинг всех клиентов для монитора (использует уже распарсенные данные)
	p.recordRecentClientParsed(r, parsed)

	// R1108: единый in-flight учёт для всех inference-путей (stream и
	// non-stream). Регистрируем до выбора бэкенда и снимаем в defer на выходе;
	// session/chat/phase дописываются по мере разрешения.
	if p.inflight != nil && model != "" && !isReadOnlyOrMgmtEndpoint(r.URL.Path) {
		clientKey, clientSource := p.stableClientKeyR910(r)
		chat, _ := chatIdentityFromContextR910(r.Context())
		clientName := p.getClientName(r)
		promptTokens, promptSource := p.promptEstimateTokensR1123(parsed.RawBody, r.URL.Path)
		outputBudget := 0
		if parsed.Plan != nil {
			outputBudget = parsed.Plan.OutputLimit
		}
		p.inflight.Begin(types.InflightRequest{
			RequestID:          rid,
			ParentSessionID:    parentSessionIDFromRequestR1123(r),
			ChatID:             chat.ID,
			ChatKey:            chat.Key,
			ChatSource:         chat.Source,
			ClientKey:          clientKey,
			ClientSource:       clientSource,
			ClientName:         clientName,
			ClientIP:           p.getClientRealIP(r),
			UserAgent:          r.UserAgent(),
			Model:              model,
			BackendID:          "",
			Path:               r.URL.Path,
			Stream:             isStream,
			Phase:              stageSelectR477,
			PromptTokens:       promptTokens,
			PromptTokensSource: promptSource,
			RequestedNCtx:      parsed.NumCtx,
			OutputBudget:       outputBudget,
		})
		r = withInflightRequestR1108(r, p.inflight, rid)
		defer p.finishInflightRequestR1123(rid)
	}

	// R72 (P0) + R76 (P3): placement policy — решение о размещении модели.
	//
	// Решение видно в логах, в счётчиках GET /api/v1/placement и в заголовках
	// ответа. R76 добавил §6 плана: если политика не может обслужить
	// заявленную стратегию, а `placement.fallback=error` (default) — отвечаем
	// явной 503 с причиной, а не подменяем стратегию молча. При `fallback=single`
	// запрос обслуживается обычным путём, но деградация видна в заголовке
	// X-LB-Placement-Fallback.
	if model != "" {
		sizeGB := float64(p.getModelSizeBytes(model)) / (1024 * 1024 * 1024)
		decision := p.ResolvePlacement(model, sizeGB, r.Header.Get("X-LB-Placement"))
		p.recordPlacementDecision(decision)

		if reason, reject := p.placementRejection(decision); reject {
			writePlacementUnavailable(w, decision, reason)
			return
		}

		declaredStrategy := decision.Strategy
		// R79: деградировавшая стратегия (не хватает бэкендов для копий)
		// исполняется как single — клиент не должен видеть X-LB-Placement:
		// replicated, если фактически отвечает одна копия. При fallback=single
		// (или auto.allowDegraded=true) запрос обслуживается, но подмена видна
		// в заголовках: X-LB-Placement = фактически исполненная стратегия,
		// X-LB-Placement-Fallback = заявленная политикой.
		if !decision.Executable || (decision.Degraded && decision.Strategy != types.PlacementSingle) {
			// fallback=single (иначе мы бы уже отказали): исполняем обычный путь.
			w.Header().Set("X-LB-Placement-Fallback", string(declaredStrategy))
			decision.Strategy = types.PlacementSingle
		}
		w.Header().Set("X-LB-Placement", string(decision.Strategy))
		w.Header().Set("X-LB-Placement-Source", string(decision.Source))
		if decision.Source != PlacementSourceDisabled {
			ridLog(ctxWithRID).Debugw(i18n.T("balancer.proxy.placement_decision_debug"),
				"model", model, "strategy", decision.Strategy,
				"declared_strategy", declaredStrategy,
				"source", decision.Source, "reason", decision.Reason,
				"rule", decision.MatchedRule, "model_size_gb", sizeGB,
				"executable", decision.Executable, "degraded", decision.Degraded)
		}
	}

	// Round 27 follow-up (v0.5.15): disabled-profile check на самом раннем
	// этапе ServeHTTP — до routeRequest, до selectBackend, до любого proxy.
	//
	// Почему здесь, а не в ensureModelLoadedOnBackend (как было в v0.5.15.1):
	//   - В mixed mode (bt == "") /api/chat и /api/generate идут через main
	//     proxy flow, который НЕ вызывает ensureModelLoadedOnBackend для
	//     уже-загруженных моделей (они идут сразу в proxyRequest).
	//   - Только llamacpp_router.Route → handleChat вызывает ensureModelLoadedOnBackend,
	//     но это срабатывает только при bt == BackendTypeLlamaCpp.
	//   - В default bundled-full config (single llama.cpp backend) bt == "" → fall
	//     through → proxyRequest → cppworker → SIGABRT.
	//
	// Поэтому ранняя проверка здесь — единственное место, которое ВСЕГДА
	// срабатывает для disabled-модели, независимо от bt и routing path.
	if model != "" {
		if prof, ok := p.GetModelProfile(model); ok && prof.Disabled {
			msg := fmt.Sprintf("model %q is marked as disabled in profile (broken: see profile.notes). "+
				"Request refused. Use a different model or remove the disabled flag from the profile.",
				model)
			ridLog(ctxWithRID).Warnw("ServeHTTP: model disabled in profile, refusing request",
				"path", r.URL.Path, "model", model, "profileNotes", prof.Notes)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"` + msg + `"}`))
			return
		}
	}

	// Очистка зомби-сессий перед обработкой запроса.
	// Предотвращает ситуацию "все бэкенды заняты" из-за старых оборванных сессий.
	p.cleanupZombieSessions()

	path := r.URL.Path
	clientName := p.getClientName(r)

	if r.URL.Path == "/health" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("{\"status\":\"healthy\"}"))
		return
	}

	if r.URL.Path == "/metrics" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "# OllamaLegion balancer metrics\n")
		fmt.Fprintf(w, "healthy 1\n")
		return
	}

	// Оборачиваем ResponseWriter для захвата статус-кода
	sr := &statusRecorder{ResponseWriter: w, statusCode: http.StatusOK}
	w = sr

	isChatOrGenerate := (path == "/api/generate" || path == "/api/chat")
	_ = isChatOrGenerate // используется для логирования/defer ниже

	// Объявляем переменные до defer, чтобы замыкание захватило их финальные значения
	var targetBackend string
	var sessionID string

	// Defer-логирование результата запроса
	defer func() {
		// R1123: статус завершённого вызова должен попасть в recentCalls до
		// finishInflightRequestR1123 (он зарегистрирован раньше и выполнится
		// после этого defer'а — LIFO).
		inflightSetStatusFromCtxR1123(r.Context(), sr.statusCode)
		// R1108: единый счётчик успешных inference-запросов для всех путей
		// (generic, llama.cpp stream/non-stream, OpenAI). Раньше он жил только
		// в generic proxyRequest, поэтому монитор показывал totalRequests=0 при
		// тысячах успешных ответов llama.cpp.
		if model != "" && !isReadOnlyOrMgmtEndpoint(path) && sr.statusCode > 0 && sr.statusCode < 400 {
			atomic.AddInt64(&p.totalRequests, 1)
		}
		if p.proxyLogger == nil {
			return
		}
		durationMs := time.Since(startTime).Milliseconds()
		// R481: request_id и стадия — чтобы запись в «Прокси-логах» можно было
		// связать с логами балансера/воркера и понять, какой компонент дал сбой.
		stageNow, _ := CurrentStageR477(r.Context())
		entry := ProxyLogEntry{
			Timestamp:  startTime,
			Method:     r.Method,
			Path:       path,
			Model:      model,
			ClientIP:   p.getClientRealIP(r),
			UserAgent:  r.UserAgent(),
			ClientName: clientName,
			BackendID:  targetBackend,
			SessionID:  sessionID,
			StatusCode: sr.statusCode,
			DurationMs: durationMs,
			Stream:     isStream,
			RequestID:  rid,
			Stage:      stageNow,
			Transport:  TransportR484(r.Context()),
		}
		// Round 16 (2026-07-10): для 4xx/5xx — заполняем Error field чтобы в WebUI
		// логах (Logs page) видно что произошло. Используем sr.errBody
		// (накоплен в statusRecorder через Write/WriteHeader).
		if sr.statusCode >= 400 && sr.errBody != "" {
			entry.Error = sr.errBody
		}
		p.proxyLogger.Append(entry)
	}()

	ctx := context.WithValue(r.Context(), modelContextKey, model)
	ctx = context.WithValue(ctx, streamContextKey, isStream)
	r = r.WithContext(ctx)
	// R1218: one immutable identity for this request. Subsequent calls from
	// handlers and proxyRequest return this value instead of re-deriving it.
	// The holder was attached before request trace so diagnostics see it too.
	sessionID = p.getSessionIDWithModel(r, clientName, model)
	// R910: чат/владелец для generic-пути (включая R659). Раньше identity
	// считалась только в llama/OpenAI-обработчиках, и сессии/Ollama теряли чат.
	p.bindSessionChatR910(r, clientName, model, sessionID)
	if p.routeRequest(w, r) {
		return
	}

	if sessionID != "" && p.config.Balancing.SessionStickiness && !isEmbeddingsRequest(path) {
		// Для всех клиентских запросов (chat, generate) используем session stickiness
		// Embeddings (/api/embed, /api/embeddings) исключаются — они не требуют привязки к сессии
		if session := p.sessionMgr.Get(sessionID); session != nil {
			// R66c (2026-09-22): BackendID читаем через снимок под мьютексом.
			// Раньше здесь было `targetBackend = session.BackendID` по общему
			// указателю, который параллельно переписывает SessionManager.Set
			// (строка ниже) — гонка на каждом кластере с двумя одновременными
			// запросами от одного клиента (session id общий).
			targetBackend, _ = p.sessionMgr.GetBackendID(sessionID)

			p.mu.RLock()
			backendState, exists := p.backends[targetBackend]
			p.mu.RUnlock()

			// R66c: статус бэкенда — под state.mu (его пишут
			// UpdateBackendStatus/EvacuateBackend/agent_manager).
			backendHealthy := false
			if exists && backendState != nil {
				backendState.mu.Lock()
				backendHealthy = backendState.Backend.Status == types.StatusHealthy && !backendDisabledGloballyState(backendState)
				backendState.mu.Unlock()
			}

			if !exists || !backendHealthy {
				logger.Get().Warnw("session backend unavailable, selecting new backend",
					"session_backend", targetBackend,
					"exists", exists,
				)
				targetBackend = ""
			} else {
				// R118.5 (2026-10-14): ПРИВЯЗКА К КОПИИ, КОТОРАЯ НЕ ПОКРЫВАЕТ ОКНО.
				//
				// Живой дефект: сессия клиента была привязана к копии модели с окном
				// 4096 на слот, клиент просил 8192 — при этом на мастере лежала
				// подготовленная копия с 16384 на слот. Запрос уходил в привязанную
				// копию, preflight планировал reload, cppworker отвечал 422, клиент
				// ждал ~33 с и получал окно меньше заготовленного. Теперь, если
				// привязанная копия окно не покрывает, а другая ГОТОВАЯ копия
				// покрывает — перепривязываемся (это и есть «prepared copy wins»).
				if parsed.NumCtx > 0 && !p.modelCopyCoversWindow(targetBackend, model, parsed.NumCtx) {
					if better, why := p.selectModelCopyForWindow(model, parsed.NumCtx, nil, allowedTypes); better != "" && better != targetBackend {
						logger.Get().Infow(i18n.T("balancer.proxy.session_restick_copy_not_covering_window_info"),
							"session", sessionID, "model", model,
							"from", targetBackend, "to", better,
							"requested_n_ctx", parsed.NumCtx, "reason", why)
						targetBackend = better
					}
				}

				forceRebalance := false
				backendState.mu.Lock()
				active := backendState.ActiveReqs
				maxReqs := backendState.Backend.EffectiveMaxConcurrentRequests()
				backendState.mu.Unlock()

				// R139 (2026-10-16): нагрузку ЭТОЙ ЖЕ сессии не считаем поводом
				// уводить её на другой backend.
				//
				// Живой дефект (deepseek harness через балансер, длинная
				// генерация): сессия привязана к прогретой копии, её
				// собственный стрим в полёте (ActiveReqs=1 при
				// MaxConcurrentReqs=1) — и следующий запрос той же сессии
				// «ребалансировался» на менее загруженный backend, где модели
				// нет и её надо грузить заново. Клиент получает десятки секунд
				// тишины (pi-ai stream idle timeout 300000ms), а если тот
				// воркер затем падает — EOF/502. Сессия должна дождаться
				// СВОЕГО слота на прогретой копии.
				//
				// Чужую нагрузку (другие сессии) учитываем как раньше:
				// ребалансировка ради справедливости сохраняется.
				own := p.sessionInflight(sessionID)
				foreign := active - own
				if foreign < 0 {
					foreign = 0
				}

				if maxReqs > 0 && foreign > 0 {
					loadRatio := float64(foreign) / float64(maxReqs)
					if loadRatio >= 1.0 {
						forceRebalance = true
					}
					if loadRatio > 0.50 || forceRebalance {
						// R459 (2026-11-06): «менее загруженный» не значит
						// «лучше». Живой дефект: живую сессию увели на копию с
						// МЕНЬШИМ окном (32768 против 65536 на слот), и
						// агентский ход сломался — контекст перестал
						// помещаться посреди работы. Переезд на холодный
						// бэкенд (модели нет) — тот же класс: unload+load
						// посреди сессии. Отсекаем таких кандидатов в том же
						// проходе отбора, а не после.
						// R480 (P1-4): «нужное окно» считается как
						// max(потребность запроса + резерв, окно АКТИВНОЙ
						// сессии) — вариант C из
						// docs/architecture/r459-window-policy-options.ru.md.
						// Раньше need всегда равнялся окну сессии, и короткий
						// запрос не мог уехать с занятой широкой копии.
						moveGate := p.sessionMoveGateR480(targetBackend, model, sessionID, parsed.NumCtx,
							p.promptTokensForMoveR480(parsed.RawBody, path))
						altBackend := p.findLessLoadedBackendWithModelWhere(model, targetBackend, allowedTypes, moveGate)
						if altBackend != "" {
							logger.Get().Infow("rebalancing session to less loaded backend (same model)",
								"session", sessionID, "from", targetBackend, "to", altBackend,
								"load_ratio", loadRatio, "force", forceRebalance,
								"window_gate", "R459")
							targetBackend = altBackend
						} else {
							altBackend = p.findLessLoadedBackendAnyWhere(model, targetBackend, allowedTypes, moveGate)
							if altBackend != "" {
								logger.Get().Infow("rebalancing session to less loaded backend (any)",
									"session", sessionID, "from", targetBackend, "to", altBackend,
									"load_ratio", loadRatio, "force", forceRebalance,
									"window_gate", "R459")
								targetBackend = altBackend
							} else if forceRebalance {
								// R493 (долг 12m): уровень зависит от того, примет ли
								// запрос единая очередь — см. logForceRebalanceNoAltR493.
								logForceRebalanceNoAltR493(sessionID, targetBackend, loadRatio)
								targetBackend = ""
							}
						}
					}
				}

				// Always update session binding — new backend or re-sticky to current
				if targetBackend != "" && p.config.Balancing.SessionStickiness {
					p.sessionMgr.SetWithProtocol(sessionID, targetBackend, model, clientName, p.getClientRealIP(r), r.UserAgent(), RequestProtocol(r.URL.Path))
				}
			}
		}
	}

	if targetBackend == "" {
		// Round 22 (2026-08-03): read/mgmt endpoints (show, pull, copy, create,
		// delete, push, blobs, models, models/files) НЕ требуют загруженной
		// модели. Пропускаем SyncModelLoad (P3 warmup), иначе balancer
		// зависает на 10-30s ожидая load модели, которая endpoint'у не нужна.
		// ТАКЖЕ пропускаем VRAM headroom check в selectBackend (P1), потому что
		// read operations не нагружают GPU — они могут работать при 95% VRAM.
		skipWarmup := isReadOnlyOrMgmtEndpoint(path)
		if skipWarmup {
			round22SkipWarmupTotal.Add(1)
		}
		if skipWarmup {
			// Для read/mgmt — выбираем backend минуя VRAM check.
			// Сначала ищем backend где модель загружена, потом любой healthy.
			targetBackend = p.findModelOnAnyBackendNoVRAMCheck(model, bt)
			if targetBackend == "" {
				targetBackend = p.selectAnyHealthy(bt)
			}
		} else {
			// R118.5: при нескольких загруженных копиях предпочитаем ту, что
			// покрывает окно клиента (см. model_copy_window.go).
			targetBackend = p.selectBackendPreferWindow(model, bt, parsed.NumCtx)
		}
		if targetBackend != "" && p.config.Balancing.SessionStickiness && !isEmbeddingsRequest(path) {
			sessionID = p.getSessionIDWithModel(r, clientName, model)
			p.bindSessionChatR910(r, clientName, model, sessionID)
			// R696: привязка создаётся ТОЛЬКО на узел, где модель есть.
			//
			// ЖИВОЙ ДЕФЕКТ (архив второго стенда, r681): selectBackendPreferWindow
			// отдавал простаивающий ASTRA-I9, где нужной модели НЕТ, и привязка
			// сессии создавалась ДО того, как это выяснялось. Дальше за тот же ход
			// срабатывал аварийный обход R303 и перевешивал привязку (3 раза за
			// 13 минут), а если живой копии не находилось — следующий запрос той же
			// сессии возвращался на узел без модели и ждал загрузку. Проверка
			// «модель на узле есть» обязана стоять ДО записи в sessionMgr: это
			// условие корректности привязки, а не её оптимизация.
			//
			// Стоимость: modelAbsentOnBackendR303 отвечает из кэша метрик, а живой
			// опрос делает только когда кэш молчит (и кэширует результат).
			if ok, why := p.sessionBindAllowedR696(targetBackend, model, skipWarmup); ok {
				p.sessionMgr.SetWithProtocol(sessionID, targetBackend, model, clientName, p.getClientRealIP(r), r.UserAgent(), RequestProtocol(r.URL.Path))
			} else if logger.Get() != nil {
				logger.Get().Infow("R696: привязка сессии не создана — на выбранном узле модели нет",
					"session", sessionID, "backend", targetBackend, "model", model,
					"reason", why, "next_step", "следующий выбор/обход R303 решит заново")
			}
		}
	}

	// R303 (D4): залипшая сессия НЕ должна держать запрос на узле, где модели нет,
	// пока она жива на другом узле.
	//
	// ЖИВОЙ ДЕФЕКТ (двухузловой отчёт, D4): донор держал gemma, кэш метрик этого
	// ещё не видел (поллер раз в ~30 c), запрос попадал на пустой мастер, preflight
	// планировал загрузку с нуля и держал клиента 300 c, после чего отдавал 503
	// «being reloaded to n_ctx=32768 (loaded=0)» — при живой модели рядом.
	//
	// Здесь проверка стоит ДО слотов и до выбора транспорта, поэтому она работает
	// и для залипшей сессии (ветка выше выставила targetBackend из sessionMgr и
	// selectBackendPreferWindow уже не вызывался). Цена: живой опрос только когда
	// кэш о модели на этом узле молчит И модель там действительно отсутствует;
	// результат опроса кэшируется на несколько секунд (live_copy_probe.go).
	if targetBackend != "" && model != "" && !isReadOnlyOrMgmtEndpoint(path) &&
		p.modelAbsentOnBackendR303(targetBackend, model) {
		alt, altPerSeq, hasAlt := p.findLiveLoadedCopyR303(model, parsed.NumCtx,
			map[string]bool{targetBackend: true})
		// R869: спасение залипшей сессии имеет смысл ТОЛЬКО если живая копия
		// обслуживает запрос как есть.
		//
		// ЖИВОЙ ДЕФЕКТ (A10-126). Выбор (в т.ч. R293-размещение) отправлял запрос
		// на свободный узел, чтобы ПОДНЯТЬ там модель с нужным окном. Этот блок
		// видел «на выбранном узле модели нет» и перевешивал запрос обратно на
		// загруженную копию — у которой окно меньше запрошенного и расти ему
		// некуда. Размещение отменялось, клиент получал 503 «окно не вырастет»,
		// и на каждом повторе всё повторялось.
		// Поэтому «модель есть» недостаточно: нужна копия, покрывающая окно.
		rescueCoversWindow := parsed.NumCtx <= 0 || altPerSeq <= 0 || altPerSeq >= parsed.NumCtx
		if hasAlt && !rescueCoversWindow && logger.Get() != nil {
			logger.Get().Infow("R303: залипшая сессия НЕ перевозится — живая копия окно не покрывает (R869)",
				"session", sessionID, "model", model, "from", targetBackend, "live_copy", alt,
				"live_copy_per_seq", altPerSeq, "requested_n_ctx", parsed.NumCtx,
				"decision", "оставляем выбранный узел: он поднимет модель с нужным окном")
			hasAlt = false
		}
		if hasAlt {
			logger.Get().Warnw("R303: сессия залипла на узле без модели — переезжаем туда, где она загружена",
				"session", sessionID, "model", model, "from", targetBackend, "to", alt,
				"reason", "sticky_backend_model_absent",
				"alt_loaded_per_seq", altPerSeq, "requested_n_ctx", parsed.NumCtx,
				"covers_request", parsed.NumCtx <= 0 || altPerSeq >= parsed.NumCtx,
				// D5 (2026-11-25): ЯВНЫЙ ПРИЗНАК ОБХОДА РЕСУРСНОГО ГЕЙТА.
				//
				// R303 перевозит заявку туда, где модель уже загружена, НЕ
				// спрашивая жёсткие лимиты (диск/RAM) — это сознательное
				// спасение живой сессии: иначе запрос ждал бы ресурсов, хотя
				// готовая копия уже работает. Живой разбор второго стенда
				// показал обратную сторону: снаружи это выглядит как «с чужого
				// IP обслуживается, а с моего — нет», и по логу нельзя было
				// понять, что ресурсный гейт был обойдён, а не пройден.
				// Теперь обход назван в самом событии, чтобы разбор не гадал.
				"resource_gate_bypassed", true,
				"bypass_policy", "r303_rescue_loaded_copy")
			targetBackend = alt
			// Привязку сессии перевешиваем на новый узел: иначе следующий запрос
			// той же сессии снова вернётся на узел без модели (пинг-понг 503).
			if sessionID != "" && p.config.Balancing.SessionStickiness && !isEmbeddingsRequest(path) {
				p.sessionMgr.SetWithProtocol(sessionID, targetBackend, model, clientName,
					p.getClientRealIP(r), r.UserAgent(), RequestProtocol(r.URL.Path))
			}
		}
	}

	// R757 (2026-11-25): ФАЙЛА МОДЕЛИ НЕТ НА ВЫБРАННОМ УЗЛЕ — ПЕРЕЕЗЖАЕМ ТУДА,
	// ГДЕ ОН ЕСТЬ.
	//
	// ЖИВАЯ ЖАЛОБА (архив второго стенда, 06:10): «она не стартанула с запроса от
	// пользователя, а поднятая вручную работала». Разбор лога: выбор отдал
	// A10-126, где файла модели НЕТ (каталог это знал — `R696: привязка сессии не
	// создана ... reason=model_absent_on_backend`), а сам файл лежал на
	// cppworker-gpu-bundled-agent. Гейт автозагрузки честно попытался поднять
	// модель именно на A10-126, воркер ответил `model ... not found in ./models`,
	// и клиент получил терминальный 404 (`model_not_found`, R325.2). Ручная
	// загрузка на узле, где файл есть, подняла модель за 8.2 с.
	//
	// ПОЧЕМУ ЭТОГО НЕ ЛОВИЛИ РАНЬШЕ. R303 спасает только когда модель УЖЕ
	// загружена на другом узле (живая копия). Здесь живых копий не было: модель
	// только что выгрузили/пересобрали, и «правильный» узел определялся именно
	// наличием ФАЙЛА на диске, а не содержимым VRAM. R552 учит выбор под загрузку
	// смотреть в каталог, но применяется он на этапах очереди, а не к уже
	// выбранному узлу.
	//
	// ПОЧЕМУ НЕЛЬЗЯ ПРОСТО ОТДАТЬ 404. Ожидание не поможет только тогда, когда
	// файла нет НИГДЕ в кластере. Если файл есть на другом узле, заявка обязана
	// поехать туда: это ровно тот случай, где пользователь видел «не стартанула»,
	// хотя кластер был готов работать.
	//
	// Условия намеренно узкие: каталог выбранного узла ПРОЧИТАН (known, без
	// dirErr) и файла там нет; модель на этом узле НЕ загружена (иначе каталог
	// устарел, а копия в памяти рабочая); и файл есть хотя бы на одном другом
	// узле. Пока каталог не опрошен — поведение прежнее (никаких догадок).
	if targetBackend != "" && model != "" && !isReadOnlyOrMgmtEndpoint(path) {
		if alt, reason := p.relocateToFileNodeR757(targetBackend, model, allowedTypes); alt != "" && alt != targetBackend {
			logger.Get().Warnw("R757: на выбранном узле НЕТ файла модели — переезжаем туда, где он есть",
				"session", sessionID, "model", model, "from", targetBackend, "to", alt,
				"reason", reason,
				"consequence_if_not", "воркер ответил бы 404 model_not_found без ожидания загрузки (R325.2)")
			targetBackend = alt
			// Привязку сессии перевешиваем: иначе следующий запрос той же сессии
			// снова вернётся на узел без файла (тот же пинг-понг, что в R303/R696).
			if sessionID != "" && p.config.Balancing.SessionStickiness && !isEmbeddingsRequest(path) {
				p.sessionMgr.SetWithProtocol(sessionID, targetBackend, model, clientName,
					p.getClientRealIP(r), r.UserAgent(), RequestProtocol(r.URL.Path))
			}
		} else if reason == reasonFileAbsentEverywhereR757 {
			logger.Get().Warnw("R757: файла модели нет на выбранном узле и не найдено узла, где он есть",
				"session", sessionID, "model", model, "backend", targetBackend,
				"reason", reason,
				"hint", "проверьте, на какой узел скопирован GGUF, и обновите каталог моделей")
		}
	}

	// R914 + R1123: generic /api/chat (OpenWebUI) раньше не попадал в
	// контекст-оптимизатор — он был подключён только в handler-путях. Поэтому
	// клиент без собственной компакции получал 413 client_context_window_exceeded,
	// даже когда оптимизатор включён. Здесь тело уже прошло выбор бэкенда (и
	// возможный R757-переезд), но ещё не взяло слот/не ушло в preflight: это та
	// же точка «последнего рубежа перед отказом», что и в handler-путях.
	//
	// Исходное тело оставляем в контексте для context_guard: проверка хода и
	// session identity обязаны идти по тому, что прислал клиент.
	if targetBackend != "" && model != "" && isChatOrGenerate {
		originalBody := parsed.RawBody
		if nb, ok := p.applyContextOptimizerR914(r, targetBackend, model, originalBody); ok {
			parsed.RawBody = nb
			r.Body = io.NopCloser(bytes.NewReader(nb))
			r.ContentLength = int64(len(nb))
			r.Header.Set("Content-Length", fmt.Sprintf("%d", len(nb)))
			r = withContextOptOriginalBodyR914(r, originalBody)
			p.primePromptEstimateR1123(r, nb, path)
			logger.Get().Infow("R914: generic path compacted context before preflight",
				"session", sessionID, "model", model, "backend", targetBackend,
				"before_bytes", len(originalBody), "after_bytes", len(nb),
				"path", path)
		}
	}

	// Переменная для отслеживания захваченного бэкенда.
	// Используем указатель на строку чтобы корректно обрабатывать
	// освобождение слота в defer без двойного освобождения.
	var acquiredBackend string
	// R73: release-функция lease единой очереди (admission). Если она задана —
	// освобождение слота и учёт per-session inflight делает именно она, чтобы
	// не было двойного releaseSlot.
	var releaseLease func()
	releaseAcquired := func() {
		if releaseLease != nil {
			releaseLease()
			releaseLease = nil
			acquiredBackend = ""
			return
		}
		if acquiredBackend != "" {
			p.releaseSlotForModel(acquiredBackend, model)
			acquiredBackend = ""
		}
	}
	// Гарантированное освобождение слота при любом выходе из ServeHTTP
	defer releaseAcquired()

	// Round 22 (2026-08-03): read/mgmt endpoints НЕ берут slot. Это короткие
	// операции (HTTP GET, сканирование файлов, ответ из in-memory кэша).
	// Брать slot для них — тратить concurrency budget бэкенда. Если бы
	// взяли slot для /api/show, balancer завис бы на slot-wait когда
	// все слоты заняты inference-запросами (Round 22 BUG #13).
	readOnlyOrMgmt := isReadOnlyOrMgmtEndpoint(path)

	// Атомарный захват слота с retry при неудаче
	if targetBackend != "" && !readOnlyOrMgmt {
		if p.tryAcquireSlotForModel(targetBackend, model) {
			acquiredBackend = targetBackend
		}
	}

	// Round 22 (2026-08-03): для read/mgmt endpoints — slot не берём,
	// но acquiredBackend всё равно ставим = targetBackend чтобы дальнейший
	// flow (proxyRequest) работал без slot-wait.
	if readOnlyOrMgmt && targetBackend != "" {
		acquiredBackend = targetBackend
	}

	// Если не удалось захватить слот на выбранном бэкенде — пробуем другие
	if targetBackend != "" && acquiredBackend == "" && !readOnlyOrMgmt {
		attemptedBackends := map[string]bool{targetBackend: true}
		const maxRetries = 10
		// R480 (P1-6): уход с занятого слота — тоже переезд живой сессии, и он
		// обязан проходить тот же гейт «нужного окна», что и ребалансировка.
		// Раньше этот путь выбирал копию только по загрузке.
		altGate := p.sessionMoveGateR480(targetBackend, model, sessionID, parsed.NumCtx,
			p.promptTokensForMoveR480(parsed.RawBody, path))
		for retry := 0; retry < maxRetries; retry++ {
			altBackend := p.selectBackendExcludingGatedR480(model, attemptedBackends, bt, altGate)
			if altBackend == "" {
				break
			}
			if p.tryAcquireSlotForModel(altBackend, model) {
				acquiredBackend = altBackend
				targetBackend = altBackend
				if sessionID != "" && p.config.Balancing.SessionStickiness && !isEmbeddingsRequest(path) {
					p.sessionMgr.SetWithProtocol(sessionID, targetBackend, model, clientName, p.getClientRealIP(r), r.UserAgent(), RequestProtocol(r.URL.Path))
				}
				logger.Get().Infow("acquired slot on alternate backend",
					"backend", targetBackend, "original", attemptedBackends)
				break
			}
			attemptedBackends[altBackend] = true
		}
	}

	// R301 (2026-10-29): «окно не вырастет» решается ДО admission-очереди.
	//
	// ЖИВОЙ ДЕФЕКТ (стенд 573a03a3, нативная поверхность Ollama :18080).
	// Второй запрос с options.num_ctx=16384 при загруженных 8192 встал в
	// unified queue (wait_max_sec=900) рядом с активным стримом и был отменён
	// клиентом через 120 с: «клиент отменил запрос, пока ждал слот». Ответ
	// «окно сейчас не вырастет» был известен в ту же миллисекунду.
	//
	// Почему guard'ы не спасали: R288/R299 стоят на пути LlamaCppRouter
	// (handleChat/handleGenerate) и на входе preflight'а в транспорте — оба
	// ПОСЛЕ этой очереди. Это ровно тот класс дефекта, который в серии уже
	// повторялся: новый путь не проходит через общий механизм.
	//
	// Проверка ничего не занимает и ничего не перезагружает: только кэш метрик
	// (growthVerdictR301). Тело отказа — стандартное «отложено» (R291/R299), без
	// нового формата: клиент обрабатывает его тем же правилом, что и остальные.
	if !readOnlyOrMgmt && acquiredBackend == "" && model != "" && parsed != nil && len(parsed.RawBody) > 0 {
		// Бэкенд для чисел — тот, где у модели САМОЕ ШИРОКОЕ загруженное окно.
		//
		// Живой факт (стенд 146307dd): при двух копиях (одна из них — мёртвый
		// донор со старыми метриками) отказ показывал loaded=32768, тогда как
		// реально загруженное окно живой копии было 8192/4096. Отказ,
		// посчитанный по меньшей копии, запретил бы запрос, который другая
		// копия обслуживает; поэтому берём максимум из наблюдений, а числа в
		// теле называют этот максимум (в логе — какой именно бэкенд).
		guardBackend := p.backendWithLoadedModelR301(model)
		if guardBackend == "" {
			guardBackend = targetBackend
		}
		if guardBackend != "" {
			v := p.growthVerdictR301(RequestIDFromContext(r.Context()), guardBackend, model, parsed.RawBody, path, parsed.Stream)
			switch {
			case v.Grow, v.WaitReload:
				// R385/R869: окно можно поднять (Grow) или уже поднимается
				// (WaitReload). Запускаем рост при необходимости и ЖДЁМ его — так
				// же, как транспорт llama.cpp-пути (serveAfterGrowthWaitR869).
				//
				// ЖИВОЙ ДЕФЕКТ (A10-126, нативная поверхность Ollama). Здесь стоял
				// «trigger + 503 сразу», поэтому из трёх одновременных клиентов
				// обслуживались два (тем повезло попасть в ветку Defer, где
				// ожидание уже было), а третий получал 503 с просьбой повторить —
				// хотя окно поднималось за 300 мс. Теперь ожидание одно на оба пути.
				logGrowthVerdictR301("servehttp-before-admission", guardBackend, model, path, v)
				served, ok := p.serveAfterGrowthWaitR869(r.Context(), guardBackend, model, parsed.RawBody, v)
				if ok {
					// Рост доведён до конца: обслуживаем ТОТ ЖЕ запрос на узле, где
					// окно выросло. Тело без num_ctx — воркер возьмёт своё окно;
					// гейт очереди продолжает сравнивать с запрошенным окном
					// (parsed.NumCtx), поэтому заявка не уедет на узкую копию.
					parsed.RawBody = served
					r.Body = io.NopCloser(bytes.NewReader(served))
					targetBackend = guardBackend
					if sessionID != "" && p.config.Balancing.SessionStickiness && !isEmbeddingsRequest(path) {
						p.sessionMgr.SetWithProtocol(sessionID, targetBackend, model, clientName,
							p.getClientRealIP(r), r.UserAgent(), RequestProtocol(r.URL.Path))
					}
					break
				}
				w.Header().Set("X-NCtx-Reload-Decision", "context-growth-starting")
				// R447: тело пишет ЧИСЛА ВЕРДИКТА (перезагрузка выше уже могла
				// изменить метрики — иначе тело и текст описывали бы разные
				// состояния мира).
				writePreflightDeferredR299Ctx(w, p, withGrowthNumbersR447(r.Context(), v),
					guardBackend, model, parsed.RawBody, path,
					growthStartsMessageR385(model, v), streamGrowthRetryAfterSecR385)
				return
			case v.Defer:
				logGrowthVerdictR301("servehttp-before-admission", guardBackend, model, path, v)
				w.Header().Set("X-NCtx-Reload-Decision", "context-growth")
				writePreflightDeferredR299Ctx(w, p, withGrowthNumbersR447(r.Context(), v),
					guardBackend, model, parsed.RawBody, path,
					growthDeferMessageR301(model, v), growthDeferRetryAfterSecR447)
				return
			}
		}
	}

	// R659 (2026-11-20): заявка не получила слот ни на одной прогретой копии —
	// здесь (после решения R301 о росте окна, до очереди) создаём ёмкость:
	// свободный узел, где модель поднимается с нужным окном, начинает загрузку.
	// Подробности и границы правила — cold_load_placement.go.
	if !readOnlyOrMgmt && acquiredBackend == "" && parsed != nil {
		p.startColdLoadBeforeQueueR659(model, bt, parsed, targetBackend, sessionID, path)
	}

	if acquiredBackend == "" {
		// Round 22 (2026-08-03): read/mgmt endpoints не идут в очередь —
		// они короткие операции, queueing тратит время впустую.
		if readOnlyOrMgmt {
			// Fallback: если не выбрали backend (нет healthy) — return 503
			http.Error(w, "Service unavailable - no healthy backends for read endpoint", http.StatusServiceUnavailable)
			return
		}

		// R73 (2026-09-24): ЕДИНАЯ ОЧЕРЕДЬ. До R73 здесь был legacy QueueManager
		// (пул worker'ов + канал), то есть у Ollama-пути и llama.cpp-пути были
		// РАЗНЫЕ очереди: разные лимиты (queueTimeout против
		// LB_ADMISSION_WAIT_SEC), разная справедливость (у legacy её не было) и
		// разная наблюдаемость. Теперь Ollama-путь ждёт слот в той же
		// admission-очереди и с теми же заголовками X-Queue-*.
		sessionKey := sessionID
		if sessionKey == "" {
			sessionKey = RequestSessionKey(r, nil)
		}
		waited, position := time.Duration(0), 0
		// R329 (2026-10-30): ждущий запрос виден в мониторе и на ЭТОМ пути.
		//
		// Строка «ждёт слот» сначала появилась только в per-backend admission
		// (acquireInferenceAdmission), но Ollama-поверхность ждёт в ЕДИНОЙ очереди
		// (waitForInferenceBackend) — то есть живой запрос Cline/OpenWebUI снова
		// был невидим на мониторе (current_size рос, pending пуст). Регистрируем
		// строку здесь, до ожидания, и снимаем при выходе.
		pendingRow := p.noteAdmissionPendingR329(model, "unified")
		defer p.clearAdmissionPendingR329(pendingRow)
		// R480 (P1-7, P1-8): если сессия привязана к прогретой копии, очередь
		// не выдаёт слот на «холодной»/узкой копии мимо гейта R459 — запрос
		// ждёт слот своей копии (правило R139). Новая сессия (нет привязки)
		// идёт по прежнему пути: ей нужен любой свободный слот. Причины отказа
		// попадают в why_queued вместе с гейтом окна (P1-8).
		sessionFromBackend := ""
		if sessionKey != "" && p.config.Balancing.SessionStickiness && p.sessionMgr != nil {
			// R480: снимок под блокировкой (R66c) — Get() отдаёт общий
			// указатель, и -race ловил гонку с параллельным Set.
			//
			// R493 (2026-11-11): привязка — ПРЕДПОЧТЕНИЕ, а не замок.
			//
			// R493-уточнение (2026-11-12, по архиву стенда): «предпочтение»
			// отдаёт бэкенд только при свободном слоте, но ИСТОЧНИКОМ ОКНА для
			// гейта R459 он остаётся всегда. Иначе при занятой копии гейт не
			// строится вовсе, и очередь берёт свободную копию с МЕНЬШИМ окном:
			// живой итог — уход на A10-126 (131072 < 198656), загрузки на
			// 8-гигабайтные узлы и 503 на стадии select_backend.
			//
			// Решение оператора: занята копия, а бэкенд с нужным окном есть —
			// ставим заявку в очередь К НЕМУ; свободная копия используется, если
			// её окно не меньше нужного (это и проверяет гейт).
			sessionFromBackend = p.stickyBackendForGateR493(sessionKey)
			// R813 (2026-11-30): «копия занята, ждём её слот» — устойчивое
			// положение заявки, а не событие хода. Печатается не чаще раза в
			// минуту на бэкенд (правило R488): иначе один клиент в цикле повторов
			// вытесняет из кольца то, ради чего архив открывают.
			if preferred := p.stickyBackendIfAvailableR493(sessionKey); preferred == "" &&
				sessionFromBackend != "" && logger.Get() != nil &&
				softLogAllowedR488(sessionFromBackend, "session_copy_busy", time.Now(), softLogEveryR488) {
				logger.Get().Infow("R493: у копии сессии нет свободного слота — ждём её слот или копию с нужным окном",
					"session", sessionKey, "backend", sessionFromBackend, "model", model)
			}
		}
		unifiedBackend, unifiedRelease, unifiedWaited, unifiedPosition, waitErr :=
			p.waitForInferenceBackendWithMoveR480(ctxWithRID, model, bt, sessionKey, sessionFromBackend,
				parsed.NumCtx, p.promptTokensForMoveR480(parsed.RawBody, path),
				p.requestLoadSpecForColdLoadR909(model, parsed))
		if waitErr == nil {
			acquiredBackend = unifiedBackend
			targetBackend = unifiedBackend
			releaseLease = unifiedRelease
			waited, position = unifiedWaited, unifiedPosition
			// Те же заголовки, что на handler-пути — через общий сеттер
			// (queue_headers.go): клиент видит ожидание одинаково на обеих
			// поверхностях.
			setQueueWaitHeadersR493(w, waited, position)
			if sessionID != "" && p.config.Balancing.SessionStickiness && !isEmbeddingsRequest(path) {
				p.sessionMgr.SetWithProtocol(sessionID, targetBackend, model, clientName, p.getClientRealIP(r), r.UserAgent(), RequestProtocol(r.URL.Path))
			}
			logger.Get().Infow(i18n.T("balancer.proxy.unified_slot_acquired_info"),
				"backend", acquiredBackend, "model", model,
				"waited_ms", waited.Milliseconds(), "position", position)
		} else {
			switch {
			case errors.Is(waitErr, errAdmissionOverloaded):
				// Backpressure: очередь переполнена — быстрый 503 (прежнее
				// поведение queueRequest при заполнении > highWatermark).
				w.Header().Set("Retry-After", "5")
				http.Error(w, "Service overloaded", http.StatusServiceUnavailable)
			case errors.Is(waitErr, errAdmissionTimeout):
				// R117: отчитываемся РЕАЛЬНЫМ бюджетом ожидания (max(admission,
				// auto-load)), иначе клиент видит 300 c там, где ждал 900.
				//
				// R696-fix: в тело 503 передаём «нужное окно» (R459/R480) — иначе
				// свободная копия с меньшим окном не попадала в backend_rejections
				// и выглядела способной взять заявку; оператор не видел причины
				// ожидания именно в гейте окна.
				gateOpts := admissionUnavailableOpts{}
				if sessionFromBackend != "" {
					gateOpts.Need, gateOpts.NeedSource = p.sessionMoveNeedR480(
						sessionFromBackend, model, sessionKey, parsed.NumCtx,
						p.promptTokensForMoveR480(parsed.RawBody, path))
				}
				writeAdmissionUnavailable(w, p, model, sessionKey, position, waited,
					p.admissionWaitBudget(), gateOpts)
			case errors.Is(waitErr, errAdmissionDisabled):
				http.Error(w, "Service unavailable - all backends busy", http.StatusServiceUnavailable)
			default:
				// Клиент отменил запрос, пока ждал слот: отвечать уже некому.
				//
				// R696: но запись в «Прокси-логах» обязана быть ПРАВДИВОЙ. Раньше
				// statusCode оставался дефолтным 200, и живой архив второго стенда
				// показывал `status=200 bytes=0 first_byte_ms=-1`: оборванное
				// клиентом ожидание в очереди выглядело как пустой УСПЕШНЫЙ ответ
				// (при этом клиент действительно видел пустоту и уходил).
				// 499 «клиент закрыл запрос» ничего не отправляет — писателя уже
				// нет, — но делает отмену видимой в логе и в статистике.
				if !sr.wroteHeader {
					sr.statusCode = statusClientClosedR696
					logger.Get().Infow("R696: заявка отменена клиентом до ответа — статус записан как 499",
						"model", model, "session", sessionKey, "request_id", rid)
				}
				logger.Get().Infow(i18n.T("balancer.proxy.unified_request_canceled_info"),
					"model", model, "session", sessionKey, "error", waitErr)
			}
			// Слот не получен — выполняем запрос нечем: выходим (как и раньше
			// при неудачной постановке в legacy-очередь).
			return
		}
	}

	// Выполняем запрос
	err := p.proxyRequest(w, r, acquiredBackend)
	if err == nil {
		return
	}

	// R1121 (2026-12-25): автозагрузка ответила «модели нет на этом узле», но
	// каталог подтверждает файл на другом узле. Немедленно переезжаем туда, а
	// не отдаём клиенту терминальный 404. Слот старого узла уже не нужен.
	var missingFile *ModelMissingFileErrorR1121
	if errors.As(err, &missingFile) {
		if clientAlreadyCommitted(w) {
			logger.Get().Warnw("R1121: повтор на узле с файлом пропущен — ответ уже частично отправлен",
				"backend", missingFile.BackendID, "model", model, "error", missingFile.Err)
			releaseAcquired()
			return
		}
		logger.Get().Warnw("R1121: модель не найдена на выбранном узле — повтор на узле с файлом",
			"from", missingFile.BackendID, "model", model, "error", missingFile.Err)
		releaseAcquired()
		attemptedBackends := map[string]bool{missingFile.BackendID: true}
		lastErr := missingFile.Err
		for attempt := 1; attempt <= 3; attempt++ {
			altBackend := p.findLeastLoadedBackendWithModelOnDiskExcluding(model, attemptedBackends)
			if altBackend == "" {
				break
			}
			if !p.tryAcquireSlotForModel(altBackend, model) {
				attemptedBackends[altBackend] = true
				continue
			}
			acquiredBackend = altBackend
			targetBackend = altBackend
			if sessionID != "" && p.config.Balancing.SessionStickiness && !isEmbeddingsRequest(path) {
				p.sessionMgr.SetWithProtocol(sessionID, altBackend, model, clientName,
					p.getClientRealIP(r), r.UserAgent(), RequestProtocol(r.URL.Path))
			}
			attemptedBackends[altBackend] = true
			logger.Get().Infow("R1121: переезд на узел с файлом модели",
				"from", missingFile.BackendID, "to", altBackend, "model", model, "attempt", attempt)
			err = p.proxyRequest(w, r, altBackend)
			if err == nil {
				return
			}
			var again *ModelMissingFileErrorR1121
			if errors.As(err, &again) {
				lastErr = again.Err
				missingFile = again
				attemptedBackends[again.BackendID] = true
				releaseAcquired()
				continue
			}
			logger.Get().Errorw("R1121: запрос на узле с файлом завершился ошибкой",
				"backend", altBackend, "model", model, "error", err)
			releaseAcquired()
			writeJSON(w, http.StatusBadGateway, map[string]interface{}{
				"error":   fmt.Sprintf("model %q failed after moving to file node %q: %v", model, altBackend, err),
				"model":   model,
				"backend": altBackend,
				"code":    "model_failover_failed",
			})
			return
		}
		nodesWithFile := p.backendsWithModelOnDiskR757(model)
		otherFileNodes := make([]string, 0, len(nodesWithFile))
		for _, id := range nodesWithFile {
			if id != missingFile.BackendID {
				otherFileNodes = append(otherFileNodes, id)
			}
		}
		if len(otherFileNodes) > 0 {
			logger.Get().Warnw("R1121: файл модели есть на других узлах, но свободного слота/узла нет",
				"model", model, "backend", missingFile.BackendID, "nodes_with_file", nodesWithFile)
			w.Header().Set("Retry-After", "5")
			writeJSON(w, http.StatusServiceUnavailable, map[string]interface{}{
				"error": fmt.Sprintf("model %q has a file on %v, but no file-bearing backend is available right now",
					model, otherFileNodes),
				"model":         model,
				"code":          "model_file_node_unavailable",
				"nodesWithFile": nodesWithFile,
			})
			return
		}
		logger.Get().Warnw("R1121: файл модели есть, но повторить запрос не удалось",
			"model", model, "backend", missingFile.BackendID, "nodes_with_file", nodesWithFile)
		writeModelMissingOnBackendResponseR1121(w, model, lastErr, nodesWithFile)
		return
	}

	// Проверяем, не является ли ошибка "backend busy" (503) — пробуем другой бэкенд
	var backendBusy *BackendBusyError
	if errors.As(err, &backendBusy) {
		logger.Get().Warnw("backend busy (503), retrying on alternate backend",
			"failed_backend", acquiredBackend, "model", model)
		// Освобождаем слот на текущем бэкенде и пробуем другие
		releaseAcquired()
		// R83: если клиенту уже отдана часть ответа, повтор дописал бы ВТОРОЙ
		// ответ в тот же стрим — именно так выглядит жалоба «OpenWebUI показывает
		// ответ дважды». Повторяем только когда ответ ещё не начат.
		if clientAlreadyCommitted(w) {
			logger.Get().Warnw("alternate-backend retry skipped: response already partially sent",
				"failed_backend", acquiredBackend, "model", model, "error", err)
			return
		}
		attemptedBackends := map[string]bool{targetBackend: true}
		// R480 (P1-6): failover после 503 — тоже переезд; гейт «нужного окна»
		// применяется, чтобы живая сессия не уехала на узкую копию.
		altGate := p.sessionMoveGateR480(acquiredBackend, model, sessionID, parsed.NumCtx,
			p.promptTokensForMoveR480(parsed.RawBody, path))
		for attempt := 1; attempt < 3; attempt++ {
			altBackend := p.selectBackendExcludingGatedR480(model, attemptedBackends, bt, altGate)
			if altBackend == "" {
				break
			}
			if !p.tryAcquireSlotForModel(altBackend, model) {
				attemptedBackends[altBackend] = true
				continue
			}
			acquiredBackend = altBackend
			if sessionID != "" && p.config.Balancing.SessionStickiness {
				p.sessionMgr.SetWithProtocol(sessionID, altBackend, model, clientName, p.getClientRealIP(r), r.UserAgent(), RequestProtocol(r.URL.Path))
			}
			attemptedBackends[altBackend] = true

			err := p.proxyRequest(w, r, altBackend)
			if err == nil {
				return
			}
			logger.Get().Errorw("alternate backend also failed",
				"backend", altBackend, "attempt", attempt, "error", err, "model", model)
			releaseAcquired()
		}
		http.Error(w, "Service unavailable - all backends busy", http.StatusServiceUnavailable)
		return
	}

	// Проверяем, не является ли ошибка "model not found" — запускаем auto-pull
	var modelNotFound *ModelNotFoundError
	if errors.As(err, &modelNotFound) && p.AutoPull != nil && model != "" {
		logger.Get().Warnw("model not found on backend, triggering auto-pull",
			"backend", acquiredBackend, "model", model,
			"ollama_error", string(modelNotFound.Body))

		// AutoPull.EnsureModel уже проверяет: есть ли модель на каком-то бэкенде,
		// не загружается ли она где-то ещё (dedup), свободны ли слоты для pull'а
		newBackendID, pullErr := p.AutoPull.EnsureModel(model)
		if pullErr == nil {
			logger.Get().Infow("auto-pull successful, retrying request on new backend",
				"model", model, "new_backend", newBackendID)

			// Обновляем привязку сессии к новому бэкенду
			if sessionID != "" && p.config.Balancing.SessionStickiness {
				p.sessionMgr.SetWithProtocol(sessionID, newBackendID, model, clientName, p.getClientRealIP(r), r.UserAgent(), RequestProtocol(r.URL.Path))
			}

			// Освобождаем старый слот и захватываем новый
			releaseAcquired()
			// R83: тот же гард, что и в alternate-backend циклах ниже —
			// auto-pull не должен дописывать второй ответ поверх начатого.
			if clientAlreadyCommitted(w) {
				logger.Get().Warnw("auto-pull retry skipped: response already partially sent",
					"backend", acquiredBackend, "model", model, "error", err)
				return
			}
			if p.tryAcquireSlotForModel(newBackendID, model) {
				acquiredBackend = newBackendID
				err = p.proxyRequest(w, r, newBackendID)
				if err == nil {
					return
				}
				logger.Get().Errorw("auto-pull: request retry failed",
					"model", model, "backend", newBackendID, "error", err)
				// R340: JSON-форма вместо plain-text http.Error (см. autopull_errors.go).
				writeAutoPullErrorR340(w, autoPullErrorFormR340(r.URL.Path), model,
					http.StatusBadGateway, "model pulled but the retried request failed", err)
			} else {
				logger.Get().Warnw("auto-pull: no free slot on new backend",
					"model", model, "backend", newBackendID)
				writeAutoPullErrorR340(w, autoPullErrorFormR340(r.URL.Path), model,
					http.StatusServiceUnavailable,
					fmt.Sprintf("model pulled but no free slot on backend %q", newBackendID), nil)
			}
		} else {
			// Auto-pull не удался — сообщаем клиенту понятную ошибку
			logger.Get().Errorw("auto-pull failed for model",
				"model", model, "error", pullErr)
			writeAutoPullErrorR340(w, autoPullErrorFormR340(r.URL.Path), model,
				http.StatusNotFound, "model not found on any backend and auto-pull failed", pullErr)
		}
		return
	}

	// Обычная обработка ошибки (не model-not-found или auto-pull выключен/недоступен)
	logger.Get().Errorw("backend request failed",
		"backend", acquiredBackend, "error", err, "model", model)
	// R194 (2026-10-20): ОТМЕНА КЛИЕНТА — НЕ ОТКАЗ БЭКЕНДА.
	// Раньше здесь безусловно выполнялось UpdateBackendStatus(Unhealthy), поэтому
	// после обрыва клиента следующий запрос получал 503 (живой замер: 740 мс).
	if isClientDisconnectErr(err) {
		logger.Get().Infow(i18n.T("balancer.proxy.client_canceled_not_unhealthy_info"),
			"backend", acquiredBackend, "model", model, "error", err)
		releaseAcquired()
		return
	}

	// R341 (2026-10-30, найдено аудитом авто-pull F1): «МОДЕЛИ НЕТ» — НЕ «УЗЕЛ
	// СЛОМАН».
	//
	// Живой факт: при выключенном auto-pull (это дефолт, config.bundled.json
	// "enabled": false) ответ воркера «model not found» попадал в общую ветку
	// ошибки — бэкенд помечался unhealthy, recovery-check для него пустой, и
	// клиент получал 503 «all backends failed» вместо честного 404 «модели нет».
	// Один запрос к несуществующей модели выключал здоровый узел из балансировки.
	var missingModel *ModelNotFoundError
	if errors.As(err, &missingModel) {
		logger.Get().Infow("backend is healthy, but the model is missing — not marking unhealthy (R341)",
			"backend", acquiredBackend, "model", model)
		releaseAcquired()
		writeJSON(w, http.StatusNotFound, map[string]interface{}{
			"error": fmt.Sprintf("model %q not found on backend %q", model, acquiredBackend),
			"model": model,
			"code":  "model_not_found",
		})
		return
	}
	// Request-scoped timeout (first byte / prefill) is not a dead backend.
	// R498/R1049-style long prefill over RPC can legitimately exceed the
	// warning threshold; health-check owns backend health. Do not retry:
	// another attempt would duplicate the generation already running.
	if isRequestTimeBudgetErr(err) {
		logger.Get().Warnw("backend request time budget exceeded; backend remains healthy, no retry",
			"backend", acquiredBackend, "model", model, "error", err)
		releaseAcquired()
		if !clientAlreadyCommitted(w) {
			writeJSON(w, http.StatusGatewayTimeout, map[string]interface{}{
				"error":   fmt.Sprintf("backend %q did not produce a response within the request time budget", acquiredBackend),
				"model":   model,
				"code":    "backend_request_timeout",
				"backend": acquiredBackend,
			})
		}
		return
	}
	p.UpdateBackendStatus(acquiredBackend, types.StatusUnhealthy)
	p.scheduleRecoveryCheck(acquiredBackend)

	// Освобождаем проблемный бэкенд и пробуем другие
	releaseAcquired()
	// R83: см. комментарий в ветке backend-busy — повтор после частичной отдачи
	// клиенту даёт дубль ответа, поэтому не повторяем.
	if clientAlreadyCommitted(w) {
		logger.Get().Warnw("backend-failure retry skipped: response already partially sent",
			"failed_backend", acquiredBackend, "model", model, "error", err)
		return
	}
	attemptedBackends := map[string]bool{targetBackend: true}
	// R480 (P1-6): failover после сбоя бэкенда — тоже переезд; узкую копию не
	// выбираем (та же проверка, что у ребалансировки).
	altGate := p.sessionMoveGateR480(acquiredBackend, model, sessionID, parsed.NumCtx,
		p.promptTokensForMoveR480(parsed.RawBody, path))
	for attempt := 1; attempt < 3; attempt++ {
		altBackend := p.selectBackendExcludingGatedR480(model, attemptedBackends, bt, altGate)
		if altBackend == "" {
			break
		}
		if !p.tryAcquireSlotForModel(altBackend, model) {
			attemptedBackends[altBackend] = true
			continue
		}
		acquiredBackend = altBackend
		if sessionID != "" && p.config.Balancing.SessionStickiness {
			p.sessionMgr.SetWithProtocol(sessionID, altBackend, model, clientName, p.getClientRealIP(r), r.UserAgent(), RequestProtocol(r.URL.Path))
		}
		attemptedBackends[altBackend] = true

		err := p.proxyRequest(w, r, altBackend)
		if err == nil {
			return
		}
		logger.Get().Errorw("backend request failed",
			"backend", altBackend, "attempt", attempt, "error", err, "model", model)
		releaseAcquired()
	}

	http.Error(w, "Service unavailable - all backends failed", http.StatusServiceUnavailable)
}
