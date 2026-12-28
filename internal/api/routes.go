package api

import (
	"net/http"
	"strings"
)

// setupRoutes - настройка маршрутов API сервера
func (s *Server) setupRoutes() {
	// Health check (без аутентификации и rate limiting)
	s.mux.HandleFunc("/api/v1/health", s.healthHandler)

	// F.γ (2026-06-28): session F — расширенный health-check для UI страницы health.html.
	// Агрегирует 3 источника: HealthChecker + SSE events (F.α) + transport EOF.
	// Без аутентификации (как /api/v1/health), rate limit — через middleware.
	s.mux.Handle("/api/v1/health/detailed", RateLimitMiddleware(http.HandlerFunc(s.healthDetailedHandler), s.rateLimiter))

	// Liveness probe — всегда 200 OK, пока HTTP-сервер жив.
	// Используется Docker healthcheck, чтобы не падать в restart loop,
	// когда бэкенды ещё не зарегистрированы (healthHandler возвращает 503 в degraded).
	s.mux.HandleFunc("/api/v1/ping", s.pingHandler)

	// F.α (2026-06-28): session F — SSE notifications endpoint.
	// Auth: token через query param (EventSource API браузера не поддерживает
	// custom headers). AuthMiddleware извлекает token из query автоматически.
	s.mux.Handle("/api/v1/events", AuthMiddleware(http.HandlerFunc(s.handleEvents), s.authenticator))

	// Auth endpoints (требуют токен, кроме health)
	// R201 (2026-10-21): вход в WebUI. login/logout/me доступны БЕЗ сессии (иначе
	// некуда войти), users — только с админскими правами.
	s.mux.Handle("/api/v1/auth/login", RateLimitMiddleware(AuthLoginHandler(s.authUsers, s.authSessions), s.rateLimiter))
	s.mux.Handle("/api/v1/auth/logout", RateLimitMiddleware(AuthLogoutHandler(s.authSessions), s.rateLimiter))
	s.mux.Handle("/api/v1/auth/me", RateLimitMiddleware(AuthMeHandler(s.authUsers, s.authSessions, s.authenticator), s.rateLimiter))
	s.mux.Handle("/api/v1/auth/users", AuthMiddleware(RateLimitMiddleware(AuthUsersHandler(s.authUsers, s.authSessions), s.rateLimiter), s.authenticator))
	// R225: активные сессии (список и отзыв) — только администратор, проверка внутри.
	s.mux.Handle("/api/v1/auth/sessions", AuthMiddleware(RateLimitMiddleware(AuthSessionsHandler(s.authSessions), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/auth/sessions/", AuthMiddleware(RateLimitMiddleware(AuthSessionsHandler(s.authSessions), s.rateLimiter), s.authenticator))

	s.mux.Handle("/api/v1/auth/status", AuthMiddleware(RateLimitMiddleware(AuthStatusHandler(s.authenticator), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/auth/token", AuthMiddleware(RateLimitMiddleware(TokenManagementHandler(s.authenticator), s.rateLimiter), s.authenticator))

	// Rate limit status endpoint (публичный, без аутентификации)
	s.mux.HandleFunc("/api/v1/ratelimit/status", RateLimitStatusHandler(s.rateLimiter))

	// Backends (с аутентификацией и rate limiting)
	s.mux.Handle("/api/v1/backends", AuthMiddleware(RateLimitMiddleware(s.backendsHandler, s.rateLimiter), s.authenticator))
	// R770 (2026-11-26): «роль на бэкенд + Применить» — пакетный вызов вместо N
	// одиночных POST /api/v1/backends/{id}/role. Изменение роли занятого узла
	// откладывается до конца генерации (backend_roles_apply.go).
	s.mux.Handle("/api/v1/backends/roles", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleBackendRolesApplyR770), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/backends/roles/status", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleBackendRolesStatusR770), s.rateLimiter), s.authenticator))
	// R862 (2026-12-07): ЯВНАЯ связка «мастер → доноры». GET — состояние узлов и
	// сохранённых связок; POST — проверка (dryRun) или применение с отчётом.
	// Отдельный путь, а не расширение /roles: у связки другой предмет (состав
	// раскладки), другая валидация и другой ответ (plans/roleChanges/warnings).
	s.mux.Handle("/api/v1/backends/bindings", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleBackendBindingsR862), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/backends/bindings/history", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleBackendBindingsHistoryR928), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/backends/", AuthMiddleware(RateLimitMiddleware(s.backendHandler, s.rateLimiter), s.authenticator))

	// Backend types info (публичный, без аутентификации)
	s.mux.HandleFunc("/api/v1/backends/types", s.handleBackendTypeInfo)

	// R269 (2026-10-29): стабильная версия llama.cpp в upstream + свежесть
	// сборок узлов. Отдельный эндпоинт, потому что уведомление в WebUI — про
	// кластер, а не про конкретный узел (и не должно зависеть от фильтрации
	// списка бэкендов). С аутентификацией: это состояние инфраструктуры.
	s.mux.Handle("/api/v1/llama-version", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.llamaVersionHandler), s.rateLimiter), s.authenticator))

	// R278 (2026-10-29): реестр «горячих» настроек (этап 2 аудита настроек WebUI).
	//
	// Отдельный API, а не PUT /api/v1/cluster/config: настройки реестра
	// применяются НА ЛЕТУ и хранятся в собственном override-файле, а не в
	// config.json. Смешивать их с полным конфигом — снова получить «сохранил
	// конфиг, а применилось не то».
	s.mux.Handle("/api/v1/settings", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.settingsHandler), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/settings/reset", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.settingsResetHandler), s.rateLimiter), s.authenticator))

	// R914 C0: оптимизатор контекста — отдельный конфиг (строковые режимы,
	// бэкенд/модель, allow/deny), полный выключатель mode=off, диагностика и
	// аудит. Запись только администратору (проверяется в хендлере).
	s.mux.Handle("/api/v1/context-optimizer", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.contextOptimizerHandler), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/context-optimizer/reset", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.contextOptimizerResetHandler), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/context-optimizer/sessions", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.contextOptimizerSessionsHandler), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/context-optimizer/sessions/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.contextOptimizerSessionHandler), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/context-optimizer/preview", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.contextOptimizerPreviewHandler), s.rateLimiter), s.authenticator))

	// R494 (2026-11-12): предложение выровнять окна копий одной модели.
	//
	// Только чтение: правило «свободная копия — можно выравнивать, занятая —
	// ждать слот или в очередь к копии с нужным окном» считает балансер (он
	// видит сессии, активные запросы и потолок LB_WINDOW_ALIGN_MAX_N_CTX).
	// Перезагрузку подтверждает оператор через уже существующий
	// POST /api/v1/cluster/models/{name}/reload.
	s.mux.Handle("/api/v1/window/align", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleWindowAlignR494), s.rateLimiter), s.authenticator))

	// R234 (2026-10-24): язык логов и ошибок. GET отдаёт действующий язык
	// (его читают воркеры: cppworker/agent синхронизируются с балансером),
	// PUT переключает язык на лету и сохраняет в config.logging.language.
	// Источник истины — балансер; тонкость: эндпоинт дешёвый и его опрашивают
	// воркеры, поэтому rate-limit применяется как к остальным.
	s.mux.Handle("/api/v1/i18n", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleI18n), s.rateLimiter), s.authenticator))

	// Operating Mode switch (с аутентификацией и rate limiting)
	s.mux.Handle("/api/v1/config/mode", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleModeSwitch), s.rateLimiter), s.authenticator))

	// Config reset to defaults (с аутентификацией и rate limiting)
	s.mux.Handle("/api/v1/config/reset", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.configResetHandler), s.rateLimiter), s.authenticator))

	// Config export/import (с аутентификацией и rate limiting)
	s.mux.Handle("/api/v1/config/export", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.configExportHandler), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/config/import", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.configImportHandler), s.rateLimiter), s.authenticator))

	// Models capacity (global)
	s.mux.Handle("/api/v1/models/capacity", AuthMiddleware(RateLimitMiddleware(s.modelsCapacityHandler, s.rateLimiter), s.authenticator))

	// R91 (2026-10-09): каталог моделей НА ДИСКЕ по бэкендам — read-only срез
	// того, что балансер знает для выбора узла (internal/balancer/model_catalog.go).
	// Нужен для диагностики «почему запрос ушёл на этот узел» и для проверки
	// свежести снимков; ?refresh=true принудительно перечитывает листинги.
	s.mux.Handle("/api/v1/models/catalog", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleModelsCatalog), s.rateLimiter), s.authenticator))

	// Model operations status endpoint
	s.mux.Handle("/api/v1/models/operations", AuthMiddleware(RateLimitMiddleware(s.modelOpsStatusHandler, s.rateLimiter), s.authenticator))

	// R89 (2026-10-08): перенос модели между бэкендами (share).
	//
	// Отдельный путь, а не расширение /api/v1/models: это НЕ управление моделью
	// на одном узле, а операция над кластером (источник → приёмники), и она
	// асинхронная (202 + опрос прогресса). Литерал «/api/v1/models/share»
	// выигрывает у префикса «/api/v1/models» в http.ServeMux, поэтому конфликта
	// с существующими ручками нет.
	s.mux.Handle("/api/v1/models/share", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleModelShare), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/models/share/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleModelShareByID), s.rateLimiter), s.authenticator))

	// Metrics (с аутентификацией и rate limiting)
	s.mux.Handle("/api/v1/metrics", AuthMiddleware(RateLimitMiddleware(s.metricsHandler, s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/metrics/", AuthMiddleware(RateLimitMiddleware(s.metricHandler, s.rateLimiter), s.authenticator))

	// Sessions (с аутентификацией и rate limiting)
	s.mux.Handle("/api/v1/sessions", AuthMiddleware(RateLimitMiddleware(s.sessionsHandler, s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/sessions/", AuthMiddleware(RateLimitMiddleware(s.sessionHandler, s.rateLimiter), s.authenticator))

	// Models (с аутентификацией и rate limiting)
	s.mux.Handle("/api/v1/models", AuthMiddleware(RateLimitMiddleware(s.modelsHandler, s.rateLimiter), s.authenticator))

	// Cluster state (с аутентификацией и rate limiting)
	s.mux.Handle("/api/v1/cluster", AuthMiddleware(RateLimitMiddleware(s.clusterHandler, s.rateLimiter), s.authenticator))

	// Cluster-level model management (с аутентификацией и rate limiting).
	// Позволяет управлять моделями через балансировщик (порт 18081) без прямого
	// обращения к cppworker (порт 18092). Полезно для UI и пользовательских скриптов.
	s.mux.Handle("/api/v1/cluster/models/loaded", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.clusterLoadedModelsHandler), s.rateLimiter), s.authenticator))
	// R910: ручное назначение/освобождение владельца копии модели из Monitor.
	// Модель передаётся в теле, а не в пути: имена вида hf:org/repo/file.gguf
	// содержат слэши и в path-маршруте разбирались бы неверно.
	s.mux.Handle("/api/v1/model-ownership", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleModelOwnership), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/cluster/models/loading", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.clusterLoadingModelsHandler), s.rateLimiter), s.authenticator))
	// Cluster-level proxy для cppworker debug endpoint /api/v1/cppworker/debug/last-prompt.
	// Используется для диагностики случаев "Cline получил 413 prompt_exceeds_context"
	// без прямого доступа к cppworker (защита сети, единая точка запроса).
	s.mux.Handle("/api/v1/cluster/cppworker/debug/last-prompt", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.clusterDebugLastPromptHandler), s.rateLimiter), s.authenticator))

	// Cluster models sub-resources: GET /info и POST /reload на одной записи mux.
	// Используем единый dispatcher, чтобы не зависеть от порядка регистрации
	// конкретных путей в Go stdlib http.ServeMux (catchall в mux матчится по префиксу,
	// и /info был бы поглощён reload-handler'ом, если бы шёл после него).
	s.mux.Handle("/api/v1/cluster/models/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.clusterModelItemDispatcher), s.rateLimiter), s.authenticator))

	// Bulk operations: POST /api/v1/cluster/models/bulk (Session A — Q3 W4).
	// Массовые load/unload/reload над списком моделей через единый endpoint,
	// с агрегацией per-backend результатов и контролем concurrency.
	s.mux.Handle("/api/v1/cluster/models/bulk", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.clusterBulkModelsHandler), s.rateLimiter), s.authenticator))

	// Queue stats (с аутентификацией и rate limiting)
	s.mux.Handle("/api/v1/queue/stats", AuthMiddleware(RateLimitMiddleware(s.queueStatsHandler, s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/queue/details", AuthMiddleware(RateLimitMiddleware(s.queueDetailsHandler, s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/queue/history", AuthMiddleware(RateLimitMiddleware(s.queueHistoryHandler, s.rateLimiter), s.authenticator))

	// R72 (P0): placement policy — резолв стратегии размещения и её
	// наблюдаемость (план docs/plans/2026-09-23-multi-backend-placement-policy.md).
	s.mux.Handle("/api/v1/placement", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.placementHandler), s.rateLimiter), s.authenticator))

	// R95 (S4 плана 2026-10-07): сухой прогон композиции кластера — проверки §7
	// (доступность узлов, версии, сумма VRAM, KV под n_ctx, трафик раскладки)
	// ДО сохранения настройки. Ничего не меняет: POST только возвращает отчёт.
	s.mux.Handle("/api/v1/placement/validate", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.placementValidateHandler), s.rateLimiter), s.authenticator))

	// R96 (S5 плана 2026-10-07): предлагаемый план размещения для мастера
	// первоначальной настройки — «состав кластера вместо выбора режима».
	// Возвращает числа и готовый фрагмент balancing.placement; не применяет.
	s.mux.Handle("/api/v1/placement/plan", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.placementPlanHandler), s.rateLimiter), s.authenticator))

	// R166 (2026-10-17): пропускная способность канала — ключевой параметр для
	// раскладки слоёв. Автозамер идёт сам (при старте и раз в период), а эта
	// ручка позволяет перезамерить по кнопке в WebUI и вернуть «что пойдёт в
	// оценку трафика» вместе с источником значения.
	s.mux.Handle("/api/v1/rpc/link/measure", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.rpcLinkMeasureHandler), s.rateLimiter), s.authenticator))

	// Round 31 #7 (2026-08-09): per-model token usage (с аутентификацией).
	// Атомарно обновляется в proxyRequestLlamaCppNonStream при каждом успешном response.
	s.mux.Handle("/api/v1/stats/tokens", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.HandleStatsTokens), s.rateLimiter), s.authenticator))

	// R302 (2026-10-29): калибровка оценки промпта по фактическим токенам
	// воркера. GET — снимок (ratio/samples/max_ratio/max_actual), POST — сброс
	// (после смены модели или токенизатора старые отношения не применимы).
	s.mux.Handle("/api/v1/stats/prompt-calibration", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.HandleStatsPromptCalibration), s.rateLimiter), s.authenticator))

	// Cluster config (runtime-смена алгоритма)
	s.mux.Handle("/api/v1/cluster/config", AuthMiddleware(RateLimitMiddleware(s.clusterConfigHandler, s.rateLimiter), s.authenticator))

	// Session 17 (2026-07-27): persistent runtime overrides для read-only config.json.
	// Sidecar-файлы в /app/data/runtime-overrides/. WebUI использует GET для badge
	// "Runtime overrides active", DELETE для кнопки "Reset to bundled defaults".
	s.mux.Handle("/api/v1/cluster/llama-cpp/overrides", AuthMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			s.handleGetLlamaCppOverride(w, r)
		case http.MethodDelete:
			s.handleDeleteLlamaCppOverride(w, r)
		default:
			http.Error(w, "Method not allowed; use GET or DELETE", http.StatusMethodNotAllowed)
		}
	}), s.authenticator))

	// Predictions (с аутентификацией и rate limiting)
	s.mux.Handle("/api/v1/predictions", AuthMiddleware(RateLimitMiddleware(s.predictionsHandler, s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/predictions/", AuthMiddleware(RateLimitMiddleware(s.predictionHandler, s.rateLimiter), s.authenticator))

	// Auto-pull endpoints (с аутентификацией и rate limiting)
	s.mux.Handle("/api/v1/autopull", AuthMiddleware(RateLimitMiddleware(s.autoPullHandler, s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/autopull/status", AuthMiddleware(RateLimitMiddleware(s.autoPullStatusHandler, s.rateLimiter), s.authenticator))

	// Agents endpoints (с аутентификацией и rate limiting)
	s.mux.Handle("/api/v1/agents/register", AuthMiddleware(RateLimitMiddleware(s.agentRegisterHandler, s.rateLimiter), s.authenticator))
	// Agent V2 routes (metrics-only, no backend duplication).
	// Оборачиваем func(w,r) handlers в http.HandlerFunc, чтобы соответствовать
	// сигнатуре mux.Handle (http.Handler) и AuthMiddleware (http.Handler).
	s.mux.Handle("/api/v1/agents/v2/register", AuthMiddleware(http.HandlerFunc(s.agentV2RegisterHandler), s.authenticator))
	s.mux.Handle("/api/v1/agents/v2/metrics", http.HandlerFunc(s.agentV2MetricsHandler))
	s.mux.Handle("/api/v1/agents/v2/heartbeat", http.HandlerFunc(s.agentV2HeartbeatHandler))

	s.mux.Handle("/api/v1/agents/metrics", AuthMiddleware(RateLimitMiddleware(s.agentMetricsHandler, s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/agents/heartbeat", AuthMiddleware(RateLimitMiddleware(s.agentHeartbeatHandler, s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/agents/stats", AuthMiddleware(RateLimitMiddleware(s.agentStatsHandler, s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/agents/", AuthMiddleware(RateLimitMiddleware(s.agentInfoHandler, s.rateLimiter), s.authenticator))

	// WebSocket (с rate limiting, аутентификация внутри handler после Upgrade)
	s.mux.Handle("/ws/metrics", RateLimitMiddleware(s.wsMetricsHandler, s.wsRateLimiter))

	// F.2 (Session F): live tail системных логов через WebSocket.
	// Формат: snapshot + live entries + ping. Auth — внутри handler через query ?token=...
	// (EventSource/WS не поддерживают custom headers; query token — единственный путь).
	s.mux.Handle("/ws/logs", RateLimitMiddleware(s.wsLogsHandler, s.wsRateLimiter))
	// R389 (2026-11-02): выгрузка логов балансера файлом.
	//
	// Отличие от /ws/logs: WS отдаёт live-tail с момента подключения и не умеет
	// ни историю до него, ни фильтры на сервере, ни файл. Здесь — снимок
	// ring-buffer'а логгера (text/plain или JSON) с фильтрами level/source/q и
	// хвостом limit; под AdminAuth, как остальные административные ручки.
	s.mux.Handle("/api/v1/logs/export",
		AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleLogsExport), s.rateLimiter), s.authenticator))
	// R476 (2026-11-07): диагностика стенда для передачи разработчику.
	//
	// summary — одна JSON-страница: версии, флаги (set/unset), конфигурация окна,
	// профили моделей, снимок кластера. bundle — zip: та же сводка + логи
	// балансера + диагностические архивы каждого воркера. Раньше эти данные
	// приходилось искать по пяти местам, и разбор шёл по догадке.
	s.mux.Handle("/api/v1/diag/summary",
		AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleDiagSummary), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/diag/bundle",
		AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleDiagBundle), s.rateLimiter), s.authenticator))
	// R1250: WebUI Tests measurements. GET — bounded history; POST (admin) —
	// store a finished browser-side measurement for diagnostics/export.
	s.mux.Handle("/api/v1/tests/results",
		AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleMeasurementResultsR1250), s.rateLimiter), s.authenticator))

	// Monitor HTML page (без аутентификации)
	s.mux.HandleFunc("/monitor", s.monitorHandler)

	// F.γ (2026-06-28): session F — health-check UI page.
	// Standalone страница со встроенной i18n, читает /api/v1/health/detailed.
	// Без аутентификации (как /monitor и /api/v1/health).
	s.mux.HandleFunc("/health", s.healthUIHandler)

	// R66c (2026-09-22): статика WebUI (css/js/img) для страниц, которые
	// балансер отдаёт сам — /monitor и /health.
	//
	// docker/balancer/Dockerfile копирует webui/css, webui/js, webui/img в образ
	// (/app/webui), но HTTP-маршрутов для них не существовало: модульная
	// monitor.html запрашивала /js/modules/*.js и /css/*.css, получала 404 и
	// выглядела пустой страницей. health.html это не задевало — она
	// самодостаточна (вся i18n и стили inline).
	//
	// R134 (2026-10-16): ЖИВАЯ ЖАЛОБА ОПЕРАТОРА — «в панели нет вкладки агенты и
	// не отображаются все иконки». Причин было две, и обе здесь:
	//   * маршрута для /webfonts/ не существовало, поэтому Font Awesome CSS
	//     ссылался на ../webfonts/fa-solid-900.woff2, получал 404 и иконки не
	//     рисовались;
	//   * страницы дашборда (index.html с навигацией, включая «Агенты») и
	//     остальных html-страниц тоже не маршрутизировались — только /monitor и
	//     /health имели обработчики, а /index.html отдавал 404.
	// Вторая половина дефекта (файлов этих вообще не было в образе) закрыта в
	// docker/balancer/Dockerfile; проверку состава образа держит
	// scripts/check_webui_assets.py.
	if staticDir, ok := webuiStaticDir(); ok {
		fileServer := http.FileServer(http.Dir(staticDir))
		s.mux.Handle("/js/", fileServer)
		s.mux.Handle("/css/", fileServer)
		s.mux.Handle("/img/", fileServer)
		// Шрифты: без этого маршрута иконки в панели балансера не рисуются.
		s.mux.Handle("/webfonts/", fileServer)
		// Страницы, которые балансер может отдать сам (навигация на них ведёт
		// из index.html). monitor.html и health.html имеют свои обработчики выше
		// (им нужны токен и параметры), поэтому здесь их нет.
		for _, page := range []string{
			"/index.html",
			"/virtual-models.html",
		} {
			s.mux.Handle(page, fileServer)
		}
		// Корень — дашборд (index.html). Без этого маршрута /index.html отвечал
		// бы 301 на /, а / отдавал 404: «страница в образе есть, а открыть
		// нельзя». Паттерн "/" — catch-all mux'а, но он срабатывает только когда
		// не совпал ни один более длинный (/api/..., /monitor, /health),
		// поэтому существующие маршруты не затрагиваются.
		//
		// ОГРАНИЧЕНИЕ (честно): /js/modules/config.js в образе балансера —
		// шаблон из репозитория (API_TOKEN пуст), своего генератора у балансера
		// нет. Дашборд отрисуется (навигация и вкладка «Агенты» на месте), но
		// действия, требующие токена, выполняются в каноническом WebUI. Панель
		// балансера — резервный вход, и это осознанно.
		s.mux.Handle("/", fileServer)
	}

	// Restart endpoint (c аутентификацией и rate limiting, только от webui)
	s.mux.Handle("/api/v1/admin/restart", AuthMiddleware(RateLimitMiddleware(s.restartHandler, s.rateLimiter), s.authenticator))
	// R900: обновление образа cppworker из WebUI (opt-in: docker.sock + CLI).
	s.mux.Handle("/api/v1/admin/worker/update", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleWorkerUpdateR900), s.rateLimiter), s.authenticator))
	// R908.1: живые замеры prefill/decode по модели и контексту — материал для
	// калибровки потенциала. Read-only, под той же авторизацией, что админ-ручки.
	s.mux.Handle("/api/v1/admin/throughput", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleThroughputSamplesR908), s.rateLimiter), s.authenticator))

	// R54.6 (2026-08-24): AutoTune admin endpoints.
	// R55.2 (2026-08-24): /history — ring buffer последних AutoTune events.
	// GET /api/v1/admin/autotune — все бэкенды с AutoTune state и circuit.
	// GET /api/v1/admin/autotune/history — ring buffer событий (newest first).
	//   Query: ?limit=N&since=RFC3339&backend=<id>
	// GET /api/v1/admin/autotune/config — global + per-model AutoTune config.
	// PUT /api/v1/admin/autotune/config — update config.
	// GET /api/v1/admin/autotune/{backendID} — детально для одного.
	// POST /api/v1/admin/autotune/{backendID}/apply — применить рекомендации.
	//
	// NB: /history must be registered BEFORE the catch-all /api/v1/admin/autotune
	// so the mux doesn't match it as /api/v1/admin/autotune/{id} (where "history"
	// becomes backendID и возвращает "backend not found").
	//
	// R65d (2026-09-20) — ИСПРАВЛЕНИЕ АВТОРИЗАЦИИ.
	//
	// Было: /history и /config регистрировались через HandleFunc БЕЗ
	// AuthMiddleware, в отличие от соседних /api/v1/admin/autotune и
	// /api/v1/admin/autotune/. Literal-паттерн выигрывает у prefix-паттерна в
	// http.ServeMux, поэтому PUT /api/v1/admin/autotune/config менял
	// balancing.autoTune и per-model autoTune БЕЗ токена и сохранял конфиг на
	// диск (s.configSaver()). То есть любой, кто мог достучаться до API-порта
	// (18081), мог отключить AutoTune или прочитать историю reload'ов.
	//
	// Теперь все четыре admin-эндпоинта идут через одну
	// auth+ratelimit обёртку — консистентно с остальными admin-ручками.
	s.mux.Handle("/api/v1/admin/autotune/history", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleAdminAutotuneHistory), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/admin/autotune/config", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleAdminAutotuneConfigDispatcher), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/admin/autotune", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleAdminAutotune), s.rateLimiter), s.authenticator))
	// Apply endpoint — отдельный handler с явной обработкой POST /apply suffix.
	s.mux.Handle("/api/v1/admin/autotune/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.routeAdminAutotuneByID), s.rateLimiter), s.authenticator))

	// R59 (2026-09-03): Cluster AutoDistribute — read-only autosuggest.
	// GET /api/v1/admin/cluster/autosuggest — returns cluster state + suggested
	// model moves. Does NOT apply (apply = R59.1, future).
	s.mux.Handle("/api/v1/admin/cluster/autosuggest", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleAdminAutosuggest), s.rateLimiter), s.authenticator))

	// R59.1 (2026-09-03): Apply selected suggestions (operator-approved).
	// POST /api/v1/admin/cluster/autosuggest/apply with {"suggestion_ids": [...]}.
	// Re-validates and returns per-suggestion apply result.
	s.mux.Handle("/api/v1/admin/cluster/autosuggest/apply", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleAdminAutosuggestApply), s.rateLimiter), s.authenticator))

	// R66 (2026-09-20): счётчики потерь MetricsBroker.
	// GET /api/v1/admin/metrics-broker/stats — сколько кадров метрик потеряно
	// на переполнении (broker_drops/client_drops) + текущая загруженность
	// очередей и число WS-подписчиков.
	//
	// Без этого оператор видел в логе только throttled WARN («доставка
	// отброшена», не чаще раза в 5 с) и не мог понять масштаб потерь и их рост.
	// Read-only, но под AuthMiddleware: число подписчиков — это топология.
	s.mux.Handle("/api/v1/admin/metrics-broker/stats", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleAdminBrokerStats), s.rateLimiter), s.authenticator))

	// Internal callbacks от cppworker (Шаг «отображение загрузки в мониторе»).
	// POST /api/v1/internal/llama-model-loaded — callback при успешной загрузке модели.
	// Endpoint требует X-API-Token (если в config задан API_TOKEN). Не публичный.
	s.mux.Handle("/api/v1/internal/llama-model-loaded", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleLlamaModelLoaded), s.rateLimiter), s.authenticator))
	// Round 34 (2026-08-12) Phase 3: callback при выгрузке модели.
	// Сбрасывает lastKnownNCtx в coordinator чтобы preflight не использовал
	// stale значение после `idle_unload_after` 10m.
	s.mux.Handle("/api/v1/internal/llama-model-unloaded", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleLlamaModelUnloaded), s.rateLimiter), s.authenticator))

	// Model Replication endpoints (Variant A) — с аутентификацией и rate limiting
	s.mux.Handle("/api/v1/replication/groups", AuthMiddleware(RateLimitMiddleware(s.replicationGroupsHandler, s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/replication/groups/", AuthMiddleware(RateLimitMiddleware(s.replicationGroupHandler, s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/replication/stats", AuthMiddleware(RateLimitMiddleware(s.replicationStatsHandler, s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/replication/reconcile", AuthMiddleware(RateLimitMiddleware(s.replicationReconcileHandler, s.rateLimiter), s.authenticator))

	// Virtual Model endpoints (Variant C) — с аутентификацией и rate limiting
	s.mux.Handle("/api/v1/virtualmodels", AuthMiddleware(RateLimitMiddleware(s.virtualModelsListHandler, s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/virtualmodels/", AuthMiddleware(RateLimitMiddleware(s.virtualModelsStatusHandler, s.rateLimiter), s.authenticator))

	// Virtual Model CRUD (Phase 8 P.2) — alias-on-pool mode management.
	// Отдельный namespace /api/v1/virtual-models (с дефисом) чтобы не
	// конфликтовать с legacy /api/v1/virtualmodels (без дефиса, pipeline mode).
	// POST/GET коллекции + GET/DELETE /{name} + POST /{name}/infer.
	s.mux.Handle("/api/v1/virtual-models", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			s.virtualModelsCRUDListHandler(w, r)
		case http.MethodPost:
			s.virtualModelsCRUDCreateHandler(w, r)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	}), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/virtual-models/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		// POST /{name}/infer → test endpoint.
		if strings.HasSuffix(path, "/infer") && r.Method == http.MethodPost {
			s.virtualModelsCRUDInferHandler(w, r)
			return
		}
		// GET /{name} → details.
		if r.Method == http.MethodGet {
			s.virtualModelsCRUDGetHandler(w, r)
			return
		}
		// DELETE /{name} → unregister.
		if r.Method == http.MethodDelete {
			s.virtualModelsCRUDDeleteHandler(w, r)
			return
		}
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}), s.rateLimiter), s.authenticator))

	// GGUF backends info for WebUI (публичный, без аутентификации — используется страницей GGUF)
	s.mux.HandleFunc("/api/v1/gguf/backends", s.handleGgufBackends)

	// GGUF backend proxy — проксирует запросы WebUI к CppWorker конкретного
	// llama.cpp бэкенда. Используется страницей GGUF для скачивания моделей,
	// списка файлов, прогресса загрузки, загрузки/выгрузки. Префикс /api/v1/gguf/
	// уже отрезается стандартным mux (см. handleGgufBackendProxy для деталей).
	//
	// R65d (2026-09-20) — ИСПРАВЛЕНИЕ АВТОРИЗАЦИИ.
	//
	// Было: HandleFunc БЕЗ AuthMiddleware. Прокси принимает GET/POST/PUT/DELETE и
	// передаёт ЛЮБОЙ путь+тело в cppworker как есть (gguf_backend_proxy.go:94),
	// включая POST /api/models/load, /api/models/delete, /api/hf/download,
	// /api/cancel. То есть любой, кто достучался до API-порта (18081), мог
	// загружать/выгружать/удалять модели и инициировать загрузки — при том что
	// все сопоставимые ручки балансера требуют токен.
	//
	// Список /api/v1/gguf/backends (без слэша) остаётся публичным: он отдаёт
	// только метаданные и нужен странице для первичной отрисовки. Прокси-путь
	// (со слэшем) теперь под auth+ratelimit.
	//
	// Клиентская часть обновлена синхронно:
	//   - fetch-запросы шлют X-API-Token (gguf-api.js requestViaBackend);
	//   - SSE-прогресс шлёт ?token= (gguf-api.js buildBackendProxyUrl),
	//     потому что EventSource не поддерживает custom headers.
	s.mux.Handle("/api/v1/gguf/backends/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleGgufBackendProxy), s.rateLimiter), s.authenticator))

	// R-Image (2026-09-27): image-бэкенды (генерация изображений, sd.cpp/sd-server).
	//
	// Симметрично gguf-путям:
	//   GET    /api/v1/image/backends                  — публичный список image-бэкендов
	//          (страница Image в WebUI рисуется до входа в настройки — как GGUF);
	//   GET    /api/v1/image/models                    — «сырые» списки моделей со всех воркеров;
	//   GET    /api/v1/image/models/catalog            — каталог моделей (состояние,
	//          дефолты, VRAM, strengths/notes) — его же читает инструмент generate_image;
	//   GET    /api/v1/image/model-catalog             — пресеты (config/image-model-catalog.json);
	//   CRUD   /api/v1/image/model-profiles[/{name}]   — профили bundle'ов;
	//   POST   /api/v1/image/model-profiles/{name}/apply (+ /apply/progress, /apply/status);
	//   ANY    /api/v1/image/backends/{id}/proxy/...   — прозрачный прокси к воркеру
	//          (+ алиасы models/load/unload/capabilities/generate/jobs/pull).
	//
	// Всё, кроме публичного списка, — под AuthMiddleware + RateLimitMiddleware:
	// прокси умеет POST /api/image/models/load (spawn sd-server) и /api/hf/bundle
	// (многогигабайтная загрузка), поэтому анонимный доступ здесь недопустим.
	// R84 (2026-10-03): политика сосуществования image-генерации с текстом
	// (balancing.image) — просмотр, изменение и сброс из WebUI. Переопределение
	// живёт в /app/data (config.json смонтирован read-only, см.
	// internal/config/image_resources.go).
	s.mux.Handle("/api/v1/image/resources", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleImageResources), s.rateLimiter), s.authenticator))

	s.mux.HandleFunc("/api/v1/image/backends", s.handleImageBackends)
	// ВАЖНО про порядок: Go ServeMux выбирает САМЫЙ ДЛИННЫЙ совпадающий шаблон,
	// поэтому "/api/v1/image/models/catalog" выигрывает у "/api/v1/image/models"
	// независимо от порядка регистрации. Регистрируем рядом с ним, чтобы связь
	// была видна читателю.
	s.mux.Handle("/api/v1/image/models/catalog", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleImageModelsCatalog), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/image/models", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleImageModelsAggregate), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/image/model-catalog", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleImageModelCatalog), s.rateLimiter), s.authenticator))
	// R710 (2026-11-24): «в вердикте не хватает VAE/text encoder» → посмотреть
	// каталог компонентов семейства и добавить недостающее на воркер.
	//
	//   GET  /api/v1/image/components/catalog?family=&roles=  — статические данные
	//        (sdbackend/components.go), отвечаются локально: каталог нужен и в
	//        кластере без image-бэкендов;
	//   POST /api/v1/image/models/{name}/components            — прокси на воркер,
	//        который держит каталог модели (?backendId= либо поиск по бэкендам).
	//
	// Под AuthMiddleware + RateLimitMiddleware: POST скачивает гигабайты в каталог
	// модели на воркере, а GET отдаёт не публичные метаданные, а management-данные
	// (по той же политике, что /api/v1/image/models/catalog).
	s.mux.Handle("/api/v1/image/components/catalog", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleImageComponentsCatalog), s.rateLimiter), s.authenticator))
	// Префиксный маршрут: имя модели в пути. ServeMux выбирает самый длинный
	// совпавший шаблон, поэтому точные "/api/v1/image/models" и
	// "/api/v1/image/models/catalog" выше продолжают работать как раньше, а
	// всё остальное под префиксом обрабатывает handleImageModelComponents
	// (неизвестные подпути он честно отдаёт 404, см. его начало).
	s.mux.Handle("/api/v1/image/models/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleImageModelComponents), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/image/model-profiles", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleImageModelProfiles), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/image/model-profiles/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleImageModelProfile), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/image/backends/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleImageBackendRoutes), s.rateLimiter), s.authenticator))

	// R-Media (2026-11-25): админ-поверхность медиа-бэкендов (музыка/3D).
	//
	// Каждая ручка принимает СЕССИЮ WebUI и сама подставляет токен воркера —
	// в браузере токена нет и быть не должно (R222). Явный ?backend= проверяется
	// на тип media_gen; без него берётся первый здоровый медиа-бэкенд.
	//
	//   GET    /api/v1/media/backends                 — список media_gen-бэкендов
	//   GET    /api/v1/media/capabilities?backend=    — движки/лимиты воркера
	//   GET    /api/v1/media/engines?backend=         — диагностика движков (живая
	//                                                   проба: ready|unreachable|disabled)
	//   POST   /api/v1/media/jobs?backend=            — постановка задания (202)
	//   GET    /api/v1/media/jobs/{id}?backend=       — статус/прогресс/артефакты
	//   DELETE /api/v1/media/jobs/{id}?backend=       — отмена
	//   GET    /api/v1/media/artifacts/{job}/{name}?backend= — файл (Range)
	//
	// Порядок не важен: ServeMux выбирает самый длинный шаблон, поэтому точные
	// пути (/jobs, /capabilities) выигрывают у префиксных (/jobs/, /artifacts/).
	s.mux.Handle("/api/v1/media/backends", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleMediaBackends), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/media/capabilities", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleMediaCapabilities), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/media/engines", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleMediaEngines), s.rateLimiter), s.authenticator))
	// R843: источники весов (HuggingFace). Правило то же: в браузере токена
	// воркера нет (R222), его подставляет сервер, а путь белый (см. handleMediaHf).
	s.mux.Handle("/api/v1/media/hf/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleMediaHf), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/media/jobs", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleMediaJobs), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/media/jobs/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleMediaJobByID), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/media/artifacts/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleMediaArtifact), s.rateLimiter), s.authenticator))

	// R903 (2026-12-16): анимация (UniMate) — админ-поверхность WebUI.
	//
	// В браузере токена unimateworker нет: балансер выбирает бэкенд типа
	// unimate по ?backend= (иначе первый здоровый), подставляет его токен и
	// проксирует запрос потоком (multipart-риг до 150 МБ и Range-артефакты).
	//
	//   GET    /api/v1/unimate/backends
	//   GET    /api/v1/unimate/capabilities?backend=
	//   GET    /api/v1/unimate/engines?backend=
	//   POST   /api/v1/unimate/engines/{id}/load|unload?backend=
	//   GET    /api/v1/unimate/models?backend=
	//   GET|POST /api/v1/unimate/assets?backend=
	//   GET|DELETE /api/v1/unimate/assets/{id}?backend=
	//   POST   /api/v1/unimate/assets/{id}/preprocess?backend=
	//   GET    /api/v1/unimate/assets/{id}/files/{name}?backend=
	//   GET|POST /api/v1/unimate/jobs?backend=
	//   GET|DELETE /api/v1/unimate/jobs/{id}?backend=
	//   GET    /api/v1/unimate/artifacts/{job}/{name}?backend=
	//
	// Все маршруты — под AuthMiddleware + RateLimitMiddleware, как media/train.
	s.mux.Handle("/api/v1/unimate/backends", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleUnimateBackends), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/unimate/contract", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleUnimateContract), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/unimate/capabilities", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleUnimateProxy), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/unimate/engines", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleUnimateProxy), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/unimate/engines/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleUnimateProxy), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/unimate/models", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleUnimateProxy), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/unimate/assets", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleUnimateProxy), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/unimate/assets/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleUnimateProxy), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/unimate/jobs", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleUnimateProxy), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/unimate/jobs/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleUnimateProxy), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/unimate/artifacts/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleUnimateProxy), s.rateLimiter), s.authenticator))

	// R802 (2026-11-29): обучение (тренажёр) — админ-поверхность WebUI.
	//
	// Тренажёр живёт на своём порту (18097) под X-API-Token, а страница
	// «Обучение» ходит из браузера без токена (R222). Здесь — тонкий прокси
	// /api/v1/train/<X> → <тренажёр>/api/train/<X>.
	//
	// R853 (2026-12-04): тренажёр — БЭКЕНД типа trainer. Каждая ручка принимает
	// ?backend=<id> и проверяет тип (опечатка не должна уводить обучение на
	// текстовый узел); без параметра берётся первый здоровый trainer-бэкенд, а
	// если реестр пуст — TRAINER_URL (обратная совместимость).
	//
	//   GET    /api/v1/train/backends     — тренажёры + выбранный по умолчанию
	//   GET    /api/v1/train/capabilities — движки, лимиты, база, VRAM-гейт
	//   GET    /api/v1/train/jobs         — задания с прогрессом
	//   POST   /api/v1/train/jobs         — постановка (202)
	//   GET    /api/v1/train/jobs/{id}    — статус/артефакты
	//   DELETE /api/v1/train/jobs/{id}    — отмена
	//   GET    /api/v1/train/artifacts/{job}/{name} — артефакт прогона
	//
	// Точный путь /api/v1/train/backends выигрывает у префиксного
	// /api/v1/train/ (ServeMux: самый длинный шаблон).
	s.mux.Handle("/api/v1/train/backends", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleTrainBackends), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/train/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleTrainProxy), s.rateLimiter), s.authenticator))

	// Phase 4 (discovery) — «расшифровка» контракта генерации изображений.
	//
	//   GET /api/v1/image/capabilities — агрегат возможностей всех здоровых
	//       image_cpp-бэкендов (samplers/schedulers/loras/upscalers/limits/models);
	//   GET /api/v1/image/contract     — порты, ручки, поля с нормализацией,
	//       лимиты, модели, curl-примеры и JSON-Schema инструмента generate_image.
	//
	// Обе ручки под AuthMiddleware + RateLimitMiddleware: они читают состояние
	// кластера и ходят в воркеры (N HTTP-запросов на промах кэша), то есть это
	// такая же «тяжёлая» management-плоскость, как /api/v1/image/models и
	// /api/v1/image/model-profiles выше.
	// См. internal/api/handlers_image_contract.go,
	// internal/balancer/image_capabilities.go.
	// R773 (2026-11-26): «объявлен ли бы инструмент generate_image этому запросу» — один GET для проверки инструмента картинок.
	// R774 (2026-11-26): обдув GPU — профиль, статус каналов, применение и fail-safe.
	// R774p (2026-11-26): обдув по ХОСТУ — несколько воркеров на одной машине делят вентиляторы.
	s.mux.Handle("/api/v1/thermal/hosts", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleThermalHostsR774p), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/thermal/hosts/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleThermalHostActionR774p), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/thermal/status", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleThermalStatusR774), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/thermal/profile", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleThermalProfileR774), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/thermal/apply", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleThermalApplyR774), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/thermal/restore", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleThermalRestoreR774), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/image/tool/status", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleImageToolStatusR773), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/image/capabilities", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleImageCapabilities), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/image/contract", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleImageContract), s.rateLimiter), s.authenticator))

	// Proxy Logs endpoint (с аутентификацией и rate limiting)
	s.mux.Handle("/api/v1/proxy/logs", AuthMiddleware(RateLimitMiddleware(s.proxyLogsHandler, s.rateLimiter), s.authenticator))

	// Per-model profiles для cppworker (Шаг 5 cppworker-preflight-nctx-session).
	// GET    /api/v1/cppworker/model-profiles         — список всех профилей
	// GET/PUT/DELETE /api/v1/cppworker/model-profiles/{name}
	// POST   /api/v1/cppworker/model-profiles/{name}/apply — save + reload на бэкендах
	s.mux.Handle("/api/v1/cppworker/model-profiles", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleListModelProfiles), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/cppworker/model-profiles/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleModelProfile), s.rateLimiter), s.authenticator))

	// R83 (2026-09-30): «доступные настройки загрузки» и модели в папке.
	//   GET/PUT /api/v1/cppworker/load-defaults — что применится к модели без
	//           своего профиля (значение + источник) и запись этих значений в
	//           конфиг балансера (defaultModelProfile) — редактируется из WebUI.
	//   GET     /api/v1/cppworker/model-catalog — файлы моделей в папке (включая
	//           ещё не загруженные) с эффективными настройками каждого.
	s.mux.Handle("/api/v1/cppworker/load-defaults", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleLoadDefaults), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/cppworker/model-catalog", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleModelCatalog), s.rateLimiter), s.authenticator))

	// Справка-рекомендации и шаблоны параметров загрузки (страница WebUI
	// «Справка/рекомендации + шаблоны»). Контракт:
	// docs/plans/archive/2026-11-17-reference-templates-design.md §3.
	//
	//   GET/PUT/DELETE /api/v1/reference/recommendations[/{id}]
	//   POST           /api/v1/reference/recommendations/{id}/to-template
	//   GET/PUT/DELETE /api/v1/reference/templates[/{id}]
	//   POST           /api/v1/reference/templates/{id}/preview  — dry-run, без записи
	//   POST           /api/v1/reference/templates/{id}/apply    — профиль + reload
	//
	// Обёртки ровно те же, что у профилей моделей выше: GET доступен viewer,
	// мутации — admin + CSRF (internal/api/auth.go:189-214). Отдельного
	// механизма прав не заводим (§1.7, §7 п.6 документа).
	s.mux.Handle("/api/v1/reference/recommendations", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleReferenceRecommendations), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/reference/recommendations/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleReferenceRecommendations), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/reference/templates", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleReferenceTemplates), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/reference/templates/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleReferenceTemplates), s.rateLimiter), s.authenticator))

	// 2026-06-24: proxy to cppworker reset-reload-counter endpoint.
	// Сбрасывает ramFallbackAttempts на cppworker (cycle counter блокирует reload
	// после превышения лимита). Без этого нужен `docker restart`.
	s.mux.Handle("/api/v1/cppworker/reset-reload-counter", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleResetCppWorkerReloadCounter), s.rateLimiter), s.authenticator))

	// R60.11 (2026-09-07): balancer loadBackoff circuit breaker admin endpoints.
	// GET для diagnostics, POST для manual reset (TTL 60s default было только
	// way сбросить до R60.11, теперь operator может reset сразу).
	s.mux.Handle("/api/v1/balancer/load-backoff", AuthMiddleware(http.HandlerFunc(s.handleGetLoadBackoffSnapshot), s.authenticator))
	s.mux.Handle("/api/v1/balancer/load-backoff/reset", AuthMiddleware(http.HandlerFunc(s.handleResetLoadBackoff), s.authenticator))

	// RPC Coordinator management endpoints (B2 — Session 5, 2026-06-26).
	// Управление worker'ами и distributed моделями через балансировщик,
	// без прямого доступа к worker'ам.
	// /api/v1/rpc/workers — GET (list) или POST (register через тот же роут)
	s.mux.Handle("/api/v1/rpc/workers", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleRpcWorkersListOrRegister), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/rpc/workers/register", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleRpcWorkersRegister_POST), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/rpc/workers/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleRpcWorkerItem), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/rpc/models", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleRpcModelsRouter), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/rpc/models/", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleRpcModelsRouter), s.rateLimiter), s.authenticator))

	// /api/v1/rpc/metrics — Prometheus exposition для RPC Coordinator (B7).
	// Возвращает text/plain; version=0.0.4 — scrape-совместимый output.
	s.mux.Handle("/api/v1/rpc/metrics", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleRpcMetrics), s.rateLimiter), s.authenticator))

	// B8 — TP (tensor parallelism) endpoints.
	s.mux.Handle("/api/v1/rpc/tp/infer", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleRPCModelTPInfer), s.rateLimiter), s.authenticator))
	s.mux.Handle("/api/v1/rpc/tp/status", AuthMiddleware(RateLimitMiddleware(http.HandlerFunc(s.handleRPCModelTPStatus), s.rateLimiter), s.authenticator))

	// Candidate Backends endpoint (с аутентификацией и rate limiting)
	// Возвращает группы бэкендов-кандидатов по приоритетам для всех моделей
	s.mux.Handle("/api/v1/candidates", AuthMiddleware(RateLimitMiddleware(s.candidatesHandler, s.rateLimiter), s.authenticator))

	// Favicon и статические ресурсы (без аутентификации, для браузеров)
	s.mux.HandleFunc("/favicon.ico", s.staticFileHandler)
	s.mux.HandleFunc("/favicon-16x16.png", s.staticFileHandler)
	s.mux.HandleFunc("/favicon-32x32.png", s.staticFileHandler)
	s.mux.HandleFunc("/logo.svg", s.staticFileHandler)
}
