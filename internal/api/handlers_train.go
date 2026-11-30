// handlers_train.go — R802 (2026-11-29): админ-поверхность тренажёра в WebUI.
//
// ЗАЧЕМ. Тренажёр (`cmd/trainer`) отдаёт свой API (`/api/train/*`) на
// `127.0.0.1:18097` и требует `X-API-Token` — из браузера он недоступен, а
// токена в браузере нет и быть не должно (R222). Живая жалоба владельца:
// «не видел в webui отображения форм новых модулей» — обучение запускалось
// только скриптами из PowerShell, хотя у воркера давно есть и capabilities, и
// jobs с прогрессом.
//
// ЧТО ДЕЛАЕМ. Тонкий прокси: `/api/v1/train/<X>` → `<TRAINER_URL>/api/train/<X>`
// с серверным токеном. Тело не разбираем — контракт задания принадлежит
// тренажёру (тот же довод, что у медиа-поверхности). Сессия WebUI проверяется
// общим AuthMiddleware, поэтому прокси не открывает обучение «всему, кто
// дотянулся до WebUI».
//
// ПОЧЕМУ НЕ БЭКЕНД ТИПА trainer. Тренажёр — контроль-плоскость, а не узел
// инференса: он не должен попадать в выбор бэкенда для текста и в VRAM-пулы.
// Адрес берётся из `TRAINER_URL` (по умолчанию `http://trainer:18097` —
// DNS-имя сервиса в compose-сети).
package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/logger"
)

// trainerWarnEveryR813 — как часто писать WARN «тренажёр недоступен».
//
// ЖИВОЙ ФАКТ (прод-архив 2026-11-30T12:47): строки `R802: тренажёр недоступен`
// было ×1120 за 4 часа — по одному WARN на каждый опрос вкладки «Обучение».
// Вкладка опрашивает статус постоянно, а сервис `trainer` в сеть балансера того
// стенда не входил вовсе: состояние не менялось ни разу. Кольцо логов 2000
// строк, и половину съедал этот WARN, вытесняя настоящие предупреждения.
//
// Правило то же, что R488 для мягких наблюдений: устойчивое состояние пишется
// не чаще одного раза в период. Ответ клиенту НЕ меняется — WebUI по-прежнему
// получает 503 с внятным `code/hint`, и вкладка показывает причину.
const trainerWarnEveryR813 = 10 * time.Minute

// trainerWarnStateR813 — когда в последний раз писали WARN.
var trainerWarnStateR813 = struct {
	mu   sync.Mutex
	last time.Time
}{}

// trainerWarnAllowedR813 — можно ли сейчас писать WARN (не чаще раза в период).
func trainerWarnAllowedR813(now time.Time) bool {
	trainerWarnStateR813.mu.Lock()
	defer trainerWarnStateR813.mu.Unlock()
	if !trainerWarnStateR813.last.IsZero() && now.Sub(trainerWarnStateR813.last) < trainerWarnEveryR813 {
		return false
	}
	trainerWarnStateR813.last = now
	return true
}

// resetTrainerWarnR813 — только для тестов.
func resetTrainerWarnR813() {
	trainerWarnStateR813.mu.Lock()
	defer trainerWarnStateR813.mu.Unlock()
	trainerWarnStateR813.last = time.Time{}
}

// trainerProxyTimeout — предел на один запрос к тренажёру.
//
// ЭТО НЕ ТАЙМАУТ ОБУЧЕНИЯ: постановка задания отдаёт 202 сразу, статус — JSON
// на несколько килобайт. Долгие операции (сам прогон) идут в контейнере и тут
// не ограничиваются.
const trainerProxyTimeout = 60 * time.Second

// trainerProxyMaxBodyBytes — предел тела запроса, которое прокси читает в
// память. Параметры задания — сотни байт; больше 1 МиБ — не наш случай.
const trainerProxyMaxBodyBytes = 1 << 20

