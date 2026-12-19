package api

// handlers_context_optimizer.go — R914 C0: конфигурация, выключатель и
// диагностика оптимизатора контекста.
//
// Контракт:
//
//	GET  /api/v1/context-optimizer          — конфиг, дефолты, предупреждения,
//	                                          аудит (без текста переписки);
//	PUT  /api/v1/context-optimizer          — полная конфигурация (только admin);
//	POST /api/v1/context-optimizer/reset    — сброс к дефолтам (только admin).
//
// Это НЕ /api/v1/settings: у оптимизатора есть строковые режимы, бэкенд/модель
// и списки клиентов, которые в числовом реестре горячих настроек не помещаются.
// C0 только хранит и валидирует настройки; изменение тела запроса появится в C1.

import (
	"encoding/json"
	"net/http"
	"strings"

	"ollama-loadbalancer/internal/contextopt"
	"ollama-loadbalancer/internal/i18n"
)

func contextOptimizerStoreOrError(w http.ResponseWriter) *contextopt.Store {
	store := contextopt.Default()
	if store == nil {
		// Честный 503 вместо пустого конфига: иначе UI выглядел бы так, будто
		// оптимизатор настроен на дефолты, хотя модуль вообще не поднят.
		http.Error(w, `{"error":"context optimizer is not initialised"}`, http.StatusServiceUnavailable)
		return nil
	}
	return store
}

// requestActorLabel — кто выполняет действие. Сам токен в журнал не пишем:
// только имя пользователя сессии или «api-token» для break-glass.
func requestActorLabel(r *http.Request) string {
	if r == nil {
		return "unknown"
	}
	tok := strings.TrimSpace(r.Header.Get("X-Authenticated-Token"))
	if strings.HasPrefix(tok, "session:") {
		if user := strings.TrimPrefix(tok, "session:"); user != "" {
			return user
		}
	}
	if tok != "" {
		return "api-token"
	}
	return "unknown"
}

// contextOptimizerActor — прежнее имя для журнала оптимизатора контекста.
func contextOptimizerActor(r *http.Request) string {
	return requestActorLabel(r)
}

func (s *Server) contextOptimizerHandler(w http.ResponseWriter, r *http.Request) {
	store := contextOptimizerStoreOrError(w)
	if store == nil {
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.writeJSON(w, http.StatusOK, store.Snapshot())

	case http.MethodPut:
		if !requestIsAdmin(r, s.authSessions) {
			s.writeJSON(w, http.StatusForbidden, map[string]interface{}{
				"error": i18n.T("api.context_optimizer.admin_required"),
			})
			return
		}
		var cfg contextopt.Config
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&cfg); err != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"error": i18n.T("api.context_optimizer.invalid_json", err),
			})
			return
		}
		snap, err := store.Update(cfg, contextOptimizerActor(r))
		if err != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"error": err.Error(),
			})
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"status": "updated",
			"config": snap,
		})

	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

// contextOptimizerSessionsHandler — C2: список сессий (метаданные без текста
// переписки/сводки) и закрытие всех сессий. GET доступен viewer, DELETE —
// только администратору.
func (s *Server) contextOptimizerSessionsHandler(w http.ResponseWriter, r *http.Request) {
	store := contextOptimizerStoreOrError(w)
	if store == nil {
		return
	}
	switch r.Method {
	case http.MethodGet:
		sessions := store.Sessions()
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"sessions": sessions,
			"count":    len(sessions),
		})
	case http.MethodDelete:
		if !requestIsAdmin(r, s.authSessions) {
			s.writeJSON(w, http.StatusForbidden, map[string]interface{}{
				"error": i18n.T("api.context_optimizer.admin_required"),
			})
			return
		}
		n := store.DeleteAllSessions()
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":  "deleted",
			"deleted": n,
		})
	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

// contextOptimizerSessionHandler — закрытие одной сессии по публичному
// ID-хешу. Ключ клиента через API не раскрывается и не принимается.
func (s *Server) contextOptimizerSessionHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	if !requestIsAdmin(r, s.authSessions) {
		s.writeJSON(w, http.StatusForbidden, map[string]interface{}{
			"error": i18n.T("api.context_optimizer.admin_required"),
		})
		return
	}
	store := contextOptimizerStoreOrError(w)
	if store == nil {
		return
	}
	id := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/v1/context-optimizer/sessions/"))
	if id == "" || strings.Contains(id, "/") {
		http.Error(w, `{"error":"invalid session id"}`, http.StatusBadRequest)
		return
	}
	if !store.DeleteSession(id) {
		s.writeJSON(w, http.StatusNotFound, map[string]interface{}{
			"error": i18n.T("api.context_optimizer.session_not_found"),
		})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"status": "deleted",
		"id":     id,
	})
}

func (s *Server) contextOptimizerResetHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	if !requestIsAdmin(r, s.authSessions) {
		s.writeJSON(w, http.StatusForbidden, map[string]interface{}{
			"error": i18n.T("api.context_optimizer.admin_required"),
		})
		return
	}
	store := contextOptimizerStoreOrError(w)
	if store == nil {
		return
	}
	snap, err := store.Reset(contextOptimizerActor(r))
	if err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]interface{}{
			"error": err.Error(),
		})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"status": "reset",
		"config": snap,
	})
}
