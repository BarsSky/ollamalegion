// measurement_results.go — R1250: server-side history of measurements run from
// the WebUI Tests page.
//
// The measurement itself runs in the browser because it must use the same
// public inference surface as real Cline/OpenWebUI clients. The browser posts
// the finished result here; diagnostics summary and ZIP archive include it.
// This is an admin-only, bounded, observational store: it never drives routing
// or model state.

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"ollama-loadbalancer/pkg/logger"
)

const (
	measurementResultsCapR1250       = 100
	measurementResultsDiagLimitR1250 = 20
	measurementBodyLimitR1250        = 256 << 10
	measurementChecksLimitR1250      = 100
)

var measurementKindReR1250 = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type measurementCheckR1250 struct {
	Name     string `json:"name"`
	OK       bool   `json:"ok"`
	Severity string `json:"severity,omitempty"` // "error" (default) or "warn"
	Detail   string `json:"detail,omitempty"`
}

type measurementResultR1250 struct {
	ID         string                  `json:"id"`
	Kind       string                  `json:"kind"`
	Title      string                  `json:"title,omitempty"`
	Status     string                  `json:"status"`
	Pass       *bool                   `json:"pass,omitempty"`
	StartedAt  string                  `json:"startedAt,omitempty"`
	FinishedAt string                  `json:"finishedAt,omitempty"`
	DurationMs int64                   `json:"durationMs,omitempty"`
	Summary    string                  `json:"summary,omitempty"`
	Parameters map[string]interface{}  `json:"parameters,omitempty"`
	Metrics    map[string]interface{}  `json:"metrics,omitempty"`
	Checks     []measurementCheckR1250 `json:"checks,omitempty"`
	Details    map[string]interface{}  `json:"details,omitempty"`
}

type measurementStoreR1250 struct {
	mu      sync.Mutex
	nextSeq uint64
	items   []measurementResultR1250
}

func (s *Server) measurementStore() *measurementStoreR1250 {
	if s == nil {
		return nil
	}
	s.measurementResultsOnce.Do(func() {
		s.measurementResults = &measurementStoreR1250{
			items: make([]measurementResultR1250, 0, measurementResultsCapR1250),
		}
	})
	return s.measurementResults
}

func (st *measurementStoreR1250) add(rec measurementResultR1250) measurementResultR1250 {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.nextSeq++
	rec.ID = fmt.Sprintf("m-%d", st.nextSeq)
	st.items = append(st.items, rec)
	if len(st.items) > measurementResultsCapR1250 {
		st.items = st.items[len(st.items)-measurementResultsCapR1250:]
	}
	return rec
}

func (st *measurementStoreR1250) list(limit int) []measurementResultR1250 {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	n := len(st.items)
	if limit <= 0 || limit > n {
		limit = n
	}
	if limit == 0 {
		return []measurementResultR1250{}
	}
	out := make([]measurementResultR1250, 0, limit)
	for i := n - 1; i >= n-limit; i-- {
		out = append(out, st.items[i])
	}
	return out
}

func (s *Server) measurementResultsForDiagR1250(limit int) []measurementResultR1250 {
	st := s.measurementStore()
	if st == nil {
		return nil
	}
	return st.list(limit)
}

// handleMeasurementResultsR1250 — GET /api/v1/tests/results,
// POST /api/v1/tests/results.
func (s *Server) handleMeasurementResultsR1250(w http.ResponseWriter, r *http.Request) {
	st := s.measurementStore()
	if st == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]interface{}{
			"success": false, "error": "measurement store unavailable",
		})
		return
	}
	switch r.Method {
	case http.MethodGet:
		limit := measurementResultsDiagLimitR1250
		if raw := strings.TrimSpace(r.URL.Query().Get("all")); raw == "1" || raw == "true" {
			limit = 0
		}
		items := st.list(limit)
		if items == nil {
			items = []measurementResultR1250{}
		}
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": true,
			"count":   len(items),
			"results": items,
		})
	case http.MethodPost:
		// With auth disabled the WebUI is open, so the local measurement
		// endpoint is open too. With auth enabled, only an admin may store.
		if s.authenticator != nil && s.authenticator.enabled && !requestIsAdmin(r, s.authSessions) {
			s.writeJSON(w, http.StatusForbidden, map[string]interface{}{
				"success": false, "error": "admin required",
			})
			return
		}
		var rec measurementResultR1250
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, measurementBodyLimitR1250))
		if err := dec.Decode(&rec); err != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"success": false, "error": "invalid measurement result: " + err.Error(),
			})
			return
		}
		rec.Kind = strings.TrimSpace(rec.Kind)
		rec.Status = strings.ToLower(strings.TrimSpace(rec.Status))
		if !measurementKindReR1250.MatchString(rec.Kind) {
			s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"success": false, "error": "kind must match [a-z0-9_-]{1,64}",
			})
			return
		}
		switch rec.Status {
		case "ok", "warn", "error":
		default:
			s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"success": false, "error": "status must be ok, warn or error",
			})
			return
		}
		if len(rec.Checks) > measurementChecksLimitR1250 {
			s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"success": false, "error": "too many checks",
			})
			return
		}
		stored := st.add(rec)
		logger.Get().Infow("measurement result stored",
			"id", stored.ID, "kind", stored.Kind, "status", stored.Status)
		s.writeJSON(w, http.StatusCreated, map[string]interface{}{
			"success": true, "result": stored,
		})
	default:
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]interface{}{
			"success": false, "error": "GET or POST only",
		})
	}
}
