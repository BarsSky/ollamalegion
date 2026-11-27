package balancer

import (
	"net/http"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// MediaRouter — R-Media (2026-11-25): маршрутизация запросов медиа-генерации
// (музыка/3D) на бэкенды типа media_gen.
//
// Отличия от ImageRouter (осознанные, на этой фазе):
//   - контракт задания ЦЕЛИКОМ принадлежит воркеру (/api/media/jobs,
//     /api/media/artifacts/...): балансер не разбирает тело и не нормализует
//     поля, а только выбирает бэкенд и переписывает поверхность;
//   - нет VRAM-гейта и батчей: это отдельная фаза (план §3.6). Пока
//     сосуществование с текстом на одной карте — ответственность оператора
//     (compose-профиль media не поднимается вместе с full);
//   - нет стриминга: job-контракт асинхронный (202 + polling).
//
// Пути: /v1/media/* (клиентская поверхность) и /api/media/* (нативный контракт).
// Оба пути ведут на один и тот же воркер: /v1/media/X переписывается в
// /api/media/X, чтобы у воркера была ОДНА поверхность, а не две.
type MediaRouter struct {
	proxy *Proxy
}

// NewMediaRouter — создание маршрутизатора медиа-бэкендов.
func NewMediaRouter(proxy *Proxy) *MediaRouter {
	return &MediaRouter{proxy: proxy}
}

// BackendType — реализация BackendRouter.
func (mr *MediaRouter) BackendType() types.BackendType {
	return types.BackendTypeMedia
}

// Name — реализация BackendRouter.
func (mr *MediaRouter) Name() string {
	return "MediaRouter"
}

// mediaRequestTimeout — duration-кап HTTP-клиента для медиа-запроса.
//
// Как и у генерации изображений: по умолчанию кап НЕ ставится (0 = ждать), а
// явный кап — opt-in оператора. Генерация песни/меша на слабой карте занимает
// секунды-десятки секунд, но загрузка модели движком может длиться минуты.
func mediaRequestTimeout() time.Duration {
	return optInTimeoutSeconds("LB_ALLOW_MEDIA_TIMEOUT_SEC", "медиа-генерация")
}

// Route — диспетчеризация запроса на медиа-бэкенд.
// Возвращает true, если путь относится к медиа (даже если подходящего бэкенда
// нет — тогда клиент получает внятную ошибку, а не проваливание в текстовый flow).
func (mr *MediaRouter) Route(w http.ResponseWriter, r *http.Request) bool {
	if !isMediaEndpointPath(r.URL.Path) {
		return false
	}

	backendID := mr.selectMediaBackend()
	if backendID == "" {
		mediaCountRejected()
		logger.Get().Warnw("media request: no healthy media backend",
			"path", r.URL.Path, "surface", requestSurfaceOf(r).String())
		writeJSON(w, http.StatusServiceUnavailable, map[string]interface{}{
			"error": map[string]string{
				"code":    "media_backend_unavailable",
				"message": "не зарегистрирован ни один здоровый бэкенд типа media_gen",
				"hint":    "поднимите mediaworker (docker compose --profile media up -d) или зарегистрируйте бэкенд в WebUI",
			},
		})
		return true
	}

	// VRAM-гейт — только для запуска генерации (POST jobs). Статус, отмена и
	// capabilities обязаны работать и при занятой карте.
	if mediaGenerationSubmit(r) && !mr.mediaGate(w, r, backendID) {
		return true
	}
	// Счётчик «всего» растёт только когда запрос реально уходит воркеру:
	// отказы гейта считаются отдельно (rejected), чтобы RPS не врал.
	mediaCountTotal()

	// Поверхность клиента → нативная поверхность воркера. Клон обязателен:
	// оригинальный *http.Request принадлежит ServeHTTP и используется в логах
	// после возврата Route.
	out := r
	if strings.HasPrefix(r.URL.Path, "/v1/media/") {
		out = r.Clone(r.Context())
		out.URL.Path = "/api/media/" + strings.TrimPrefix(r.URL.Path, "/v1/media/")
		out.URL.RawPath = ""
	}

	logger.Get().Infow("media request routed",
		"path", r.URL.Path,
		"backend", backendID,
		"surface", requestSurfaceOf(r).String())

	resp, err := mr.proxy.proxyRequestToBackend(out, backendID, mediaRequestTimeout())
	if err != nil {
		logger.Get().Errorw("media request failed",
			"path", r.URL.Path, "backend", backendID, "error", err)
		mediaCountFailed()
		writeUpstreamError(w, backendID, "", err)
		return true
	}
	copyResponse(w, resp)
	mediaCountOK()
	return true
}

// selectMediaBackend — выбор медиа-бэкенда по ресурсам, затем «любой свободный».
// Пустой результат означает «нет здоровых media_gen» (вызывающий отдаёт 503).
func (mr *MediaRouter) selectMediaBackend() string {
	if mr == nil || mr.proxy == nil {
		return ""
	}
	allowed := []types.BackendType{types.BackendTypeMedia}
	if id := mr.proxy.selectByResources(allowed); id != "" {
		return id
	}
	return mr.proxy.selectFreeBackendAny(allowed)
}
