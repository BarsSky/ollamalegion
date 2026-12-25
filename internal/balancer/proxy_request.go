package balancer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// OllamaErrorResponse — структура ошибки от Ollama API
type OllamaErrorResponse struct {
	Error string `json:"error"`
}

// determineErrorType — классифицирует ошибку HTTP-запроса для логирования и retry-логики
//
// R83-fix (2026-09-30): reqCtx может быть nil (классификация «по одной ошибке»,
// без контекста запроса — см. classifyUpstreamError). Раньше здесь было
// безусловное `reqCtx.Err()`, и вызов с nil ронял ВЕСЬ балансер паникой
// `invalid memory address or nil pointer dereference` (адрес 0x28): живой
// сценарий — таймаут первого байта от cppworker, воспроизведён тестом
// tests/first_byte_timeout_test.go (TestOpenAIChat_HeaderTimeout_StillWorks).
func determineErrorType(err error, reqCtx context.Context) string {
	if err == nil {
		return "unknown"
	}
	errDetail := err.Error()
	if reqCtx != nil {
		if reqCtx.Err() == context.DeadlineExceeded {
			return "context_deadline_exceeded"
		}
		if reqCtx.Err() == context.Canceled {
			return "context_canceled"
		}
	}
	if strings.Contains(errDetail, "connection refused") ||
		// R82: Windows-формулировка WSAECONNREFUSED — «...actively refused it».
		// Без неё на Windows error_type уходил в "unknown", backend не помечался
		// unhealthy и запрос не ретраился/не переезжал (замер P4: 502 через 7 с
		// вместо переезда на живую копию).
		strings.Contains(errDetail, "actively refused") {
		return "connection_refused"
	}
	if strings.Contains(errDetail, "connection reset") {
		return "connection_reset_by_peer"
	}
	if strings.Contains(errDetail, "no such host") {
		return "dns_resolution_failed"
	}
	// R55.11 (2026-08-25): "server misbehaving" — Docker embedded DNS
	// (127.0.0.11:53) returned a malformed/truncated response. Транзиентная
	// DNS-ошибка, обычно во время recreate / restart контейнера. Без
	// этого ветка падает в "unknown" и запрос НЕ ретраится (duration_ms≈1).
	if strings.Contains(errDetail, "server misbehaving") {
		return "dns_server_misbehaving"
	}
	if strings.Contains(errDetail, "timeout") || strings.Contains(errDetail, "deadline") {
		return "timeout"
	}
	if strings.Contains(errDetail, "broken pipe") {
		return "broken_pipe"
	}
	if strings.Contains(errDetail, "EOF") {
		return "unexpected_eof"
	}
	return "unknown"
}

// isConnectionLevelError — проверяет, является ли ошибка сетевой/connection-level
// (а не HTTP-уровня). Для таких ошибок мы делаем retry с exponential backoff
// (cppworker в transition window: port ещё не listening, контейнер запускается).
//
// Connection-level:
//   - connection refused (cppworker port not yet listening)
//   - connection reset by peer (cppworker closed keep-alive during restart)
//   - no such host (DNS не резолвится — редко)
//   - server misbehaving (Docker embedded DNS 127.0.0.11:53 hiccup,
//     R55.11 2026-08-25) — транзиентный DNS failure во время recreate
//   - broken pipe (remote closed during write)
//
// Round 29 (2026-08-09): добавлены Windows-specific error markers
//   - "connectex" (Windows эквивалент connection refused)
//   - "wsarecv" (Windows эквивалент connection reset)
//
// R55.11 (2026-08-25): добавлен "server misbehaving" — DNS-ошибка от Docker
// embedded DNS. Без неё request падает с error_type=unknown и duration_ms≈1
// без retry (CLine-юзкейс на оффлайн-машине с A10 2026-08-25).
//
// NOT connection-level (HTTP errors handled by other paths):
//   - EOF (handled by EOF retry/EOF event publisher)
//   - timeout (caller должен решить)
//   - context canceled / deadline (не retry — caller уже ушёл)
func isConnectionLevelError(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "connection refused") ||
		// R82: Windows-формулировка WSAECONNREFUSED (см. determineErrorType).
		strings.Contains(s, "actively refused") ||
		strings.Contains(s, "connection reset") ||
		strings.Contains(s, "no such host") ||
		strings.Contains(s, "server misbehaving") || // R55.11
		strings.Contains(s, "broken pipe") ||
		// Windows-specific markers (Round 29, 2026-08-09)
		strings.Contains(s, "connectex") || // connection refused on Windows
		strings.Contains(s, "wsarecv") // connection reset on Windows
}

// IsConnectionLevelError — экспортированная обёртка для использования в
// internal/api package (см. gguf_backend_proxy.go). Тот же алгоритм, просто
// публичный идентификатор.
func IsConnectionLevelError(err error) bool { return isConnectionLevelError(err) }

// markBackendConnectionFailed — пометить backend как unhealthy после persistent
// connection_refused. Healthcheck (который запускается каждые 10s) снимет метку
// когда backend восстановится.
//
// Round 8 (2026-07-10): после добавления connection-level retry, если все 3
// retry с backoff вернули connection_refused — backend скорее всего мёртв
// (recreate, network partition, etc.). Помечаем unhealthy чтобы не routing'ить
// новые запросы к нему пока healthcheck не восстановит.
func (p *Proxy) markBackendConnectionFailed(backendID string) {
	if p == nil || p.healthChecker == nil {
		return
	}
	p.healthChecker.MarkUnhealthy(backendID, "connection_refused_after_retry")
	logger.Get().Warnw("proxyRequest: backend marked unhealthy after persistent connection failures",
		"backend", backendID, "reason", "connection_refused_after_retry")
}

// isModelNotFoundError — проверяет, является ли ошибка от Ollama "model not found"
func isModelNotFoundError(body []byte) bool {
	var errResp OllamaErrorResponse
	if err := json.Unmarshal(body, &errResp); err != nil {
		return false
	}
	errLower := strings.ToLower(errResp.Error)
	return strings.Contains(errLower, "model") &&
		(strings.Contains(errLower, "not found") ||
			strings.Contains(errLower, "does not exist") ||
			strings.Contains(errLower, "not exist") ||
			strings.Contains(errLower, "not supported"))
}

