package balancer

import (
	"net/http"
	"strings"
)

// stampWorkerSessionHeaderR1064 forwards the balancer-issued conversation
// identity to the worker before any upstream request. R776 uses it as part of
// its loop-guard state scope. The response-header block in proxyRequest runs
// after the upstream call and therefore cannot provide this header.
func (p *Proxy) stampWorkerSessionHeaderR1064(r *http.Request, model string) {
	if p == nil || r == nil {
		return
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	sessionID := p.getSessionIDWithModel(r, p.getClientName(r), model)
	if strings.TrimSpace(sessionID) != "" {
		r.Header.Set("X-Session-ID", sessionID)
	}
}
