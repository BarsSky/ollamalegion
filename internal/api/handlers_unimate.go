// handlers_unimate.go — R903 (2026-12-16): админ-поверхность unimateworker
// в WebUI.
//
// ЗАЧЕМ. unimateworker слушает 18100 под X-API-Token воркера, а браузер
// токена воркера не знает и знать не должен (R222). Страница «Анимация» ходит
// только на /api/v1/unimate/*; балансер выбирает unimate-бэкенд, подставляет
// его токен и проксирует запрос как есть. Тело не разбирается: контракт задания
// и активов принадлежит воркеру.
//
// ВЫБОР БЭКЕНДА. ?backend=<id> — явный (неизвестный = 404, чужой тип = 400);
// без него — первый здоровый unimate-бэкенд, иначе первый зарегистрированный
// (как у media/train). Несколько unimateworker'ов допустимы.
//
// ПОЧЕМУ ПРОКСИРУЕМ ПОТОКОМ. Через эту поверхность идут загрузка рига до
// 150 МБ (multipart) и скачивание GLB/FBX с Range. Буберенизация тела в памяти
// (как у универсального proxyToWorker для cppworker) здесь недопустима.

package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// unimateAdminProxyTimeout — предел одного прокси-запроса к воркеру.
// Это НЕ таймаут генерации: задание ставится за 202 и считается в воркере.
// Но синхронный preprocess и загрузка крупного рига могут идти минуты.
const unimateAdminProxyTimeout = 15 * time.Minute

// unimateBackend — unimate-бэкенд в ответе админ-API.
type unimateBackend struct {
	ID          string              `json:"id"`
	Name        string              `json:"name"`
	Host        string              `json:"host"`
	UnimatePort int                 `json:"unimatePort"`
	Status      types.BackendStatus `json:"status"`
}

// handleUnimateBackends — GET /api/v1/unimate/backends.
func (s *Server) handleUnimateBackends(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET only"})
		return
	}
	backends := make([]unimateBackend, 0)
	selected := ""
	healthySelected := false
	if s.proxy != nil {
		for _, b := range s.proxy.GetAllBackends() {
			if b.Type != types.BackendTypeUnimate {
				continue
			}
			backends = append(backends, unimateBackend{
				ID:          b.ID,
				Name:        b.Name,
				Host:        b.Host,
				UnimatePort: b.EffectiveUnimatePort(),
				Status:      b.Status,
			})
			if selected == "" {
				selected = b.ID
				healthySelected = b.Status == types.StatusHealthy
			} else if !healthySelected && b.Status == types.StatusHealthy {
				selected = b.ID
				healthySelected = true
			}
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"backends": backends,
		"total":    len(backends),
		"selected": selected,
	})
}

// pickUnimateBackend — выбор воркера для прокси. Возвращает (id, http-код
// ошибки, code, message, hint). Код 0 — успех.
func (s *Server) pickUnimateBackend(r *http.Request) (string, int, string, string, string) {
	if s.proxy == nil {
		return "", http.StatusServiceUnavailable, "proxy_unavailable",
			"реестр бэкендов недоступен", "перезапустите балансер"
	}
	if want := strings.TrimSpace(r.URL.Query().Get("backend")); want != "" {
		b := s.proxy.GetBackend(want)
		if b == nil {
			return "", http.StatusNotFound, "unimate_backend_not_found",
				"бэкенд " + want + " не найден",
				"выберите воркер из GET /api/v1/unimate/backends"
		}
		if b.Type != types.BackendTypeUnimate {
			return "", http.StatusBadRequest, "unimate_backend_invalid",
				"бэкенд " + want + " имеет тип " + string(b.Type) + ", а не unimate",
				"анимацию обслуживают только бэкенды типа unimate"
		}
		return want, 0, "", "", ""
	}
	var fallback string
	for _, b := range s.proxy.GetAllBackends() {
		if b.Type != types.BackendTypeUnimate {
			continue
		}
		if b.Status == types.StatusHealthy {
			return b.ID, 0, "", "", ""
		}
		if fallback == "" {
			fallback = b.ID
		}
	}
	if fallback != "" {
		return fallback, 0, "", "", ""
	}
	return "", http.StatusServiceUnavailable, "unimate_backend_unavailable",
		"нет зарегистрированного бэкенда типа unimate",
		"поднимите unimateworker: docker compose -f deployments/docker-compose.unimate.yml up -d"
}

// unimateWorkerURL — базовый URL воркера по записи бэкенда.
func (s *Server) unimateWorkerURL(backendID string) (string, error) {
	if s.proxy == nil {
		return "", errors.New("proxy unavailable")
	}
	b := s.proxy.GetBackend(backendID)
	if b == nil {
		return "", fmt.Errorf("backend %q not found", backendID)
	}
	if b.Type != types.BackendTypeUnimate {
		return "", fmt.Errorf("backend %q is not unimate (type=%q)", backendID, b.Type)
	}
	return "http://" + b.Host + ":" + strconv.Itoa(b.EffectiveUnimatePort()), nil
}

