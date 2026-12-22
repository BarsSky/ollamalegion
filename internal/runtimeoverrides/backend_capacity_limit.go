package runtimeoverrides

// backend_capacity_limit.go — persisted operator capacity limit per backend.
//
// The backend record is rebuilt by agent registration/heartbeat and the
// bundled config.json is read-only. A capacity limit entered in WebUI must
// therefore live in the same writable runtime-overrides sidecar as roles,
// disabled state and assistant policy. Otherwise an image update or backend
// re-registration silently resets it to the node's n_parallel (often 1), even
// when several loaded models provide more slots.
//
// Presence of a record means the operator explicitly chose a value; a record
// with maxConcurrentRequests=0 means "auto by loaded model slots" and must not
// be overwritten by a node heartbeat.

import (
	"encoding/json"
	"os"
	"path/filepath"
)

const BackendCapacityLimitsFileName = "capacity-limits.json"

// BackendCapacityLimitRecord — operator decision for one backend.
type BackendCapacityLimitRecord struct {
	// MaxConcurrentRequests is the backend-wide admission cap. 0 = auto by
	// loaded model slots; >0 is an explicit operator upper bound.
	MaxConcurrentRequests int    `json:"maxConcurrentRequests"`
	MaxModels             int    `json:"maxModels,omitempty"`
	UpdatedAt             string `json:"updatedAt,omitempty"`
	UpdatedBy             string `json:"updatedBy,omitempty"`
}

func (s *Store) backendCapacityLimitsPath() string {
	return filepath.Join(s.dataDir, DirName, BackendCapacityLimitsFileName)
}

// LoadBackendCapacityLimits reads the sidecar. Contract matches the other
// sidecars: (records, true, nil) when the file exists; (nil, false, nil) when
// absent; error on I/O or malformed JSON.
func (s *Store) LoadBackendCapacityLimits() (map[string]BackendCapacityLimitRecord, bool, error) {
	if s == nil || !s.IsEnabled() {
		return nil, false, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	data, err := os.ReadFile(s.backendCapacityLimitsPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	out := map[string]BackendCapacityLimitRecord{}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// SaveBackendCapacityLimits writes the sidecar atomically (tmp + rename).
func (s *Store) SaveBackendCapacityLimits(records map[string]BackendCapacityLimitRecord) error {
	if s == nil || !s.IsEnabled() {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Join(s.dataDir, DirName), 0o755); err != nil {
		return err
	}
	if records == nil {
		records = map[string]BackendCapacityLimitRecord{}
	}
	data, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	path := s.backendCapacityLimitsPath()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
