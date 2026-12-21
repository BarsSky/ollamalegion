package runtimeoverrides

// backend_assistant_policy.go — R1049: persistent per-backend strict-assistant
// policy. Sidecar (like roles/disabled) survives agent re-registration and
// read-only config.json.

import (
	"encoding/json"
	"os"
	"path/filepath"

	"ollama-loadbalancer/pkg/types"
)

const BackendAssistantPolicyFileNameR1049 = "assistant-policy.json"

// BackendAssistantPolicyRecord — операторское решение для одного бэкенда.
// R1061 extends the legacy assistant record with R776/client-guidance fields;
// old files without them remain valid.
type BackendAssistantPolicyRecord struct {
	Mode           string                     `json:"mode,omitempty"` // off | strict
	ToolLoopGuard  *types.ToolLoopGuardPolicy `json:"toolLoopGuard,omitempty"`
	ClientGuidance string                     `json:"clientGuidance,omitempty"` // on | off
	UpdatedAt      string                     `json:"updatedAt,omitempty"`
	UpdatedBy      string                     `json:"updatedBy,omitempty"`
}

func (s *Store) backendAssistantPolicyPathR1049() string {
	return filepath.Join(s.dataDir, DirName, BackendAssistantPolicyFileNameR1049)
}

func (s *Store) LoadBackendAssistantPoliciesR1049() (map[string]BackendAssistantPolicyRecord, bool, error) {
	if s == nil || !s.IsEnabled() {
		return nil, false, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	data, err := os.ReadFile(s.backendAssistantPolicyPathR1049())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	out := map[string]BackendAssistantPolicyRecord{}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, false, err
	}
	return out, true, nil
}

func (s *Store) SaveBackendAssistantPoliciesR1049(records map[string]BackendAssistantPolicyRecord) error {
	if s == nil || !s.IsEnabled() {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Join(s.dataDir, DirName), 0o755); err != nil {
		return err
	}
	if records == nil {
		records = map[string]BackendAssistantPolicyRecord{}
	}
	data, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	path := s.backendAssistantPolicyPathR1049()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
