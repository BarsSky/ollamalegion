// owner_shape_params.go — R910 (2026-12-18): владелец чата может менять
// shape/load-параметры загруженной копии (batch, KV, flash attention, mmap,
// advanced, gpu_layers) через обычный inference-запрос.
//
// Правила:
//   - меняет только владелец копии (ChatKey совпадает с записью ownership);
//   - не-владелец shape-поля по-прежнему игнорирует (его запрос обслуживается);
//   - изменение не делается, пока на копии есть чужие активные сессии/стримы:
//     модель должна быть свободна, иначе возвращается структурированный 409;
//   - меняются только поля, реально отличающиеся от текущих; остальные
//     параметры reload наследует (плюс явно сохраняется batched_parallel);
//   - перезагрузка синхронная (wait=true): после неё запрос продолжает
//     обслуживаться уже с новыми параметрами. Окно (num_ctx) не здесь —
//     его по-прежнему ведёт preflight/R385; параллельность — только оператор.
package balancer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

const ownerShapeReloadTimeoutR910 = 10 * time.Minute

// ownerShapeCurrentR910 — фактическое состояние загруженной копии, с которым
// сравниваются явные shape-поля запроса.
type ownerShapeCurrentR910 struct {
	BatchSize       int
	KVCacheType     string
	FlashAttnType   int
	UseMmap         bool
	BatchedParallel bool
	Parallel        int
	ContextPerSeq   int
	GPULayers       int
	Advanced        *types.LlamaAdvanced
	FromWorker      bool
}

// ownerShapeChangeR910 — набор изменений для тела /api/models/reload.
type ownerShapeChangeR910 struct {
	Fields map[string]interface{}
	Names  []string
}

func (c ownerShapeChangeR910) empty() bool { return len(c.Fields) == 0 }

