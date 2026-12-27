package balancer

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// OllamaRouter — маршрутизатор для Ollama API endpoint'ов
type OllamaRouter struct {
	proxy *Proxy
}

// NewOllamaRouter — создание маршрутизатора
func NewOllamaRouter(proxy *Proxy) *OllamaRouter {
	return &OllamaRouter{proxy: proxy}
}

// BackendType — R59.15a: реализация BackendRouter.
func (or *OllamaRouter) BackendType() types.BackendType {
	return types.BackendTypeOllama
}

// Name — R59.15a: реализация BackendRouter.
func (or *OllamaRouter) Name() string {
	return "OllamaRouter"
}

// Route — диспетчеризация запроса по URL.Path.
// Возвращает true если запрос был обработан.
func (or *OllamaRouter) Route(w http.ResponseWriter, r *http.Request) bool {
	switch r.URL.Path {
	case "/api/tags":
		or.handleTags(w, r)
		return true
	case "/api/version":
		or.handleVersion(w, r)
		return true
	case "/api/embed":
		// Round 21: Ollama v0.1.14+ new-style embeddings. Path passes through
		// to cppworker (which now natively supports /api/embed). Falls through
		// to main proxy flow if router doesn't handle it.
		return false
	case "/api/ps":
		// Round 21: don't proxy /api/ps to Ollama backend (which doesn't expose
		// this endpoint natively, fetchPS returns nothing). Fall through to
		// LlamaCppRouter which reads from llamaMetrics[id].LoadedModels
		// (Round 21 cppworker added real /api/ps handler too).
		return false
	case "/api/show":
		or.handleShow(w, r)
		return true
	case "/api/create":
		or.handleCreate(w, r)
		return true
	case "/api/pull":
		or.handlePull(w, r)
		return true
	case "/api/delete":
		or.handleDelete(w, r)
		return true
	case "/api/copy":
		or.handleCopy(w, r)
		return true
	case "/api/push":
		or.handlePush(w, r)
		return true
	}
	return false
}

// ---------- Вспомогательные структуры и функции ----------

type ollamaBackendInfo struct {
	id   string
	host string
	port int
}

// getHealthyBackends — возвращает все healthy и degraded бэкенды для агрегации.
func (or *OllamaRouter) getHealthyBackends() []ollamaBackendInfo {
	backends := or.proxy.GetAllBackends()
	result := make([]ollamaBackendInfo, 0, len(backends))
	for _, b := range backends {
		if backendDisabledGloballyBackend(b) {
			continue
		}
		if b.Status == "healthy" || b.Status == "degraded" {
			// Используем getBackendPort для правильного разрешения порта
			// (CppWorkerPort для llama_cpp, OllamaPort для ollama)
			port := or.proxy.getBackendPort(&b)
			result = append(result, ollamaBackendInfo{
				id:   b.ID,
				host: b.Host,
				port: port,
			})
		}
	}
	logger.Get().Debugw("getHealthyBackends for aggregation",
		"total_backends", len(backends),
		"included", len(result),
	)
	return result
}

func (or *OllamaRouter) findBackendWithModel(model string) string {
	or.proxy.metricsMgr.mu.RLock()
	defer or.proxy.metricsMgr.mu.RUnlock()

	for id, metrics := range or.proxy.metricsMgr.metrics {
		// Проверяем статус бэкенда через proxy
		or.proxy.mu.RLock()
		state, ok := or.proxy.backends[id]
		or.proxy.mu.RUnlock()
		if !ok || backendDisabledGloballyState(state) ||
			(state.Backend.Status != types.StatusHealthy && string(state.Backend.Status) != "degraded") {
			continue
		}
		// R304: донор держит только память мастера. Найденная у него копия — это
		// нарушение роли, а не узел, куда можно отправить запрос.
		if or.proxy.cannotHostModelR304(id) {
			continue
		}
		// Ищем в Ollama running models
		for _, m := range metrics.Ollama.RunningModels {
			if m.Name == model {
				return id
			}
		}
		// Также ищем в llama.cpp loaded models (для смешанных кластеров)
		for _, m := range metrics.LlamaCpp.LoadedModels {
			if m.Name == model {
				return id
			}
		}
		// R478 (2026-11-09): у llama.cpp-бэкенда loaded-модели лежат в
		// metricsMgr.llamaMetrics, а не в metrics.LlamaCpp (это поле в проде никто
		// не заполняет). Без этого источника /api/show|delete|copy|push по
		// cppworker-модели уходили в СЛУЧАЙНЫЙ здоровый узел или давали 404.
		if lm, ok := or.proxy.metricsMgr.llamaMetrics[id]; ok {
			for _, m := range lm.LoadedModels {
				if m.Name == model {
					return id
				}
			}
		}
	}
	return ""
}