// proxyRequest - проксирование запроса к бэкенду с поддержкой streaming/SSE.
// Вызывающий код (ServeHTTP / processRequest) должен предварительно захватить слот
// через tryAcquireSlot и гарантировать вызов releaseSlot через defer после возврата.
func (p *Proxy) proxyRequest(w http.ResponseWriter, r *http.Request, backendID string) error {
	state, ok := p.backends[backendID]
	if !ok {
		err := fmt.Errorf("backend %s not found", backendID)
		logger.Get().Errorw("proxyRequest: backend not found", "backend", backendID)
		return err
	}

	// Проверка совместимости типа бэкенда с текущим OperatingMode
	bt := normalizeBackendType(state.Backend.Type)
	if !types.IsModeCompatibleWithBackendType(p.config.Balancing.OperatingMode, bt) {
		err := fmt.Errorf("backend type %s not compatible with operating mode %s", bt, p.config.Balancing.OperatingMode)
		logger.Get().Errorw("proxyRequest: backend type incompatible with operating mode",
			"backend", backendID, "backend_type", bt, "operating_mode", p.config.Balancing.OperatingMode)
		return err
	}

	p.recordRequest(backendID)
	// R1049: tool-нагрузка + пер-бэкендное право на строгий режим.
	// Для llama.cpp это делает транспорт (router-путь не всегда проходит здесь);
	// для остальных типов — generic-путь.
	if !p.isLlamaCppBackend(state.Backend) {
		p.prepareAssistantPolicyR1049(r, backendID, nil)
	}
	startTime := time.Now()

	// R487: с этого места заявка выполняется на конкретном бэкенде — фиксируем
	// это, чтобы POST /api/cancel с известным request_id попал РОВНО сюда, а не
	// во все бэкенды с этой моделью.
	reqIDR487 := getRequestIDFromRequest(r)
	if reqIdx := p.requestIndexR487(); reqIdx != nil && reqIDR487 != "" {
		reqIdx.MarkRunning(reqIDR487, backendID)
		reqIdx.MarkIdentity(reqIDR487, cancelIdentityR487(r.Header, ""), "")
		defer reqIdx.Drop(reqIDR487)
	}

	targetURL := p.getBackendBaseURL(state.Backend)

	// Для llama.cpp бэкендов — используем отдельный прокси с трансляцией форматов
	//
	// R813 (2026-11-30): уровень Debug. Строка печаталась на КАЖДЫЙ запрос
	// (прод-архив 12:47 — ×226 за 6 часов) и сообщала то, что уже есть в
	// `request trace`: к какому бэкенду и каким транспортом ушёл запрос. Решение
	// «через какой прокси идём» видно по результату (trace: transport/backend), а
	// повтор одного и того же факта вытеснял из кольца настоящие предупреждения.
	logger.Get().Debugw("proxyRequest: checking backend type for llamacpp routing",
		"backend_id", backendID,
		"backend_type", state.Backend.Type,
		"normalized_type", normalizeBackendType(state.Backend.Type),
		"is_llamacpp", p.isLlamaCppBackend(state.Backend),
	)
	if p.isLlamaCppBackend(state.Backend) {
		// Читаем тело запроса для трансляции
		var bodyBuf []byte
		if r.Body != nil {
			var readErr error
			bodyBuf, readErr = io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewBuffer(bodyBuf))
			if readErr != nil {
				logger.Get().Errorw("proxyRequest: failed to read body for llamacpp translation",
					"backend", backendID, "error", readErr)
			}
		}

		// R118 (2026-10-14): READ-ONLY/MGMT пути НЕ идут в inference-транспорт.
		//
		// ЖИВОЙ ДЕФЕКТ (OpenWebUI → POST /api/show на :18080). Запрос попадал сюда,
		// дальше в proxyRequestLlamaCppNonStream, где живёт preflight n_ctx. Тот
		// видел `loaded_n_ctx=0` (модель не загружена), решал «надо перезагрузить»
		// и РЕАЛЬНО запускал загрузку — цепочка логов со стенда:
		//
		//	proxyRequest: checking backend type for llamacpp routing  path=/api/show
		//	preflightNCtxReload: detected n_ctx mismatch, loaded_n_ctx=0 requested=32768
		//	preflightNCtxReload(async): starting reload ... target_n_ctx=32768
		//	cppworker: loading model ctxSize=32768 gpuLayers=-2 (partial_offload/cpu_only)
		//	proxyRequestLlamaCppNonStream: preflight n_ctx reload, returning 503
		//
		// То есть ЧТЕНИЕ МЕТАДАННЫХ грузило модель — на этом стенде почти целиком на
		// CPU (16 слоёв на GPU), CPU уходил в 96% и сторож `checkResourceLimits`
		// начинал блокировать бэкенд для остальных запросов. Клиент при этом ждал
		// до таймаута или получал 503: OpenWebUI показывает это как
		// «Server Connection Error» и 503 не повторяет.
		//
		// Контракт Ollama: /api/show отдаёт метаданные СРАЗУ, не ждёт загрузку, не
		// меняет состояние и не отвечает 503. Поэтому такие пути проксируем напрямую.
		if isReadOnlyOrMgmtEndpoint(r.URL.Path) {
			logger.Get().Infow(i18n.T("balancer.proxy_request.readonly_direct_info"),
				"backend", backendID, "path", r.URL.Path, "method", r.Method)
			return p.proxyReadOnlyRequest(w, r, backendID)
		}

		// R325 (2026-10-30): НЕ ОТПРАВЛЯТЬ inference на незагруженную модель.
		//
		// ЖИВОЙ ДЕФЕКТ (жалоба оператора «запрос потерялся: крутится, на мониторе
		// его нет»). Гейт автозагрузки (ensureModelLoadedWithFailover) стоит в
		// роутерных обработчиках (handleChat/handleGenerate), а ЭТОТ, generic-путь
		// отправлял запрос как есть. Последствия на холодном старте: воркер начинал
		// грузить модель ВНУТРИ запроса и не отдавал заголовки ~250 с, балансер
		// рвал соединение по first-byte (180 с) и клиент получал 503 «all backends
		// failed» — при том что загрузка шла нормально и через минуту модель была
		// готова. Повтор запроса «работал», поэтому дефект выглядел как случайная
		// потеря.
		//
		// Теперь ждём загрузку ЗДЕСЬ, до обращения к воркеру: тот же гейт, то же
		// правило «клиент ждёт», что и на обработчиках. Если модель уже загружена —
		// isModelReadyOnBackend внутри гейта выходит сразу (проверка по живому
		// /api/models), то есть на горячем пути цена — один HTTP-опрос воркера.
		if p.llamaCppRouter != nil {
			model := ""
			if m, ok := r.Context().Value(modelContextKey).(string); ok {
				model = m
			}
			if model != "" {
				resolved := p.ResolveNumCtx(model, bodyBuf, backendID)
				spec := p.ResolveRequestLoadSpec(model, bodyBuf, backendID, resolved)
				if _, loadErr := p.llamaCppRouter.ensureModelLoadedOnBackend(
					backendID, model,
					warmupOptions{NumCtx: resolved.Value, Spec: spec, Ctx: r.Context(), SessionKey: RequestSessionKey(r, bodyBuf)},
				); loadErr != nil {
					// R325.1 (2026-10-30, найдено живой матрицей API): ТАЙМАУТ
					// ЗАГРУЗКИ — НЕ ОТКАЗ. Загрузка воркера идёт 140-260 с, а
					// executeLlamaCppLoad ждёт загрузку своим бюджетом (180 с) и
					// возвращает ошибку вида "model load failed: " — пустую по
					// смыслу. Живой прогон матрицы: /api/chat получал 503 через
					// 180.6 с, хотя модель успешно загрузилась за 143 с (в логе
					// "model loaded successfully"). Клиент видел «нет модели».
					//
					// Поэтому при ошибке загрузки сначала СПРАШИВАЕМ ГОТОВНОСТЬ в
					// пределах штатного бюджета ожидания (LB_AUTO_LOAD_WAIT_SEC,
					// тот же, что у handler-путей). Отказ отдаём только если модель
					// так и не поднялась.
					// R325.2 (2026-10-30, поймано живой матрицей): ОТСУТСТВУЮЩАЯ
					// МОДЕЛЬ — ТЕРМИНАЛЬНЫЙ 404, А НЕ ОЖИДАНИЕ.
					// Живой факт: запрос к "no-such-model-xyz" висел 900 с (полный
					// бюджет автозагрузки) прежде чем получить 503, хотя воркер
					// сразу ответил «model not found». Модели не появится от
					// ожидания, поэтому отдаём 404 немедленно — как это делают
					// handler-пути (model_missing_r119).
					if isModelMissingLoadError(loadErr) {
						// R757 (2026-11-25): в ответе — узлы, где файл модели
						// ЕСТЬ. Живой разбор второго стенда: клиент получил 404
						// «model not found in ./models» по узлу A10-126, тогда
						// как файл лежал на cppworker-gpu-bundled-agent, и
						// оператор искал причину в логах воркера. Разные факты
						// («нет на этом узле» и «нет в кластере») обязаны
						// выглядеть по-разному прямо в ответе.
						nodesWithFile := p.backendsWithModelOnDiskR757(model)
						// R1121 (2026-12-25): не отдаём 404, если файл есть на
						// другом узле. Возвращаем типизированную ошибку — serveHTTP
						// освободит слот и повторит запрос на узле с файлом.
						// R757 до загрузки требует уже опрошенный каталог
						// ВЫБРАННОГО узла; здесь опираемся на факт ответа worker'а
						// и каталог любого узла, где файл подтверждён.
						alt := p.findLeastLoadedBackendWithModelOnDiskExcluding(
							model, map[string]bool{backendID: true})
						fileOnOtherNode := p.modelFileKnownOnOtherBackendR1121(model, backendID)
						if alt != "" || fileOnOtherNode {
							logger.Get().Infow("R1121: модель отсутствует на выбранном узле — переезд на узел с файлом",
								"backend", backendID, "model", model, "target", alt,
								"file_on_other_node", fileOnOtherNode,
								"error", loadErr, "nodes_with_file", nodesWithFile)
							return &ModelMissingFileErrorR1121{
								BackendID:     backendID,
								Model:         model,
								Err:           loadErr,
								NodesWithFile: nodesWithFile,
							}
						}
						logger.Get().Infow("proxyRequest: модель отсутствует — 404 без ожидания (R325.2)",
							"backend", backendID, "model", model, "error", loadErr,
							"nodes_with_file", nodesWithFile)
						writeModelMissingOnBackendResponseR1121(w, model, loadErr, nodesWithFile)
						return nil
					}
					// R325.3: воркер недоступен — ждать нечего (см. helper).
					if isBackendUnreachableLoadError(loadErr) {
						logger.Get().Errorw("proxyRequest: воркер недоступен при автозагрузке — 503 без ожидания (R325.3)",
							"backend", backendID, "model", model, "error", loadErr)
						writeJSON(w, http.StatusServiceUnavailable, map[string]interface{}{
							"error": fmt.Sprintf("backend %q is unreachable: %v", backendID, loadErr),
							"model": model,
						})
						return nil
					}
					// R421: загрузка вернула КОНКРЕТНУЮ причину (битый файл,
					// неподдерживаемая модель) — это терминальный отказ, ждать
					// готовности бессмысленно. Без этой ветки клиент висел весь
					// бюджет автозагрузки (180 с) при известной причине.
					if isModelLoadFailedError(loadErr) {
						logger.Get().Errorw("proxyRequest: загрузка модели провалилась по конкретной причине — 503 без ожидания (R421)",
							"backend", backendID, "model", model, "error", loadErr)
						writeJSON(w, http.StatusServiceUnavailable, map[string]interface{}{
							"error": fmt.Sprintf("model %q is not loaded and auto-load failed: %v", model, loadErr),
							"model": model,
						})
						return nil
					}
					if p.waitModelReadyForAutoLoad(r.Context(), backendID, model) {
						logger.Get().Infow("proxyRequest: auto-load reported error but model became ready (R325.1)",
							"backend", backendID, "model", model, "load_error", loadErr)
					} else {
						logger.Get().Errorw("proxyRequest: auto-load failed on generic llama.cpp path (R325)",
							"backend", backendID, "model", model, "error", loadErr)
						writeJSON(w, http.StatusServiceUnavailable, map[string]interface{}{
							"error": fmt.Sprintf("model %q is not loaded and auto-load failed: %v", model, loadErr),
							"model": model,
						})
						return nil
					}
				}
			}
		}

		// R1064: forward the balancer-issued session key to the worker before any
		// upstream request. The response-handling block below sets it as well, but
		// that is too late for the request headers.
		p.stampWorkerSessionHeaderR1064(r, modelFromCtxOrBodyR493(r, bodyBuf))

		// R1092: mixed mode routes /api/chat and /api/generate through this
		// generic flow (bt == ""), not through LlamaCppRouter.handleChat. Fill
		// missing sampling from the model profile here too; explicit client
		// fields stay untouched. This must happen before the generic image/
		// UniMate loop and before the backend request is built.
		if nb, changed := p.applyRecommendedSamplingR1092(modelFromCtxOrBodyR493(r, bodyBuf), r.URL.Path, bodyBuf); changed {
			bodyBuf = nb
			r.Body = io.NopCloser(bytes.NewReader(bodyBuf))
		}

		// R493-12q (этап 5 «два мозга», флаг LB_ONE_INFERENCE): на generic-пути
		// инструмент генерации изображений объявляется и исполняется ТЕМ ЖЕ кодом,
		// что и на handler-пути (/ollama/api/chat): injectImageToolOllama +
		// runImageToolLoopOllama. До этого /api/chat инструмента не объявлял вовсе,
		// и один кластер вёл себя по-разному в зависимости от URL у клиента.
		//
		// Ставится ДО выбора транспорта: цикл сам решает, нужен ли второй turn, и
		// пишет ответ клиенту; false — обслуживаем обычным путём с ИСХОДНЫМ телом.
		if handled, toolBody := p.genericImageToolLoopR493(w, r, backendID, modelFromCtxOrBodyR493(r, bodyBuf), bodyBuf); handled {
			return nil
		} else if len(toolBody) > 0 {
			// Инструмент объявлен, но первый шаг цикла не удался: обслуживаем
			// обычным путём с ТЕМ ЖЕ телом, что у handler-пути (R493-12q).
			bodyBuf = toolBody
			r.Body = io.NopCloser(bytes.NewReader(bodyBuf))
		}

		// Выбираем прокси по режиму streaming.
		// Для streaming — proxyRequestLlamaCpp (SSE→NDJSON).
		// Для non-streaming — proxyRequestLlamaCppNonStream (JSON→JSON с Content-Type: application/json).
		if isStreamingFromBody(r.URL.Path, bodyBuf) {
			SetTransportR484(r.Context(), transportStreamR484)
			return p.proxyRequestLlamaCpp(w, r, backendID, bodyBuf)
		}
		SetTransportR484(r.Context(), transportJSONR484)
		return p.proxyRequestLlamaCppNonStream(w, r, backendID, bodyBuf)
	}

	target, err := url.Parse(targetURL)
	if err != nil {
		err = fmt.Errorf("invalid backend URL: %v", err)
		logger.Get().Errorw("proxyRequest: invalid backend URL", "backend", backendID, "url", targetURL, "error", err)
		return err
	}

	isStreamingRequest := p.isStreamingRequest(r)
	modelFromCtx := ""
	if m, ok := r.Context().Value(modelContextKey).(string); ok {
		modelFromCtx = m
	}

	logger.Get().Debugw("proxyRequest: starting",
		"backend", backendID, "method", r.Method, "path", r.URL.Path,
		"model", modelFromCtx, "is_streaming", isStreamingRequest)

	// Вычисляем эффективный таймаут для этого бэкенда (адаптивный / per-backend / глобальный).
	//
	// R60.26 (2026-09-10): вместо config.Balancing.RequestTimeout (legacy, 600s)
	// используем getRequestTimeout() — ENV override или 0 (disabled).
	// Это убирает "magic number" поведение: timeout только если оператор
	// явно поставил LB_REQUEST_TIMEOUT_SEC. config.json: requestTimeout
	// остаётся для backward compat, но ИГНОРИРУЕТСЯ без ENV.
	effectiveTimeout := getEffectiveTimeout(state, int(getRequestTimeout().Seconds()))
	logger.Get().Debugw("proxyRequest: effective timeout",
		"backend", backendID, "timeout_sec", effectiveTimeout, "model", modelFromCtx)

	client := p.client
	if isStreamingRequest {
		client = p.streamingClient
		logger.Get().Debugw("proxyRequest: using streaming client (no timeout)",
			"backend", backendID, "model", modelFromCtx)
	}

	// Читаем тело запроса в буфер, чтобы можно было восстановить r.Body
	// если потребуется повторный запрос (например, при auto-pull retry).
	var bodyBuf []byte
	if r.Body != nil {
		bodyBuf, err = io.ReadAll(r.Body)
		if err != nil {
			logger.Get().Errorw("proxyRequest: failed to read request body",
				"backend", backendID, "error", err)
			r.Body = io.NopCloser(bytes.NewBuffer(bodyBuf))
		}
		r.Body = io.NopCloser(bytes.NewBuffer(bodyBuf))
	}

	// Создаём контекст с адаптивным таймаутом.
	// Для non-streaming: используем effectiveTimeout (замена глобальному client.Timeout).
	// Для streaming: используем per-model адаптивный таймаут (3-tier resolver).
	reqCtx := r.Context()
	if isStreamingRequest {
		// Per-model адаптивный таймаут для streaming inference.
		// Использует 3-tier resolver:
		//   1. Per-model profile (config.LlamaCppModelProfiles[modelName].StreamingTimeoutSec)
		//   2. ModelLatencyTracker (автоматический расчёт на основе истории генерации)
		//   3. Глобальный конфиг StreamTimeout (дефолт 600s)
		// Для CPU-моделей с partial offload автоматически вычисляет 1800+ секунд.
		//
		// R58.1: если getModelStreamTimeout вернул 0 (LB_STREAMING_NEVER_TIMEOUT=1),
		// НЕ устанавливаем context.WithTimeout — стрим живёт пока клиент не
		// отменит (r.Context().Done()) или backend не закроет соединение.
		streamTimeout := p.getModelStreamTimeout(modelFromCtx)
		var streamCancel context.CancelFunc
		if streamTimeout > 0 {
			reqCtx, streamCancel = context.WithTimeout(r.Context(), streamTimeout)
			defer streamCancel()
			logger.Get().Debugw("proxyRequest: using per-model stream timeout",
				"backend", backendID, "model", modelFromCtx,
				"stream_timeout_sec", streamTimeout.Seconds())
		} else {
			reqCtx = r.Context()
			logger.Get().Debugw("proxyRequest: LB_STREAMING_NEVER_TIMEOUT=1 — no stream timeout",
				"backend", backendID, "model", modelFromCtx)
		}
	} else if effectiveTimeout > 0 {
		// Non-streaming: контекст с адаптивным таймаутом
		// R58.1: effectiveTimeout=0 → no timeout (LB_STREAMING_NEVER_TIMEOUT)
		var cancel context.CancelFunc
		if effectiveTimeout > 0 {
			reqCtx, cancel = context.WithTimeout(r.Context(), time.Duration(effectiveTimeout)*time.Second)
			defer cancel()
		} else {
			reqCtx = r.Context()
		}
	}

	req, err := http.NewRequestWithContext(reqCtx, r.Method, targetURL+r.URL.String(), r.Body)
	if err != nil {
		err = fmt.Errorf("failed to create request: %v", err)
		logger.Get().Errorw("proxyRequest: failed to create request",
			"backend", backendID, "url", targetURL+r.URL.String(), "error", err)
		return err
	}

	for key, values := range r.Header {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}

	// R376: correlation-id клиента обязан доехать до воркера — иначе отмена по нему
	// (POST /api/cancel {""request_id"": ...}) не находит генерацию (см. upstream_request_id.go).
	stampUpstreamRequestIDFromRequestR376(req, r)

	// Пробрасываем реальный IP клиента, а не адрес контейнера Docker
	clientRealIP := p.getClientRealIP(r)
	if existingXFF := r.Header.Get("X-Forwarded-For"); existingXFF != "" {
		req.Header.Set("X-Forwarded-For", existingXFF)
	} else {
		req.Header.Set("X-Forwarded-For", clientRealIP)
	}
	req.Header.Set("X-Real-IP", clientRealIP)
	req.Host = target.Host

	logger.Get().Debugw("proxyRequest: sending request to backend",
		"backend", backendID, "url", targetURL+r.URL.String(),
		"method", r.Method, "model", modelFromCtx,
		"timeout", client.Timeout)

	// R477: с этого места запрос живёт у воркера — стадия upstream. Раньше
	// generic-путь (/api/chat и прочие Ollama-эндпоинты) стадию не ставил
	// вообще, поэтому в request trace сбой апстрима показывался как сбой
	// выбора бэкенда (P1-9).
	SetStageR477(reqCtx, stageUpstreamR477)
	resp, err := client.Do(req)
	if err != nil {
		// Детальная классификация ошибки для диагностики TransferEncodingError
		errType := determineErrorType(err, reqCtx)

		logger.Get().Errorw("PROXY_BACKEND_REQUEST_FAILED",
			"backend", backendID,
			"url", targetURL+r.URL.String(),
			"model", modelFromCtx,
			"error", err,
			"error_type", errType,
			"is_streaming", isStreamingRequest,
			"context_error", reqCtx.Err(),
			"body_size", len(bodyBuf),
			"elapsed_ms", time.Since(startTime).Milliseconds(),
		)

		// STRATEGIC RETRY для streaming-запросов: одна повторная попытка к тому же бэкенду.
		if isStreamingRequest && errType != "context_deadline_exceeded" && errType != "context_canceled" {
			logger.Get().Warnw("PROXY_STREAMING_RETRY_SAME_BACKEND",
				"backend", backendID,
				"model", modelFromCtx,
				"error_type", errType,
				"retry_delay_ms", 500,
			)
			time.Sleep(p.getStreamingRetryDelay())

			if len(bodyBuf) > 0 {
				r.Body = io.NopCloser(bytes.NewBuffer(bodyBuf))
			}
			// R83/v62 (2026-10-02): БЕЗ жёсткого капа 5 минут. Ретрай легитимного
			// инференс-запроса не должен обрываться таймером: на A10/больших моделях
			// prefill идёт минутами, и такой кап выглядел как «клиент отвалился».
			// Контекст наследует жизнь запроса (клиент решает), кап — только явный env.
			retryCtx, retryCancel := context.WithCancel(r.Context())
			defer retryCancel()
			retryReq, retryErr := http.NewRequestWithContext(retryCtx, r.Method, targetURL+r.URL.String(), r.Body)
			if retryErr == nil {
				for key, values := range r.Header {
					for _, value := range values {
						retryReq.Header.Add(key, value)
					}
				}
				stampUpstreamRequestIDFromRequestR376(retryReq, r)
				retryReq.Host = target.Host

				retryResp, retryDoErr := client.Do(retryReq)
				if retryDoErr == nil {
					logger.Get().Infow("PROXY_STREAMING_RETRY_SUCCESS",
						"backend", backendID, "model", modelFromCtx)
					resp = retryResp
					goto retrySucceeded
				}
				logger.Get().Warnw("PROXY_STREAMING_RETRY_FAILED",
					"backend", backendID, "model", modelFromCtx,
					"retry_error", retryDoErr)
			}
		}

		p.logStreamingError(backendID, err)
		if len(bodyBuf) > 0 {
			r.Body = io.NopCloser(bytes.NewBuffer(bodyBuf))
		}
		return fmt.Errorf("backend error [%s]: %v", errType, err)
	}
