package api

// handlers_backend_assistant.go — R1049: per-backend strict assistant policy.
//
// Operator switch only; recommendation is computed by balancer from R908
// potential + observed tool traffic. Policy is persisted in
// runtime-overrides/assistant-policy.json so agent heartbeat/re-registration
// cannot erase it.

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"time"

	"ollama-loadbalancer/internal/runtimeoverrides"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// restoreBackendAssistantPoliciesR1049 — поднять политику с диска и вернуть её
// в записи бэкендов (те же причины, что у ролей/disabled).
func (s *Server) restoreBackendAssistantPoliciesR1049() {
	store, ok := s.overridesStore.(BackendAssistantPolicyStore)
	if !ok || store == nil {
		return
	}
	// Петля должна работать и тогда, когда sidecar ещё пуст: политику могут
	// включить позже, а heartbeat/перерегистрация агента способны её затереть.
	if s.stopCh != nil {
		s.backendAssistantLoopOnce.Do(func() {
			go s.reapplyBackendAssistantPoliciesLoopR1049()
		})
	}
	records, exists, err := store.LoadBackendAssistantPoliciesR1049()
	if err != nil {
		logger.Get().Warnw("R1049: не удалось прочитать assistant-policy.json", "error", err)
		return
	}
	if !exists || len(records) == 0 {
		return
	}
	s.backendAssistantPolicyMu.Lock()
	s.backendAssistantPolicyMap = records
	s.backendAssistantPolicyMu.Unlock()
	logger.Get().Infow("R1049: политика строгого помощника восстановлена", "records", len(records))
	s.reapplyBackendAssistantPoliciesOnceR1049()
}

func (s *Server) reapplyBackendAssistantPoliciesLoopR1049() {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.reapplyBackendAssistantPoliciesOnceR1049()
		}
	}
}

func (s *Server) reapplyBackendAssistantPoliciesOnceR1049() int {
	s.backendAssistantPolicyMu.Lock()
	snapshot := make(map[string]runtimeoverrides.BackendAssistantPolicyRecord, len(s.backendAssistantPolicyMap))
	for id, rec := range s.backendAssistantPolicyMap {
		snapshot[id] = rec
	}
	s.backendAssistantPolicyMu.Unlock()
	if len(snapshot) == 0 || s.proxy == nil {
		return 0
	}
	restored := 0
	for _, b := range s.proxy.GetAllBackends() {
		rec, ok := snapshot[b.ID]
		if !ok {
			continue
		}
		at, _ := time.Parse(time.RFC3339, rec.UpdatedAt)
		policy := types.RuntimePolicy{
			Version:         types.RuntimePolicyVersion,
			AssistantPolicy: normalizedAssistantModeR1049(rec.Mode),
			ToolLoopGuard:   rec.ToolLoopGuard,
			ClientGuidance:  rec.ClientGuidance,
		}
		current := s.proxy.RuntimePolicySnapshotR1061(b.ID)
		currentAt := ""
		if current != nil {
			currentAt = current.UpdatedAt
		}
		if current != nil &&
			reflect.DeepEqual(current.Policy, policy) &&
			(rec.UpdatedAt == "" || currentAt == rec.UpdatedAt) {
			continue
		}
		if s.proxy.SetBackendRuntimePolicyR1061(b.ID, policy, at, rec.UpdatedBy) {
			restored++
		}
	}
	return restored
}

func normalizedAssistantModeR1049(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case types.AssistantPolicyStrict:
		return types.AssistantPolicyStrict
	default:
		return types.AssistantPolicyOff
	}
}

func (s *Server) assistantInfoForBackendR1049(backendID string) *types.AssistantInfo {
	if s == nil || s.proxy == nil {
		return nil
	}
	state := s.proxy.GetClusterState()
	for _, m := range state.Backends {
		if m.ID == backendID && m.Assistant != nil {
			return m.Assistant
		}
	}
	b := s.proxy.GetBackend(backendID)
	if b == nil {
		return nil
	}
	policy := normalizedAssistantModeR1049(b.AssistantPolicy)
	info := &types.AssistantInfo{Policy: policy}
	if b.AssistantPolicyAt != nil {
		info.UpdatedAt = b.AssistantPolicyAt.UTC().Format(time.RFC3339)
	}
	info.UpdatedBy = b.AssistantPolicyBy
	return info
}

// backendAssistantPolicy — GET/PUT/POST /api/v1/backends/{id}/assistant-policy.
func (s *Server) backendAssistantPolicy(w http.ResponseWriter, r *http.Request, backendID string) {
	if s.proxy == nil || s.proxy.GetBackend(backendID) == nil {
		http.Error(w, `{"error":"backend not found"}`, http.StatusNotFound)
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"backend":   backendID,
			"assistant": s.assistantInfoForBackendR1049(backendID),
		})
		return
	case http.MethodPut, http.MethodPost:
		var req struct {
			Mode string `json:"mode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":"invalid json"}`, http.StatusBadRequest)
			return
		}
		mode := strings.ToLower(strings.TrimSpace(req.Mode))
		if mode != types.AssistantPolicyOff && mode != types.AssistantPolicyStrict {
			http.Error(w, `{"error":"unknown mode (use off|strict)"}`, http.StatusBadRequest)
			return
		}
		now := time.Now().UTC()
		if !s.proxy.SetBackendAssistantPolicyR1049(backendID, mode, now, "admin") {
			http.Error(w, `{"error":"failed to set policy"}`, http.StatusInternalServerError)
			return
		}
		// Preserve R1061 guard/clientGuidance fields when the legacy assistant
		// endpoint changes only the strict-mode bit.
		s.backendAssistantPolicyMu.Lock()
		prev := s.backendAssistantPolicyMap[backendID]
		s.backendAssistantPolicyMu.Unlock()
		rec := runtimeoverrides.BackendAssistantPolicyRecord{
			Mode:           mode,
			ToolLoopGuard:  prev.ToolLoopGuard,
			ClientGuidance: prev.ClientGuidance,
			UpdatedAt:      now.Format(time.RFC3339),
			UpdatedBy:      "admin",
		}
		s.backendAssistantPolicyMu.Lock()
		if s.backendAssistantPolicyMap == nil {
			s.backendAssistantPolicyMap = map[string]runtimeoverrides.BackendAssistantPolicyRecord{}
		}
		s.backendAssistantPolicyMap[backendID] = rec
		snapshot := make(map[string]runtimeoverrides.BackendAssistantPolicyRecord, len(s.backendAssistantPolicyMap))
		for id, v := range s.backendAssistantPolicyMap {
			snapshot[id] = v
		}
		s.backendAssistantPolicyMu.Unlock()
		persisted := true
		warning := ""
		if store, ok := s.overridesStore.(BackendAssistantPolicyStore); ok && store != nil {
			if err := store.SaveBackendAssistantPoliciesR1049(snapshot); err != nil {
				persisted = false
				warning = err.Error()
				logger.Get().Warnw("R1049: не удалось сохранить assistant-policy.json",
					"backend", backendID, "error", err)
			}
		} else {
			persisted = false
			warning = "runtime overrides store unavailable"
		}
		logger.Get().Infow("R1049: политика строгого помощника изменена",
			"backend", backendID, "mode", mode)
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"backend":   backendID,
			"mode":      mode,
			"persisted": persisted,
			"warning":   warning,
			"assistant": s.assistantInfoForBackendR1049(backendID),
		})
		return
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}
