package balancer

import (
	"context"
	"net/http"
	"sync"
)

// requestIdentityR1218 is the per-request, immutable in-flight identity.
//
// Before R1218 the handler resolved a session ID, copied it into the
// X-Session-ID request header for the worker, and proxyRequest resolved it
// again. getSessionIDWithModel treats X-Session-ID as a client header and
// appends "::model::endpoint" again. That produced two session IDs for one
// request (and therefore ghost/clone rows in the monitor).
//
// The holder is created once at ingress and stored in the request context.
// getSessionIDWithModel returns the stored ID on every later call; downstream
// code must not derive it again.
type requestIdentityR1218 struct {
	mu        sync.RWMutex
	sessionID string
}

type requestIdentityKeyR1218 struct{}

func withRequestIdentityR1218(r *http.Request) *http.Request {
	if r == nil || r.Context().Value(requestIdentityKeyR1218{}) != nil {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), requestIdentityKeyR1218{}, &requestIdentityR1218{}))
}

func requestIdentityR1218FromRequest(r *http.Request) *requestIdentityR1218 {
	if r == nil {
		return nil
	}
	if v := r.Context().Value(requestIdentityKeyR1218{}); v != nil {
		if h, ok := v.(*requestIdentityR1218); ok {
			return h
		}
	}
	return nil
}

func requestIdentitySessionIDR1218(r *http.Request) string {
	h := requestIdentityR1218FromRequest(r)
	if h == nil {
		return ""
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.sessionID
}

func setRequestIdentitySessionIDR1218(r *http.Request, id string) {
	h := requestIdentityR1218FromRequest(r)
	if h == nil || id == "" {
		return
	}
	h.mu.Lock()
	if h.sessionID == "" {
		h.sessionID = id
	}
	h.mu.Unlock()
}

// withResolvedInferenceIdentityR1218 attaches the already-resolved identity to
// a handler request that did not enter through serveHTTP (for example direct
// handler tests or LlamaCppRouter entry points).
func withResolvedInferenceIdentityR1218(r *http.Request, id inferenceKeysR378) *http.Request {
	r = withRequestIdentityR1218(r)
	if id.SessionID != "" {
		setRequestIdentitySessionIDR1218(r, id.SessionID)
	}
	return r
}