retrySucceeded:
	// R332 (2026-10-30): ошибки воркера в НЕ-JSON форме приводим к форме своей
	// поверхности. Живой факт (тесты api_contract): неизвестный путь уходил в
	// generic-прокси, воркер отвечал текстом "404 page not found", и клиент
	// получал text/plain вместо JSON-ошибки.
	resp = normalizeUpstreamErrorBodyR332(r.URL.Path, resp)
	logger.Get().Debugw("proxyRequest: backend responded",
		"backend", backendID, "status", resp.StatusCode,
		"model", modelFromCtx, "content_type", resp.Header.Get("Content-Type"),
		"elapsed_ms", time.Since(startTime).Milliseconds())

	// R1108: p.totalRequests теперь инкрементируется в общем defer serveHTTP
	// после любого успешного inference-пути (llama/non-stream тоже), а не
	// только в generic proxyRequest. state.TotalRequests остаётся счётчиком
	// конкретного BackendState.
	atomic.AddInt64(&state.TotalRequests, 1)

	// Копируем заголовки ответа бэкенда, исключаем:
	// - Transfer-Encoding, Content-Length, Connection (управляются Go/http)
	// - CORS-заголовки (уже установлены в ServeHTTP, дублирование ломает браузеры)
	// - Vary: Origin (связан с CORS, тоже исключаем)
	// - X-Request-Id (R60.15: balancer УЖЕ выставил свой через requestIDHeader;
	//   upstream X-Request-Id перенесём в X-Upstream-Request-Id для трейсинга)
	for key, values := range resp.Header {
		keyLower := strings.ToLower(key)
		if keyLower == "transfer-encoding" || keyLower == "content-length" || keyLower == "connection" {
			continue
		}
		if strings.HasPrefix(keyLower, "access-control-") {
			continue
		}
		// R60.15 (2026-09-07): preserve upstream request ID for distributed
		// tracing, but as a separate header (X-Upstream-Request-Id) to
		// avoid duplicate X-Request-Id (balancer already set its own
		// in proxy.go:524 with the request ID it generated/forwarded).
		if keyLower == "x-request-id" {
			for _, value := range values {
				if existing := w.Header().Get("X-Upstream-Request-Id"); existing == "" {
					w.Header().Set("X-Upstream-Request-Id", value)
				}
			}
			continue
		}
		if keyLower == "vary" {
			for _, value := range values {
				if strings.ToLower(strings.TrimSpace(value)) == "origin" {
					continue
				}
				w.Header().Add(key, value)
			}
			continue
		}
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}

	// R55.8 (2026-08-25): Сессии создаются для всех клиентских chat/generate запросов,
	// включая OpenAI-совместимые /v1/chat/completions и /v1/completions.
	// Pre-R55.8: sessions создавались только для /api/generate + /api/chat (native Ollama).
	// OpenAI-совместимые клиенты (Cline, OpenWebUI, Roo Code, Continue.dev) посылают
	// /v1/chat/completions → session НЕ создавалась → WebUI показывал "0 сессий"
	// даже под нагрузкой (user'ский feedback 2026-08-25).
	path := r.URL.Path
	isClientRequest := (path == "/api/generate" || path == "/api/chat" ||
		path == "/v1/chat/completions" || path == "/v1/completions")
	if isClientRequest {
		clientNameForSession := p.getClientName(r)
		modelFromCtx := ""
		if m, ok := r.Context().Value(modelContextKey).(string); ok {
			modelFromCtx = m
		}
		sessionID := p.getSessionIDWithModel(r, clientNameForSession, modelFromCtx)
		if sessionID != "" {
			p.sessionMgr.SetWithProtocol(sessionID, backendID, modelFromCtx, clientNameForSession, p.getClientRealIP(r), r.UserAgent(), RequestProtocol(r.URL.Path))
			w.Header().Set("X-Session-ID", sessionID)
			// R1064: explicit session scope for worker-side loop guards.
			r.Header.Set("X-Session-ID", sessionID)
		}
		w.Header().Set("X-Backend-ID", backendID)
	}

	isStreaming := p.isStreamingResponse(resp)
	// R484: фактический транспорт ответа (не флаг запроса).
	if isStreaming {
		SetTransportR484(r.Context(), transportStreamR484)
	} else {
		SetTransportR484(r.Context(), transportJSONR484)
	}

	// Обработка ошибки "model not found"
	if !isStreaming && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusBadRequest) {
		bodyBytes, readErr := io.ReadAll(resp.Body)
		if readErr == nil && isModelNotFoundError(bodyBytes) {
			modelFromCtx := ""
			if m, ok := r.Context().Value(modelContextKey).(string); ok {
				modelFromCtx = m
			}
			logger.Get().Warnw("model not found on backend, auto-pull may be triggered",
				"backend", backendID, "model", modelFromCtx,
				"status", resp.StatusCode, "ollama_error", string(bodyBytes))
			if len(bodyBuf) > 0 {
				r.Body = io.NopCloser(bytes.NewBuffer(bodyBuf))
			}
			return &ModelNotFoundError{
				BackendID: backendID,
				Model:     modelFromCtx,
				Status:    resp.StatusCode,
				Body:      bodyBytes,
			}
		}
		if readErr == nil {
			w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(bodyBytes)))
			w.WriteHeader(resp.StatusCode)
			w.Write(bodyBytes)
			return nil
		}
		return p.proxyNonStreamingResponse(w, r, resp, backendID)
	}

	// Обработка 503 Service Unavailable от Ollama
	if resp.StatusCode == http.StatusServiceUnavailable {
		modelFromCtx := ""
		if m, ok := r.Context().Value(modelContextKey).(string); ok {
			modelFromCtx = m
		}
		if isStreaming {
			logger.Get().Warnw("backend returned 503 for streaming request, will retry on alternate backend",
				"backend", backendID, "model", modelFromCtx)
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			return &BackendBusyError{
				BackendID: backendID,
				Model:     modelFromCtx,
			}
		}
		bodyBytes, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		w.Header().Set("Retry-After", "3")
		if len(bodyBytes) > 0 {
			w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(bodyBytes)))
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write(bodyBytes)
		} else {
			errBody := []byte(`{"error":"backend temporarily unavailable"}`)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(errBody)))
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write(errBody)
		}
		return nil
	}

	if isStreaming {
		p.handleStreamingResponse(w, r, resp, backendID)
	} else {
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			logger.Get().Errorw("proxyRequest: failed to read non-streaming body",
				"backend", backendID, "error", readErr)
			if len(body) > 0 {
				w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
				w.WriteHeader(resp.StatusCode)
				w.Write(body)
			} else {
				errBody := []byte(`{"error":"backend response incomplete"}`)
				w.Header().Set("Content-Length", fmt.Sprintf("%d", len(errBody)))
				w.WriteHeader(http.StatusBadGateway)
				w.Write(errBody)
			}
			return fmt.Errorf("failed to read response body: %w", readErr)
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
		w.WriteHeader(resp.StatusCode)
		w.Write(body)
	}

	// Record for background controllers
	modelFromCtx = ""
	if m, ok := r.Context().Value(modelContextKey).(string); ok {
		modelFromCtx = m
	}
	latencyMs := time.Since(startTime).Milliseconds()
	success := resp.StatusCode < 500
	if p.unloadScheduler != nil {
		p.unloadScheduler.RecordModelUse(modelFromCtx, backendID)
	}

	// Записываем latency для адаптивного таймаута
	recordLatency(state, latencyMs, modelFromCtx, success)

	return nil
}

