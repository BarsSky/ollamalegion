package api

import "net/http"

// handleThroughputSamplesR908 — R908.1: живые замеры prefill/decode в разрезе
// (backend, model, context) для калибровки потенциала.
//
// Эндпоинт только читает данные, которые уже собраны на горячем пути
// (throughput_ema.go). Он не меняет выбор бэкенда и не запускает измерений.
func (s *Server) handleThroughputSamplesR908(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.proxy == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "proxy not initialized",
		})
		return
	}
	samples := s.proxy.ThroughputSamplesR908()
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"samples": samples,
		"count":   len(samples),
	})
}
