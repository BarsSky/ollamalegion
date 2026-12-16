package balancer

// r907_memory_harness_test.go — имитация бэкендов с реальной памятью для
// сценарных тестов балансера.
//
// Зачем отдельный memory-aware режим у r869Worker, а не ещё один «простой»
// мок: сценарий должен проверять РЕШЕНИЯ балансера о месте под модель с
// заданным окном и KV-кэшем. Поэтому мок обязан:
//   - отдавать /api/models/files с sizeBytes/nLayers/KV-планом (из них R900
//     считает окно до загрузки);
//   - отдавать свежий /api/v1/cppworker/capacity/plan с раздельными VRAM,
//     локальной RAM и RAM доноров;
//   - на load/reload считать раскладку тем же memfit (VRAM → локальная RAM →
//     RAM доноров), обновлять занятую память и отдавать фактические слои;
//   - отклонять загрузку, если суммарной памяти не хватает.
//
// R869-режим (Memory == nil) остаётся прежним: старые сценарии не должны
// измениться от появления этого стенда.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"ollama-loadbalancer/internal/memfit"
	"ollama-loadbalancer/pkg/types"
)

// memorySnapshotR907 — состояние памяти для отчёта сценарного теста.
func (w *r869Worker) memorySnapshotR907() (loaded bool, perSeq, slots int, plan *memfit.Verdict, vramUsed, ramUsed, remoteRAMUsed uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.memPlan != nil {
		copyPlan := *w.memPlan
		plan = &copyPlan
	}
	return w.loaded, w.perSeq, w.slots, plan, w.vramUsed, w.ramUsed, w.remoteRAMUsed
}

// r907MemoryOpts — описание ёмкости и модели памяти для одного мок-воркера.
// Все размеры — в MiB, кроме Spec.SizeBytes (байты, как у GGUF).
type r907MemoryOpts struct {
	Spec memfit.ModelSpec
	// KVType — тип KV-кэша по умолчанию (f16/q8_0/q4_0).
	KVType string
	// UseMmap — веса локального CPU читаются через mmap (не резиденты RAM).
	UseMmap bool

	// VRAMTotalMB/VRAMBaseUsedMB — локальная карта и занятое до модели.
	VRAMTotalMB    uint64
	VRAMBaseUsedMB uint64
	// RAMTotalMB/RAMBaseUsedMB — локальная RAM мастера.
	RAMTotalMB    uint64
	RAMBaseUsedMB uint64
	// Remote* — ёмкость доноров, подключённых по RPC.
	RemoteVRAMTotalMB    uint64
	RemoteVRAMBaseUsedMB uint64
	RemoteRAMTotalMB     uint64
	RemoteRAMBaseUsedMB  uint64
	RPCServers           []string
}

type r907Capacity struct {
	LocalVRAMFreeMB   uint64
	LocalVRAMTotalMB  uint64
	RemoteVRAMFreeMB  uint64
	RemoteVRAMTotalMB uint64
	LayoutFreeMB      uint64
	LayoutTotalMB     uint64
	LocalRAMFreeMB    uint64
	LocalRAMTotalMB   uint64
	RemoteRAMFreeMB   uint64
	RemoteRAMTotalMB  uint64
	RPCEnabled        bool
	RPCReady          bool
	RemoteRAMKnown    bool
	RPCServers        []string
}

func subU64(a, b uint64) uint64 {
	if b >= a {
		return 0
	}
	return a - b
}

func ceilMB(v int64) uint64 {
	if v <= 0 {
		return 0
	}
	const mb = int64(1024 * 1024)
	return uint64((v + mb - 1) / mb)
}

func (w *r869Worker) initMemoryR907() {
	m := w.mem
	if m == nil {
		return
	}
	if m.Spec.Name == "" {
		m.Spec.Name = w.model
	}
	if m.KVType == "" {
		m.KVType = "q8_0"
	}
	w.vramTotal = m.VRAMTotalMB
	w.vramUsed = m.VRAMBaseUsedMB
	w.ramTotal = m.RAMTotalMB
	w.ramUsed = m.RAMBaseUsedMB
	w.remoteVRAMUsed = m.RemoteVRAMBaseUsedMB
	w.remoteRAMUsed = m.RemoteRAMBaseUsedMB
	if !w.loaded {
		return
	}
	v, ok := w.planMemoryLoadR907Locked(w.perSeq, m.KVType, nil, w.slots, m.UseMmap)
	if !ok {
		return
	}
	w.applyMemoryPlanR907Locked(v, w.perSeq, m.KVType)
}