// proxyRequestOpenAIStreaming — проксирует OpenAI-совместимый streaming-ответ (SSE)
// от llama.cpp/cppworker к клиенту БЕЗ трансляции форматов.
//
// Зачем нужен отдельный метод:
//   - proxyRequestLlamaCpp транслирует SSE→Ollama NDJSON (нужно для OpenWebUI,
//     который шлёт Ollama-формат на /api/chat).
//   - Roo Code, Cline и прочие OpenAI-клиенты шлют запросы напрямую на
//     /v1/chat/completions и ожидают SSE-ответ в OpenAI-формате (data: {...}\n\n
//     с choices[].delta.content). Транслировать его в NDJSON нельзя — клиент
//     не поймёт.
//
// Особенности:
//   - SSE-heartbeat каждые p.getHeartbeatInterval() секунд (default 15s).
//     Это критично: cppworker может генерировать токены порциями, и между
//     первым и вторым чанком может пройти 30+ секунд (особенно на cold start).
//     Без heartbeat клиенты типа Roo Code/Cline закрывают соединение по
//     таймауту (~60s) и переключаются на retry, что выглядит как «бесконечная
//     загрузка».
//   - Idle-timeout: p.getStreamingIdleTimeout() (default 120s). Если за это
//     время от бэкенда не пришёл ни один байт — стрим закрывается явно.
//   - Все headers бэкенда копируются, кроме Transfer-Encoding/Content-Length/
//     Connection (управляются Go/http) и CORS (уже выставлены в ServeHTTP).
//   - Если тело ответа не-SSE (Content-Type отличается) — проксируется как
//     обычный JSON с заданным Content-Length, без heartbeat.
func (p *Proxy) proxyRequestOpenAIStreaming(w http.ResponseWriter, r *http.Request, resp *http.Response, backendID string) error {
	// R493 (этап 6): проверки http.Hijacker здесь больше НЕТ — транспорт открывает
	// сток (openOpenAIStreamSinkR493), и он же пишет заголовки. Диспетчер не обязан
	// помнить про два пути, поэтому и рекурсия R66c здесь невозможна.
	if handled, err := p.openAIStreamNon2xxR493(w, resp); handled {
		return err
	}
	// R869: «это поток или обычный JSON» решается ДО открытия стока.
	//
	// ЖИВОЙ ДЕФЕКТ. OpenAI-клиент с `stream:false` (openai-python по умолчанию,
	// скрипты, часть агентов) получал ОТВЕТ 200 С ПУСТЫМ ТЕЛОМ: сток уже был
	// перехвачен (Hijack), в соединение уходили заголовки SSE с
	// `Transfer-Encoding: chunked`, а тело upstream'а (`application/json`)
	// писалось ВТОРЫМ сырым HTTP-ответом. Клиент читал первый — пустой поток — и
	// закрывал соединение. Пустой ответ на не-стриминговый вопрос для клиента
	// неотличим от «модель ничего не сказала».
	if !isSSEUpstreamResponseR493(resp) {
		return p.proxyNonStreamingResponse(w, r, resp, backendID)
	}
	opened := p.openOpenAIStreamSinkR493(w, resp, backendID, nil, false)
	defer opened.close()
	return p.streamOpenAIWithSinkR493(w, r, resp, backendID, opened)
}

