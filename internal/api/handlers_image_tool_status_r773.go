// handlers_image_tool_status_r773.go — R773 (2026-11-26): «объявлен ли бы
// инструмент generate_image вот этому запросу и готов ли гейт».
//
// Один GET отвечает на вопрос, который до этого решался чтением исходников и
// логов: включён ли инструмент, какой режим инъекции действует, прошёл ли гейт
// (здоровый image_cpp + модель, которую можно генерать) и был бы инструмент
// объявлен запросу с заданным числом tools[]. См. balancer.ImageToolStatusR773.
package api

import (
	"net/http"
	"strconv"
	"strings"
)

// handleImageToolStatusR773 — GET /api/v1/image/tool/status?hasTools=N.
func (s *Server) handleImageToolStatusR773(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	clientTools := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("hasTools")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			clientTools = n
		}
	}
	if s.proxy == nil {
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"enabled": false, "wouldInject": false,
			"gate": map[string]interface{}{"ready": false, "reason": "proxy_unavailable"},
		})
		return
	}
	s.writeJSON(w, http.StatusOK, s.proxy.ImageToolStatusR773(r.Context(), clientTools))
}