// memoryBudgetR907Locked собирает memfit.Budget из текущего состояния.
// includeCurrent=false — бюджет для ПЕРЕЗАГРУЗКИ (старая копия будет снята);
// includeCurrent=true — фактически свободно сейчас (для отчёта).
func (w *r869Worker) memoryBudgetR907Locked(includeCurrent bool) (memfit.Budget, memfit.Policy) {
	m := w.mem
	localVRAMTotal := m.VRAMTotalMB
	remoteVRAMTotal := m.RemoteVRAMTotalMB
	localRAMTotal := m.RAMTotalMB
	remoteRAMTotal := m.RemoteRAMTotalMB

	var localVRAMUsed, remoteVRAMUsed, localRAMUsed, remoteRAMUsed uint64
	if includeCurrent {
		localVRAMUsed, remoteVRAMUsed = w.vramUsed, w.remoteVRAMUsed
		localRAMUsed, remoteRAMUsed = w.ramUsed, w.remoteRAMUsed
	} else {
		localVRAMUsed, remoteVRAMUsed = m.VRAMBaseUsedMB, m.RemoteVRAMBaseUsedMB
		localRAMUsed, remoteRAMUsed = m.RAMBaseUsedMB, m.RemoteRAMBaseUsedMB
	}
	budget := memfit.Budget{
		VRAMFree:       memfit.MiBOf(int64(subU64(localVRAMTotal, localVRAMUsed) + subU64(remoteVRAMTotal, remoteVRAMUsed))),
		VRAMTotal:      memfit.MiBOf(int64(localVRAMTotal + remoteVRAMTotal)),
		VRAMKnown:      localVRAMTotal+remoteVRAMTotal > 0,
		RAMAvail:       memfit.MiBOf(int64(subU64(localRAMTotal, localRAMUsed))),
		RAMTotal:       memfit.MiBOf(int64(localRAMTotal)),
		RAMKnown:       localRAMTotal > 0,
		RemoteRAMAvail: memfit.MiBOf(int64(subU64(remoteRAMTotal, remoteRAMUsed))),
		RemoteRAMTotal: memfit.MiBOf(int64(remoteRAMTotal)),
		RemoteRAMKnown: remoteRAMTotal > 0,
		// Как в cppbackend.MemfitBudget: резерв на CUDA/runtime и ОС/runtime.
		VRAMReserve: memfit.MiBOf(2048),
		RAMReserve:  memfit.MiBOf(4096),
		Source:      "r907-sim",
	}
	policy := memfit.Policy{VRAMUtil: 1.0, RAMUtil: 1.0, WeightsMmap: m.UseMmap}
	return budget, policy
}

// planMemoryLoadR907Locked считает раскладку для загрузки/перезагрузки.
// Бюджет — после снятия текущей копии (перезагрузка не должна считать её
// дважды). gpuLayers — явное число из запроса; nil или -2 = AUTO.
func (w *r869Worker) planMemoryLoadR907Locked(window int, kvType string, gpuLayers *int, slots int, useMmap bool) (memfit.Verdict, bool) {
	m := w.mem
	if window <= 0 {
		window = w.perSeq
	}
	if window <= 0 {
		window = 8192
	}
	if slots <= 0 {
		slots = 1
	}
	if kvType == "" {
		kvType = m.KVType
		if kvType == "" {
			kvType = "q8_0"
		}
	}
	budget, _ := w.memoryBudgetR907Locked(false)
	policy := memfit.Policy{VRAMUtil: 1.0, RAMUtil: 1.0, WeightsMmap: useMmap}
	req := memfit.Request{Ctx: window * slots, KVType: memfit.KVType(kvType)}
	if gpuLayers != nil && *gpuLayers != -2 {
		req.GPULayers = *gpuLayers
		req.GPULayersLocked = true
	}
	spec := m.Spec
	if spec.Name == "" {
		spec.Name = w.model
	}
	v := memfit.Evaluate(spec, req, budget, policy)
	return v, v.Fits()
}

