package api

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"ollama-loadbalancer/internal/balancer"
	"ollama-loadbalancer/pkg/types"
)

// handlers_media.go — R-Media (2026-11-25): админ-поверхность медиа-бэкендов.
//
// ЗАЧЕМ ОНА. Страница WebUI ходит в браузере с сессией (cookie + CSRF), а
// токена воркера в браузере нет и быть не должно (R222). Эти ручки принимают
// сессию, сами выбирают бэкенд и подставляют ЕГО токен при проксировании в
// воркер — ровно как image-пути (/api/v1/image/backends/...).
//
// ПОЧЕМУ НЕ /v1/media/* ДЛЯ UI. /v1/ в nginx уже проксируется на балансер, но
// без токена: воркер ответил бы 401, а инжектить токен в /v1/ значило бы
// открыть генерацию любому, кто дотянулся до WebUI.

// mediaBackend — медиа-бэкенд в ответе админ-API.
type mediaBackend struct {
	ID        string              `json:"id"`
	Name      string              `json:"name"`
	Host      string              `json:"host"`
	MediaPort int                 `json:"mediaPort"`
	Status    types.BackendStatus `json:"status"`
}

// handleMediaBackends — GET /api/v1/media/backends: список бэкендов media_gen.
func (s *Server) handleMediaBackends(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET only"})
		return
	}
	if s.proxy == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "proxy unavailable"})
		return
	}
	backends := make([]mediaBackend, 0)
	for _, b := range s.proxy.GetAllBackends() {
		if balancer.BackendDisabledGlobally(b) {
			continue
		}
		if b.Type != types.BackendTypeMedia {
			continue
		}
		backends = append(backends, mediaBackend{
			ID:        b.ID,
			Name:      b.Name,
			Host:      b.Host,
			MediaPort: b.EffectiveMediaPort(),
			Status:    b.Status,
		})
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"backends": backends,
		"total":    len(backends),
		// R-Media: счётчики пула (total/ok/failed/rejected) — их читает
		// страница «Медиа»; отдельный запрос к /metrics для этого не нужен.
		"requests": balancer.MediaStatsSnapshot(),
	})
}

// handleMediaCapabilities — GET /api/v1/media/capabilities?backend=...
// Без backend — первый здоровый медиа-бэкенд (типичный стенд с одним воркером).
func (s *Server) handleMediaCapabilities(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET only"})
		return
	}
	id, ok := s.pickMediaBackend(r)
	if !ok {
		s.writeMediaNoBackend(w)
		return
	}
	s.proxyToMediaWorker(w, r, id, "/api/media/capabilities")
}

// handleMediaEngines — GET /api/v1/media/engines?backend=...
//
// ЗАЧЕМ ОТДЕЛЬНАЯ РУЧКА. На воркере `/api/media/engines` отдаёт ЖИВУЮ пробу
// каждого движка (ready | unreachable | disabled + текст ошибки пробы), но она
// под `X-API-Token` воркера, а в браузере токена нет (R222). Без проксирования
// страница «Медиа» знала только `capabilities`, где есть лишь «объявлен и
// выключен»: «движок включён, но не отвечает» выглядело как рабочий движок, и
// оператор искал причину сбоя в задании, а не в недоступном сервисе.
//
// Проба синхронная (2 с на движок, параллельно — см. mediaengine.Admin), поэтому
// это диагностическая ручка для страницы, а не то, что дёргается на каждом тике.
func (s *Server) handleMediaEngines(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET only"})
		return
	}
	id, ok := s.pickMediaBackend(r)
	if !ok {
		s.writeMediaNoBackend(w)
		return
	}
	s.proxyToMediaWorker(w, r, id, "/api/media/engines")
}

// handleMediaHf — /api/v1/media/hf/{метод}: источники весов медиа-воркера
// (R843). GET: status|search|files|pulls|progress, POST: pull|cancel|cleanup.
//
// ЗАЧЕМ ПРОКСИ. На воркере поверхность /api/media/hf/* под X-API-Token
// воркера, а в браузере токена нет и быть не должно (R222) — ровно как у
// capabilities/engines. Пути белые: иначе один обработчик стал бы прозрачным
// прокси во ВСЮ поверхность воркера, включая то, что странице не нужно.
func (s *Server) handleMediaHf(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/media/hf/"), "/")
	switch rest {
	case "status", "search", "files", "pulls", "progress":
		if r.Method != http.MethodGet {
			s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET only"})
			return
		}
	case "pull", "cancel", "cleanup":
		if r.Method != http.MethodPost {
			s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST only"})
			return
		}
	default:
		s.writeJSON(w, http.StatusNotFound, map[string]string{
			"error": "нужен /api/v1/media/hf/{status|search|files|pull|pulls|progress|cancel|cleanup}",
		})
		return
	}
	id, ok := s.pickMediaBackend(r)
	if !ok {
		s.writeMediaNoBackend(w)
		return
	}
	s.proxyToMediaWorker(w, r, id, "/api/media/hf/"+rest)
}

