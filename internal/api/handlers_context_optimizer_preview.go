package api

// handlers_context_optimizer_preview.go — admin-only dry-run предпросмотра
// оптимизатора контекста.
//
// POST /api/v1/context-optimizer/preview:
//   {"body": {... chat request ...}, "path"?, "client"?, "window"?, "sessionId"?,
//    "config"?}
//
// Ничего не меняет: план считается чистой функцией, сессия только читается,
// runtime-счётчики/аудит не пополняются, модель не вызывается, конфиг не
// сохраняется. Текст сообщений/сводки возвращается только этому admin-handler.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"ollama-loadbalancer/internal/balancer"
	"ollama-loadbalancer/internal/contextopt"
	"ollama-loadbalancer/internal/i18n"
)

type contextOptimizerPreviewRequest struct {
	Body      json.RawMessage    `json:"body"`
	Path      string             `json:"path"`
	Client    string             `json:"client"`
	Window    int                `json:"window"`
	SessionID string             `json:"sessionId"`
	Config    *contextopt.Config `json:"config,omitempty"`
}

func contextOptimizerPreviewBody(raw json.RawMessage) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, errPreviewBodyRequired
	}
	// Разрешаем и объект, и JSON-строку с телом (удобно вставлять из curl/буфера).
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, err
		}
		if strings.TrimSpace(s) == "" {
			return nil, errPreviewBodyRequired
		}
		return []byte(s), nil
	}
	return append([]byte(nil), trimmed...), nil
}

type previewBodyError string

func (e previewBodyError) Error() string { return string(e) }

const errPreviewBodyRequired previewBodyError = "preview body is required"

func (s *Server) contextOptimizerPreviewHandler(w http.ResponseWriter, r *http.Request) {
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
	var req contextOptimizerPreviewRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"error": i18n.T("api.context_optimizer.invalid_json", err),
		})
		return
	}
	body, err := contextOptimizerPreviewBody(req.Body)
	if err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"error": i18n.T("api.context_optimizer.preview_body_required"),
		})
		return
	}
	if req.Window < 0 {
		s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"error": "window must be >= 0",
		})
		return
	}
	cfg := store.Current()
	if req.Config != nil {
		cfg = req.Config.Clone()
		cfg.Normalize()
		if err := cfg.Validate(); err != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"error": err.Error(),
			})
			return
		}
	}
	window := req.Window
	if window <= 0 {
		window = cfg.Window
	}
	if window <= 0 {
		window = balancer.ExtractNumCtxFromBody(body)
	}
	if window < 0 {
		window = 0
	}
	preview, err := contextopt.BuildPreview(store, contextopt.PreviewInput{
		Config:    cfg,
		Window:    window,
		Path:      req.Path,
		Client:    req.Client,
		Body:      body,
		SessionID: req.SessionID,
	})
	if err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"error": err.Error(),
		})
		return
	}
	preview.Stage = store.Snapshot().Stage
	// Предпросмотр не должен попадать в аудит/статистику; это только чтение.
	s.writeJSON(w, http.StatusOK, preview)
}