// memoryUsageR907 переводит вердикт memfit в занятую память по пулам.
func memoryUsageR907(v *memfit.Verdict) (vramMB, localRAMMB, remoteRAMMB uint64) {
	if v == nil {
		return 0, 0, 0
	}
	vramMB = ceilMB(int64(v.GPUWeights + v.GPUKV))
	local := v.LocalCPUKV
	if !v.Mmap {
		local += v.LocalCPUWeights
	}
	localRAMMB = ceilMB(int64(local))
	remoteRAMMB = ceilMB(int64(v.RemoteCPUWeights + v.RemoteCPUKV))
	return
}

func (w *r869Worker) applyMemoryPlanR907Locked(v memfit.Verdict, window int, kvType string) {
	m := w.mem
	gpuMB, localRAMMB, remoteRAMMB := memoryUsageR907(&v)
	localFree := subU64(m.VRAMTotalMB, m.VRAMBaseUsedMB)
	remoteFree := subU64(m.RemoteVRAMTotalMB, m.RemoteVRAMBaseUsedMB)
	localUse := gpuMB
	if localUse > localFree {
		localUse = localFree
	}
	remoteUse := gpuMB - localUse
	if remoteUse > remoteFree {
		remoteUse = remoteFree
	}
	w.vramUsed = m.VRAMBaseUsedMB + localUse
	w.remoteVRAMUsed = m.RemoteVRAMBaseUsedMB + remoteUse
	w.ramUsed = m.RAMBaseUsedMB + localRAMMB
	w.remoteRAMUsed = m.RemoteRAMBaseUsedMB + remoteRAMMB
	w.memPlan = &v
	w.memWindow = window
	w.memKVType = kvType
	w.memUseMmap = v.Mmap
	w.perSeq = window
}

func (w *r869Worker) clearMemoryPlanR907Locked() {
	m := w.mem
	if m == nil {
		return
	}
	w.memPlan = nil
	w.memWindow = 0
	w.vramUsed = m.VRAMBaseUsedMB
	w.ramUsed = m.RAMBaseUsedMB
	w.remoteVRAMUsed = m.RemoteVRAMBaseUsedMB
	w.remoteRAMUsed = m.RemoteRAMBaseUsedMB
}

func (w *r869Worker) capacityR907Locked() r907Capacity {
	m := w.mem
	localVRAMFree := subU64(m.VRAMTotalMB, w.vramUsed)
	remoteVRAMFree := subU64(m.RemoteVRAMTotalMB, w.remoteVRAMUsed)
	localRAMFree := subU64(m.RAMTotalMB, w.ramUsed)
	remoteRAMFree := subU64(m.RemoteRAMTotalMB, w.remoteRAMUsed)
	rpc := len(m.RPCServers) > 0 || m.RemoteVRAMTotalMB > 0 || m.RemoteRAMTotalMB > 0
	ready := len(m.RPCServers) > 0 && (m.RemoteVRAMTotalMB > 0 || m.RemoteRAMTotalMB > 0)
	return r907Capacity{
		LocalVRAMFreeMB:   localVRAMFree,
		LocalVRAMTotalMB:  m.VRAMTotalMB,
		RemoteVRAMFreeMB:  remoteVRAMFree,
		RemoteVRAMTotalMB: m.RemoteVRAMTotalMB,
		LayoutFreeMB:      localVRAMFree + remoteVRAMFree,
		LayoutTotalMB:     m.VRAMTotalMB + m.RemoteVRAMTotalMB,
		LocalRAMFreeMB:    localRAMFree,
		LocalRAMTotalMB:   m.RAMTotalMB,
		RemoteRAMFreeMB:   remoteRAMFree,
		RemoteRAMTotalMB:  m.RemoteRAMTotalMB,
		RPCEnabled:        rpc,
		RPCReady:          ready,
		RemoteRAMKnown:    m.RemoteRAMTotalMB > 0,
		RPCServers:        append([]string(nil), m.RPCServers...),
	}
}

