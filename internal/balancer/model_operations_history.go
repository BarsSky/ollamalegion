// model_operations_history.go — R1221: terminal history for model operations.
//
// modelOps already exposes active load/unload/pull operations. The WebUI and
// diagnostics also need the terminal outcome after the HTTP request finishes,
// otherwise a failed or deferred load leaves only a toast and the next operator
// (or restart) cannot tell what was requested. Active state remains in
// activeOps; this file records finished operations and never affects routing.

package balancer

import (
	"fmt"
	"time"
)

const modelOperationHistoryCapR1221 = 64

// ModelOperationRecordR1221 is a terminal model operation. It is observational:
// no scheduler or routing decision reads it.
type ModelOperationRecordR1221 struct {
	ID             string                 `json:"id"`
	ApplyID        string                 `json:"applyId,omitempty"`
	Operation      string                 `json:"operation,omitempty"`
	ModelName      string                 `json:"modelName,omitempty"`
	BackendID      string                 `json:"backendId,omitempty"`
	Status         string                 `json:"status"`
	Error          string                 `json:"error,omitempty"`
	ErrorCode      string                 `json:"errorCode,omitempty"`
	Message        string                 `json:"message,omitempty"`
	StartedAt      time.Time              `json:"startedAt"`
	FinishedAt     time.Time              `json:"finishedAt"`
	DurationMs     int64                  `json:"durationMs,omitempty"`
	Requested      map[string]interface{} `json:"requested,omitempty"`
	Applied        map[string]interface{} `json:"applied,omitempty"`
	Progress       map[string]interface{} `json:"progress,omitempty"`
	WorkerStatus   int                    `json:"workerStatus,omitempty"`
	Success        bool                   `json:"success,omitempty"`
	StillLoading   bool                   `json:"stillLoading,omitempty"`
	Busy           bool                   `json:"busy,omitempty"`
	Deferred       bool                   `json:"deferred,omitempty"`
	RoleRefused    bool                   `json:"roleRefused,omitempty"`
	RetryWithForce bool                   `json:"retryWithForce,omitempty"`
	RetryAfterSec  int                    `json:"retryAfterSec,omitempty"`
	PollAfterSec   int                    `json:"pollAfterSec,omitempty"`
	LoadOrigin     string                 `json:"loadOrigin,omitempty"`
}

// activeModelOpR1225 is the metadata of an in-flight ModelManager operation.
// It powers the same operation ID in activeOps and terminal history.
type activeModelOpR1225 struct {
	ID        string
	StartedAt time.Time
	Requested map[string]interface{}
}

func (mm *ModelManager) nextOperationIDR1225Locked() string {
	mm.operationHistorySeq++
	return fmt.Sprintf("op-%d", mm.operationHistorySeq)
}

func operationStatusR1221(result *ModelOpResult) string {
	if result == nil {
		return "error"
	}
	if result.Success {
		return "completed"
	}
	if result.StillLoading {
		return "still_loading"
	}
	if result.Deferred {
		return "deferred"
	}
	if result.Busy {
		return "busy"
	}
	return "error"
}

func requestedModelOpParamsR1221(req ModelOpRequest) map[string]interface{} {
	out := make(map[string]interface{})
	if req.ContextSize != nil {
		out["contextSize"] = *req.ContextSize
	}
	if req.GPULayers != nil {
		out["gpuLayers"] = *req.GPULayers
	}
	if req.BatchSize != nil {
		out["batchSize"] = *req.BatchSize
	}
	if req.Parallel != nil {
		out["parallel"] = *req.Parallel
	}
	if req.ContextPerSeq != nil {
		out["contextPerSeq"] = *req.ContextPerSeq
	}
	if req.Force != nil {
		out["force"] = *req.Force
	}
	if req.UseMmap != nil {
		out["useMmap"] = *req.UseMmap
	}
	if req.FlashAttn != nil {
		out["flashAttn"] = *req.FlashAttn
	}
	if req.KVCacheType != nil {
		out["kvCacheType"] = *req.KVCacheType
	}
	if req.PlacementPolicy != nil {
		out["placementPolicy"] = *req.PlacementPolicy
	}
	if req.EnableReasoning != nil {
		out["enableReasoning"] = *req.EnableReasoning
	}
	if req.OperatorLoad != nil && !req.OperatorLoad.IsZero() {
		out["operatorLoad"] = req.OperatorLoad.Clone()
	}
	if req.SlotPlan != nil {
		out["slotPlan"] = req.SlotPlan.Clone()
	}
	return out
}

func (mm *ModelManager) recordModelOperationResultR1221(req ModelOpRequest, backendID string, startedAt time.Time, result *ModelOpResult) {
	mm.recordModelOperationResultWithIDR1221(req, backendID, startedAt, result, "")
}

