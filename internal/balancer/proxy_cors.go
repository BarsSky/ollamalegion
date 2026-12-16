package balancer

import "net/http"

// applyCORSHeaders выставляет CORS-заголовки для всех ответов (нужно для
// OpenWebUI и других браузерных клиентов) и обрабатывает preflight OPTIONS.
// Возвращает true, если запрос уже обслужен и serveHTTP должен завершиться.
//
// Вынесено из proxy.go в R628, чтобы файл оставался ниже порога 1500 непустых
// строк; поведение не менялось.
func applyCORSHeaders(w http.ResponseWriter, r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Requested-With, Accept, Origin")
		w.Header().Set("Access-Control-Expose-Headers", "Content-Length, Content-Type")
		w.Header().Set("Access-Control-Max-Age", "86400")
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	return false
}