func capacityFieldsR907(c r907Capacity) map[string]interface{} {
	remoteNodes := 0
	if len(c.RPCServers) > 0 {
		remoteNodes = len(c.RPCServers)
	}
	return map[string]interface{}{
		"available_vram_mb":    int64(c.LayoutFreeMB),
		"total_vram_mb":        int64(c.LayoutTotalMB),
		"vram_local_free_mb":   int64(c.LocalVRAMFreeMB),
		"vram_local_total_mb":  int64(c.LocalVRAMTotalMB),
		"vram_remote_free_mb":  int64(c.RemoteVRAMFreeMB),
		"vram_remote_total_mb": int64(c.RemoteVRAMTotalMB),
		"vram_remote_nodes":    remoteNodes,
		"vram_layout_free_mb":  int64(c.LayoutFreeMB),
		"vram_layout_total_mb": int64(c.LayoutTotalMB),
		"rpc_enabled":          c.RPCEnabled,
		"rpc_servers_active":   c.RPCServers,
		"ram_local_avail_mb":   int64(c.LocalRAMFreeMB),
		"ram_local_total_mb":   int64(c.LocalRAMTotalMB),
		"available_ram_mb":     int64(c.LocalRAMFreeMB),
		"total_ram_mb":         int64(c.LocalRAMTotalMB),
		"ram_remote_free_mb":   int64(c.RemoteRAMFreeMB),
		"ram_remote_total_mb":  int64(c.RemoteRAMTotalMB),
		"ram_remote_nodes":     remoteNodes,
		"ram_remote_known":     c.RemoteRAMKnown,
	}
}

func (w *r869Worker) ceilingsR907Locked() (exact, hard int, policy memfit.Policy) {
	budget, policy := w.memoryBudgetR907Locked(false)
	spec := w.mem.Spec
	if spec.Name == "" {
		spec.Name = w.model
	}
	kv := memfit.KVType(w.mem.KVType)
	exact, hard = memfit.Ceilings(spec, kv, budget, policy)
	return exact, hard, policy
}

func (w *r869Worker) modelDocR907Locked(state string) map[string]interface{} {
	m := w.mem
	spec := m.Spec
	if spec.Name == "" {
		spec.Name = w.model
	}
	total := w.perSeq * w.slots
	vramMB, localRAMMB, remoteRAMMB := memoryUsageR907(w.memPlan)
	exact, hard, _ := w.ceilingsR907Locked()
	gpuLayers := spec.NLayers + 1
	vramLayers, localLayers, remoteLayers := 0, 0, 0
	if w.memPlan != nil {
		gpuLayers = w.memPlan.GPULayers
		vramLayers = w.memPlan.VRAMGPULayers
		localLayers = w.memPlan.LocalCPULayers
		remoteLayers = w.memPlan.RemoteCPULayers
	}
	doc := map[string]interface{}{
		"name":                       w.model,
		"path":                       "/models/" + w.model + ".gguf",
		"state":                      state,
		"size":                       spec.SizeBytes,
		"size_bytes":                 spec.SizeBytes,
		"size_vram":                  int64(vramMB) << 20,
		"vram_usage":                 vramMB,
		"ram_usage":                  localRAMMB,
		"context_size":               total,
		"context_per_seq":            w.perSeq,
		"parallel":                   w.slots,
		"max_slots":                  w.slots,
		"n_layers":                   spec.NLayers,
		"n_kv_heads":                 spec.NKvHeads,
		"n_embd":                     spec.NEmbd,
		"n_heads":                    spec.NHeads,
		"head_dim_k":                 spec.KVHeadDim,
		"head_dim_v":                 spec.KVHeadDim,
		"gpu_layers_actual":          gpuLayers,
		"gpu_layers":                 vramLayers,
		"vram_gpu_layers":            vramLayers,
		"local_cpu_layers":           localLayers,
		"remote_cpu_layers":          remoteLayers,
		"vram_weights_mb":            ceilMB(int64(w.planVRAMWeightsR907())),
		"vram_kv_mb":                 ceilMB(int64(w.planVRAMKVR907())),
		"local_ram_used_mb":          localRAMMB,
		"remote_ram_used_mb":         remoteRAMMB,
		"architecture":               spec.Arch,
		"quantization":               "Q4_K_M",
		"kv_cache_type":              w.memKVType,
		"use_mmap":                   w.memUseMmap,
		"vram_known":                 true,
		"gguf_max_context":           spec.TrainCtx,
		"max_n_ctx":                  spec.TrainCtx,
		"feasible_max_context":       hard,
		"feasible_exact_max_context": exact,
		"feasible_partial_only":      exact == 0 && hard > 0,
		"feasible_known":             true,
		"feasible_does_not_fit":      hard == 0,
		"kv_plan_source":             "plan",
		"kv_plan_exact":              true,
		"kv_layers":                  spec.EffectiveKVLayers(),
		"kv_global_layers":           spec.EffectiveKVLayers(),
		"kv_swa_layers":              0,
		"loaded_at":                  time.Now().UTC().Format(time.RFC3339),
	}
	return doc
}

