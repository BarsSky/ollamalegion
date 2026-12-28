// model_operations_progress.go — R1229: attach the worker's current model
// loading snapshot to active ModelManager operations.
//
// activeOps knows that a load is running, but the operator also needs the
// worker-side state (loading/error/loaded) and start/error details. These are
// read from the existing poller cache; no extra worker request is made here.
// Progress is observational and does not affect routing.

package balancer

import (
	"time"

	"ollama-loadbalancer/pkg/types"
)

func (mm *ModelManager) loadingProgressR1229(backendID, modelName string) map[string]interface{} {
	if mm == nil || mm.proxy == nil || backendID == "" || modelName == "" {
		return nil
	}
	lm := mm.proxy.LlamaCppMetricsWithProvenance(backendID)
	if lm == nil {
		return nil
	}
	for _, m := range lm.LoadingModels {
		if !modelNameMatches(m.Name, modelName) {
			continue
		}
		return loadingModelProgressR1229(m)
	}
	for _, m := range lm.LoadedModels {
		if !modelNameMatches(m.Name, modelName) {
			continue
		}
		return loadingModelProgressR1229(m)
	}
	return nil
}

func loadingModelProgressR1229(m types.LlamaCppModel) map[string]interface{} {
	out := map[string]interface{}{
		"state": m.State,
	}
	if m.LoadingStartedAt != nil && *m.LoadingStartedAt != "" {
		out["loadingStartedAt"] = *m.LoadingStartedAt
		if t, err := time.Parse(time.RFC3339Nano, *m.LoadingStartedAt); err == nil {
			out["elapsedMs"] = time.Since(t).Milliseconds()
		}
	}
	if m.LoadingError != "" {
		out["error"] = m.LoadingError
	}
	if m.ContextLength > 0 {
		out["contextLength"] = m.ContextLength
	}
	if m.Parallel > 0 {
		out["parallel"] = m.Parallel
	}
	return out
}
