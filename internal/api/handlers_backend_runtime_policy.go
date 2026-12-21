package api

// handlers_backend_runtime_policy.go — R1061: unified per-backend runtime
// policy API (assistant + R776 tool-loop guard + R455-R457 client guidance).

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"ollama-loadbalancer/internal/runtimeoverrides"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// backendRuntimePolicy — GET/PUT/POST/DELETE
// /api/v1/backends/{id}/runtime-policy.
func (s *Server) backendRuntimePolicy(w http.ResponseWriter, r *http.Request, backendID string) {
	if s.proxy == nil || s.proxy.GetBackend(backendID) == nil {
		http.Error(w, `{"error":"backend not found"}`, http.StatusNotFound)
		return
	}
	switch r.Method {
	case http.MethodGet:
		info := s.proxy.RuntimePolicySnapshotR1061(backendID)
		if info == nil {
			http.Error(w, `{"error":"backend not found"}`, http.StatusNotFound)
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"backend":       backendID,
			"runtimePolicy": info,
			"assistant":     s.assistantInfoForBackendR1049(backendID),
		})
		return
	case http.MethodPut, http.MethodPost:
		var req types.RuntimePolicy
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":"invalid json"}`, http.StatusBadRequest)
			return
		}
		current := s.proxy.RuntimePolicySnapshotR1061(backendID)
		assistant := strings.ToLower(strings.TrimSpace(req.AssistantPolicy))
		if assistant == "" && current != nil {
			assistant = current.Policy.AssistantPolicy
		}
		if assistant == "" {
			assistant = types.AssistantPolicyOff
		}
		if assistant != types.AssistantPolicyOff && assistant != types.AssistantPolicyStrict {
			http.Error(w, `{"error":"unknown assistantPolicy (use off|strict)"}`, http.StatusBadRequest)
			return
		}
		policy := types.RuntimePolicy{
			Version:         types.RuntimePolicyVersion,
			AssistantPolicy: assistant,
		}
		if req.ToolLoopGuard != nil {
			g := *req.ToolLoopGuard
			mode := types.NormalizeToolLoopGuardMode(g.Mode)
			if strings.TrimSpace(g.Mode) == "" {
				mode = types.ToolLoopGuardModeOn
			}
			if mode == "" {
				http.Error(w, `{"error":"unknown toolLoopGuard.mode (use on|shadow|off)"}`, http.StatusBadRequest)
				return
			}
			if g.Limit != nil {
				if *g.Limit < 1 || *g.Limit > 50 {
					http.Error(w, `{"error":"toolLoopGuard.limit must be 1..50"}`, http.StatusBadRequest)
					return
				}
				n := *g.Limit
				g.Limit = &n
			}
			g.Mode = mode
			policy.ToolLoopGuard = &g
		}
		if strings.TrimSpace(req.ClientGuidance) != "" {
			mode := types.NormalizeClientGuidanceMode(req.ClientGuidance)
			if mode == "" {
				http.Error(w, `{"error":"unknown clientGuidance (use on|off or omit)"}`, http.StatusBadRequest)
				return
			}
			policy.ClientGuidance = mode
		}
		now := time.Now().UTC()
		if !s.proxy.SetBackendRuntimePolicyR1061(backendID, policy, now, "admin") {
			http.Error(w, `{"error":"failed to set runtime policy"}`, http.StatusInternalServerError)
			return
		}
		rec := runtimeoverrides.BackendAssistantPolicyRecord{
			Mode:           policy.AssistantPolicy,
			ToolLoopGuard:  policy.ToolLoopGuard,
			ClientGuidance: policy.ClientGuidance,
			UpdatedAt:      now.Format(time.RFC3339),
			UpdatedBy:      "admin",
		}
		persisted, warning := s.saveBackendRuntimePolicyR1061(backendID, rec)
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"backend":       backendID,
			"runtimePolicy": s.proxy.RuntimePolicySnapshotR1061(backendID),
			"persisted":     persisted,
			"warning":       warning,
		})
		return
	case http.MethodDelete:
		if !s.proxy.SetBackendRuntimePolicyR1061(backendID, types.RuntimePolicy{
			Version:         types.RuntimePolicyVersion,
			AssistantPolicy: types.AssistantPolicyOff,
		}, time.Time{}, "") {
			http.Error(w, `{"error":"failed to reset runtime policy"}`, http.StatusInternalServerError)
			return
		}
		s.backendAssistantPolicyMu.Lock()
		delete(s.backendAssistantPolicyMap, backendID)
		snapshot := make(map[string]runtimeoverrides.BackendAssistantPolicyRecord, len(s.backendAssistantPolicyMap))
		for id, v := range s.backendAssistantPolicyMap {
			snapshot[id] = v
		}
		s.backendAssistantPolicyMu.Unlock()
		persisted, warning := s.saveBackendRuntimePolicyMapR1061(snapshot)
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"backend":       backendID,
			"runtimePolicy": s.proxy.RuntimePolicySnapshotR1061(backendID),
			"persisted":     persisted,
			"warning":       warning,
		})
		return
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) saveBackendRuntimePolicyR1061(backendID string, rec runtimeoverrides.BackendAssistantPolicyRecord) (bool, string) {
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
	return s.saveBackendRuntimePolicyMapR1061(snapshot)
}

func (s *Server) saveBackendRuntimePolicyMapR1061(snapshot map[string]runtimeoverrides.BackendAssistantPolicyRecord) (bool, string) {
	if store, ok := s.overridesStore.(BackendAssistantPolicyStore); ok && store != nil {
		if err := store.SaveBackendAssistantPoliciesR1049(snapshot); err != nil {
			logger.Get().Warnw("R1061: не удалось сохранить runtime policy",
				"error", err)
			return false, err.Error()
		}
		return true, ""
	}
	return false, "runtime overrides store unavailable"
}
