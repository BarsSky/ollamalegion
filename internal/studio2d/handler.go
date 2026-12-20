package studio2d

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"ollama-loadbalancer/pkg/version"
)

const apiPrefix = "/api/v1/studio2d"

// Handler — HTTP-поверхность проектов studio2d. Админ-API, без /v1/*:
// сервис не является inference-типом и не попадает в маршрутизацию моделей.
type Handler struct {
	store *Store
	token string
}

// NewHandler создаёт HTTP-обработчик проектов.
func NewHandler(store *Store, token string) *Handler {
	return &Handler{store: store, token: strings.TrimSpace(token)}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/health" || r.URL.Path == apiPrefix+"/health" {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		projects := 0
		if h.store != nil {
			if list, err := h.store.List(); err == nil {
				projects = len(list)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "projects": projects})
		return
	}
	if !h.authorized(r) {
		writeAPIError(w, http.StatusUnauthorized, "unauthorized", "нужен заголовок X-API-Token")
		return
	}
	p := r.URL.Path
	switch {
	case p == apiPrefix+"/capabilities":
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		caps := map[string]any{
			"surface": apiPrefix, "kind": "studio2d", "projects": true,
			"exports": []string{}, "maxProjectBytes": h.store.MaxProjectBytes(),
			"maxProjects": h.store.MaxProjects(), "version": version.Get().String(),
		}
		writeJSON(w, http.StatusOK, caps)
	case p == apiPrefix+"/projects":
		h.handleProjects(w, r)
	case strings.HasPrefix(p, apiPrefix+"/projects/"):
		h.handleProject(w, r, strings.TrimPrefix(p, apiPrefix+"/projects/"))
	default:
		writeAPIError(w, http.StatusNotFound, "not_found", "неизвестный путь")
	}
}

func (h *Handler) authorized(r *http.Request) bool {
	if h == nil || h.token == "" {
		return true
	}
	got := r.Header.Get("X-API-Token")
	if got == "" {
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
			got = strings.TrimPrefix(auth, "Bearer ")
		}
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(h.token)) == 1
}

func (h *Handler) handleProjects(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		list, err := h.store.List()
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"projects": list, "count": len(list)})
	case http.MethodPost:
		body, ok := h.readProjectBody(w, r)
		if !ok {
			return
		}
		meta, err := h.store.Create(body, "")
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"project": meta})
	default:
		methodNotAllowed(w, http.MethodGet+", "+http.MethodPost)
	}
}

func (h *Handler) handleProject(w http.ResponseWriter, r *http.Request, id string) {
	if !validID(id) {
		writeAPIError(w, http.StatusNotFound, "not_found", "проект не найден")
		return
	}
	switch r.Method {
	case http.MethodGet:
		rec, err := h.store.Get(id)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"project": rec.Meta, "data": rec.Project})
	case http.MethodPut:
		body, ok := h.readProjectBody(w, r)
		if !ok {
			return
		}
		meta, err := h.store.Update(id, body, "")
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"project": meta})
	case http.MethodDelete:
		if err := h.store.Delete(id); err != nil {
			writeStoreError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		methodNotAllowed(w, http.MethodGet+", "+http.MethodPut+", "+http.MethodDelete)
	}
}

func (h *Handler) readProjectBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	limit := int64(h.store.MaxProjectBytes())
	r.Body = http.MaxBytesReader(w, r.Body, limit+1)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeAPIError(w, http.StatusRequestEntityTooLarge, "too_large", "проект превышает лимит")
			return nil, false
		}
		writeAPIError(w, http.StatusBadRequest, "invalid_body", "не удалось прочитать тело")
		return nil, false
	}
	if int64(len(body)) > limit {
		writeAPIError(w, http.StatusRequestEntityTooLarge, "too_large", "проект превышает лимит")
		return nil, false
	}
	return body, true
}

func writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		writeAPIError(w, http.StatusNotFound, "not_found", "проект не найден")
	case errors.Is(err, ErrTooLarge):
		writeAPIError(w, http.StatusRequestEntityTooLarge, "too_large", "проект превышает лимит")
	case errors.Is(err, ErrLimit):
		writeAPIError(w, http.StatusConflict, "limit_reached", "достигнут лимит числа проектов")
	case errors.Is(err, ErrInvalid):
		writeAPIError(w, http.StatusBadRequest, "invalid_project", err.Error())
	default:
		writeAPIError(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "метод не поддерживается")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeAPIError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{"code": code, "message": message},
	})
}
