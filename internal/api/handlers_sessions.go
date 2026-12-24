package api

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// ============================================================
// Sessions API handlers
// ============================================================

// sessionsHandler - получение активных сессий
func (s *Server) sessionsHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		sessions := s.proxy.GetSessionSnapshotsR910()
		activity := s.proxy.GetSessionActivityR1108()

		type SessionInfo struct {
			ID            string    `json:"id"`
			ClientName    string    `json:"clientName"`
			ClientIP      string    `json:"clientIP"`
			BackendID     string    `json:"backendId"`
			BackendName   string    `json:"backendName"`
			Model         string    `json:"model"`
			CreatedAt     time.Time `json:"createdAt"`
			LastRequestAt time.Time `json:"lastRequestAt"`
			RequestCount  int       `json:"requestCount"`
			IdleSeconds   int       `json:"idleSeconds"`
			// R229 (2026-10-22): openai (/v1/...) или ollama (/api/...); пусто = не определён.
			Protocol string `json:"protocol,omitempty"`
			// R910: чат, которому принадлежит сессия. Monitor показывает его в
			// раскрываемом списке под плашкой клиента.
			ChatID          string `json:"chatId,omitempty"`
			ChatKey         string `json:"chatKey,omitempty"`
			ChatSource      string `json:"chatSource,omitempty"`
			HasActiveStream bool   `json:"hasActiveStream,omitempty"`
			// R1108: активность non-stream запросов и фаза. hasActiveStream
			// сохранён для совместимости и означает именно SSE.
			ActiveRequests int    `json:"activeRequests,omitempty"`
			ActiveStreams  int    `json:"activeStreams,omitempty"`
			Phase          string `json:"phase,omitempty"`
			// R1113: какие слоты плана занимают активные запросы сессии.
			Slots []types.SlotAssignment `json:"slots,omitempty"`
			// R910: владелец копии backend+model для этой сессии (Monitor
			// показывает бейдж владельца); поля пусты, если владельца нет.
			ModelOwnerChatID     string     `json:"modelOwnerChatId,omitempty"`
			ModelOwnerChatKey    string     `json:"modelOwnerChatKey,omitempty"`
			ModelOwnerChatSource string     `json:"modelOwnerChatSource,omitempty"`
			ModelOwnerLeaseUntil *time.Time `json:"modelOwnerLeaseUntil,omitempty"`
			IsModelOwner         bool       `json:"isModelOwner,omitempty"`
			// R1109: явные роли копии. В shared-режиме Chat* — инициатор
			// загрузки, а не эксклюзивный владелец; конфигурацией владеет оператор.
			OwnershipMode           string `json:"ownershipMode,omitempty"`
			ConfigAuthority         string `json:"configAuthority,omitempty"`
			LoadInitiatorChatID     string `json:"loadInitiatorChatId,omitempty"`
			LoadInitiatorChatKey    string `json:"loadInitiatorChatKey,omitempty"`
			LoadInitiatorChatSource string `json:"loadInitiatorChatSource,omitempty"`
		}

		result := make([]SessionInfo, 0, len(sessions))
		for _, session := range sessions {
			backend := s.proxy.GetBackend(session.BackendID)
			backendName := ""
			if backend != nil {
				backendName = backend.Name
			}
			act := activity[session.ID]
			lastRequestAt := session.LastRequestAt
			if act.ActiveRequests > 0 && act.LastActivity.After(lastRequestAt) {
				lastRequestAt = act.LastActivity
			}
			result = append(result, SessionInfo{
				ID:                      session.ID,
				ClientName:              session.ClientName,
				ClientIP:                session.ClientIP,
				BackendID:               session.BackendID,
				BackendName:             backendName,
				Model:                   session.Model,
				CreatedAt:               session.CreatedAt,
				LastRequestAt:           lastRequestAt,
				RequestCount:            session.RequestCount,
				IdleSeconds:             int(time.Since(lastRequestAt).Seconds()),
				Protocol:                session.Protocol,
				ChatID:                  session.ChatID,
				ChatKey:                 session.ChatKey,
				ChatSource:              session.ChatSource,
				HasActiveStream:         session.HasActiveStream || act.ActiveStreams > 0,
				ActiveRequests:          act.ActiveRequests,
				ActiveStreams:           act.ActiveStreams,
				Phase:                   act.Phase,
				Slots:                   act.Slots,
				ModelOwnerChatID:        session.ModelOwnerChatID,
				ModelOwnerChatKey:       session.ModelOwnerChatKey,
				ModelOwnerChatSource:    session.ModelOwnerChatSource,
				ModelOwnerLeaseUntil:    session.ModelOwnerLeaseUntil,
				IsModelOwner:            session.IsModelOwner,
				OwnershipMode:           session.OwnershipMode,
				ConfigAuthority:         session.ConfigAuthority,
				LoadInitiatorChatID:     session.LoadInitiatorChatID,
				LoadInitiatorChatKey:    session.LoadInitiatorChatKey,
				LoadInitiatorChatSource: session.LoadInitiatorChatSource,
			})
		}
		// R909: GetAll() отдаёт сессии в порядке map. Таблица WebUI — keyed-
		// список; стабильный ID-порядок нужен, чтобы строки не перескакивали
		// между опросами, а состояние раскрытой строки не «переезжало».
		sort.SliceStable(result, func(i, j int) bool {
			return result[i].ID < result[j].ID
		})

		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"total":    len(result),
			"sessions": result,
		})
	case http.MethodDelete:
		s.proxy.ClearSessions()
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": true,
			"message": "All sessions cleared",
		})
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// sessionHandler - управление конкретной сессией
func (s *Server) sessionHandler(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/sessions/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.Error(w, "Session ID required", http.StatusBadRequest)
		return
	}

	sessionID := parts[0]

	switch r.Method {
	case http.MethodDelete:
		if s.proxy.DeleteSession(sessionID) {
			s.writeJSON(w, http.StatusOK, map[string]interface{}{
				"success":   true,
				"sessionId": sessionID,
				"message":   "Session removed successfully",
			})
		} else {
			s.writeJSON(w, http.StatusNotFound, map[string]interface{}{
				"success": false,
				"error":   "Session " + sessionID + " not found",
			})
		}
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// modelsHandler - получение запущенных моделей с полными details
func (s *Server) modelsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	state := s.proxy.GetClusterState()

	type BackendModels struct {
		BackendID     string               `json:"backendId"`
		BackendName   string               `json:"backendName"`
		BackendStatus types.BackendStatus  `json:"backendStatus"`
		HasAgent      bool                 `json:"hasAgent"`
		Models        []types.RunningModel `json:"models"`
	}

	result := make([]BackendModels, 0, len(state.Backends))
	for _, metrics := range state.Backends {
		backend := s.proxy.GetBackend(metrics.ID)
		name := ""
		if backend != nil {
			name = backend.Name
		}
		result = append(result, BackendModels{
			BackendID:     metrics.ID,
			BackendName:   name,
			BackendStatus: metrics.Status,
			HasAgent:      metrics.HasAgent,
			Models:        metrics.Ollama.RunningModels,
		})
	}

	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"backends": result,
		"total":    len(result),
	})
}