// isSSEUpstreamResponseR493 — upstream ответил потоком (SSE или NDJSON), а не
// обычным JSON. Одно правило для диспетчера (решение ДО открытия стока) и для
// самого цикла чтения (R493): иначе заголовки одного формата пишутся, а тело
// приходит в другом — ровно этот дефект и давал пустой 200.
func isSSEUpstreamResponseR493(resp *http.Response) bool {
	if resp == nil {
		return false
	}
	contentType := resp.Header.Get("Content-Type")
	return strings.Contains(contentType, "text/event-stream") ||
		strings.Contains(contentType, "application/x-ndjson")
}

// proxyRequestOpenAIStreamingLegacy — SSE-стриминг БЕЗ hijack'а: пишет в
// обычный http.ResponseWriter и полагается на отмену через r.Context().
//
// R66c (2026-09-22): ВЫДЕЛЕНО из proxyRequestOpenAIStreaming в отдельную
// функцию, потому что раньше fallback при ОШИБКЕ hijack'а звал обратно
// диспетчер — `p.proxyRequestOpenAIStreaming(w, ...)`
// (proxy_request_hijack.go:119). Диспетчер снова видел, что w реализует
// http.Hijacker (динамический тип не меняется), снова звал Hijacked, тот
// снова получал ошибку и снова звал диспетчер — бесконечная взаимная
// рекурсия, `fatal error: stack overflow` и падение всего процесса
// балансера (не паники в горутине, а именно смерть процесса).
// Воспроизводилось локально: `go test -short ./tests/...` падал со stack
// overflow. Теперь оба входа (нет Hijacker'а / hijack не удался) ведут
// сюда напрямую, без повторной проверки интерфейса.
func (p *Proxy) proxyRequestOpenAIStreamingLegacy(w http.ResponseWriter, r *http.Request, resp *http.Response, backendID string) error {
	// Обычный транспорт принудительно (forcePlain): этот вход существует для
	// писателей без http.Hijacker и для тестов. Тело — общий цикл, отдельных
	// реализаций больше нет.
	if handled, err := p.openAIStreamNon2xxR493(w, resp); handled {
		return err
	}
	// R869: не-SSE ответ отдаётся как обычный JSON и здесь — заголовки потока
	// уже не должны уйти клиенту (см. proxyRequestOpenAIStreaming).
	if !isSSEUpstreamResponseR493(resp) {
		return p.proxyNonStreamingResponse(w, r, resp, backendID)
	}
	opened := p.openOpenAIStreamSinkR493(w, resp, backendID, nil, true)
	defer opened.close()
	return p.streamOpenAIWithSinkR493(w, r, resp, backendID, opened)
}

// proxyNonStreamingResponse — проксирует тело ответа как есть (без streaming).
func (p *Proxy) proxyNonStreamingResponse(w http.ResponseWriter, r *http.Request, resp *http.Response, backendID string) error {
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	// Round 31 #7 (2026-08-09): record token usage для мониторинга.
	// Парсим OpenAI usage из response body. Не критично если не распарсили —
	// просто пропускаем (некоторые endpoints не возвращают usage).
	if resp.StatusCode < 400 {
		var openaiResp map[string]interface{}
		if json.Unmarshal(body, &openaiResp) == nil {
			if usage, ok := openaiResp["usage"].(map[string]interface{}); ok {
				var prompt, completion int64
				if v, ok := usage["prompt_tokens"].(float64); ok {
					prompt = int64(v)
				}
				if v, ok := usage["completion_tokens"].(float64); ok {
					completion = int64(v)
				}
				if prompt > 0 || completion > 0 {
					modelName, _ := openaiResp["model"].(string)
					p.recordTokenUsageForRequestR1123(RequestIDFromContext(r.Context()), modelName, prompt, completion)
				}
			}
		}
	}
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
	w.WriteHeader(resp.StatusCode)
	w.Write(body)
	return nil
}

// ModelNotFoundError — кастомная ошибка, сигнализирующая что модели нет на бэкенде
type ModelNotFoundError struct {
	BackendID string
	Model     string
	Status    int
	Body      []byte
}

func (e *ModelNotFoundError) Error() string {
	return fmt.Sprintf("model '%s' not found on backend %s (HTTP %d): %s",
		e.Model, e.BackendID, e.Status, string(e.Body))
}