func (w *r869Worker) planVRAMWeightsR907() int64 {
	if w.memPlan == nil {
		return 0
	}
	return int64(w.memPlan.GPUWeights)
}

func (w *r869Worker) planVRAMKVR907() int64 {
	if w.memPlan == nil {
		return 0
	}
	return int64(w.memPlan.GPUKV)
}

func (w *r869Worker) handleMemoryModelsR907(rw http.ResponseWriter) {
	w.mu.Lock()
	cap := w.capacityR907Locked()
	state := ""
	switch {
	case w.loading:
		state = "loading"
	case w.loaded:
		state = "loaded"
	}
	var models []map[string]interface{}
	if state != "" {
		models = append(models, w.modelDocR907Locked(state))
	}
	exact, hard, _ := w.ceilingsR907Locked()
	spec := w.mem.Spec
	w.mu.Unlock()
	out := map[string]interface{}{
		"count":                      len(models),
		"models":                     models,
		"max_n_ctx":                  spec.TrainCtx,
		"max_vram_n_ctx":             exact,
		"vram_known":                 true,
		"gguf_max_context":           spec.TrainCtx,
		"feasible_max_context":       hard,
		"feasible_exact_max_context": exact,
		"feasible_partial_only":      exact == 0 && hard > 0,
		"feasible_known":             true,
		"feasible_does_not_fit":      hard == 0,
		"model_max_context":          spec.TrainCtx,
	}
	for k, v := range capacityFieldsR907(cap) {
		out[k] = v
	}
	rw.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(rw).Encode(out)
}

func (w *r869Worker) handleMemoryFilesR907(rw http.ResponseWriter) {
	spec := w.mem.Spec
	if spec.Name == "" {
		spec.Name = w.model
	}
	kvLayers := spec.EffectiveKVLayers()
	file := map[string]interface{}{
		"name":              w.model + ".gguf",
		"path":              "/models/" + w.model + ".gguf",
		"sizeBytes":         spec.SizeBytes,
		"splitParts":        1,
		"splitPartsPresent": 1,
		"splitComplete":     true,
		"architecture":      spec.Arch,
		"nLayers":           spec.NLayers,
		"maxContext":        spec.TrainCtx,
		"kv_layers":         kvLayers,
		"kv_slots":          spec.NLayers + 1,
		"kv_global_layers":  kvLayers,
		"kv_swa_layers":     0,
		"kv_plan_source":    "plan",
		"kv_plan_exact":     true,
		"head_dim_k":        spec.KVHeadDim,
		"head_dim_v":        spec.KVHeadDim,
		"n_kv_heads":        spec.NKvHeads,
		"n_embd":            spec.NEmbd,
	}
	rw.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(rw).Encode(map[string]interface{}{
		"files": []interface{}{file}, "count": 1, "aliases": []interface{}{},
	})
}

