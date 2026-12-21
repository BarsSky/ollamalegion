// loop_session_key_r1064.go — explicit session scope for loop-guard state.
//
// The balancer already computes the conversation session identity
// (resolveInferenceKeysR378). R1064 forwards it to the worker in
// X-Session-ID; R776 keys its state by (model, session key). Direct worker
// callers without the header keep the historical model-only fallback.
package main

import (
	"net/http"
	"strings"
)

func loopSessionKeyForRequestR1064(r *http.Request) string {
	if r == nil {
		return ""
	}
	return strings.TrimSpace(r.Header.Get("X-Session-ID"))
}
