package balancer

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// balancerOwnedAPIPaths — /api/v1/* пути, которые обслуживает САМ балансер
// (LlamaCppRouter), а не API-сервер.
//
// ЗАЧЕМ ИСКЛЮЧЕНИЕ. Round 40 #3 увёл ВСЕ /api/v1/* на API-сервер (порт 18081),
// и ветка LlamaCppRouter для runtime-конфига стала недостижимой: эндпоинт
// GET /api/v1/cppworker/config/runtime отвечал 404, хотя документирован
// (docs/api/api.ru.md) и разобран в аудите как дефект C6
// (docs/archive/audits/AUDIT-client-api-fidelity-2026.md). Путь ниже возвращается в proxy flow,
// где его обрабатывает LlamaCppRouter.Route.
//
// Остальные /api/v1/cppworker/* (config/update, model-profiles, load-defaults,
// active-queries, debug/last-prompt и т.п.) обслуживает API-сервер — их
// исключать нельзя.
var balancerOwnedAPIPaths = map[string]bool{
	"/api/v1/cppworker/config/runtime": true,
}

// isAPIv1Path — Round 40 #3 (2026-08-18): проверяет, является ли путь
// admin / management endpoint'ом, обслуживаемым API-сервером (порт 18081).
// Все пути под /api/v1/ (cluster/*, cppworker/*, events SSE, rpc/tp/*, gguf/*,
// llama-cpp/overrides, и т.д.) живут на API сервере, не на proxy flow —
// кроме перечисленных в balancerOwnedAPIPaths.
//
// Без этой проверки balancer проксирует /api/v1/* на backend → 404 (cppworker
// не знает /api/v1/cluster/* и т.п.) → 30s timeout (Round 22 BUG #7).
func isAPIv1Path(path string) bool {
	if balancerOwnedAPIPaths[path] {
		return false
	}
	return strings.HasPrefix(path, "/api/v1/")
}

// serveAPIv1Request — Round 40 #3 (2026-08-18): forward /api/v1/* запросы
// на локальный API-сервер. Использует cached httputil.ReverseProxy
// (initialized в NewProxy) — не делает DNS lookup на каждый запрос.
//
// Авторизация: API сервер применяет свой AuthMiddleware к /api/v1/* routes
// (см. internal/api/routes.go). Мы только пробрасываем оригинальные
// заголовки (X-API-Token / Authorization: Bearer) без изменений —
// default Director в httputil.NewSingleHostReverseProxy это делает.
func (p *Proxy) serveAPIv1Request(w http.ResponseWriter, r *http.Request) bool {
	if p.apiReverseProxy == nil {
		// Defensive: NewProxy должен был инициализировать. Не должно случаться
		// в production, но если API port не настроен — лучше 503 чем panic.
		logger.Get().Errorw("apiReverseProxy not initialized, returning 503",
			"path", r.URL.Path)
		http.Error(w, `{"error":"api_server_not_configured","message":"API server not configured in balancer"}`,
			http.StatusServiceUnavailable)
		return true
	}
	logger.Get().Debugw("forwarding /api/v1/* to API server",
		"path", r.URL.Path, "method", r.Method)
	p.apiReverseProxy.ServeHTTP(w, r)
	return true
}