// BackendBusyError — кастомная ошибка, сигнализирующая что бэкенд перегружен (503)
type BackendBusyError struct {
	BackendID string
	Model     string
}

func (e *BackendBusyError) Error() string {
	return fmt.Sprintf("backend '%s' is busy (503) for model '%s'", e.BackendID, e.Model)
}

// isStreamingRequest - проверка, является ли запрос streaming запросом
func (p *Proxy) isStreamingRequest(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}

	if isStream, ok := r.Context().Value(streamContextKey).(bool); ok {
		return isStream
	}

	if r.Body == nil {
		return false
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		return false
	}

	r.Body = io.NopCloser(bytes.NewBuffer(body))

	// R484: тот же разбор, что и на остальных путях. Дефолт здесь — true
	// (историческое поведение этого вызова); различия в дефолте видны в одном
	// месте — stream_flag.go.
	stream, _, ok := streamFlagFromBodyR484(body, true)
	if !ok {
		return false
	}
	return stream
}

// isStreamingResponse - проверка на streaming ответ (SSE, NDJSON или chunked)
func (p *Proxy) isStreamingResponse(resp *http.Response) bool {
	contentType := resp.Header.Get("Content-Type")
	if strings.Contains(contentType, "text/event-stream") {
		return true
	}

	// Ollama возвращает Content-Type: application/x-ndjson для streaming
	// /api/generate и /api/chat. Если не распознать это как стриминг,
	// балансер прочитает всё тело через ReadAll и установит Content-Length,
	// что сломает длинные стриминговые ответы.
	if strings.Contains(contentType, "application/x-ndjson") {
		return true
	}

	if resp.Header.Get("Transfer-Encoding") == "chunked" {
		return true
	}

	// Go's http.Response.TransferEncoding — это распарсенный массив из Transfer-Encoding header.
	// Если бэкенд вернул "Transfer-Encoding: chunked", Go помещает его сюда.
	if len(resp.TransferEncoding) > 0 && resp.TransferEncoding[0] == "chunked" {
		return true
	}

	if resp.ContentLength == -1 {
		return true
	}

	if resp.Header.Get("X-Accel-Buffering") == "no" {
		return true
	}

	return false
}

// recordRequest - записывает таймстемп запроса для расчёта RPS
func (p *Proxy) recordRequest(backendID string) {
	p.mu.RLock()
	state, ok := p.backends[backendID]
	p.mu.RUnlock()
	if !ok {
		return
	}

	now := time.Now()
	state.mu.Lock()
	state.RequestHistory = append(state.RequestHistory, now)
	cutoff := now.Add(-60 * time.Second)
	var startIdx int
	for i, t := range state.RequestHistory {
		if t.After(cutoff) {
			startIdx = i
			break
		}
	}
	if startIdx > 0 {
		state.RequestHistory = state.RequestHistory[startIdx:]
	}
	state.CalculatedRPS = float64(len(state.RequestHistory)) / 60.0
	state.mu.Unlock()
}

// warmupOptions — опциональные параметры для загрузки модели в VRAM.
// Используется в warmupModel для передачи num_ctx и gpu_layers в llama.cpp бэкенд.
type warmupOptions struct {
	NumCtx    int // optional: override n_ctx (0 = not set, cppworker использует default)
	GPULayers int // optional: override gpu_layers (0 = not set, cppworker использует default)

	// R909: request-origin спецификация auto-load со всеми явными load-полями
	// запроса и их источниками. Если задана, ensureModelLoadedOnBackend берёт
	// параметры из неё вместо legacy-полей NumCtx/GPULayers.
	Spec *ResolvedLoadSpec

	// R67a (2026-09-23): контекст запроса клиента и ключ сессии/пользователя.
	// Нужны, чтобы ожидание авто-загрузки прерывалось при отмене клиентом
	// (Ctx) и чтобы в логах/очереди различать разных пользователей OpenWebUI
	// (SessionKey). Пустые значения = прежнее поведение.
	Ctx        context.Context
	SessionKey string

	// R659 (2026-11-20): окно НА КЛИЕНТА (слот) для загрузки — `contextPerSeq`.
	//
	// Зачем отдельное поле, если есть NumCtx: NumCtx уезжает воркеру как
	// `contextSize`, то есть СУММАРНОЕ окно модели. При parallel > 1 воркер
	// делит его между слотами, и слот получает ровно половину запрошенного
	// (живой дефект R83: запросили 32768 — слот получил 16384). Загрузка
	// «вместо ожидания» обязана дать слоту НЕ МЕНЬШЕ нужного окна (иначе это
	// сжатие под живым клиентом, R294/R459), поэтому окно передаётся как
	// contextPerSeq: воркер сам считает суммарное = PAD256(per) × слоты.
	ContextPerSeq int
}

// warmupModel — загрузка модели в VRAM:
// для Ollama: POST /api/generate с пустым промптом,
// для llama.cpp: POST /load или аналогичный warmup вызов.
// numCtx и gpuLayers — опциональные параметры для llama.cpp загрузки (0 = не заданы).
//
// Round 9 (2026-07-28) BUGFIX: пропускаем warmup если model=="" — это
// происходит для служебных эндпоинтов (health, models list, cluster
// introspect) и приводит к 4-5 лишним POST /load 400 ошибкам в логах
// cppworker + к 30s timeout на balancer /api/health (warmup-цикл
// блокирует прокси-запрос).
func (p *Proxy) warmupModel(backendID, host string, port int, model string, extraOpts ...warmupOptions) {

	if p.client == nil {
		logger.Get().Warnw("warmupModel: no HTTP client configured", "backend", backendID, "model", model)
		return
	}

	// Round 9 BUGFIX: warmup имеет смысл только когда мы знаем какую
	// модель загружать. Для /health, /api/models, /api/v1/cluster/* и
	// других служебных эндпоинтов model=="" — не дёргаем бэкенд.
	if model == "" {
		return
	}

	backend := p.GetBackend(backendID)
	if backend == nil {
		logger.Get().Warnw("warmupModel: backend not found", "backend", backendID, "model", model)
		return
	}

	var opts warmupOptions
	if len(extraOpts) > 0 {
		opts = extraOpts[0]
	}

	engine := types.ResolveEngine(backend.Engine, backend.Type)

	// Шаг 1: проверяем наличие модели на бэкенде
	switch engine {
	case types.EngineLlamaCPP:
		p.warmupLlamaCppModel(backendID, host, port, model, opts)
	case types.EngineImageCPP:
		// R-Image (2026-09-27): image-бэкенды НЕ прогреваются текстовыми
		// вызовами. У них нет /api/tags и /load текстовой модели: модель
		// задаётся флагами при спавне sd-server (одна модель на процесс).
		// Прогрев/загрузка image-модели — задача image-воркера (Phase 3).
		logger.Get().Debugw("warmupModel: skipping image backend (no textual warmup)",
			"backend", backendID, "model", model)
		return
	default:
		p.warmupOllamaModel(backendID, host, port, model)
	}
}