// trainerBaseURL — откуда балансер видит тренажёр.
//
// TRAINER_URL — единственная ручка: в compose это `http://trainer:18097`, на
// стенде с отдельным хостом — его адрес. Пустое/битое значение не роняет
// балансер: ручка просто ответит 503 с подсказкой.
func trainerBaseURL() (string, bool) {
	raw := strings.TrimSpace(os.Getenv("TRAINER_URL"))
	if raw == "" {
		raw = "http://trainer:" + strconv.Itoa(18097)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	return strings.TrimRight(raw, "/"), true
}

// trainerAPIToken — токен для тренажёра.
//
// В bundled-стеке токен ОДИН (LB_API_TOKEN = CPPWORKER_API_TOKEN =
// TRAINER_API_TOKEN), но порядок явный: сначала собственный токен тренажёра,
// потом общий. Как у медиа/имадж-воркеров.
func trainerAPIToken() string {
	for _, envVar := range []string{"TRAINER_API_TOKEN", "CPPWORKER_API_TOKEN", "LB_API_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(envVar)); v != "" {
			return v
		}
	}
	return ""
}

// handleTrainProxy — прокси WebUI → тренажёр.
//
//	GET  /api/v1/train/capabilities  — движки, лимиты, база, VRAM-гейт
//	GET  /api/v1/train/jobs          — список заданий с прогрессом
//	POST /api/v1/train/jobs          — постановка задания (202)
//	GET  /api/v1/train/jobs/{id}     — статус/артефакты
//	DEL  /api/v1/train/jobs/{id}     — отмена (queued+running)
//	GET  /api/v1/train/artifacts/{job}/{name} — артефакт прогона
func (s *Server) handleTrainProxy(w http.ResponseWriter, r *http.Request) {
	base, ok := trainerBaseURL()
	if !ok {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]interface{}{
			"error": map[string]string{
				"code":    "trainer_misconfigured",
				"message": "TRAINER_URL не задан или не является http(s)-адресом",
				"hint":    "задайте TRAINER_URL (в compose по умолчанию http://trainer:18097)",
			},
		})
		return
	}

	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/train")
	target := base + "/api/train" + rest
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}

	var body []byte
	if r.Body != nil {
		var err error
		body, err = io.ReadAll(io.LimitReader(r.Body, trainerProxyMaxBodyBytes))
		if err != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{
				"error":   "failed to read request body",
				"message": err.Error(),
			})
			return
		}
		_ = r.Body.Close()
	}

	ctx, cancel := context.WithTimeout(r.Context(), trainerProxyTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, r.Method, target, bytes.NewReader(body))
	if err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error":   "failed to build trainer request",
			"message": err.Error(),
		})
		return
	}
	req.Header.Set("X-API-Token", trainerAPIToken())
	if ct := r.Header.Get("Content-Type"); ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	if accept := r.Header.Get("Accept"); accept != "" {
		req.Header.Set("Accept", accept)
	}

	resp, err := (&http.Client{Timeout: trainerProxyTimeout}).Do(req)
	if err != nil {
		// R813: WARN — на переход «недоступен», а не на каждый опрос вкладки.
		if trainerWarnAllowedR813(time.Now()) {
			logger.Get().Warnw("R802: тренажёр недоступен",
				"target", target, "path", r.URL.Path, "error", err.Error(),
				"note", "состояние устойчивое: повтор этого предупреждения — не чаще раза в 10 минут (R813)")
		} else {
			logger.Get().Debugw("R802: тренажёр недоступен (повтор в пределах 10 минут, R813)",
				"target", target, "path", r.URL.Path, "error", err.Error())
		}
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]interface{}{
			"error": map[string]string{
				"code":    "trainer_unavailable",
				"message": "тренажёр не отвечает по " + base,
				"hint":    "поднимите trainer: docker compose -f docker-compose.stack.yml --profile train up -d",
			},
		})
		return
	}
	defer resp.Body.Close()

	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("X-Trainer-URL", base)
	w.WriteHeader(resp.StatusCode)
	// Копируем потоком: артефакты (adapter/metrics.json) не проходят через
	// память целиком.
	if _, err := io.Copy(w, resp.Body); err != nil {
		logger.Get().Debugw("R802: поток ответа тренажёра прерван",
			"target", target, "error", err.Error())
	}
}