// routeRequest — маршрутизация входящего HTTP запроса.
// Возвращает true если запрос обработан (Ollama/llama.cpp API), false для основного flow.
//
// P2-14 (R480): ветка /health отсюда убрана — её обслуживает ServeHTTP выше
// (proxy.go), и до routeRequest такой запрос не доходит. Две копии одного
// ответа расходились при правках.
func (p *Proxy) routeRequest(w http.ResponseWriter, r *http.Request) bool {
	// Round 40 #3 (2026-08-18): /api/v1/* пути — admin / management endpoints
	// обслуживаемые API-сервером на порту 18081, а не backend'ами.
	// Forward'им напрямую — иначе balancer проксирует на cppworker →
	// 404 → 30s timeout (Round 22 BUG #7).
	if isAPIv1Path(r.URL.Path) {
		return p.serveAPIv1Request(w, r)
	}

	// Round 22 (2026-08-03): early 404 для OpenAI endpoints, которые мы НЕ
	// поддерживаем (audio/images). Без этого balancer проксирует на
	// backend → 404 → ждёт 30s timeout (Round 22 BUG #7). Клиент сразу
	// получает 404 + понятное сообщение.
	if isUnsupportedOpenAIEndpoint(r.URL.Path) || isUnsupportedOllamaEndpoint(r.URL.Path) {
		round22Early404Total.Add(1)
		logger.Get().Debugw("routeRequest: unsupported endpoint, returning 404",
			"path", r.URL.Path, "method", r.Method)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":"not_supported","message":"this endpoint is not implemented in OllamaLegion balancer","path":"` + r.URL.Path + `"}`))
		return true
	}

	// Ollama/llama.cpp API routing
	bt := p.determineRequestBackendType(r)
	// R813 (2026-11-30): оба сообщения ниже — Debug.
	//
	// Печатались на КАЖДЫЙ запрос: в прод-архиве 12:47 — ×228 каждая за 6 часов,
	// вместе ~треть кольца логов. Информация (к какому типу отнесён запрос и куда
	// ушёл) уже есть в `request trace` (backend/transport/status). Тест матрицы
	// путей (route_matrix_t1_test.go) захватывает логи на уровне Debug, поэтому
	// решение по-прежнему читается, но кольцо на уровне info остаётся чистым.
	logger.Get().Debugw("routeRequest: backend type resolved",
		"path", r.URL.Path,
		"backend_type", bt,
		"method", r.Method)

	// Инференс-запросы (/api/chat, /api/generate) в смешанных режимах
	// (bt == "") должны идти через основной flow ServeHTTP, где selectBackend
	// выбирает конкретный бэкенд по модели/ресурсам. Специализированные роутеры
	// перехватывают эти пути только когда режим жёстко привязан к llama.cpp.
	if bt == "" && isChatOrGenerateRequest(r.URL.Path) {
		logger.Get().Debugw("routeRequest: mixed mode, falling through to selectBackend",
			"path", r.URL.Path)
		return false
	}

	// R59.15b (2026-09-03): build priority-ordered list of routers and
	// dispatch through a single helper. Replaces three repeated `if X != nil
	// && X.Route(w, r)` ladders. The order is what matters:
	//   • mixed mode with Ollama backends → Ollama first, then llama.cpp
	//     (Ollama has the most native /api/* support)
	//   • mixed mode with only llama.cpp → llama.cpp first, then Ollama
	//     fallback (avoid empty aggregate responses)
	//   • no backends registered → Ollama first as default
	//   • locked llama.cpp mode → only llama.cpp router
	//   • locked Ollama mode → only Ollama router
	routers := p.buildRoutersForDispatch(bt)
	if p.dispatchRouters(routers, w, r) {
		return true
	}
	// R332 (2026-10-30): НЕИЗВЕСТНЫЙ ПУТЬ — это 404 в форме СВОЕЙ поверхности,
	// а не «проксируем куда-нибудь».
	//
	// Живой факт (тесты api_contract, полная матрица): запрос на несуществующий
	// путь уходил в общий прокси-путь, воркер отвечал своим `http.NotFound` —
	// текстом "404 page not found" с Content-Type: text/plain, и балансер
	// пересылал это как есть. Клиенты (Cline/OpenWebUI) разбирают тело ошибки как
	// JSON, поэтому пользователь видел невнятную ошибку, а оператор — неверный код.
	//
	// Правило: если путь не обработан ни одним роутером, не является
	// инференс-путём (chat/generate идут дальше в selectBackend) и не относится к
	// read-only/mgmt (их проксируем как есть по контракту), то это 404 — и его
	// тело обязано быть JSON своей поверхности.
	// R332.2 (2026-10-30, поймано живой матрицей): НЕ 404-им инференс-пути.
	// Первая версия правила отдавала 404 на /api/embed и /api/embeddings: они не
	// обрабатываются роутерами и не входят в read-only/mgmt — их обслуживает
	// нативный путь generic-прокси. Список «что обязано идти дальше» берём из
	// существующих предикатов, а не перечислением руками.
	if !isReadOnlyOrMgmtEndpoint(r.URL.Path) &&
		!isChatOrGenerateRequest(r.URL.Path) &&
		!isOllamaNativePath(r.URL.Path) &&
		!isEmbeddingsRequest(r.URL.Path) {
		writeUnknownPathJSONR332(w, r)
		return true
	}
	return false
}