// handleMediaJobs — POST /api/v1/media/jobs?backend=...: поставить задание.
// Тело уходит воркеру как есть (контракт задания принадлежит ему).
func (s *Server) handleMediaJobs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST only"})
		return
	}
	id, ok := s.pickMediaBackend(r)
	if !ok {
		s.writeMediaNoBackend(w)
		return
	}
	s.proxyToMediaWorker(w, r, id, "/api/media/jobs")
}

// handleMediaJobByID — GET/DELETE /api/v1/media/jobs/{id}?backend=...
func (s *Server) handleMediaJobByID(w http.ResponseWriter, r *http.Request) {
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/media/jobs/"), "/")
	if id == "" || strings.Contains(id, "/") {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "нужен /api/v1/media/jobs/{id}"})
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodDelete {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET or DELETE"})
		return
	}
	backendID, ok := s.pickMediaBackend(r)
	if !ok {
		s.writeMediaNoBackend(w)
		return
	}
	s.proxyToMediaWorker(w, r, backendID, "/api/media/jobs/"+id)
}

// handleMediaArtifact — GET /api/v1/media/artifacts/{job}/{name}?backend=...
// Отдаёт файл (WAV/GLB) через воркер; Range поддерживается прозрачным прокси.
func (s *Server) handleMediaArtifact(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/media/artifacts/")
	parts := strings.SplitN(strings.Trim(rest, "/"), "/", 2)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET only"})
		return
	}
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "нужен /api/v1/media/artifacts/{job}/{name}"})
		return
	}
	backendID, ok := s.pickMediaBackend(r)
	if !ok {
		s.writeMediaNoBackend(w)
		return
	}
	s.proxyToMediaWorker(w, r, backendID, "/api/media/artifacts/"+parts[0]+"/"+parts[1])
}

// pickMediaBackend — бэкенд из ?backend= или первый здоровый media_gen.
//
// Явный backend проверяется на тип: опечатка в id не должна отправить медиа-
// запрос в текстовый воркер (у image-путей ровно этот довод — imageOnly в
// resolveWorkerURL).
func (s *Server) pickMediaBackend(r *http.Request) (string, bool) {
	if s.proxy == nil {
		return "", false
	}
	if want := strings.TrimSpace(r.URL.Query().Get("backend")); want != "" {
		b := s.proxy.GetBackend(want)
		if b == nil || b.Type != types.BackendTypeMedia {
			return "", false
		}
		return want, true
	}
	var fallback string
	for _, b := range s.proxy.GetAllBackends() {
		if balancer.BackendDisabledGlobally(b) {
			continue
		}
		if b.Type != types.BackendTypeMedia {
			continue
		}
		if b.Status == types.StatusHealthy {
			return b.ID, true
		}
		if fallback == "" {
			fallback = b.ID
		}
	}
	return fallback, fallback != ""
}

func (s *Server) writeMediaNoBackend(w http.ResponseWriter) {
	s.writeJSON(w, http.StatusServiceUnavailable, map[string]interface{}{
		"error": map[string]string{
			"code":    "media_backend_unavailable",
			"message": "нет зарегистрированного медиа-бэкенда (media_gen) или он нездоров",
			"hint":    "поднимите mediaworker: docker compose --profile media up -d",
		},
	})
}

// resolveMediaWorkerURL — базовый URL медиа-воркера (EffectiveMediaPort).
// Тип обязан быть media_gen: иначе опечатка в backendID отправила бы задание
// текстовому воркеру.
func (s *Server) resolveMediaWorkerURL(backendID string) (string, int, string, error) {
	if s.proxy == nil {
		return "", 0, "", errors.New("proxy unavailable")
	}
	b := s.proxy.GetBackend(backendID)
	if b == nil {
		return "", 0, "", fmt.Errorf("backend %q not found", backendID)
	}
	if b.Type != types.BackendTypeMedia {
		return "", 0, "", fmt.Errorf("backend %q is not media_gen (type=%q)", backendID, b.Type)
	}
	port := b.EffectiveMediaPort()
	return b.Host, port, fmt.Sprintf("http://%s:%d", b.Host, port), nil
}

// mediaWorkerAPIToken — токен для авторизации на медиа-воркере.
// Порядок тот же, что у image-воркера: токен бэкенда → MEDIA_API_TOKEN →
// CPPWORKER_API_TOKEN → LB_API_TOKEN (в bundled-стеке токен один).
func (s *Server) mediaWorkerAPIToken(backendID string) string {
	if s.proxy != nil {
		if b := s.proxy.GetBackend(backendID); b != nil && b.CppWorkerApiToken != "" {
			return b.CppWorkerApiToken
		}
	}
	for _, envVar := range []string{"MEDIA_API_TOKEN", "CPPWORKER_API_TOKEN", "LB_API_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(envVar)); v != "" {
			return v
		}
	}
	return ""
}

// proxyToMediaWorker — прокси WebUI → медиа-воркер с его токеном.
func (s *Server) proxyToMediaWorker(w http.ResponseWriter, r *http.Request, backendID, path string) {
	s.proxyToWorker(w, r, backendID, path, s.resolveMediaWorkerURL, s.mediaWorkerAPIToken(backendID), "MediaWorker")
}
