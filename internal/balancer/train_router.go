package balancer

import (
	"net/http"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// TrainRouter — R853 (2026-12-04): маршрутизация запросов обучения на бэкенды
// типа trainer.
//
// ЗАЧЕМ. До R853 у тренажёра был ОДИН адрес (TRAINER_URL): ни выбора, ни
// кластера, ни отображения в панели. На стенде с несколькими тренажёрами
// (разные карты/очереди) задание всегда уходило на один, а «почему задание
// ушло не туда» не имело ответа. Теперь trainer — полноценный тип бэкенда:
// запись создаёт сам тренажёр (cmd/trainer/registration.go), балансер выбирает
// здоровый бэкенд и переписывает поверхность.
//
// ЧТО ЗДЕСЬ ЕСТЬ И ЧЕГО НЕТ (осознанно, на этой фазе):
//   - НЕТ VRAM-гейта и батчей балансера: у тренажёра СВОЙ гейт
//     (internal/traingate) — он владеет числами своей карты и отказывает
//     заданию заранее (503 + свободно/нужно/запас). Двух гейтов быть не должно:
//     балансер отказывал бы по устаревшему кэшу;
//   - НЕТ стриминга: контракт асинхронный (202 + polling), как у media_gen;
//   - НЕТ переписывания тела: контракт задания принадлежит тренажёру.
//
// Пути: /v1/train/* (клиентская поверхность) и /api/train/* (нативный контракт).
// /v1/train/X переписывается в /api/train/X, чтобы у воркера была ОДНА
// поверхность. Управляющая ручка WebUI (/api/v1/train/*) живёт в API-сервере
// балансера (internal/api/handlers_train.go) и этот роутер не затрагивает:
// префиксы разные (/api/v1/ ≠ /api/train/), поэтому конфликта нет.
type TrainRouter struct {
	proxy *Proxy
}

// NewTrainRouter — создание маршрутизатора тренажёров.
func NewTrainRouter(proxy *Proxy) *TrainRouter {
	return &TrainRouter{proxy: proxy}
}

// BackendType — реализация BackendRouter.
func (tr *TrainRouter) BackendType() types.BackendType {
	return types.BackendTypeTrainer
}

// Name — реализация BackendRouter.
func (tr *TrainRouter) Name() string {
	return "TrainRouter"
}

// trainRequestTimeout — duration-кап HTTP-клиента для запроса обучения.
//
// По умолчанию кап НЕ ставится (0 = ждать): постановка задания отдаёт 202
// сразу, статус — небольшой JSON, а скачивание артефакта (adapter.safetensors
// на сотни мегабайт) идёт потоком. Явный кап — opt-in оператора, как у
// image/media (см. timeout_policy.go).
func trainRequestTimeout() time.Duration {
	return optInTimeoutSeconds("LB_ALLOW_TRAIN_TIMEOUT_SEC", "обучение")
}

// Route — диспетчеризация запроса на бэкенд обучения.
// Возвращает true, если путь относится к обучению (даже когда подходящего
// бэкенда нет — клиент получает внятную ошибку, а не 404 общего вида).
func (tr *TrainRouter) Route(w http.ResponseWriter, r *http.Request) bool {
	if !isTrainEndpointPath(r.URL.Path) {
		return false
	}

	backendID := tr.selectTrainBackend()
	if backendID == "" {
		logger.Get().Warnw("train request: no healthy trainer backend",
			"path", r.URL.Path, "surface", requestSurfaceOf(r).String())
		writeJSON(w, http.StatusServiceUnavailable, map[string]interface{}{
			"error": map[string]string{
				"code":    "trainer_backend_unavailable",
				"message": "не зарегистрирован ни один здоровый бэкенд типа trainer",
				"hint":    "поднимите тренажёр (docker compose --profile train up -d) или зарегистрируйте бэкенд в WebUI",
			},
		})
		return true
	}

	// Поверхность клиента → нативная поверхность воркера. Клон обязателен:
	// оригинальный *http.Request принадлежит ServeHTTP и используется в логах
	// после возврата Route.
	out := r
	if strings.HasPrefix(r.URL.Path, "/v1/train/") {
		out = r.Clone(r.Context())
		out.URL.Path = "/api/train/" + strings.TrimPrefix(r.URL.Path, "/v1/train/")
		out.URL.RawPath = ""
	}

	logger.Get().Infow("train request routed",
		"path", r.URL.Path,
		"backend", backendID,
		"surface", requestSurfaceOf(r).String())

	resp, err := tr.proxy.proxyRequestToBackend(out, backendID, trainRequestTimeout())
	if err != nil {
		logger.Get().Errorw("train request failed",
			"path", r.URL.Path, "backend", backendID, "error", err)
		writeUpstreamError(w, backendID, "", err)
		return true
	}
	copyResponse(w, resp)
	return true
}

// selectTrainBackend — выбор тренажёра: сначала по ресурсам, затем «любой
// свободный». Пустой результат означает «нет здоровых trainer» (вызывающий
// отдаёт 503).
//
// Почему тем же порядком, что у media: у тренажёра нет модели в запросе, по
// которой его можно выбрать, а «первый здоровый» без учёта загрузки отправлял
// бы второе задание на занятый воркер (он ответит 429/503 очередью). Роутеры
// ресурсов учитывают active requests, поэтому занятый тренажёр проигрывает
// свободному.
func (tr *TrainRouter) selectTrainBackend() string {
	if tr == nil || tr.proxy == nil {
		return ""
	}
	allowed := []types.BackendType{types.BackendTypeTrainer}
	if id := tr.proxy.selectByResources(allowed); id != "" {
		return id
	}
	return tr.proxy.selectFreeBackendAny(allowed)
}
