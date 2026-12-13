// turn_client_r899.go — R899: клиентская метка хода для WebUI-истории.
//
// Зачем. В истории ходов оператору нужно видеть не только модель, но и от
// какого клиента пришёл запрос и как долго непрерывно шла сессия. Токены и
// тело запроса не сохраняем: только IP (без порта) и User-Agent, обрезанный
// до 160 символов. X-Forwarded-For учитывается, потому что WebUI/балансер
// ходят через прокси.
package main

import (
	"net"
	"net/http"
	"strings"
)

func clientIPR899(r *http.Request) string {
	if r == nil {
		return ""
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if i := strings.IndexByte(xff, ','); i >= 0 {
			xff = strings.TrimSpace(xff[:i])
		}
		if xff != "" {
			return xff
		}
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func clientUAR899(r *http.Request) string {
	if r == nil {
		return ""
	}
	ua := strings.TrimSpace(r.UserAgent())
	ua = strings.ReplaceAll(ua, "\n", " ")
	ua = strings.ReplaceAll(ua, "\r", " ")
	if len(ua) > 160 {
		ua = ua[:160]
	}
	return ua
}
