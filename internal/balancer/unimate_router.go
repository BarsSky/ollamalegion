package balancer

// unimate_router.go — R903 (2026-12-16): маршрутизация запросов генерации
// 3D-анимаций на бэкенды типа unimate (unimateworker).
//
// Пути: /v1/unimate/* (клиентская поверхность) и /api/unimate/* (нативный
// контракт воркера). /v1/unimate/X переписывается в /api/unimate/X, чтобы у
// воркера была одна поверхность. Текст на эти пути не попадает: тип unimate
// не входит в getDefaultAllowedTypes и достижим только по явному пути.
//
// Управляющая поверхность WebUI (/api/v1/unimate/*) живёт в API-сервере
// балансера (internal/api/handlers_unimate.go) и этот роутер не затрагивает:
// префиксы разные (/api/v1/ ≠ /api/unimate/).

import (
	"net/http"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// UnimateRouter — маршрутизатор генерации анимаций.
type UnimateRouter struct {
	proxy *Proxy
}

// NewUnimateRouter — создание маршрутизатора unimate-бэкендов.
func NewUnimateRouter(proxy *Proxy) *UnimateRouter {
	return &UnimateRouter{proxy: proxy}
}

// BackendType — реализация BackendRouter.
func (ur *UnimateRouter) BackendType() types.BackendType {
	return types.BackendTypeUnimate
}

// Name — реализация BackendRouter.
func (ur *UnimateRouter) Name() string {
	return "UnimateRouter"
}

// unimateRequestTimeout — duration-кап HTTP-клиента для запроса к
// unimateworker. По умолчанию кап не ставится: постановка задания отдаёт 202
// сразу, но загрузка рига (до 150 МБ) и синхронный preprocess могут идти
// дольше обычного. Явный кап — opt-in оператора, как у media/train.
func unimateRequestTimeout() time.Duration {
	return optInTimeoutSeconds("LB_ALLOW_UNIMATE_TIMEOUT_SEC", "генерация анимаций")
}

// Route — диспетчеризация запроса на unimateworker.
// Возвращает true, если путь относится к unimate (даже когда подходящего
// бэкенда нет — клиент получает внятную ошибку, а не 404 общего вида).
func (ur *UnimateRouter) Route(w http.ResponseWriter, r *http.Request) bool {
	if !isUnimateEndpointPath(r.URL.Path) {
		return false
	}

	backendID := ur.selectUnimateBackend()
	if backendID == "" {
		logger.Get().Warnw("unimate request: no healthy unimate backend",
			"path", r.URL.Path, "surface", requestSurfaceOf(r).String())
		writeJSON(w, http.StatusServiceUnavailable, map[string]interface{}{
			"error": map[string]string{
				"code":    "unimate_backend_unavailable",
				"message": "не зарегистрирован ни один здоровый бэкенд типа unimate",
				"hint":    "поднимите unimateworker (deployments/docker-compose.unimate.yml) или зарегистрируйте бэкенд в WebUI",
			},
		})
		return true
	}

	// VRAM-гейт — только для запуска генерации (POST jobs). Загрузка рига,
	// разметка, статус, отмена и артефакты обязаны работать и при занятой карте.
	if unimateGenerationSubmit(r) && !ur.unimateGate(w, r, backendID) {
		return true
	}

	// Поверхность клиента → нативная поверхность воркера. Клон обязателен:
	// оригинальный *http.Request принадлежит ServeHTTP и используется в логах
	// после возврата Route.
	out := r
	if strings.HasPrefix(r.URL.Path, "/v1/unimate/") {
		out = r.Clone(r.Context())
		out.URL.Path = "/api/unimate/" + strings.TrimPrefix(r.URL.Path, "/v1/unimate/")
		out.URL.RawPath = ""
	}

	logger.Get().Infow("unimate request routed",
		"path", r.URL.Path,
		"backend", backendID,
		"surface", requestSurfaceOf(r).String())

	resp, err := ur.proxy.proxyRequestToBackend(out, backendID, unimateRequestTimeout())
	if err != nil {
		logger.Get().Errorw("unimate request failed",
			"path", r.URL.Path, "backend", backendID, "error", err)
		writeUpstreamError(w, backendID, "", err)
		return true
	}
	copyResponse(w, resp)
	return true
}

// selectUnimateBackend — выбор unimateworker'а: сначала по ресурсам, затем
// «любой свободный». Пустой результат означает «нет здоровых unimate».
func (ur *UnimateRouter) selectUnimateBackend() string {
	if ur == nil || ur.proxy == nil {
		return ""
	}
	allowed := []types.BackendType{types.BackendTypeUnimate}
	if id := ur.proxy.selectByResources(allowed); id != "" {
		return id
	}
	return ur.proxy.selectFreeBackendAny(allowed)
}