// warmupOllamaModel — загрузка модели через Ollama API.
func (p *Proxy) warmupOllamaModel(backendID, host string, port int, model string) {
	tagsURL := fmt.Sprintf("http://%s:%d/api/tags", host, port)
	tagsResp, err := p.client.Get(tagsURL)
	if err != nil {
		logger.Get().Warnw("warmupOllamaModel: cannot reach backend tags endpoint, skipping warmup",
			"backend", backendID, "model", model, "error", err)
		return
	}
	var tagsData struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(tagsResp.Body).Decode(&tagsData); err != nil {
		tagsResp.Body.Close()
		logger.Get().Warnw("warmupOllamaModel: failed to decode tags, skipping warmup",
			"backend", backendID, "model", model, "error", err)
		return
	}
	tagsResp.Body.Close()

	modelExists := false
	for _, m := range tagsData.Models {
		if modelNameMatches(m.Name, model) {
			modelExists = true
			break
		}
	}
	if !modelExists {
		logger.Get().Warnw("warmupOllamaModel: model not found in backend tags, skipping warmup (Ollama will pull on first request)",
			"backend", backendID, "model", model)
		return
	}

	genURL := fmt.Sprintf("http://%s:%d/api/generate", host, port)
	body := fmt.Sprintf(`{"model":"%s","prompt":"","stream":false,"keep_alive":"5m"}`, model)

	go func() {
		select {
		case p.warmupSem <- struct{}{}:
			defer func() { <-p.warmupSem }()
		case <-time.After(p.getWarmupSemaphoreTimeout()):
			logger.Get().Warnw("warmupOllamaModel: semaphore timeout, skipping warmup",
				"backend", backendID, "model", model)
			return
		}

		req, err := http.NewRequest("POST", genURL, strings.NewReader(body))
		if err != nil {
			logger.Get().Errorw("warmupOllamaModel: request creation failed", "backend", backendID, "model", model, "error", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := p.client.Do(req)
		if err != nil {
			logger.Get().Errorw("warmupOllamaModel: request failed", "backend", backendID, "model", model, "error", err)
			return
		}
		resp.Body.Close()

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			logger.Get().Infow("warmupOllamaModel: model loaded into VRAM",
				"backend", backendID, "model", model, "status", resp.StatusCode)
			p.updateRunningModelInMetrics(backendID, model)
		} else {
			logger.Get().Warnw("warmupOllamaModel: model load returned non-2xx",
				"backend", backendID, "model", model, "status", resp.StatusCode)
		}
	}()
}

// warmupLlamaCppModel — загрузка модели через llama.cpp backend.
// Принимает опциональные параметры num_ctx и gpu_layers для переопределения.
func (p *Proxy) warmupLlamaCppModel(backendID, host string, port int, model string, opts warmupOptions) {
	// Для llama.cpp используем CppWorkerPort из конфигурации бэкенда,
	// а не переданный port (который может быть OllamaPort=0).
	backend := p.GetBackend(backendID)
	if backend == nil {
		logger.Get().Warnw("warmupLlamaCppModel: backend not found", "backend", backendID, "model", model)
		return
	}
	actualPort := p.getBackendPort(backend)
	baseURL := fmt.Sprintf("http://%s:%d", host, actualPort)

	// Проверяем доступность бэкенда через health endpoint
	healthURL := baseURL + "/health"
	healthResp, err := p.client.Get(healthURL)
	if err != nil {
		logger.Get().Warnw("warmupLlamaCppModel: cannot reach backend health endpoint, skipping warmup",
			"backend", backendID, "model", model, "error", err)
		return
	}
	healthResp.Body.Close()
	if healthResp.StatusCode != http.StatusOK {
		logger.Get().Warnw("warmupLlamaCppModel: backend not healthy, skipping warmup",
			"backend", backendID, "model", model, "status", healthResp.StatusCode)
		return
	}

	// Загружаем модель через /load endpoint cppworker
	loadURL := baseURL + "/load"
	loadBody := map[string]interface{}{
		"name": model,
	}
	// Audit 2026-08-17 P0.1 fix: lookup path через /api/models/files ПЕРЕД load.
	// Если нашли matching file — передаём explicit path в body. Это:
	//   1) faster (cppworker не делает disk scan resolveModelPath)
	//   2) correct (no ambiguity если 2+ .gguf в директории)
	// Fallback: если lookup fail'нет — старое поведение (cppworker resolveModelPath).
	if resolvedPath, ok := p.resolveLlamaCppModelPath(baseURL, model); ok {
		loadBody["path"] = resolvedPath
		logger.Get().Debugw("warmupLlamaCppModel: resolved model path via /api/models/files",
			"backend", backendID, "model", model, "path", resolvedPath)
	}
	// Передаём contextSize (num_ctx) если задан
	if opts.NumCtx > 0 {
		loadBody["contextSize"] = opts.NumCtx
	}
	// R659 (2026-11-20): окно НА КЛИЕНТА.
	//
	// `contextSize` воркер трактует как СУММАРНОЕ окно модели и делит его между
	// слотами (EffectiveContextSize, internal/cppbackend). Загрузка «вместо
	// ожидания» знает окно на КЛИЕНТА и обязана дать слоту не меньше него —
	// поэтому, когда окно известно как per-slot, оно уезжает в contextPerSeq
	// (R83: суммарное = PAD256(per) × слоты, считает воркер). contextSize
	// оставляем как есть: старые сборки contextPerSeq не знают, и для них это
	// единственный способ поднять модель с ненулевым окном.
	if opts.ContextPerSeq > 0 {
		loadBody["contextPerSeq"] = opts.ContextPerSeq
	}
	// Передаём gpuLayers если задан
	if opts.GPULayers > 0 {
		loadBody["gpuLayers"] = opts.GPULayers
	}
	// R909: для request-origin (R659/R876b) переносим явные load-поля запроса.
	// Окно уже задано opts.NumCtx/ContextPerSeq из плана очереди; helper его не
	// меняет. Явные поля запроса далее не перетираются хинтами профиля.
	if opts.Spec != nil {
		applyRequestLoadFieldsToWarmupPayloadR909(loadBody, opts.Spec.Request)
	}
	// R119 (2026-10-15): прогрев обязан поднимать модель с ТЕМИ ЖЕ настройками,
	// что и обычная загрузка из профиля.
	//
	// Было: тело прогрева состояло из name/path/contextSize/gpuLayers, поэтому
	// kvCacheType не уходил вовсе и cppworker брал свой дефолт (f16/q8_0), а
	// parallel не уходил — модель поднималась с CPPWORKER_N_PARALLEL. Оператор
	// видел «модель загружена не так, как настроено», и первая же сессия шла на
	// модели с другим KV-кэшем и другим числом слотов.
	//
	// Поля добавляются ТОЛЬКО когда хинт известен (профиль/фактическое
	// состояние), поэтому на стендах без профилей тело не меняется.
	hints := p.reloadHintsFor(backendID, model)
	if opts.Spec != nil {
		// R909: явные поля запроса главнее профиля; профиль/факты добирают
		// только отсутствующие ключи.
		applyReloadHintsToPayloadMissingR909(loadBody, hints)
		// R910: то, что не дали ни запрос, ни профиль/факты, получает
		// встроенные дефолты клиентской автозагрузки. Ставить ПОСЛЕ hints,
		// иначе builtin перебил бы профиль.
		if opts.Spec.Origin == LoadOriginRequest {
			applyBuiltinLoadFieldsToWarmupPayloadR910(loadBody)
		}
	} else {
		applyReloadHintsToPayload(loadBody, hints)
	}
	loadBodyBytes, _ := json.Marshal(loadBody)

	go func() {
		select {
		case p.warmupSem <- struct{}{}:
			defer func() { <-p.warmupSem }()
		case <-time.After(p.getWarmupSemaphoreTimeout()):
			logger.Get().Warnw("warmupLlamaCppModel: semaphore timeout, skipping warmup",
				"backend", backendID, "model", model)
			return
		}

		req, err := http.NewRequest("POST", loadURL, bytes.NewReader(loadBodyBytes))
		if err != nil {
			logger.Get().Errorw("warmupLlamaCppModel: request creation failed", "backend", backendID, "model", model, "error", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		// R307: /load у воркера закрыт authMiddleware — предъявляем его токен.
		applyWorkerAdminTokenR307(req.Header, "/load", p.workerAdminToken(backendID))
		resp, err := p.client.Do(req)
		if err != nil {
			logger.Get().Errorw("warmupLlamaCppModel: load request failed", "backend", backendID, "model", model, "error", err)
			return
		}
		resp.Body.Close()

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			// R696-fix (2026-11-24): 202 Accepted — это «загрузка ПРИНЯТА», а не
			// «модель загружена».
			//
			// ЖИВОЙ ДЕФЕКТ. cppworker по умолчанию грузит АСИНХРОННО и отвечает
			// 202 Accepted СРАЗУ (cmd/cppworker/handlers_model_async.go:16-17:
			// «По умолчанию handleLoadModel возвращает 202 Accepted СРАЗУ»), а
			// warmup ниже проверял только диапазон 2xx и писал запись
			// State="loaded" с окном на слот. Комментарий R659 «воркер отвечает
			// 2xx на /load только после успешной загрузки» неверен для
			// асинхронного режима.
			//
			// ЧЕМ ЭТО ВРЕДИЛО ПОСЛЕ R696. R696 научил гейты окна
			// (loadedPerSeqNCtx / loadedWindowFromCache) читать ContextPerSeq из
			// этой записи. Запись появлялась в момент 202, то есть у ЕЩЁ
			// ГРУЗЯЩЕЙСЯ копии с полным окном: гейт R459/R480 считал её готовой,
			// очередь выдавала её слот, и заявка уходила ждать загрузку
			// (30–180 с) вместо готовой копии — снаружи это снова «не
			// распределяет на свободный бэкенд».
			//
			// Теперь 202 пишет состояние loading БЕЗ окна: loadedWindowFromCache
			// отвечает loadedWindowLoading, loadedPerSeqNCtxKnownR480 — «известно,
			// что не готово» (заявка ждёт свою копию), backendHasModelByID такую
			// запись загруженной не считает. Готовность подтвердит поллер
			// (/api/models, ≤30 с, 2 с пока видит loading) или синхронная
			// загрузка (200).
			if resp.StatusCode == http.StatusAccepted {
				logger.Get().Infow("warmupLlamaCppModel: загрузка принята асинхронно (202) — модель ещё грузится, запись «loaded» не создаётся",
					"backend", backendID, "model", model, "status", resp.StatusCode,
					"numCtx", opts.NumCtx, "contextPerSeq", opts.ContextPerSeq)
				p.markLlamaCppModelLoadingInMetrics(backendID, model)
				// R1109: 202 — это только принятие. initiator фиксируем после
				// фактического loaded, а не до результата асинхронной загрузки.
				go p.waitForColdLoadOwnerR1109(backendID, model, opts)
				return
			}
			logger.Get().Infow("warmupLlamaCppModel: model loaded into VRAM",
				"backend", backendID, "model", model, "status", resp.StatusCode,
				"numCtx", opts.NumCtx, "contextPerSeq", opts.ContextPerSeq,
				"gpuLayers", opts.GPULayers)
			p.updateLlamaCppRunningModelInMetrics(backendID, model, opts.ContextPerSeq)
			p.claimColdLoadOwnerR1109(backendID, model, opts)
		} else {
			logger.Get().Warnw("warmupLlamaCppModel: model load returned non-2xx",
				"backend", backendID, "model", model, "status", resp.StatusCode,
				"numCtx", opts.NumCtx, "gpuLayers", opts.GPULayers)
		}
	}()
}

// updateRunningModelInMetrics — обновляет RunningModels в метриках бэкенда
// после успешного warmup, чтобы не ждать следующего heartbeat от агента.
func (p *Proxy) updateRunningModelInMetrics(backendID, model string) {
	p.metricsMgr.mu.Lock()
	defer p.metricsMgr.mu.Unlock()

	metrics, ok := p.metricsMgr.metrics[backendID]
	if !ok {
		metrics = &types.BackendMetrics{
			ID: backendID,
			Ollama: types.OllamaMetrics{
				RunningModels: []types.RunningModel{},
			},
		}
		p.metricsMgr.metrics[backendID] = metrics
	}

	for _, m := range metrics.Ollama.RunningModels {
		if m.Name == model {
			return
		}
	}

	metrics.Ollama.RunningModels = append(metrics.Ollama.RunningModels, types.RunningModel{
		Name: model,
	})
	logger.Get().Debugw("updateRunningModelInMetrics: added model to running models",
		"backend", backendID, "model", model)
}

// markLlamaCppModelLoadingInMetrics — R696-fix: загрузка ПРИНЯТА (202), но не
// завершена. Пишем состояние loading БЕЗ окна, чтобы «копия ещё грузится» было
// отличимо от «копия готова» и от «про этот узел ничего не известно»:
//   - loadedWindowFromCache → loadedWindowLoading;
//   - loadedPerSeqNCtxKnownR480 → (0, known=true) — гейт R459/R480 отклоняет
//     переезд живой сессии на грузящуюся копию;
//   - backendHasModelByID → false (loading не равно loaded).
//
// Существующую запись State="loaded" НЕ понижаем: 202 может прийти на reload уже
// загруженной модели, и старое окно всё ещё описывает копию, которую поллер
// вот-вот обновит.
func (p *Proxy) markLlamaCppModelLoadingInMetrics(backendID, model string) {
	if p == nil || p.metricsMgr == nil || backendID == "" || model == "" {
		return
	}
	p.metricsMgr.mu.Lock()
	defer p.metricsMgr.mu.Unlock()

	lm, ok := p.metricsMgr.llamaMetrics[backendID]
	if !ok {
		lm = &types.LlamaCppMetrics{LoadedModels: []types.LlamaCppModel{}}
		p.metricsMgr.llamaMetrics[backendID] = lm
	}
	for i, m := range lm.LoadedModels {
		if m.Name == model {
			if m.State != "loaded" {
				lm.LoadedModels[i].State = "loading"
			}
			return
		}
	}
	lm.LoadedModels = append(lm.LoadedModels, types.LlamaCppModel{
		Name:  model,
		State: "loading",
	})
}

// updateLlamaCppRunningModelInMetrics — обновляет LlamaCppMetrics после успешного warmup.
//
// R659 (2026-11-20): perSeqNCtx — окно НА КЛИЕНТА, с которым загрузка только
// что прошла (contextPerSeq). Зачем записывать: без него запись о загрузке
// сообщает ContextLength=0, то есть «окно неизвестно», и первый же запрос,
// пришедший на свежую копию до опроса поллера (≤30 с), preflight планирует
// перезагрузить — вторую загрузку подряд. Значение достоверно: воркер отвечает
// 2xx на /load только после успешной загрузки, а окно он либо принял, либо
// отверг (молчаливого понижения нет — R522).
func (p *Proxy) updateLlamaCppRunningModelInMetrics(backendID, model string, perSeqNCtx ...int) {
	p.metricsMgr.mu.Lock()
	defer p.metricsMgr.mu.Unlock()

	lm, ok := p.metricsMgr.llamaMetrics[backendID]
	if !ok {
		lm = &types.LlamaCppMetrics{
			LoadedModels: []types.LlamaCppModel{},
		}
		p.metricsMgr.llamaMetrics[backendID] = lm
	}

	window := 0
	if len(perSeqNCtx) > 0 && perSeqNCtx[0] > 0 {
		window = perSeqNCtx[0]
	}
	for i, m := range lm.LoadedModels {
		if m.Name == model {
			if window > 0 && m.ContextPerSeq <= 0 {
				lm.LoadedModels[i].ContextPerSeq = window
			}
			return
		}
	}

	lm.LoadedModels = append(lm.LoadedModels, types.LlamaCppModel{
		Name:          model,
		State:         "loaded",
		ContextPerSeq: window,
	})
	logger.Get().Debugw("updateLlamaCppRunningModelInMetrics: added model to llama.cpp metrics",
		"backend", backendID, "model", model, "context_per_seq", window)
}

// resolveLlamaCppModelPath — Audit 2026-08-17 P0.1 fix.
// Lookup model path через cppworker's /api/models/files endpoint.
//
// Проблема (P0.1 в docs/plans/archive/round-20-ollama-api-coverage-audit.md):
//
//	warmupLlamaCppModel отправлял POST /load с {name: "qwen3-4b"} без path.
//	cppworker делал resolveModelPath() = disk scan models/<name>.gguf.
//	При 2+ .gguf в директории alias qwen3-4b НЕ резолвился → 500 →
//	все inference падали кроме первого цикла.
//
// Fix: GET /api/models/files, ищем matching file (по canonical name
// и по .gguf basename), возвращаем path. Caller передаёт path explicit
// в load body — cppworker использует его без disk scan.
//
// Возвращает (path, true) если найден, ("", false) если нет/ошибка.
// Caller должен fallback к поведению без path (cppworker resolveModelPath).
//
// Примеры matching:
//
//	modelName="qwen3-4b" → fileName="Qwen3-Instruct-2507-q4km.gguf"
//	  → match если modelName содержится в basename (case-insensitive).
//	modelName="gemma-4"  → fileName="gemma-4-E4B-it-Q4_K_M.gguf"
//	  → match если modelName == basename minus .gguf minus quant suffix
//	  (heuristic: модель == "gemma-4-E4B-it" не сработает без heuristic,
//	  но обычно nameHistory от Round 22 fix #2 покроет).
func (p *Proxy) resolveLlamaCppModelPath(baseURL, modelName string) (string, bool) {
	if p.client == nil || modelName == "" {
		return "", false
	}
	filesURL := baseURL + "/api/models/files"
	resp, err := p.client.Get(filesURL)
	if err != nil {
		logger.Get().Debugw("resolveLlamaCppModelPath: cannot reach /api/models/files",
			"model", modelName, "error", err)
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	var filesResp struct {
		Files []struct {
			Name string `json:"name"`
			Path string `json:"path"`
		} `json:"files"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&filesResp); err != nil {
		return "", false
	}
	modelLower := strings.ToLower(modelName)
	// First pass: exact match (with or without .gguf)
	for _, f := range filesResp.Files {
		baseName := strings.TrimSuffix(f.Name, ".gguf")
		if strings.EqualFold(baseName, modelName) || strings.EqualFold(f.Name, modelName) {
			if f.Path != "" {
				return f.Path, true
			}
		}
	}
	// Second pass: substring match (modelName is alias, fileName is full)
	for _, f := range filesResp.Files {
		baseName := strings.TrimSuffix(f.Name, ".gguf")
		if strings.Contains(strings.ToLower(baseName), modelLower) {
			if f.Path != "" {
				return f.Path, true
			}
		}
	}
	// Third pass: modelName contains fileName (e.g. "qwen3-4b" contains "qwen3")
	for _, f := range filesResp.Files {
		baseName := strings.TrimSuffix(f.Name, ".gguf")
		if strings.Contains(modelLower, strings.ToLower(baseName)) {
			if f.Path != "" {
				return f.Path, true
			}
		}
	}
	// Fourth pass: prefix-part match (e.g. "qwen3-4b" → "qwen3" matches "Qwen3-Instruct-2507-q4km").
	// Это критично для Round 21 use case: alias qwen3-4b ссылается на файл с другим именем,
	// но общий префикс (qwen3) есть. Split modelName по '-'/'_' и проверяем что
	// ПЕРВАЯ непустая часть содержится в basename (lower-case).
	for _, f := range filesResp.Files {
		baseName := strings.TrimSuffix(f.Name, ".gguf")
		baseLower := strings.ToLower(baseName)
		for _, sep := range []string{"-", "_", "/"} {
			if idx := strings.Index(modelLower, sep); idx > 0 {
				prefix := modelLower[:idx]
				if prefix != "" && strings.Contains(baseLower, prefix) && len(prefix) >= 3 {
					if f.Path != "" {
						return f.Path, true
					}
				}
				break // only check first separator
			}
		}
	}
	return "", false
}