func (mm *ModelManager) recordModelOperationResultWithIDR1221(req ModelOpRequest, backendID string, startedAt time.Time, result *ModelOpResult, operationID string) {
	if mm == nil {
		return
	}
	now := time.Now().UTC()
	rec := ModelOperationRecordR1221{
		ID:         operationID,
		Operation:  req.Operation,
		ModelName:  req.ModelName,
		BackendID:  backendID,
		Status:     operationStatusR1221(result),
		StartedAt:  startedAt.UTC(),
		FinishedAt: now,
		DurationMs: now.Sub(startedAt).Milliseconds(),
		Requested:  requestedModelOpParamsR1221(req),
		LoadOrigin: req.LoadOrigin,
		Progress:   mm.loadingProgressR1229(backendID, req.ModelName),
	}
	if result != nil {
		rec.Error = result.Error
		rec.Message = result.Message
		rec.WorkerStatus = result.WorkerStatus
		rec.Success = result.Success
		rec.StillLoading = result.StillLoading
		rec.Busy = result.Busy
		rec.Deferred = result.Deferred
		rec.RoleRefused = result.RoleRefused
		rec.RetryWithForce = result.RetryWithForce
		rec.RetryAfterSec = result.RetryAfterSec
		rec.PollAfterSec = result.PollAfterSec
	} else {
		rec.Error = "operation returned no result"
	}
	if len(rec.Requested) == 0 {
		rec.Requested = nil
	}
	mm.appendModelOperationRecordR1221(rec)
}

// RecordOperationOutcomeR1224 records a terminal operation that is not
// executed through ModelManager (for example a model-profile apply). The
// profile apply path uses the same bounded history so Monitor/API diagnostics
// see apply failures next to load/unload outcomes.
func (mm *ModelManager) RecordOperationOutcomeR1224(operation, modelName, backendID string, startedAt time.Time, success bool, errText, message, errorCode string, requested, applied map[string]interface{}, applyID ...string) {
	id := ""
	if len(applyID) > 0 {
		id = applyID[0]
	}
	mm.RecordOperationOutcomeWithProgressR1233(operation, modelName, backendID, startedAt, success, errText, message, errorCode, requested, applied, nil, id)
}

// RecordOperationOutcomeWithProgressR1233 records an external terminal
// operation (currently profile apply) together with a compact progress
// snapshot. The snapshot is deliberately state-oriented: live per-backend
// apply progress stays available through the applyId/progress endpoints.
func (mm *ModelManager) RecordOperationOutcomeWithProgressR1233(operation, modelName, backendID string, startedAt time.Time, success bool, errText, message, errorCode string, requested, applied, progress map[string]interface{}, applyID string) {
	if mm == nil {
		return
	}
	now := time.Now().UTC()
	rec := ModelOperationRecordR1221{
		Operation:  operation,
		ModelName:  modelName,
		BackendID:  backendID,
		Status:     "error",
		Error:      errText,
		ErrorCode:  errorCode,
		Message:    message,
		StartedAt:  startedAt.UTC(),
		FinishedAt: now,
		DurationMs: now.Sub(startedAt).Milliseconds(),
		Requested:  requested,
		Applied:    applied,
		Progress:   progress,
		Success:    success,
	}
	if success {
		rec.Status = "completed"
		rec.Error = ""
	}
	if len(rec.Requested) == 0 {
		rec.Requested = nil
	}
	if len(rec.Applied) == 0 {
		rec.Applied = nil
	}
	if len(rec.Progress) == 0 {
		rec.Progress = nil
	}
	rec.ApplyID = applyID
	mm.appendModelOperationRecordR1221(rec)
}

func (mm *ModelManager) appendModelOperationRecordR1221(rec ModelOperationRecordR1221) {
	mm.mu.Lock()
	defer mm.mu.Unlock()
	if rec.ID == "" {
		mm.operationHistorySeq++
		rec.ID = fmt.Sprintf("op-%d", mm.operationHistorySeq)
	}
	mm.operationHistory = append(mm.operationHistory, rec)
	if len(mm.operationHistory) > modelOperationHistoryCapR1221 {
		mm.operationHistory = mm.operationHistory[len(mm.operationHistory)-modelOperationHistoryCapR1221:]
	}
}

// GetRecentModelOperationsR1221 returns the latest terminal operations, newest
// first. limit <= 0 means the full retained window.
func (mm *ModelManager) GetRecentModelOperationsR1221(limit int) []ModelOperationRecordR1221 {
	if mm == nil {
		return nil
	}
	mm.mu.RLock()
	defer mm.mu.RUnlock()
	n := len(mm.operationHistory)
	if limit <= 0 || limit > n {
		limit = n
	}
	if limit == 0 {
		return nil
	}
	out := make([]ModelOperationRecordR1221, 0, limit)
	for i := n - 1; i >= n-limit; i-- {
		rec := mm.operationHistory[i]
		if rec.Requested != nil {
			reqCopy := make(map[string]interface{}, len(rec.Requested))
			for k, v := range rec.Requested {
				reqCopy[k] = v
			}
			rec.Requested = reqCopy
		}
		if rec.Applied != nil {
			apCopy := make(map[string]interface{}, len(rec.Applied))
			for k, v := range rec.Applied {
				apCopy[k] = v
			}
			rec.Applied = apCopy
		}
		if rec.Progress != nil {
			prCopy := make(map[string]interface{}, len(rec.Progress))
			for k, v := range rec.Progress {
				prCopy[k] = v
			}
			rec.Progress = prCopy
		}
		out = append(out, rec)
	}
	return out
}