// currentOwnerShapeR910 читает /api/v1/cppworker/config/runtime. Этот endpoint
// уже отдаёт фактические batch/kv/flash/mmap/batched/parallel/gpu_layers для копии, в
// отличие от /api/models (там нет flash/mmap). advanced берём из метрик:
// worker /api/models отдаёт его, поллер теперь сохраняет.
func (p *Proxy) currentOwnerShapeR910(backendID, modelName string) (ownerShapeCurrentR910, error) {
	out := ownerShapeCurrentR910{}
	if p == nil {
		return out, fmt.Errorf("proxy is nil")
	}
	base := p.backendHTTPAddrByID(backendID)
	if base == "" {
		return out, fmt.Errorf("backend %q not found", backendID)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(base + "/api/v1/cppworker/config/runtime")
	if err != nil {
		return out, fmt.Errorf("runtime config request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return out, fmt.Errorf("runtime config returned HTTP %d", resp.StatusCode)
	}
	var payload struct {
		LoadedModels []struct {
			Name            string `json:"name"`
			State           string `json:"state"`
			BatchSize       int    `json:"batch_size"`
			KVCacheType     string `json:"kv_cache_type"`
			FlashAttnType   int    `json:"flash_attn_type"`
			UseMmap         bool   `json:"use_mmap"`
			BatchedParallel bool   `json:"batched_parallel"`
			Parallel        int    `json:"parallel"`
			ContextPerSeq   int    `json:"context_per_seq"`
			GPULayers       int    `json:"gpu_layers"`
		} `json:"loaded_models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return out, fmt.Errorf("runtime config decode failed: %w", err)
	}
	found := false
	for _, m := range payload.LoadedModels {
		if !modelNameMatches(m.Name, modelName) {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(m.State), "loaded") {
			continue
		}
		out.BatchSize = m.BatchSize
		out.KVCacheType = m.KVCacheType
		out.FlashAttnType = m.FlashAttnType
		out.UseMmap = m.UseMmap
		out.BatchedParallel = m.BatchedParallel
		out.Parallel = m.Parallel
		out.ContextPerSeq = m.ContextPerSeq
		out.GPULayers = m.GPULayers
		out.FromWorker = true
		found = true
		break
	}
	if !found {
		return out, fmt.Errorf("loaded model %q not found in runtime config", modelName)
	}
	if loaded, ok := p.loadedLlamaCppModelR910(backendID, modelName); ok {
		out.Advanced = loaded.Advanced
	}
	return out, nil
}

func (p *Proxy) loadedLlamaCppModelR910(backendID, modelName string) (types.LlamaCppModel, bool) {
	if p == nil || p.metricsMgr == nil {
		return types.LlamaCppModel{}, false
	}
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()
	lm := p.metricsMgr.llamaMetrics[backendID]
	if lm == nil {
		return types.LlamaCppModel{}, false
	}
	for _, m := range lm.LoadedModels {
		if modelNameMatches(m.Name, modelName) {
			return m, true
		}
	}
	return types.LlamaCppModel{}, false
}

// ownerShapeChangesR910 — вычислить минимальный набор отличий. Параллельность и
// окно намеренно не входят: клиент не должен менять распределение слотов, а
// окно ведёт preflight.
func ownerShapeChangesR910(cur ownerShapeCurrentR910, fields RequestLoadParams) ownerShapeChangeR910 {
	out := ownerShapeChangeR910{Fields: make(map[string]interface{}, 4)}
	if fields.BatchSize != nil && *fields.BatchSize != cur.BatchSize {
		out.Fields["batchSize"] = *fields.BatchSize
		out.Names = append(out.Names, "batchSize")
	}
	if fields.KVCacheType != nil && strings.TrimSpace(*fields.KVCacheType) != "" &&
		!strings.EqualFold(strings.TrimSpace(*fields.KVCacheType), cur.KVCacheType) {
		out.Fields["kvCacheType"] = *fields.KVCacheType
		out.Names = append(out.Names, "kvCacheType")
	}
	if fields.FlashAttn != nil && *fields.FlashAttn != cur.FlashAttnType {
		out.Fields["flashAttn"] = *fields.FlashAttn
		out.Names = append(out.Names, "flashAttn")
	}
	if fields.UseMmap != nil && *fields.UseMmap != cur.UseMmap {
		out.Fields["useMmap"] = *fields.UseMmap
		out.Names = append(out.Names, "useMmap")
	}
	// gpu_layers: только явное неотрицательное число. -1/-2 — «все слои»/
	// «auto»: их фактическое значение в runtime config уже развёрнуто, поэтому
	// сравнивать sentinel с числом нельзя (иначе вечный reload). Авто-выбор
	// слоёв остаётся preflight/R900/оператору.
	if fields.GPULayers != nil && *fields.GPULayers >= 0 && *fields.GPULayers != cur.GPULayers {
		out.Fields["gpuLayers"] = *fields.GPULayers
		out.Names = append(out.Names, "gpuLayers")
	}
	if fields.Advanced != nil {
		merged := mergeAdvancedR910(cur.Advanced, fields.Advanced)
		if !reflect.DeepEqual(cur.Advanced, merged) {
			out.Fields["advanced"] = merged
			out.Names = append(out.Names, "advanced")
		}
	}
	return out
}

func mergeAdvancedR910(current, patch *types.LlamaAdvanced) *types.LlamaAdvanced {
	if patch == nil {
		return current
	}
	merged := types.LlamaAdvanced{}
	if current != nil {
		merged = *current.Clone()
	}
	raw, err := json.Marshal(patch)
	if err != nil {
		return patch
	}
	_ = json.Unmarshal(raw, &merged)
	return &merged
}

// ownerShapeBusyR910 — описание чужих активных сессий/стримов, которые не дают
// менять shape. Владелец текущего запроса и его же chat не считаются чужими.
func (p *Proxy) ownerShapeBusyR910(backendID, modelName, ownerChatKey, currentSessionID string) (int, []types.Session) {
	if p == nil {
		return 0, nil
	}
	streams := p.activeStreamsOnModel(backendID, modelName)
	var active []types.Session
	if p.sessionMgr == nil {
		return streams, nil
	}
	now := time.Now()
	idleTTL := p.sessionMgr.idleTTL
	if idleTTL <= 0 {
		idleTTL = 5 * time.Minute
	}
	for _, s := range p.sessionMgr.GetAllSnapshots() {
		if !modelNameMatches(s.Model, modelName) || s.BackendID != backendID {
			continue
		}
		if s.ID == currentSessionID || (ownerChatKey != "" && s.ChatKey == ownerChatKey) {
			continue
		}
		activeStream := s.HasActiveStream
		recent := !s.LastRequestAt.IsZero() && now.Sub(s.LastRequestAt) < idleTTL
		if activeStream || recent {
			active = append(active, s)
		}
	}
	return streams, active
}

// applyOwnerShapeParamsR910 — проверить owner/занятость и применить отличия
// через sync reload. Возвращает true, если запрос уже завершён отказом/ошибкой;
// false — можно продолжать inference. Для не-владельца всегда false (поля
// игнорируются, как и раньше).
func (p *Proxy) applyOwnerShapeParamsR910(
	w http.ResponseWriter, r *http.Request,
	backendID, modelName, currentSessionID string, body []byte,
) bool {
	if p == nil || r == nil || backendID == "" || modelName == "" {
		return false
	}
	fields := ExtractRequestLoadParams(body)
	if fields.BatchSize == nil && fields.KVCacheType == nil && fields.FlashAttn == nil &&
		fields.UseMmap == nil && fields.GPULayers == nil && fields.Advanced == nil {
		return false
	}
	chat, _ := chatIdentityFromContextR910(r.Context())
	if chat.Key == "" {
		return false
	}
	owner, owned := p.ModelOwnershipR910(backendID, modelName)
	if !owned || !ownershipChatPrivilegesActiveR910(owner, chat.Key) {
		return false
	}
	cur, err := p.currentOwnerShapeR910(backendID, modelName)
	if err != nil {
		// Не читаются текущие параметры (старый/чужой воркер, временная
		// недоступность runtime config): не применяем shape-изменение, но и не
		// ломаем основной inference-запрос. Оператор увидит факт в логе и
		// заголовке X-LB-Owner-Shape.
		logger.Get().Warnw("R910: owner shape change skipped — current runtime params unavailable",
			"backend", backendID, "model", modelName, "error", err)
		if w != nil {
			w.Header().Set("X-LB-Owner-Shape", "ignored_current_unavailable")
		}
		setModelRequestDiagOwnerR910(r.Context(), owner)
		setModelRequestDiagDecisionR910(r.Context(), "owner_shape_skipped_unavailable")
		return false
	}
	changes := ownerShapeChangesR910(cur, fields)
	gpuLayersEffectiveOther := false
	// Воркер вправе снизить запрошенное число GPU-слоёв по памяти. Если этот
	// же chat уже просил такое значение, а runtime config всё ещё показывает
	// другое, не устраиваем reload-цикл: один и тот же запрос не должен
	// бесконечно перезагружать модель. Другое значение — новое решение.
	if fields.GPULayers != nil && owner.ShapeGpuLayers != nil &&
		*owner.ShapeGpuLayers == *fields.GPULayers &&
		owner.ShapeGpuLayersEffective != nil && *owner.ShapeGpuLayersEffective == cur.GPULayers {
		if _, ok := changes.Fields["gpuLayers"]; ok {
			delete(changes.Fields, "gpuLayers")
			names := changes.Names[:0]
			for _, n := range changes.Names {
				if n != "gpuLayers" {
					names = append(names, n)
				}
			}
			changes.Names = names
			gpuLayersEffectiveOther = true
			if w != nil {
				w.Header().Set("X-LB-Owner-Shape",
					fmt.Sprintf("gpu_layers_requested_%d_effective_%d", *fields.GPULayers, cur.GPULayers))
			}
			logger.Get().Infow("R910: gpu_layers owner request already applied differently by worker — skipping repeated reload",
				"backend", backendID, "model", modelName,
				"requested_gpu_layers", *fields.GPULayers, "effective_gpu_layers", cur.GPULayers)
		}
	}
	if changes.empty() {
		setModelRequestDiagOwnerR910(r.Context(), owner)
		if gpuLayersEffectiveOther {
			setModelRequestDiagDecisionR910(r.Context(), "owner_shape_gpu_layers_effective_other")
		} else {
			setModelRequestDiagDecisionR910(r.Context(), "owner_shape_unchanged")
		}
		return false
	}
	streams, active := p.ownerShapeBusyR910(backendID, modelName, owner.ChatKey, currentSessionID)
	if streams > 0 || len(active) > 0 {
		writeOwnerShapeRefusalR910(w, http.StatusConflict,
			"owner_shape_busy", "model has active sessions or streams",
			backendID, modelName, changes.Names, active, []map[string]interface{}{
				{"param": "active_streams", "value": streams, "preferred": 0},
				{"param": "other_active_sessions", "value": len(active), "preferred": 0},
			}, 30,
			"wait until other active sessions finish, then repeat the request with the same parameters")
		setModelRequestDiagOwnerR910(r.Context(), owner)
		setModelRequestDiagDecisionR910(r.Context(), "owner_shape_busy")
		return true
	}
	payload := map[string]interface{}{
		"name":  modelName,
		"force": true,
		// reload не должен менять планировщик из-за autoEnableBatchedParallel:
		// сохраняем фактическое значение, если владелец не просил менять parallel.
		"enableBatchedParallel": cur.BatchedParallel,
	}
	for k, v := range changes.Fields {
		payload[k] = v
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		writeOwnerShapeRefusalR910(w, http.StatusInternalServerError,
			"owner_shape_payload", "could not encode parameter change",
			backendID, modelName, changes.Names, nil, nil, 5, "retry the request")
		setModelRequestDiagOwnerR910(r.Context(), owner)
		setModelRequestDiagDecisionR910(r.Context(), "owner_shape_reload_failed")
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), ownerShapeReloadTimeoutR910)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		p.backendHTTPAddrByID(backendID)+"/api/models/reload?wait=true&waitTimeoutSec=300", bytes.NewReader(raw))
	if err != nil {
		writeOwnerShapeRefusalR910(w, http.StatusInternalServerError,
			"owner_shape_request", err.Error(), backendID, modelName, changes.Names, nil, nil, 5, "retry the request")
		setModelRequestDiagOwnerR910(r.Context(), owner)
		setModelRequestDiagDecisionR910(r.Context(), "owner_shape_reload_failed")
		return true
	}
	req.Header.Set("Content-Type", "application/json")
	applyWorkerAdminTokenR307(req.Header, "/api/models/reload", p.workerAdminToken(backendID))
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		writeOwnerShapeRefusalR910(w, http.StatusServiceUnavailable,
			"owner_shape_reload_failed", err.Error(), backendID, modelName, changes.Names,
			active, []map[string]interface{}{
				{"param": "model_params", "preferred": "retry after reload/load completes"},
			}, 10, "the model reload could not be confirmed; repeat the request after a short wait")
		setModelRequestDiagOwnerR910(r.Context(), owner)
		setModelRequestDiagDecisionR910(r.Context(), "owner_shape_reload_failed")
		return true
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusAccepted {
		// wait=true не успел (или старый воркер): reload продолжается в фоне.
		// Не повторяем его здесь; клиент получит Retry-After, а параметры
		// доедут после завершения загрузки.
		writeOwnerShapeRefusalR910(w, http.StatusServiceUnavailable,
			"owner_shape_reload_pending", "parameter reload is still running in the background",
			backendID, modelName, changes.Names, nil, []map[string]interface{}{
				{"param": "model_params", "preferred": "retry after the model reload completes"},
			}, 5, "repeat the request after a short wait")
		setModelRequestDiagOwnerR910(r.Context(), owner)
		setModelRequestDiagDecisionR910(r.Context(), "owner_shape_reload_pending")
		return true
	}
	if resp.StatusCode != http.StatusOK {
		status := http.StatusBadGateway
		switch {
		case resp.StatusCode == http.StatusConflict, resp.StatusCode == http.StatusUnprocessableEntity, resp.StatusCode == http.StatusLocked:
			status = resp.StatusCode
		case resp.StatusCode >= 400 && resp.StatusCode < 500:
			status = resp.StatusCode
		case resp.StatusCode == http.StatusServiceUnavailable:
			status = http.StatusServiceUnavailable
		}
		writeOwnerShapeRefusalR910(w, status,
			"owner_shape_reload_failed", "worker rejected or failed parameter reload",
			backendID, modelName, changes.Names, nil, []map[string]interface{}{
				{"param": "model_params", "preferred": "wait for the model/worker to become available"},
			}, 30, "worker body: "+truncateStringR910(string(respBody), 1024))
		setModelRequestDiagOwnerR910(r.Context(), owner)
		setModelRequestDiagDecisionR910(r.Context(), "owner_shape_reload_failed")
		return true
	}
	// Успех: фиксируем факт в ownership и обновляем кэш модели, чтобы
	// следующий запрос не вызвал ту же перезагрузку повторно. Для gpu_layers
	// запоминаем именно запрошенное значение: воркер мог снизить фактическое,
	// и сравнение с фактическим иначе дало бы вечный reload.
	var gpuLayersToNote, gpuLayersEffectiveToNote *int
	if _, ok := changes.Fields["gpuLayers"]; ok {
		gpuLayersToNote = fields.GPULayers
	}
	p.updateOwnerShapeMetricsR910(backendID, modelName, respBody)
	if gpuLayersToNote != nil {
		// Фактическое значение — то, что воркер реально оставил (он мог снизить
		// его по памяти). Runtime config авторитетнее кэша ответа reload.
		if after, err := p.currentOwnerShapeR910(backendID, modelName); err == nil {
			v := after.GPULayers
			gpuLayersEffectiveToNote = &v
		} else if loaded, ok := p.loadedLlamaCppModelR910(backendID, modelName); ok {
			v := loaded.NumGPULayers
			gpuLayersEffectiveToNote = &v
		}
	}
	p.noteOwnerShapeAppliedR910(backendID, modelName, owner.ChatKey, changes.Names,
		gpuLayersToNote, gpuLayersEffectiveToNote)
	logger.Get().Infow("R910: owner shape parameters applied",
		"backend", backendID, "model", modelName, "params", changes.Names)
	setModelRequestDiagOwnerR910(r.Context(), owner)
	setModelRequestDiagDecisionR910(r.Context(), "owner_shape_reload")
	return false
}

// ApplyOwnerShapeFromMonitorR910 — R910: адаптер Monitor-API для shape-полей
// текущего владельца копии. Он не дублирует правила: подставляет владельца в
// chat-контекст запроса и вызывает тот же applyOwnerShapeParamsR910, что и
// inference-путь (owner-busy, diff, sync reload, X-LB-Owner-Shape). Поэтому
// оператор меняет shape от имени владельца, но не обходит его ограничения.
//
// Возвращает true, если hook уже записал отказ/ошибку в w (вызывающий не должен
// писать ответ повторно). false — hook вернулся штатно (изменение применено или
// менять нечего).
func (p *Proxy) ApplyOwnerShapeFromMonitorR910(
	w http.ResponseWriter, r *http.Request,
	backendID, modelName string, body []byte,
) bool {
	if p == nil || r == nil || backendID == "" || modelName == "" {
		return false
	}
	owner, ok := p.ModelOwnershipR910(backendID, modelName)
	if !ok || owner.ChatKey == "" {
		return false
	}
	req := withChatScopeR910(r)
	if req == nil {
		return false
	}
	setChatIdentityInContextR910(req.Context(), ChatIdentityR910{
		ID:           owner.ChatID,
		Key:          owner.ChatKey,
		Source:       owner.ChatSource,
		ClientKey:    owner.ClientKey,
		ClientSource: owner.ClientSource,
	})
	return p.applyOwnerShapeParamsR910(w, req, backendID, modelName, "", body)
}

// updateOwnerShapeMetricsR910 — обновить кэш загруженной модели по ответу
// worker /api/models/reload. Без этого повторный запрос того же владельца до
// очередного poll видел бы старые параметры и запускал reload снова.
func (p *Proxy) updateOwnerShapeMetricsR910(backendID, modelName string, body []byte) {
	if p == nil || p.metricsMgr == nil {
		return
	}
	var resp struct {
		Model *struct {
			Name            string               `json:"name"`
			ContextSize     int                  `json:"contextSize"`
			ContextPerSeq   int                  `json:"contextPerSeq"`
			BatchSize       int                  `json:"batchSize"`
			KVCacheType     string               `json:"kvCacheType"`
			FlashAttnType   int                  `json:"flashAttnType"`
			UseMmap         bool                 `json:"useMmap"`
			Parallel        int                  `json:"parallel"`
			BatchedParallel bool                 `json:"batchedParallel"`
			Advanced        *types.LlamaAdvanced `json:"advanced"`
			GPULayers       int                  `json:"gpuLayers"`
		} `json:"model"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.Model == nil {
		return
	}
	m := resp.Model
	p.metricsMgr.mu.Lock()
	defer p.metricsMgr.mu.Unlock()
	lm := p.metricsMgr.llamaMetrics[backendID]
	if lm == nil {
		lm = &types.LlamaCppMetrics{}
		p.metricsMgr.llamaMetrics[backendID] = lm
	}
	found := false
	for i := range lm.LoadedModels {
		if !modelNameMatches(lm.LoadedModels[i].Name, modelName) {
			continue
		}
		lm.LoadedModels[i].ContextLength = m.ContextSize
		lm.LoadedModels[i].ContextPerSeq = m.ContextPerSeq
		lm.LoadedModels[i].BatchSize = m.BatchSize
		lm.LoadedModels[i].KvCacheType = m.KVCacheType
		lm.LoadedModels[i].FlashAttnType = m.FlashAttnType
		lm.LoadedModels[i].UseMmap = m.UseMmap
		lm.LoadedModels[i].Parallel = m.Parallel
		lm.LoadedModels[i].Advanced = m.Advanced
		lm.LoadedModels[i].NumGPULayers = m.GPULayers
		lm.LoadedModels[i].State = "loaded"
		found = true
		break
	}
	if !found {
		lm.LoadedModels = append(lm.LoadedModels, types.LlamaCppModel{
			Name:          modelName,
			State:         "loaded",
			ContextLength: m.ContextSize,
			ContextPerSeq: m.ContextPerSeq,
			BatchSize:     m.BatchSize,
			KvCacheType:   m.KVCacheType,
			FlashAttnType: m.FlashAttnType,
			UseMmap:       m.UseMmap,
			Parallel:      m.Parallel,
			Advanced:      m.Advanced,
			NumGPULayers:  m.GPULayers,
		})
	}
	if m.ContextPerSeq > 0 {
		if c := p.nctxReload; c != nil {
			c.SetLastKnownNCtxForModel(backendID, modelName, m.ContextPerSeq)
		}
	}
}

func (p *Proxy) noteOwnerShapeAppliedR910(backendID, modelName, chatKey string, names []string, gpuLayers *int, gpuLayersEffective *int) {
	if p == nil || backendID == "" || modelName == "" {
		return
	}
	key := modelOwnershipKeyR910(backendID, modelName)
	now := time.Now()
	p.modelOwnersMu.Lock()
	rec, ok := p.modelOwners[key]
	if !ok || rec.ChatKey != chatKey {
		p.modelOwnersMu.Unlock()
		return
	}
	rec.ShapeChangedAt = now
	rec.ShapeParams = append(rec.ShapeParams[:0], names...)
	if gpuLayers != nil {
		v := *gpuLayers
		rec.ShapeGpuLayers = &v
	}
	if gpuLayersEffective != nil {
		v := *gpuLayersEffective
		rec.ShapeGpuLayersEffective = &v
	}
	rec.LastSeenAt = now
	rec.LeaseUntil = now.Add(modelOwnershipLeaseR910)
	p.modelOwners[key] = rec
	p.modelOwnersMu.Unlock()
	p.markModelOwnersChangedR910(true)
}

// writeOwnerShapeRefusalR910 — структурированный отказ. В blocking[] всегда
// есть param/value/preferred, чтобы клиент мог понять, что именно мешает, и
// какой параметр/условие предпочтительны.
func writeOwnerShapeRefusalR910(
	w http.ResponseWriter, status int,
	reason, message, backendID, modelName string,
	requested []string, active []types.Session,
	blocking []map[string]interface{}, retryAfterSec int, preferred string,
) {
	if blocking == nil {
		blocking = []map[string]interface{}{}
	}
	if len(blocking) == 0 {
		blocking = append(blocking, map[string]interface{}{
			"param": "model_params", "preferred": preferred,
		})
	}
	for i := range blocking {
		if _, ok := blocking[i]["preferred"]; !ok {
			blocking[i]["preferred"] = preferred
		}
	}
	sessions := make([]map[string]interface{}, 0, len(active))
	for _, s := range active {
		sessions = append(sessions, map[string]interface{}{
			"session_id":        s.ID,
			"chat_id":           s.ChatID,
			"has_active_stream": s.HasActiveStream,
			"idle_seconds":      int(time.Since(s.LastRequestAt).Seconds()),
		})
	}
	body := map[string]interface{}{
		"error":             message,
		"reason":            reason,
		"backend_id":        backendID,
		"model":             modelName,
		"requested_changes": requested,
		"blocking":          blocking,
		"preferred":         preferred,
		"retry_after_sec":   retryAfterSec,
	}
	if len(sessions) > 0 {
		body["sessions"] = sessions
	}
	if retryAfterSec > 0 {
		w.Header().Set("Retry-After", fmt.Sprintf("%d", retryAfterSec))
	}
	writeJSON(w, status, body)
}

func truncateStringR910(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
