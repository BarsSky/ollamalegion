// operator_load_advice.go — R1141: advisory (не автоприменение) для
// operator-only MoE-настроек. Оценка намеренно консервативная: колонки
// MoE-слоёв берутся из FFNPerLayer, веса экспертов распределяются по ним
// равномерно, KV — по текущей геометрии модели. Это рекомендация оператору
// для ручного Apply, а не решение за него.
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/types"
)

type operatorLoadAdviceRequestR1141 struct {
	Model       string `json:"model"`
	ContextSize int    `json:"contextSize"`
	KVCacheType string `json:"kvCacheType"`
	GPULayers   int    `json:"gpuLayers"`
}

type operatorLoadAdviceR1141 struct {
	Model                string                     `json:"model"`
	Estimated            bool                       `json:"estimated"`
	MoE                  bool                       `json:"moe"`
	ExpertCount          int                        `json:"expertCount,omitempty"`
	MTPLayers            int                        `json:"mtpLayers,omitempty"`
	ArchType             string                     `json:"archType,omitempty"`
	ContextSize          int                        `json:"contextSize"`
	KVCacheType          string                     `json:"kvCacheType"`
	BaseGPULayers        int                        `json:"baseGpuLayers"`
	Recommended          *types.OperatorLoadOptions `json:"recommendedOperatorLoad,omitempty"`
	RecommendedGPULayers int                        `json:"recommendedGpuLayers"`
	RecommendedLoadMode  string                     `json:"recommendedLoadMode"`
	RPCRecommended       bool                       `json:"rpcRecommended"`
	LocalFit             bool                       `json:"estimatedFit"`
	LocalFitReason       string                     `json:"fitReason,omitempty"`
	Warnings             []string                   `json:"warnings,omitempty"`
	Reason               string                     `json:"reason,omitempty"`
	Budget               map[string]interface{}     `json:"budget,omitempty"`
}

func operatorLoadAdviceHandlerR1141(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "use GET or POST")
		return
	}
	var req operatorLoadAdviceRequestR1141
	if r.Method == http.MethodPost {
		if r.Body != nil {
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				// Пустое тело допустимо — параметры могут прийти в query.
				req = operatorLoadAdviceRequestR1141{}
			}
		}
	}
	q := r.URL.Query()
	if req.Model == "" {
		req.Model = q.Get("model")
	}
	if req.Model == "" {
		req.Model = q.Get("name")
	}
	if req.ContextSize <= 0 {
		if v, err := strconv.Atoi(q.Get("contextSize")); err == nil && v > 0 {
			req.ContextSize = v
		}
	}
	if req.KVCacheType == "" {
		req.KVCacheType = q.Get("kvCacheType")
	}
	if req.GPULayers == 0 {
		if v, err := strconv.Atoi(q.Get("gpuLayers")); err == nil {
			req.GPULayers = v
		}
	}
	if req.Model == "" {
		writeError(w, http.StatusBadRequest, "model is required")
		return
	}
	if backend == nil || backend.ModelManager() == nil {
		writeError(w, http.StatusInternalServerError, "model manager not initialized")
		return
	}
	mm := backend.ModelManager()
	resolved := req.Model
	if _, canonical, ok := mm.FindModelByVariants(req.Model); ok && canonical != "" {
		resolved = canonical
	}
	meta, err := mm.GetModelMetaResolved(resolved)
	if err != nil {
		meta, err = mm.GetModelMeta(strings.TrimSuffix(resolved, ".gguf"))
	}
	if err != nil || meta == nil {
		writeError(w, http.StatusNotFound, "model metadata not found")
		return
	}
	if req.ContextSize <= 0 {
		req.ContextSize = currentConfig.DefaultCtxSize
		if req.ContextSize <= 0 {
			req.ContextSize = 32768
		}
	}
	env := globalEnv.Get()
	base := SelectStrategyWithKV(
		&env, resolved, *meta, req.ContextSize, req.GPULayers,
		currentConfig, req.KVCacheType,
	)
	archType := detectArchType(meta.Architecture, meta.NHeads, meta.NKvHeads)
	adv := recommendOperatorLoadR1141(meta, archType, &env, req.ContextSize, base)
	adv.Model = resolved
	writeJSON(w, http.StatusOK, adv)
}

