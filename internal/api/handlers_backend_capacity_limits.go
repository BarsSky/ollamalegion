package api

// handlers_backend_capacity_limits.go — persisted operator capacity limits.
//
// The backend record is rebuilt by agent registration/heartbeat and the
// bundled config.json is read-only. Without a sidecar an explicit operator
// limit survives only until the next image update / registration and silently
// falls back to the node's n_parallel (often 1), even when several loaded
// models provide more slots. Restore + periodic reapply mirrors the R1049
// assistant-policy pattern.

import (
	"strings"
	"time"

	"ollama-loadbalancer/internal/runtimeoverrides"
	"ollama-loadbalancer/pkg/logger"
)

// restoreBackendCapacityLimits loads the sidecar and applies it to current
// backends. It also starts the reapply loop when the server has a stop channel.
func (s *Server) restoreBackendCapacityLimits() {
	store, ok := s.overridesStore.(BackendCapacityLimitStore)
	if !ok || store == nil {
		return
	}
	if s.stopCh != nil {
		s.backendCapacityLimitLoopOnce.Do(func() {
			go s.reapplyBackendCapacityLimitsLoop()
		})
	}
	records, exists, err := store.LoadBackendCapacityLimits()
	if err != nil {
		logger.Get().Warnw("capacity limits: не удалось прочитать capacity-limits.json", "error", err)
		return
	}
	if !exists || len(records) == 0 {
		return
	}
	s.backendCapacityLimitMu.Lock()
	s.backendCapacityLimitMap = records
	s.backendCapacityLimitMu.Unlock()
	logger.Get().Infow("capacity limits: операторские лимиты восстановлены", "records", len(records))
	s.reapplyBackendCapacityLimitsOnce()
}

func (s *Server) reapplyBackendCapacityLimitsLoop() {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.reapplyBackendCapacityLimitsOnce()
		}
	}
}

// reapplyBackendCapacityLimitsOnce restores operator limits on backends whose
// record was rebuilt by re-registration/heartbeat. It only touches backends
// with a persisted operator decision.
func (s *Server) reapplyBackendCapacityLimitsOnce() int {
	s.backendCapacityLimitMu.Lock()
	snapshot := make(map[string]runtimeoverrides.BackendCapacityLimitRecord, len(s.backendCapacityLimitMap))
	for id, rec := range s.backendCapacityLimitMap {
		snapshot[id] = rec
	}
	s.backendCapacityLimitMu.Unlock()
	if len(snapshot) == 0 || s.proxy == nil {
		return 0
	}
	restored := 0
	for _, b := range s.proxy.GetAllBackends() {
		rec, ok := snapshot[b.ID]
		if !ok {
			continue
		}
		cur, ok := s.proxy.GetBackendSnapshot(b.ID)
		if ok && cur != nil &&
			cur.RuntimeMaxConcurrentRequests == rec.MaxConcurrentRequests &&
			cur.RuntimeMaxModels == rec.MaxModels &&
			cur.RuntimeCapacityOperatorSet &&
			!cur.RuntimeCapacityFromNode {
			continue
		}
		if err := s.proxy.UpdateBackendLimits(b.ID, rec.MaxModels, rec.MaxConcurrentRequests); err == nil {
			restored++
		}
	}
	return restored
}

// saveBackendCapacityLimit persists one operator decision. It returns
// (persisted, warning) analogous to the runtime-policy handler.
func (s *Server) saveBackendCapacityLimit(backendID string, rec runtimeoverrides.BackendCapacityLimitRecord) (bool, string) {
	s.backendCapacityLimitMu.Lock()
	if s.backendCapacityLimitMap == nil {
		s.backendCapacityLimitMap = map[string]runtimeoverrides.BackendCapacityLimitRecord{}
	}
	s.backendCapacityLimitMap[backendID] = rec
	snapshot := make(map[string]runtimeoverrides.BackendCapacityLimitRecord, len(s.backendCapacityLimitMap))
	for id, v := range s.backendCapacityLimitMap {
		snapshot[id] = v
	}
	s.backendCapacityLimitMu.Unlock()

	store, ok := s.overridesStore.(BackendCapacityLimitStore)
	if !ok || store == nil {
		return false, "runtime overrides store unavailable (limit applies in memory only)"
	}
	if err := store.SaveBackendCapacityLimits(snapshot); err != nil {
		logger.Get().Warnw("capacity limits: не удалось сохранить capacity-limits.json", "backend", backendID, "error", err)
		return false, strings.TrimSpace(err.Error())
	}
	return true, ""
}
