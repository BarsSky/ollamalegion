// handlers_model_ownership.go — R910: ручное управление владельцем копии
// модели из WebUI Monitor.
//
// Владелец копии backend+model по-прежнему фиксируется при загрузке и
// управляет reasoning/shape через свои inference-запросы. Этот endpoint даёт
// оператору две явные операции монитора:
//
//	assign  — назначить владельцем ЧАТА, который уже активен на этой копии;
//	release — снять владельца (копия остаётся загруженной, но без владельца);
//	shape   — применить shape-поля текущего владельца через его же путь
//	          (owner_shape_busy / reload / X-LB-Owner-Shape).
//
// Назначение принимает только ChatKey активной сессии backend+model: иначе
// можно записать ключ, который никогда не совпадёт с запросами и будет
// «мёртвым» владельцем. Release идемпотентен: если владельца уже нет,
// возвращается 200 с released:false.
package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"ollama-loadbalancer/internal/balancer"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

type modelOwnershipRequest struct {
	Action    string `json:"action"`
	BackendID string `json:"backendId"`
	Model     string `json:"model"`
	ChatKey   string `json:"chatKey,omitempty"`
	// Options — load-поля для action=shape (как в inference-запросе владельца).
	Options json.RawMessage `json:"options,omitempty"`
}

// activeOwnershipChatR910 ищет активную сессию чата на конкретной копии и
// возвращает идентичность именно этой сессии. Чат не может стать владельцем
// копии, на которой его нет: иначе ключ не совпадёт с будущими запросами.
func activeOwnershipChatR910(
	sessions []types.Session,
	backendID, modelName, chatKey string,
) (balancer.ChatIdentityR910, bool) {
	for _, s := range sessions {
		if s.ChatKey == "" || s.ChatKey != chatKey {
			continue
		}
		if s.BackendID != backendID || s.Model != modelName {
			continue
		}
		return balancer.ChatIdentityR910{
			ID:     s.ChatID,
			Key:    s.ChatKey,
			Source: s.ChatSource,
		}, true
	}
	return balancer.ChatIdentityR910{}, false
}

// handleModelOwnership — POST /api/v1/model-ownership.
//
// Тело:
//
//	{"action":"assign","backendId":"A10-126","model":"qwen","chatKey":"conv:..."}
//	{"action":"release","backendId":"A10-126","model":"qwen"}
//	{"action":"shape","backendId":"A10-126","model":"qwen","options":{"num_batch":1024}}
//
// Ручка защищена AuthMiddleware и предназначена для Monitor; тексты промптов
// и секреты в ответ/лог не попадают.
func (s *Server) handleModelOwnership(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{
			"error": "method not allowed",
		})
		return
	}
	if s.proxy == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "proxy is not ready",
		})
		return
	}

	var req modelOwnershipRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":   "invalid request body",
			"message": err.Error(),
		})
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	backendID := strings.TrimSpace(req.BackendID)
	modelName := strings.TrimSpace(req.Model)
	if action == "" || backendID == "" || modelName == "" {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":   "missing required fields",
			"message": "action, backendId and model are required",
		})
		return
	}

	switch action {
	case "assign":
		chatKey := strings.TrimSpace(req.ChatKey)
		if chatKey == "" {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{
				"error":   "missing chatKey",
				"message": "assign requires chatKey of an active session",
			})
			return
		}
		// R1109: shared-копией управляет оператор через профиль; чат не
		// назначается её владельцем. Пусть API скажет это явно, а не 500.
		if s.proxy.EffectiveOwnershipModeR1109(backendID, modelName) == "shared" {
			s.writeJSON(w, http.StatusConflict, map[string]string{
				"error":   "shared_copy_operator_only",
				"message": "model copy uses a shared slot plan; change the profile as operator instead of assigning a chat owner",
			})
			return
		}
		chat, ok := activeOwnershipChatR910(
			s.proxy.GetSessionSnapshotsR910(), backendID, modelName, chatKey)
		if !ok {
			s.writeJSON(w, http.StatusConflict, map[string]string{
				"error":   "chat_not_active",
				"message": "chat is not active on this backend+model; refresh Monitor and try again",
			})
			return
		}
		if !s.proxy.AssignModelOwnershipR910(backendID, modelName, chat) {
			s.writeJSON(w, http.StatusInternalServerError, map[string]string{
				"error": "ownership assignment failed",
			})
			return
		}
		if lg := logger.Get(); lg != nil {
			lg.Infow("R910: model owner assigned from Monitor",
				"backend", backendID, "model", modelName,
				"chat_id", chat.ID, "chat_key", chat.Key, "chat_source", chat.Source)
		}
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":     "ok",
			"action":     "assign",
			"backendId":  backendID,
			"model":      modelName,
			"chatId":     chat.ID,
			"chatKey":    chat.Key,
			"chatSource": chat.Source,
		})

	case "release":
		released := s.proxy.ReleaseModelOwnershipR910(backendID, modelName)
		if lg := logger.Get(); lg != nil {
			lg.Infow("R910: model owner released from Monitor",
				"backend", backendID, "model", modelName, "released", released)
		}
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":    "ok",
			"action":    "release",
			"backendId": backendID,
			"model":     modelName,
			"released":  released,
		})

	case "shape":
		if len(req.Options) == 0 || string(req.Options) == "null" {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{
				"error":   "missing options",
				"message": "shape requires load fields in options (e.g. num_batch, num_gpu, kv_cache_type, flash_attn, use_mmap, advanced)",
			})
			return
		}
		if _, ok := s.proxy.ModelOwnershipR910(backendID, modelName); !ok {
			s.writeJSON(w, http.StatusConflict, map[string]string{
				"error":   "no_owner",
				"message": "model has no owner; assign an owner before changing shape",
			})
			return
		}
		// shape-путь синхронный: reload может идти минуты. Снимаем серверный
		// WriteTimeout, иначе успешный ответ оборвётся на 60 с.
		extendWriteDeadline(w)
		shapeBody := append([]byte(`{"options":`), req.Options...)
		shapeBody = append(shapeBody, '}')
		handled := s.proxy.ApplyOwnerShapeFromMonitorR910(w, r, backendID, modelName, shapeBody)
		if handled {
			return
		}
		if lg := logger.Get(); lg != nil {
			lg.Infow("R910: owner shape request handled from Monitor",
				"backend", backendID, "model", modelName)
		}
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":    "ok",
			"action":    "shape",
			"backendId": backendID,
			"model":     modelName,
		})

	default:
		s.writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":   "invalid action",
			"message": "supported actions: assign, release, shape",
		})
	}
}