func recommendOperatorLoadR1141(meta *cppbackend.GGUFModelMeta, archType string, env *EnvironmentProfile, contextSize int, base LoadStrategyResult) operatorLoadAdviceR1141 {
	out := operatorLoadAdviceR1141{
		Estimated:            true,
		MoE:                  meta != nil && meta.ExpertCount > 0,
		ContextSize:          contextSize,
		KVCacheType:          base.KVCacheType,
		BaseGPULayers:        base.GPULayers,
		RecommendedGPULayers: base.GPULayers,
		RecommendedLoadMode:  "auto",
		LocalFit:             false,
	}
	if meta == nil {
		out.Warnings = append(out.Warnings, "metadata is missing; no recommendation")
		return out
	}
	out.ExpertCount = meta.ExpertCount
	out.MTPLayers = meta.NextNPredictLayers
	out.ArchType = archType
	if env == nil {
		out.Warnings = append(out.Warnings, "environment is unknown; no recommendation")
		return out
	}
	err := func() error {
		if meta.NLayers <= 0 || meta.SizeBytes <= 0 {
			return fmt.Errorf("model geometry is unknown (layers/size)")
		}
		if meta.ExpertCount <= 0 {
			out.Reason = "not a MoE model; operatorLoad is not required"
			out.LocalFit = true
			out.RecommendedLoadMode = "auto"
			return nil
		}
		if env.FreeVRAM <= 0 || env.FreeRAM <= 0 {
			return fmt.Errorf("free VRAM/RAM is unknown")
		}
		// Оценка долей весов согласована с legacy adaptive_loader:
		// moefrac — доля trunk/attention, остальное — эксперты.
		trunkFrac := MoEWeightRatioForSize(archType, meta.SizeBytes)
		if trunkFrac <= 0 || trunkFrac > 1 {
			trunkFrac = 0.3
		}
		trunkBytes := int64(float64(meta.SizeBytes) * trunkFrac)
		expertBytes := meta.SizeBytes - trunkBytes
		moeIdx := make([]int, 0, meta.NLayers)
		if len(meta.FFNPerLayer) >= meta.NLayers {
			for i := 0; i < meta.NLayers; i++ {
				if meta.FFNPerLayer[i] > 0 {
					moeIdx = append(moeIdx, i)
				}
			}
		}
		if len(moeIdx) == 0 {
			// Нет послойной геометрии — консервативно считаем все блоки MoE.
			for i := 0; i < meta.NLayers; i++ {
				moeIdx = append(moeIdx, i)
			}
		}
		perMoE := int64(0)
		if len(moeIdx) > 0 {
			perMoE = expertBytes / int64(len(moeIdx))
		}
		kvLayers := meta.NLayers
		if l, _ := meta.KVLayers(); l > 0 {
			kvLayers = l
		}
		kvBytes := estimateKVCacheBytesForLayers(contextSize, kvLayers, meta.NKvHeads, meta.KVHeadDim(), base.KVCacheType)
		overhead := env.OverheadBytes
		if overhead <= 0 {
			overhead = int64(1024) * 1024 * 1024
		}
		// 15% запас VRAM; RAM — как в legacy cpu-only policy (0.5).
		safeVRAM := int64(float64(env.FreeVRAM) * 0.85)
		safeRAM := int64(float64(env.FreeRAM) * 0.5)
		if safeVRAM <= 0 || safeRAM <= 0 {
			return fmt.Errorf("usable VRAM/RAM is unknown")
		}
		bestN := -1
		bestGPU := int64(0)
		bestRAM := int64(0)
		gpuFeasibleN := -1
		for n := 0; n <= meta.NLayers; n++ {
			cpuExperts := int64(0)
			for _, idx := range moeIdx {
				if idx < n {
					cpuExperts += perMoE
				}
			}
			gpuExperts := expertBytes - cpuExperts
			if gpuExperts < 0 {
				gpuExperts = 0
			}
			gpuNeed := trunkBytes + gpuExperts + kvBytes + overhead
			ramNeed := cpuExperts
			if gpuFeasibleN < 0 && gpuNeed <= safeVRAM {
				gpuFeasibleN = n
				bestGPU = gpuNeed
			}
			if gpuNeed <= safeVRAM && ramNeed <= safeRAM {
				bestN = n
				bestGPU = gpuNeed
				bestRAM = ramNeed
				break
			}
		}
		out.Budget = map[string]interface{}{
			"freeVramMb": env.FreeVRAM >> 20,
			"freeRamMb":  env.FreeRAM >> 20,
			"safeVramMb": safeVRAM >> 20,
			"safeRamMb":  safeRAM >> 20,
			"trunkMb":    trunkBytes >> 20,
			"expertsMb":  expertBytes >> 20,
			"kvMb":       kvBytes >> 20,
			"overheadMb": overhead >> 20,
			"moeBlocks":  len(moeIdx),
		}
		if bestN < 0 {
			// Возвращаем минимальный N, при котором проходит VRAM; по RAM
			// честно говорим, что локально не помещается.
			if gpuFeasibleN >= 0 {
				bestN = gpuFeasibleN
			} else {
				bestN = meta.NLayers
			}
			out.LocalFit = false
			out.RPCRecommended = true
			if gpuFeasibleN < 0 {
				out.LocalFitReason = "even with all experts on CPU, VRAM is insufficient"
			} else {
				out.LocalFitReason = "GPU fits, but CPU experts exceed the conservative RAM budget"
			}
			out.Warnings = append(out.Warnings, "fit is an estimate; worker fit may refuse; use RPC or more RAM/VRAM")
			// при невозможности RAM всё равно даём nCpuMoe по VRAM, чтобы
			// оператор видел, какой VRAM-бюджет нужен, но не применяем.
			out.Recommended = &types.OperatorLoadOptions{NCPUMoe: intPtrLocal(bestN), MoECacheMib: intPtrLocal(0)}
			out.RecommendedLoadMode = "none"
		} else {
			out.LocalFit = true
			if bestN > 0 {
				out.Recommended = &types.OperatorLoadOptions{NCPUMoe: intPtrLocal(bestN), MoECacheMib: intPtrLocal(0)}
				out.RecommendedLoadMode = "none"
			} else {
				out.Recommended = &types.OperatorLoadOptions{MoECacheMib: intPtrLocal(0)}
				out.RecommendedLoadMode = "auto"
			}
			out.Reason = fmt.Sprintf("estimated fit: nCpuMoe=%d, GPU≈%d MiB, RAM≈%d MiB", bestN, bestGPU>>20, bestRAM>>20)
		}
		if out.Recommended != nil && meta.NextNPredictLayers > 0 {
			// MTP включается только явным operatorLoad.mtp и feature gate;
			// advisor рекомендует только MoE-поля и не навязывает MTP.
			out.Warnings = append(out.Warnings, "model has an MTP layer; MTP is not included in this recommendation and activates only with explicit operatorLoad.mtp")
		}
		if out.Recommended != nil {
			out.Warnings = append(out.Warnings, "recommendation is an estimate; moeCacheMib starts at 0 and is tuned after a successful load")
			out.Warnings = append(out.Warnings, "MoE cache only caches GPU-assigned layers whose experts are all in CPU memory; nCpuMoe must cover those layers (often all layers), otherwise the worker logs 'no layer has all of its experts in CPU memory' and disables the cache")
		}
		return nil
	}()
	if err != nil {
		out.LocalFit = false
		out.LocalFitReason = err.Error()
		out.Warnings = append(out.Warnings, "advice unavailable: "+err.Error())
	}
	return out
}

func intPtrLocal(v int) *int { return &v }
