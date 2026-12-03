// handlers_train.go — R802 (2026-11-29): админ-поверхность тренажёра в WebUI.
//
// ЗАЧЕМ. Тренажёр (`cmd/trainer`) отдаёт свой API (`/api/train/*`) на
// `127.0.0.1:18097` и требует `X-API-Token` — из браузера он недоступен, а
// токена в браузере нет и быть не должно (R222). Живая жалоба владельца:
// «не видел в webui отображения форм новых модулей» — обучение запускалось
// только скриптами из PowerShell, хотя у воркера давно есть и capabilities, и
// jobs с прогрессом.
//
// ЧТО ДЕЛАЕМ. Тонкий прокси: `/api/v1/train/<X>` → `<тренажёр>/api/train/<X>`
// с серверным токеном. Тело не разбираем — контракт задания принадлежит
// тренажёру (тот же довод, что у медиа-поверхности). Сессия WebUI проверяется
// общим AuthMiddleware, поэтому прокси не открывает обучение «всему, кто
// дотянулся до WebUI».
//
// R853 (2026-12-04): ТРЕНАЖЁР СТАЛ БЭКЕНДОМ ТИПА trainer, И ЭТО МЕНЯЕТ ВЫБОР
// АДРЕСА. Раньше был ровно один TRAINER_URL, и страница «Обучение» не могла ни
// выбрать тренажёр, ни увидеть его в «Кластере». Теперь:
//   - `?backend=<id>` — явный выбор записи реестра (опечатка не должна молча
//     уводить задание на другой тренажёр: неизвестный id — 404);
//   - без параметра — первый ЗДОРОВЫЙ trainer-бэкенд, иначе первый
//     зарегистрированный (как у media: «выбран, но нездоров» лучше, чем смена
//     адреса на дефолтный);
//   - реестр пуст — прежний TRAINER_URL (обратная совместимость стендов, где
//     тренажёр ещё не саморегистрируется).
//
// ПОЧЕМУ ЭТО НЕ ТЕКСТОВЫЙ БЭКЕНД. Тренажёр — контроль-плоскость, а не узел
// инференса: selectBackend для текста его не выбирает и в VRAM-пулы инференса он
// не входит (у него свой гейт — internal/traingate). Тип trainer существует
// ровно для того, чтобы у записи был свой порт и своя поверхность.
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
	"ollama-loadbalancer/pkg/types"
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

// trainerAPITokenFor — токен для КОНКРЕТНОЙ записи тренажёра.
//
// Порядок тот же, что у media/image-воркеров: токен бэкенда (его мог задать
// оператор в WebUI) → общий токен тренажёра → общий токен стека. Пустой токен
// не ошибка: на dev-стенде тренажёр может быть без авторизации.
func (s *Server) trainerAPITokenFor(backendID string) string {
	if backendID != "" && s.proxy != nil {
		if b := s.proxy.GetBackend(backendID); b != nil && strings.TrimSpace(b.CppWorkerApiToken) != "" {
			return b.CppWorkerApiToken
		}
	}
	return trainerAPIToken()
}

// trainBackend — тренажёр в ответе админ-API (страница «Обучение»).
type trainBackend struct {
	ID          string              `json:"id"`
	Name        string              `json:"name"`
	Host        string              `json:"host"`
	TrainerPort int                 `json:"trainerPort"`
	Status      types.BackendStatus `json:"status"`
}

// handleTrainBackends — GET /api/v1/train/backends: список бэкендов типа trainer
// и тот, который будет выбран без ?backend=.
//
// ЗАЧЕМ. Страница «Обучение» должна показать, к какому тренажёру она
// подключена, и дать выбрать другой — ровно как селектор медиа-бэкендов
// (R852). `selected` считает ТА ЖЕ логика, что и прокси: иначе панель
// показывала бы один тренажёр, а задание уходило на другой.
func (s *Server) handleTrainBackends(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET only"})
		return
	}
	backends := make([]trainBackend, 0)
	selected := ""
	if s.proxy != nil {
		for _, b := range s.proxy.GetAllBackends() {
			if b.Type != types.BackendTypeTrainer {
				continue
			}
			backends = append(backends, trainBackend{
				ID:          b.ID,
				Name:        b.Name,
				Host:        b.Host,
				TrainerPort: b.EffectiveTrainerPort(),
				Status:      b.Status,
			})
			if selected == "" || (b.Status == types.StatusHealthy && !trainerBackendHealthy(backends, selected)) {
				selected = b.ID
			}
		}
	}
	resp := map[string]interface{}{
		"backends": backends,
		"total":    len(backends),
		"selected": selected,
	}
	if len(backends) == 0 {
		// Реестр пуст: страница обязана видеть, что работа идёт по TRAINER_URL
		// (обратная совместимость), а не считать, что обучения нет вовсе.
		if envBase, ok := trainerBaseURL(); ok {
			resp["source"] = "env"
			resp["envUrl"] = envBase
		} else {
			resp["source"] = "none"
		}
	} else {
		resp["source"] = "registry"
	}
	s.writeJSON(w, http.StatusOK, resp)
}