// writeUnknownPathJSONR332 — JSON-404 в форме поверхности запроса.
//
// Ollama: {"error": "<строка>"} — так его читают Cline/OpenWebUI.
// OpenAI: {"error": {"message","type","code"}} — контракт OpenAI.
func writeUnknownPathJSONR332(w http.ResponseWriter, r *http.Request) {
	path := ""
	prefix := ""
	if r != nil && r.URL != nil {
		path = r.URL.Path
	}
	if strings.HasPrefix(path, "/v1/") {
		prefix = "openai"
	}
	body := map[string]interface{}{
		"error": "unknown endpoint: " + path,
		"code":  http.StatusNotFound,
		"path":  path,
	}
	if prefix == "openai" {
		body = map[string]interface{}{
			"error": map[string]interface{}{
				"message": "unknown endpoint: " + path,
				"type":    "invalid_request_error",
				"code":    http.StatusNotFound,
			},
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	if encoded, err := json.Marshal(body); err == nil {
		_, _ = w.Write(append(encoded, '\n'))
	}
}

// buildRoutersForDispatch — R59.15b: returns the priority-ordered list of
// BackendRouter instances to try for the given request backend type. nil
// routers are preserved in the list so dispatchRouters can skip them
// uniformly (instead of inlining nil checks at each call site).
//
// R-Image (2026-09-27): список теперь включает ImageRouter. Порядок:
//   - locked image-тип (bt == image_cpp) → только imageRouter;
//   - mixed mode → imageRouter ставится ПЕРВЫМ: его Route() срабатывает
//     только на явных image-путях (/v1/images/*, /sdapi/v1/*, /api/image/*
//     и префиксы модели), поэтому для текстовых запросов он безвреден,
//     а для image-запросов не даёт Ollama/llama.cpp роутерам перехватить
//     запрос раньше времени.
func (p *Proxy) buildRoutersForDispatch(bt types.BackendType) []BackendRouter {
	// Locked modes: only one router is relevant.
	switch bt {
	case types.BackendTypeLlamaCpp:
		return []BackendRouter{p.llamaCppRouter}
	case types.BackendTypeOllama:
		return []BackendRouter{p.ollamaRouter}
	case types.BackendTypeImage:
		return []BackendRouter{p.imageRouter}
	case types.BackendTypeMedia:
		return []BackendRouter{p.mediaRouter}
	case types.BackendTypeTrainer:
		return []BackendRouter{p.trainRouter}
	case types.BackendTypeUnimate:
		return []BackendRouter{p.unimateRouter}
	}

	// Mixed mode (bt == ""): order by which backend types are registered.
	counts := p.countBackendsByType()
	hasOllama := counts[types.BackendTypeOllama] > 0
	hasLlama := counts[types.BackendTypeLlamaCpp] > 0
	// R-Image: imageRouter идёт первым независимо от состава кластера —
	// он реагирует только на явные image-пути.
	// R-Media: mediaRouter — тот же принцип (только явные /v1/media|/api/media).
	// R853: trainRouter — тоже: реагирует только на явные /v1/train|/api/train.
	// R903: unimateRouter — тоже: реагирует только на /v1/unimate|/api/unimate.
	imageFirst := p.imageRouter
	mediaFirst := p.mediaRouter
	trainFirst := p.trainRouter
	unimateFirst := p.unimateRouter

	switch {
	case hasOllama:
		// Ollama-приоритет: большинство /api/* endpoint'ов нативные.
		return []BackendRouter{imageFirst, mediaFirst, trainFirst, unimateFirst, p.ollamaRouter, p.llamaCppRouter}
	case hasLlama:
		// Только llama.cpp: пробуем его первым, иначе OllamaRouter вернёт
		// пустой aggregate (нельзя делать aggregation без Ollama backends).
		return []BackendRouter{imageFirst, mediaFirst, trainFirst, unimateFirst, p.llamaCppRouter, p.ollamaRouter}
	default:
		// Нет зарегистрированных бэкендов — стандартный fallback: Ollama,
		// затем llama.cpp (для случая когда router инициализирован, но
		// backends ещё не подключились).
		return []BackendRouter{imageFirst, mediaFirst, trainFirst, unimateFirst, p.ollamaRouter, p.llamaCppRouter}
	}
}

// isNilRouter — true и для nil-интерфейса, и для TYPED NIL (nil-указатель
// внутри интерфейса).
//
// Зачем: `router == nil` ложно для typed nil, поэтому вызов Route() уходил бы
// в метод с nil-получателем. Ровно такой случай — `imageRouter *ImageRouter`,
// не заданный в тестах/при частичной инициализации: в списке роутеров он лежит
// как BackendRouter, и проверка `== nil` его не отсеивает.
func isNilRouter(r BackendRouter) bool {
	if r == nil {
		return true
	}
	v := reflect.ValueOf(r)
	switch v.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Slice, reflect.Map, reflect.Func, reflect.Chan:
		return v.IsNil()
	}
	return false
}

// dispatchRouters — R59.15b: единая диспетчеризация по приоритетному списку
// BackendRouter. Возвращает true если любой router в списке обработал запрос.
// nil-элементы (включая typed nil) пропускаются.
func (p *Proxy) dispatchRouters(routers []BackendRouter, w http.ResponseWriter, r *http.Request) bool {
	for _, router := range routers {
		if isNilRouter(router) {
			continue
		}
		if router.Route(w, r) {
			return true
		}
	}
	return false
}

// isEmbeddingsRequest — проверяет, является ли запрос embeddings (skip stickiness)
func isEmbeddingsRequest(path string) bool {
	return path == "/api/embeddings" || path == "/api/embed"
}

// Round 22 (2026-08-03): endpoints которые НЕ требуют загруженной модели в VRAM.
// Для них warmup/sync-load ПРОПУСКАЕТСЯ — иначе balancer зависает на 10-30s
// ожидая load модели, которая этому endpoint'у не нужна.
//
// Read-only (информация о моделях/бэкендах):
//   - /api/version      (Ollama version)
//   - /api/tags         (список моделей)
//   - /api/ps           (running processes)
//   - /v1/models        (OpenAI models)
//   - /api/models       (cppworker state)
//   - /api/models/files (cppworker filesystem scan)
//   - /api/show         (model info — НЕ требует loaded модели, файл на диске)
//
// Model management (Ollama registry-style):
//   - /api/pull         (скачать модель)
//   - /api/push         (залить модель в registry, cppworker отдаёт 501)
//   - /api/copy         (скопировать)
//   - /api/delete       (удалить)
//   - /api/create       (создать из Modelfile)
//
// Blob upload/download:
//   - /api/blobs/*      (digest-based file storage)
//
// Embeddings — отдельная категория: требует загруженную модель, но НЕ должна
// триггерить sync-warmup (т.к. embeddings — короткие операции, лучше 503
// чем 30s wait). Поэтому их тут НЕТ — они идут через обычный flow.
func isReadOnlyOrMgmtEndpoint(path string) bool {
	switch path {
	case "/api/version", "/api/tags", "/api/ps", "/v1/models",
		"/api/models", "/api/models/files", "/api/show",
		"/api/pull", "/api/push", "/api/copy", "/api/delete", "/api/create":
		return true
	}
	// /api/blobs/<digest> — upload/download
	if len(path) >= len("/api/blobs/") && path[:len("/api/blobs/")] == "/api/blobs/" {
		return true
	}
	// H7: GET /v1/models/{id} (by-id) — читает тот же набор моделей, что и
	// /v1/models, поэтому слот не занимает.
	if strings.HasPrefix(path, "/v1/models/") {
		return true
	}
	return false
}

// isUnsupportedOpenAIEndpoint — OpenAI endpoints, которые OllamaLegion НЕ
// реализует (audio/etc). Возвращаем early 404 вместо проксирования
// на backend → 30s timeout (Round 22 BUG #7).
//
// R-Image (2026-09-27): case "/v1/images/" УБРАН — генерация изображений
// обслуживается image-бэкендами (тип image_cpp, см. ImageRouter).
func isUnsupportedOpenAIEndpoint(path string) bool {
	switch {
	case strings.HasPrefix(path, "/v1/audio/"):
		return true
	case path == "/v1/realtime":
		return true
	case path == "/v1/fine_tuning/jobs" || strings.HasPrefix(path, "/v1/fine_tuning/"):
		return true
	case path == "/v1/batches" || strings.HasPrefix(path, "/v1/batches/"):
		return true
	case path == "/v1/assistants" || strings.HasPrefix(path, "/v1/assistants/"):
		return true
	case path == "/v1/threads" || strings.HasPrefix(path, "/v1/threads/"):
		return true
	}
	return false
}

// isUnsupportedOllamaEndpoint — Ollama endpoints, которые OllamaLegion НЕ
// реализует (signin/logout/web UI). Возвращаем early 404 чтобы не висеть
// 30s на проксировании (Round 22 BUG #11).
func isUnsupportedOllamaEndpoint(path string) bool {
	switch {
	case path == "/api/signin":
		return true
	case path == "/api/logout":
		return true
	case strings.HasPrefix(path, "/api/web/"):
		return true
	}
	return false
}

// isChatOrGenerateRequest — проверяет, является ли запрос основным LLM-вызовом
func isChatOrGenerateRequest(path string) bool {
	return path == "/api/generate" || path == "/api/chat"
}

// logRoutingDecision — логирование решения о маршрутизации
func (p *Proxy) logRoutingDecision(path string, targetBackend string, sessionID string, reason string) {
	logger.Get().Debugw("routing decision",
		"path", path,
		"target_backend", targetBackend,
		"session_id", sessionID,
		"reason", reason,
	)
}
