// profile_apply_history.go — R1224: keep model-profile apply outcomes next to
// load/unload history. The profiler apply path does not run through
// ModelManager.ExecuteOperation, so it needs an explicit terminal record for
// /api/v1/models/operations.recent and diagnostics.

package api

import (
	"fmt"
	"time"

	"ollama-loadbalancer/pkg/types"
)

func newProfileApplyIDR1228() string {
	return fmt.Sprintf("apply-%d", time.Now().UnixNano())
}

func profileApplyParamsR1224(p types.LlamaCppModelProfile) map[string]interface{} {
	out := make(map[string]interface{})
	if p.ContextLength > 0 {
		out["contextSize"] = p.ContextLength
	}
	if p.BatchSize > 0 {
		out["batchSize"] = p.BatchSize
	}
	if p.NumGPULayers != 0 {
		out["gpuLayers"] = p.NumGPULayers
	}
	if p.Parallel > 0 {
		out["parallel"] = p.Parallel
	}
	if p.ContextPerSeq > 0 {
		out["contextPerSeq"] = p.ContextPerSeq
	}
	if p.KVCacheType != "" {
		out["kvCacheType"] = p.KVCacheType
	}
	if p.FlashAttn != nil {
		out["flashAttn"] = *p.FlashAttn
	}
	if p.UseMmap != nil {
		out["useMmap"] = *p.UseMmap
	}
	if p.EnableReasoning != nil {
		out["enableReasoning"] = *p.EnableReasoning
	}
	if p.PlacementPolicy != "" {
		out["placementPolicy"] = p.PlacementPolicy
	}
	if p.OperatorLoad != nil && !p.OperatorLoad.IsZero() {
		out["operatorLoad"] = p.OperatorLoad.Clone()
	}
	if p.SlotPlan != nil {
		out["slotPlan"] = p.SlotPlan.Clone()
	}
	return out
}

func profileApplyProgressR1233(results []modelProfileApplyBackendResult) map[string]interface{} {
	backends := make(map[string]interface{}, len(results))
	errors, okCount := 0, 0
	for _, r := range results {
		backends[r.BackendID] = r.Status
		if r.Status == "error" {
			errors++
		} else {
			okCount++
		}
	}
	state := "completed"
	switch {
	case errors > 0 && okCount == 0:
		state = "error"
	case errors > 0:
		state = "partial"
	}
	return map[string]interface{}{
		"state":    state,
		"backends": backends,
	}
}

// recordProfileApplyHistoryR1224 records one terminal entry per backend
// touched by a manual profile apply (sync and async paths use the same shape).
// It is observational and safe when the model manager is not configured.
func (s *Server) recordProfileApplyHistoryR1224(modelName, applyID string, startedAt time.Time, requested, applied types.LlamaCppModelProfile, results []modelProfileApplyBackendResult) {
	if s == nil || s.proxy == nil {
		return
	}
	mm := s.proxy.GetModelManager()
	if mm == nil {
		return
	}
	reqMap := profileApplyParamsR1224(requested)
	appMap := profileApplyParamsR1224(applied)
	progress := profileApplyProgressR1233(results)
	for _, r := range results {
		success := r.Status != "error"
		errText := ""
		if !success {
			errText = r.Message
		}
		mm.RecordOperationOutcomeWithProgressR1233(
			"apply-profile",
			modelName,
			r.BackendID,
			startedAt,
			success,
			errText,
			r.Message,
			r.ErrorCode,
			reqMap,
			appMap,
			progress,
			applyID,
		)
	}
}
