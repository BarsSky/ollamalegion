// backend_bindings_history.go — R928: история применений связок «мастер ↔ доноры».
//
// Контракт:
//
//	GET /api/v1/backends/bindings/history?limit=20
//	  -> {"entries":[...], "available":true, "limit":20}
//
// Журнал — append-only JSONL рядом с backend-bindings.json; запись появляется
// только после реального применения (dryRun и rejected ничего не пишут).
package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
)

// BackendBindingsJournalStore — необязательная часть хранилища: старые
// реализации BackendBindingsStore продолжают работать без журнала.
type BackendBindingsJournalStore interface {
	LoadBackendBindingsJournal(limit int) ([]json.RawMessage, error)
	AppendBackendBindingsJournal(line []byte) error
}

type bindingHistoryMasterR928 struct {
	MasterID string   `json:"masterId"`
	DonorIDs []string `json:"donorIds,omitempty"`
	Servers  []string `json:"servers,omitempty"`
	Degraded bool     `json:"degraded,omitempty"`
	Reason   string   `json:"reason,omitempty"`
}

type bindingHistoryEntryR928 struct {
	At       string                     `json:"at"`
	Actor    string                     `json:"actor,omitempty"`
	Status   string                     `json:"status"`
	Bindings map[string][]string        `json:"bindings,omitempty"`
	Masters  []bindingHistoryMasterR928 `json:"masters,omitempty"`
	Deferred []map[string]any           `json:"deferred,omitempty"`
	Degraded bool                       `json:"degraded,omitempty"`
}

const (
	bindingsHistoryDefaultLimitR928 = 20
	bindingsHistoryMaxLimitR928     = 200
)

func (s *Server) handleBackendBindingsHistoryR928(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	limit := bindingsHistoryDefaultLimitR928
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > bindingsHistoryMaxLimitR928 {
		limit = bindingsHistoryMaxLimitR928
	}
	store, ok := s.overridesStore.(BackendBindingsJournalStore)
	if !ok || store == nil || s.overridesStore == nil || !s.overridesStore.IsEnabled() {
		s.writeJSON(w, http.StatusOK, map[string]any{
			"entries":   []json.RawMessage{},
			"available": false,
			"limit":     limit,
		})
		return
	}
	entries, err := store.LoadBackendBindingsJournal(limit)
	if err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error":  "failed to read bindings history",
			"detail": err.Error(),
		})
		return
	}
	if entries == nil {
		entries = []json.RawMessage{}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"entries":   entries,
		"available": true,
		"limit":     limit,
	})
}

// appendBindingsHistoryR928 — записать одно успешное применение.
func (s *Server) appendBindingsHistoryR928(r *http.Request, bindings map[string][]string,
	masters []bindingHistoryMasterR928, deferred []map[string]any) error {
	store, ok := s.overridesStore.(BackendBindingsJournalStore)
	if !ok || store == nil || s.overridesStore == nil || !s.overridesStore.IsEnabled() {
		return nil
	}
	entry := bindingHistoryEntryR928{
		At:       time.Now().UTC().Format(time.RFC3339),
		Actor:    requestActorLabel(r),
		Status:   "applied",
		Bindings: bindings,
		Masters:  masters,
		Deferred: deferred,
	}
	for _, m := range masters {
		if m.Degraded {
			entry.Degraded = true
			break
		}
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	if err := store.AppendBackendBindingsJournal(raw); err != nil {
		logger.Get().Warnw(i18n.T("api.backend_bindings.journal_save_failed"),
			"error", err)
		return err
	}
	return nil
}