// trainerBackendHealthy — здоров ли уже выбранный бэкенд в списке.
// Нужен только чтобы «первый здоровый» не заменялся «первым по порядку».
func trainerBackendHealthy(list []trainBackend, id string) bool {
	for _, b := range list {
		if b.ID == id {
			return b.Status == types.StatusHealthy
		}
	}
	return false
}

// trainBackendChoice — куда проксировать запрос обучения.
type trainBackendChoice struct {
	Base      string
	BackendID string // пусто = env-fallback (TRAINER_URL)
	Source    string // registry | env
}

// pickTrainBackendR853 выбирает тренажёр для запроса.
//
// Возвращает (выбор, статус ошибки, code, message, hint). Статус 0 = успех.
func (s *Server) pickTrainBackendR853(r *http.Request) (trainBackendChoice, int, string, string, string) {
	want := strings.TrimSpace(r.URL.Query().Get("backend"))
	if want != "" {
		if s.proxy == nil {
			return trainBackendChoice{}, http.StatusServiceUnavailable, "proxy_unavailable",
				"реестр бэкендов недоступен", "перезапустите балансер"
		}
		b := s.proxy.GetBackend(want)
		if b == nil {
			return trainBackendChoice{}, http.StatusNotFound, "trainer_backend_not_found",
				"бэкенд " + want + " не найден", "выберите тренажёр из GET /api/v1/train/backends"
		}
		if b.Type != types.BackendTypeTrainer {
			return trainBackendChoice{}, http.StatusBadRequest, "trainer_backend_invalid",
				"бэкенд " + want + " имеет тип " + string(b.Type) + ", а не trainer",
				"обучение обслуживают только бэкенды типа trainer"
		}
		return trainBackendChoice{
			Base:      fmtTrainerBase(b.Host, b.EffectiveTrainerPort()),
			BackendID: want,
			Source:    "registry",
		}, 0, "", "", ""
	}

	if s.proxy != nil {
		var fallbackBase, fallbackID string
		for _, b := range s.proxy.GetAllBackends() {
			if b.Type != types.BackendTypeTrainer {
				continue
			}
			if b.Status == types.StatusHealthy {
				return trainBackendChoice{
					Base:      fmtTrainerBase(b.Host, b.EffectiveTrainerPort()),
					BackendID: b.ID,
					Source:    "registry",
				}, 0, "", "", ""
			}
			if fallbackID == "" {
				fallbackBase = fmtTrainerBase(b.Host, b.EffectiveTrainerPort())
				fallbackID = b.ID
			}
		}
		// Нездоровый, но зарегистрированный: пробуем его. Это лучше, чем молча
		// переключиться на env-адрес другого стенда — ответ будет про конкретный
		// тренажёр, и страница покажет причину.
		if fallbackID != "" {
			return trainBackendChoice{
				Base:      fallbackBase,
				BackendID: fallbackID,
				Source:    "registry",
			}, 0, "", "", ""
		}
	}

	base, ok := trainerBaseURL()
	if !ok {
		return trainBackendChoice{}, http.StatusServiceUnavailable, "trainer_misconfigured",
			"TRAINER_URL не задан или не является http(s)-адресом",
			"задайте TRAINER_URL (в compose по умолчанию http://trainer:18097) или зарегистрируйте бэкенд типа trainer"
	}
	return trainBackendChoice{Base: base, Source: "env"}, 0, "", "", ""
}

// fmtTrainerBase — http(s)-адрес тренажёра по записи бэкенда.
func fmtTrainerBase(host string, port int) string {
	return "http://" + host + ":" + strconv.Itoa(port)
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
	choice, status, code, msg, hint := s.pickTrainBackendR853(r)
	if status != 0 {
		s.writeJSON(w, status, map[string]interface{}{
			"error": map[string]string{
				"code":    code,
				"message": msg,
				"hint":    hint,
			},
		})
		return
	}
	base := choice.Base

	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/train")
	target := base + "/api/train" + rest
	// backend= — параметр ВЫБОРА балансера, а не контракта тренажёра: воркер
	// про такой ключ не знает и не должен.
	if q := r.URL.Query(); len(q) > 0 {
		q.Del("backend")
		if enc := q.Encode(); enc != "" {
			target += "?" + enc
		}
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
	req.Header.Set("X-API-Token", s.trainerAPITokenFor(choice.BackendID))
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
	if choice.BackendID != "" {
		// Какая ИМЕННО запись обслужила запрос: без этого при нескольких
		// тренажёрах «почему другой движок/лимиты» выясняется по логам.
		w.Header().Set("X-Trainer-Backend", choice.BackendID)
	}
	w.WriteHeader(resp.StatusCode)
	// Копируем потоком: артефакты (adapter/metrics.json) не проходят через
	// память целиком.
	if _, err := io.Copy(w, resp.Body); err != nil {
		logger.Get().Debugw("R802: поток ответа тренажёра прерван",
			"target", target, "error", err.Error())
	}
}