func (w *r869Worker) handleMemoryCapacityPlanR907(rw http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(rw, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Model string `json:"model"`
		Lease *bool  `json:"lease"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	w.mu.Lock()
	cap := w.capacityR907Locked()
	state := ""
	switch {
	case w.loading:
		state = "loading"
	case w.loaded:
		state = "loaded"
	}
	var models []map[string]interface{}
	if state != "" {
		vramMB, _, _ := memoryUsageR907(w.memPlan)
		models = append(models, map[string]interface{}{
			"name":           w.model,
			"state":          state,
			"size_vram":      int64(vramMB) << 20,
			"vram_usage":     int64(vramMB) << 20,
			"active_queries": 0,
		})
	}
	seq := atomic.AddInt64(&w.planSeq, 1)
	w.mu.Unlock()
	out := map[string]interface{}{
		"plan_id":                       fmt.Sprintf("r907-%d", seq),
		"fresh":                         true,
		"capacity_source":               "sim-memory",
		"snapshot_age_sec":              0,
		"snapshot_seq":                  1,
		"capacity_epoch":                1,
		"rpc_ready":                     cap.RPCReady,
		"models":                        models,
		"device_classification":         "sim",
		"rpc_registry_stale":            false,
		"rpc_registry_expected_devices": 0,
		"rpc_registry_actual_devices":   0,
	}
	for k, v := range capacityFieldsR907(cap) {
		out[k] = v
	}
	rw.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(rw).Encode(out)
}

type memoryLoadBodyR907 struct {
	Name          string `json:"name"`
	Model         string `json:"model"`
	ContextPerSeq *int   `json:"contextPerSeq"`
	ContextSize   *int   `json:"contextSize"`
	NCtx          *int   `json:"n_ctx"`
	GPULayers     *int   `json:"gpuLayers"`
	NumGPULayers  *int   `json:"numGpuLayers"`
	Parallel      *int   `json:"parallel"`
	KVCacheType   string `json:"kvCacheType"`
	UseMmap       *bool  `json:"useMmap"`
}

func readMemoryLoadBodyR907(r *http.Request) (memoryLoadBodyR907, error) {
	var b memoryLoadBodyR907
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return b, err
	}
	if len(raw) == 0 {
		return b, nil
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return b, err
	}
	return b, nil
}

func (b memoryLoadBodyR907) windowR907(slots int) int {
	if b.ContextPerSeq != nil && *b.ContextPerSeq > 0 {
		return *b.ContextPerSeq
	}
	if slots <= 0 {
		slots = 1
	}
	if b.ContextSize != nil && *b.ContextSize > 0 {
		return *b.ContextSize / slots
	}
	if b.NCtx != nil && *b.NCtx > 0 {
		return *b.NCtx / slots
	}
	return 0
}

func (b memoryLoadBodyR907) gpuLayersR907() *int {
	if b.GPULayers != nil {
		return b.GPULayers
	}
	return b.NumGPULayers
}

func gpuLayersLabelR907(g *int) string {
	if g == nil {
		return "auto"
	}
	return fmt.Sprintf("%d", *g)
}

func (w *r869Worker) finishMemoryLoadR907Locked() {
	if w.pendingPlan != nil {
		w.applyMemoryPlanR907Locked(*w.pendingPlan, w.pendingWindow, w.pendingKVType)
		w.memUseMmap = w.pendingUseMmap
	}
	w.loaded = true
	w.loading = false
	w.pendingPlan = nil
}

func (w *r869Worker) handleMemoryLoadR907(rw http.ResponseWriter, r *http.Request) {
	atomic.AddInt32(&w.loads, 1)
	if atomic.LoadInt32(&w.loadFailLeft) > 0 {
		atomic.AddInt32(&w.loadFailLeft, -1)
		http.Error(rw, `{"error":"CUDA out of memory (mock)"}`, http.StatusInternalServerError)
		return
	}
	body, err := readMemoryLoadBodyR907(r)
	if err != nil {
		http.Error(rw, "invalid JSON", http.StatusBadRequest)
		return
	}
	w.mu.Lock()
	slots := w.slots
	if body.Parallel != nil && *body.Parallel > 0 {
		slots = *body.Parallel
	}
	want := body.windowR907(slots)
	if want <= 0 {
		want = w.perSeq
	}
	if want <= 0 {
		want = 8192
	}
	kvType := body.KVCacheType
	if kvType == "" {
		kvType = w.mem.KVType
	}
	useMmap := w.mem.UseMmap
	if body.UseMmap != nil {
		useMmap = *body.UseMmap
	}
	plan, fits := w.planMemoryLoadR907Locked(want, kvType, body.gpuLayersR907(), slots, useMmap)
	if !fits {
		w.mu.Unlock()
		w.note("load refused per_seq=%d gpu=%s (no fit)", want, gpuLayersLabelR907(body.gpuLayersR907()))
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(rw).Encode(map[string]interface{}{
			"error": "model does not fit in available memory", "code": "model_does_not_fit",
			"requested_n_ctx": want,
		})
		return
	}
	sameWindow := w.loaded && !w.loading && want == w.perSeq
	if sameWindow {
		doc := w.modelDocR907Locked("loaded")
		w.mu.Unlock()
		writeJSONStatusR869(rw, http.StatusOK, map[string]interface{}{"status": "already_loaded", "model": doc})
		return
	}
	wasLoaded := w.loaded
	w.loading = true
	w.loaded = false
	w.clearMemoryPlanR907Locked()
	w.pendingPlan = &plan
	w.pendingWindow = want
	w.pendingKVType = kvType
	w.pendingUseMmap = useMmap
	if body.Parallel != nil && *body.Parallel > 0 {
		w.slots = slots
	}
	w.note("load per_seq=%d gpu=%s", want, gpuLayersLabelR907(body.gpuLayersR907()))
	if wasLoaded {
		atomic.AddInt32(&w.unloads, 1)
	}
	delay := w.loadDelay
	w.mu.Unlock()
	if delay <= 0 {
		w.mu.Lock()
		w.finishMemoryLoadR907Locked()
		doc := w.modelDocR907Locked("loaded")
		applied := w.perSeq * w.slots
		w.mu.Unlock()
		writeJSONStatusR869(rw, http.StatusOK, map[string]interface{}{
			"status": "loaded", "model": doc, "context_size": applied,
		})
		return
	}
	go func() {
		time.Sleep(delay)
		w.mu.Lock()
		w.finishMemoryLoadR907Locked()
		w.mu.Unlock()
	}()
	writeJSONStatusR869(rw, http.StatusAccepted, map[string]interface{}{"status": "loading", "model": w.model})
}

func (w *r869Worker) handleMemoryReloadR907(rw http.ResponseWriter, r *http.Request) {
	atomic.AddInt32(&w.reloads, 1)
	body, err := readMemoryLoadBodyR907(r)
	if err != nil {
		http.Error(rw, "invalid JSON", http.StatusBadRequest)
		return
	}
	w.mu.Lock()
	slots := w.slots
	if body.Parallel != nil && *body.Parallel > 0 {
		slots = *body.Parallel
	}
	want := body.windowR907(slots)
	if want <= 0 {
		want = w.perSeq
	}
	kvType := body.KVCacheType
	if kvType == "" {
		kvType = w.mem.KVType
	}
	useMmap := w.mem.UseMmap
	if body.UseMmap != nil {
		useMmap = *body.UseMmap
	}
	plan, fits := w.planMemoryLoadR907Locked(want, kvType, body.gpuLayersR907(), slots, useMmap)
	delay := w.reloadDelay
	w.mu.Unlock()
	w.note("reload per_seq=%d", want)
	if delay > 0 {
		time.Sleep(delay)
	}
	if !fits {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(rw).Encode(map[string]interface{}{
			"error": "model does not fit in available memory", "code": "model_does_not_fit",
			"requested_n_ctx": want,
		})
		return
	}
	w.mu.Lock()
	if body.Parallel != nil && *body.Parallel > 0 {
		w.slots = slots
	}
	w.applyMemoryPlanR907Locked(plan, want, kvType)
	w.loaded = true
	w.loading = false
	applied := w.perSeq * w.slots
	doc := w.modelDocR907Locked("loaded")
	w.mu.Unlock()
	writeJSONStatusR869(rw, http.StatusOK, map[string]interface{}{
		"status": "reloaded", "model": doc,
		"context_size": applied, "n_ctx": applied,
	})
}

func (w *r869Worker) handleMemoryUnloadR907(rw http.ResponseWriter) {
	atomic.AddInt32(&w.unloads, 1)
	w.note("unload")
	w.mu.Lock()
	w.loaded = false
	w.loading = false
	w.clearMemoryPlanR907Locked()
	w.mu.Unlock()
	_ = json.NewEncoder(rw).Encode(map[string]interface{}{"status": "unloaded"})
}

func (w *r869Worker) memoryCapacitySnapshotR907() r907Capacity {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.capacityR907Locked()
}

func (w *r869Worker) handleMemoryR907(rw http.ResponseWriter, r *http.Request) bool {
	switch r.URL.Path {
	case "/api/models":
		w.handleMemoryModelsR907(rw)
	case "/api/models/files":
		w.handleMemoryFilesR907(rw)
	case capacityPlanPathR902:
		w.handleMemoryCapacityPlanR907(rw, r)
	case "/api/models/load":
		w.handleMemoryLoadR907(rw, r)
	case "/api/models/reload":
		w.handleMemoryReloadR907(rw, r)
	case "/api/models/unload":
		w.handleMemoryUnloadR907(rw)
	default:
		return false
	}
	return true
}

func (h *r869Harness) seedMemoryMetricsR907(w *r869Worker) {
	w.mu.Lock()
	cap := w.capacityR907Locked()
	loaded := w.loaded
	perSeq := w.perSeq
	slots := w.slots
	spec := w.mem.Spec
	vramMB, _, _ := memoryUsageR907(w.memPlan)
	w.mu.Unlock()

	var loadedModels []types.LlamaCppModel
	if loaded {
		loadedModels = append(loadedModels, types.LlamaCppModel{
			Name:           w.model,
			Size:           uint64(spec.SizeBytes),
			ContextLength:  perSeq * slots,
			ContextPerSeq:  perSeq,
			Parallel:       slots,
			MaxSlots:       slots,
			State:          "loaded",
			VRAMUsage:      vramMB,
			Architecture:   spec.Arch,
			NLayers:        spec.NLayers,
			NKvHeads:       spec.NKvHeads,
			NEmbd:          spec.NEmbd,
			HeadDimK:       spec.KVHeadDim,
			HeadDimV:       spec.KVHeadDim,
			GGUFMaxContext: spec.TrainCtx,
			MaxContext:     spec.TrainCtx,
			VramKnown:      true,
		})
	}
	h.px.metricsMgr.mu.Lock()
	h.px.metricsMgr.metrics[w.id] = &types.BackendMetrics{
		ID: w.id,
		GPU: types.GPUMetrics{
			MemoryTotal: cap.LocalVRAMTotalMB,
			MemoryUsed:  cap.LocalVRAMTotalMB - cap.LocalVRAMFreeMB,
			MemoryFree:  cap.LocalVRAMFreeMB,
		},
		System: types.SystemMetrics{
			MemoryTotal: cap.LocalRAMTotalMB,
			MemoryUsed:  cap.LocalRAMTotalMB - cap.LocalRAMFreeMB,
			MemoryFree:  cap.LocalRAMFreeMB,
		},
		LlamaCpp: types.LlamaCppMetrics{
			LoadedModels:       loadedModels,
			VramKnown:          true,
			AvailableVRAMMB:    cap.LocalVRAMFreeMB,
			TotalVRAMMB:        cap.LocalVRAMTotalMB,
			VramLocalFreeMB:    cap.LocalVRAMFreeMB,
			VramRemoteFreeMB:   cap.RemoteVRAMFreeMB,
			VramRemoteNodes:    len(cap.RPCServers),
			RPCEnabled:         cap.RPCEnabled,
			RPCServersActive:   cap.RPCServers,
			MaxConcurrentReqs:  slots,
			MaxFeasibleContext: 0,
			GGUFMaxContext:     spec.TrainCtx,
		},
		Ollama: types.OllamaMetrics{MaxConcurrentRequests: slots},
	}
	h.px.metricsMgr.mu.Unlock()
}