// unimateWorkerAPIToken — токен для авторизации на unimateworker. Порядок тот
// же, что у media/image: токен записи бэкенда → UNIMATE_API_TOKEN →
// CPPWORKER_API_TOKEN → LB_API_TOKEN (в bundled-стеке токен один).
func (s *Server) unimateWorkerAPIToken(backendID string) string {
	if s.proxy != nil {
		if b := s.proxy.GetBackend(backendID); b != nil && strings.TrimSpace(b.CppWorkerApiToken) != "" {
			return b.CppWorkerApiToken
		}
	}
	for _, name := range []string{"UNIMATE_API_TOKEN", "CPPWORKER_API_TOKEN", "LB_API_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
	}
	return ""
}

// unimateAdminAllowed — белый список путей и методов админ-поверхности.
// Управляющая ручка не должна становиться прозрачным прокси во всю поверхность
// воркера: наружу отдаём только то, что нужно странице «Анимация».
func unimateAdminAllowed(method, rest string) bool {
	if rest == "" || strings.Contains(rest, "..") || strings.ContainsAny(rest, "\\\x00\r\n") {
		return false
	}
	switch {
	case rest == "/capabilities" || rest == "/engines" || rest == "/models":
		return method == http.MethodGet
	case strings.HasPrefix(rest, "/engines/"):
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		return len(parts) == 3 && (parts[2] == "load" || parts[2] == "unload") && method == http.MethodPost
	case rest == "/assets":
		return method == http.MethodGet || method == http.MethodPost
	case strings.HasPrefix(rest, "/assets/"):
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		switch len(parts) {
		case 2:
			return method == http.MethodGet || method == http.MethodDelete
		case 3:
			return parts[2] == "preprocess" && method == http.MethodPost
		case 4:
			return parts[2] == "files" && (method == http.MethodGet || method == http.MethodHead)
		}
		return false
	case rest == "/jobs":
		return method == http.MethodGet || method == http.MethodPost
	case strings.HasPrefix(rest, "/jobs/"):
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		return len(parts) == 2 && (method == http.MethodGet || method == http.MethodDelete)
	case strings.HasPrefix(rest, "/artifacts/"):
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		return len(parts) == 3 && (method == http.MethodGet || method == http.MethodHead)
	}
	return false
}

// handleUnimateProxy — общий вход /api/v1/unimate/* → unimateworker.
func (s *Server) handleUnimateProxy(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/unimate")
	if !unimateAdminAllowed(r.Method, rest) {
		s.writeJSON(w, http.StatusNotFound, map[string]interface{}{
			"error": map[string]string{
				"code":    "not_found",
				"message": "неизвестный путь или метод: " + r.Method + " " + r.URL.Path,
			},
		})
		return
	}
	backendID, status, code, msg, hint := s.pickUnimateBackend(r)
	if status != 0 {
		s.writeJSON(w, status, map[string]interface{}{
			"error": map[string]string{"code": code, "message": msg, "hint": hint},
		})
		return
	}
	base, err := s.unimateWorkerURL(backendID)
	if err != nil {
		s.writeJSON(w, http.StatusNotFound, map[string]interface{}{
			"error": map[string]string{"code": "unimate_backend_not_found", "message": err.Error()},
		})
		return
	}
	target := base + "/api/unimate" + rest
	if q := r.URL.Query(); len(q) > 0 {
		q.Del("backend")
		if enc := q.Encode(); enc != "" {
			target += "?" + enc
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), unimateAdminProxyTimeout)
	defer cancel()
	upReq, err := http.NewRequestWithContext(ctx, r.Method, target, r.Body)
	if err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "failed to build unimate request", "message": err.Error(),
		})
		return
	}
	upReq.ContentLength = r.ContentLength
	if ct := r.Header.Get("Content-Type"); ct != "" {
		upReq.Header.Set("Content-Type", ct)
	}
	if accept := r.Header.Get("Accept"); accept != "" {
		upReq.Header.Set("Accept", accept)
	}
	if rng := r.Header.Get("Range"); rng != "" {
		upReq.Header.Set("Range", rng)
	}
	if tok := s.unimateWorkerAPIToken(backendID); tok != "" {
		upReq.Header.Set("X-API-Token", tok)
	}

	client := &http.Client{Timeout: unimateAdminProxyTimeout}
	resp, err := client.Do(upReq)
	if err != nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]interface{}{
			"error": map[string]string{
				"code":    "unimate_worker_unavailable",
				"message": "unimateworker не отвечает по " + base,
				"hint":    "проверьте GET /api/v1/unimate/engines и лог unimateworker",
			},
		})
		return
	}
	defer resp.Body.Close()

	for _, h := range []string{
		"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges",
		"Content-Disposition", "Location", "Retry-After", "ETag", "Last-Modified",
		"Cache-Control",
	} {
		for _, v := range resp.Header.Values(h) {
			w.Header().Add(h, v)
		}
	}
	w.Header().Set("X-Unimate-Backend", backendID)
	w.Header().Set("X-Unimate-URL", base)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
