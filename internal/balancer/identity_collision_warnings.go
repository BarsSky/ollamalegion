// identity_collision_warnings.go — R1218: expose collision-prone client
// identity in diagnostics without guessing an agent or changing routing.
//
// Cline currently does not send X-Session-ID/X-Client-ID by default. Two
// instances on one machine therefore share a client fingerprint and are
// separated only by conversation fingerprint. That is a documented
// best-effort fallback, not strict isolation. Diagnostics should say so when
// the recent request ring actually shows this situation, instead of making
// an operator infer it from session rows.

package balancer

import "sort"

// ModelIdentityCollisionWarningR1218 is one fingerprint shared by multiple
// conversations without an explicit client identity.
type ModelIdentityCollisionWarningR1218 struct {
	ClientFingerprint string   `json:"client_fingerprint,omitempty"`
	ClientNames       []string `json:"client_names,omitempty"`
	DistinctChats     int      `json:"distinct_chats"`
	DistinctSessions  int      `json:"distinct_sessions"`
	Requests          int      `json:"requests"`
	Message           string   `json:"message"`
}

// ModelIdentityCollisionWarningsR1218 derives warnings from the recent-request
// ring. It is read-only and never feeds routing. A warning appears only when
// the same non-empty client fingerprint has recent requests from at least two
// different conversations and none of them carried an explicit X-Client-ID.
func ModelIdentityCollisionWarningsR1218(limit int) []ModelIdentityCollisionWarningR1218 {
	if limit <= 0 {
		limit = modelRequestDiagRingCapR910
	}
	recent := ModelRequestDiagnosticsR910(limit)
	type group struct {
		names    map[string]bool
		chats    map[string]bool
		sessions map[string]bool
		requests int
	}
	groups := make(map[string]*group)
	for _, d := range recent {
		id := d.Identity
		fp := id.ClientFingerprint
		if fp == "" {
			continue
		}
		g := groups[fp]
		if g == nil {
			g = &group{
				names:    make(map[string]bool, 2),
				chats:    make(map[string]bool, 2),
				sessions: make(map[string]bool, 2),
			}
			groups[fp] = g
		}
		g.requests++
		if id.XClientIDPresent {
			continue
		}
		if name := id.ClientName; name != "" {
			g.names[name] = true
		}
		chat := id.ChatKey
		if chat == "" {
			chat = id.ChatID
		}
		if chat == "" {
			chat = id.SessionKey
		}
		if chat != "" {
			g.chats[chat] = true
		}
		if id.SessionKey != "" {
			g.sessions[id.SessionKey] = true
		}
	}

	fps := make([]string, 0, len(groups))
	for fp, g := range groups {
		if len(g.chats) < 2 {
			continue
		}
		fps = append(fps, fp)
	}
	sort.Strings(fps)
	out := make([]ModelIdentityCollisionWarningR1218, 0, len(fps))
	for _, fp := range fps {
		g := groups[fp]
		names := make([]string, 0, len(g.names))
		for name := range g.names {
			names = append(names, name)
		}
		sort.Strings(names)
		out = append(out, ModelIdentityCollisionWarningR1218{
			ClientFingerprint: fp,
			ClientNames:       names,
			DistinctChats:     len(g.chats),
			DistinctSessions:  len(g.sessions),
			Requests:          g.requests,
			Message: "multiple conversations share this client fingerprint without X-Client-ID; " +
				"isolation is conversation-fingerprint best-effort. Configure a per-instance " +
				"X-Client-ID/X-Tab-ID for strict isolation.",
		})
	}
	return out
}