func (or *OllamaRouter) findBackendsWithModel(model string) []string {
	or.proxy.metricsMgr.mu.RLock()
	runningModelsMap := make(map[string][]types.RunningModel)
	loadedModelsMap := make(map[string][]types.LlamaCppModel)
	for id, metrics := range or.proxy.metricsMgr.metrics {
		runningModelsMap[id] = metrics.Ollama.RunningModels
		loadedModelsMap[id] = metrics.LlamaCpp.LoadedModels
		// R478: реальный источник loaded-моделей cppworker'а.
		if lm, ok := or.proxy.metricsMgr.llamaMetrics[id]; ok && len(lm.LoadedModels) > 0 {
			loadedModelsMap[id] = lm.LoadedModels
		}
	}
	or.proxy.metricsMgr.mu.RUnlock()

	var result []string
	for _, b := range or.proxy.GetAllBackends() {
		if backendDisabledGloballyBackend(b) {
			continue
		}
		if b.Status != types.StatusHealthy && string(b.Status) != "degraded" {
			continue
		}
		if models, ok := runningModelsMap[b.ID]; ok {
			for _, m := range models {
				if m.Name == model {
					result = append(result, b.ID)
					break
				}
			}
		}
		if models, ok := loadedModelsMap[b.ID]; ok {
			for _, m := range models {
				if m.Name == model {
					// avoid duplicates
					found := false
					for _, existing := range result {
						if existing == b.ID {
							found = true
							break
						}
					}
					if !found {
						result = append(result, b.ID)
					}
					break
				}
			}
		}
	}
	return result
}

func (or *OllamaRouter) selectAnyHealthy() string {
	backends := or.proxy.GetAllBackends()
	for _, b := range backends {
		// R304: донор healthy, но его VRAM отдана мастеру — «любой healthy»
		// перестало быть безопасным ответом.
		if or.proxy.cannotHostModelR304(b.ID) {
			continue
		}
		if backendDisabledGloballyBackend(b) {
			continue
		}
		if b.Status == "healthy" {
			return b.ID
		}
	}
	return ""
}

// selectBackendByResources выбирает healthy бэкенд для Ollama-админ endpoint'ов.
// Для смешанных кластеров сначала пытаемся найти llama_cpp бэкенд,
// т.к. cppworker реализует Ollama-совместимое API для llama.cpp.
// Если llama_cpp недоступен — fallback на ollama.
func (or *OllamaRouter) selectBackendByResources(r *http.Request) string {
	model := or.extractModelFromBody(r)

	// Сначала пробуем llama_cpp backend
	if backend := or.proxy.selectBackend(model, types.BackendTypeLlamaCpp); backend != "" {
		return backend
	}
	// Fallback на ollama backend для обратной совместимости
	return or.proxy.selectBackend(model, types.BackendTypeOllama)
}

func (or *OllamaRouter) extractModelFromBody(r *http.Request) string {
	if r == nil || r.Body == nil {
		return ""
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return ""
	}
	r.Body = io.NopCloser(bytes.NewBuffer(body))

	var req map[string]interface{}
	if err := json.Unmarshal(body, &req); err != nil {
		return ""
	}

	if model, ok := req["model"].(string); ok {
		return model
	}
	if name, ok := req["name"].(string); ok {
		return name
	}
	if source, ok := req["source"].(string); ok {
		return source
	}
	return ""
}

func (or *OllamaRouter) readBody(r *http.Request) []byte {
	if r == nil || r.Body == nil {
		return nil
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil
	}
	return body
}

// proxyHTTP — R59.15c: thin wrapper over Proxy.proxyRequestToBackend.
// 30s timeout: Ollama endpoints are fast, no long-poll operations.
// Previously this was a 22-line copy of the same logic in llamacpp_router.
//
// R83/v67 (2026-10-02): таймаут снят. Утверждение «no long-poll operations»
// неверно: через этот путь идёт POST /api/pull — скачивание модели на много
// гигабайт. 30-секундный http.Client.Timeout обрывал запрос при живом
// прогрессе закачки. Ждём терминального состояния (ответ/ошибка/отмена
// клиентского контекста); явный кап — LB_ALLOW_MODEL_OP_TIMEOUT_SEC.
func (or *OllamaRouter) proxyHTTP(r *http.Request, backendID string) (*http.Response, error) {
	return or.proxy.proxyRequestToBackend(r, backendID, modelOpHTTPTimeout())
}

// NOTE: writeJSON and copyResponse moved to proxy_helpers.go in R51.1.
// This file used to define them (lines 258-273 of R48) but the placement
// was fragile — R49 audit tried to remove them as "dead code" and broke
// the build. See docs/archive/superpowers/specs/2026-08-19-balancer-api-routing-design.md §4.1.
