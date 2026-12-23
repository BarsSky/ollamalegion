// owner_window_preflight.go — R910 (2026-12-18): окно загруженной копии —
// собственность владеющего чата.
//
// Если preflight хочет вырастить окно (reload), но модель принадлежит другому
// чату, балансер не имеет права перезагружать эту копию. Он пытается поднять
// НОВУЮ копию с нужным окном на свободном узле (R659); если места нет —
// возвращает структурированный отказ с blocking[]/preferred и не меняет чужую
// модель. Владелец по-прежнему может растить окно своей копии штатным reload.
package balancer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// ownerWindowMutationBlockedR910 — дешёвая проверка для fallback-путей
// (реактивный reload после ошибки upstream). Возвращает владельца и текущий
// чат, если перезагружать окно этой копии нельзя.
func (p *Proxy) ownerWindowMutationBlockedR910(ctx context.Context, backendID, modelName string) (modelOwnershipR910, ChatIdentityR910, bool) {
	if p == nil || backendID == "" || modelName == "" {
		return modelOwnershipR910{}, ChatIdentityR910{}, false
	}
	chat, _ := chatIdentityFromContextR910(ctx)
	// R1109: shared-копия не принадлежит ни одному чату. Менять её окно
	// может только оператор через профиль; клиентские preflight/reload
	// обязаны быть остановлены, а не переходить на «владельца-инициатора».
	if p.loadedCopyIsSharedR1109(backendID, modelName) {
		return modelOwnershipR910{
			BackendID:       backendID,
			Model:           modelName,
			Mode:            modelOwnershipModeSharedR1109,
			ConfigAuthority: modelConfigAuthorityOperatorR1109,
		}, chat, true
	}
	owner, owned := p.ModelOwnershipR910(backendID, modelName)
	if !owned {
		return modelOwnershipR910{}, chat, false
	}
	if ownershipModeOfR910(owner) == modelOwnershipModeSharedR1109 {
		return owner, chat, true
	}
	// R1109: истёкший lease не даёт chat-владельцу права менять окно.
	if !ownershipLeaseActiveR910(owner) {
		return owner, chat, false
	}
	if owner.ChatKey == chat.Key {
		return owner, chat, false
	}
	return owner, chat, true
}

// interceptNonOwnerWindowReloadR910 — вызывается из runInferencePreflight до
// coordinator.RunPreflight. Возвращает handled=true, если ответ уже записан.
func (p *Proxy) interceptNonOwnerWindowReloadR910(
	args runInferencePreflightArgs,
	meta *RequestMeta,
	state *NCtxBackendState,
	cfg NCtxReloadConfig,
) (bool, *PreflightResult) {
	if p == nil || meta == nil || state == nil || args.w == nil || args.r == nil {
		return false, nil
	}
	if !cfg.AutoReloadNCtx {
		return false, nil
	}
	modelName := meta.ModelName
	if modelName == "" {
		modelName = args.model
	}
	if modelName == "" || args.backendID == "" {
		return false, nil
	}
	owner, owned := p.ModelOwnershipR910(args.backendID, modelName)
	chat, _ := chatIdentityFromContextR910(args.r.Context())
	// R1109: shared-копия (смешанный slotPlan) не имеет chat-владельца.
	// Клиентский preflight не может менять окно общей копии — это делает
	// только оператор через профиль. Сначала проверяем, нужен ли вообще reload.
	if p.loadedCopyIsSharedR1109(args.backendID, modelName) || (owned && ownershipModeOfR910(owner) == modelOwnershipModeSharedR1109) {
		sharedOwner := owner
		if !owned {
			sharedOwner = modelOwnershipR910{
				BackendID:       args.backendID,
				Model:           modelName,
				Mode:            modelOwnershipModeSharedR1109,
				ConfigAuthority: modelConfigAuthorityOperatorR1109,
			}
		}
		decision := DecidePreflight(meta, state, cfg)
		if decision.Decision != PreflightReload {
			return false, nil
		}
		target := decision.TargetNCtx
		if target <= 0 {
			target = state.effectivePerSeqNCtx()
		}
		loaded := state.effectivePerSeqNCtx()
		p.writeOwnerWindowGateR910(args.w, http.StatusServiceUnavailable,
			"shared_slot_plan_operator_only",
			modelName, args.backendID, sharedOwner, chat, target, loaded,
			map[string]interface{}{
				"error":            "shared model copy: window changes are operator-only",
				"new_copy_started": false,
				"hint":             "change the slot plan/profile through the operator UI; client requests cannot reload a shared copy",
				"blocking":         []blockingParamR910{windowBlockingParamR910(target, loaded, target)},
			}, 30)
		setModelRequestDiagOwnerR910(args.r.Context(), sharedOwner)
		setModelRequestDiagDecisionR910(args.r.Context(), "shared_slot_plan_operator_only")
		return true, &PreflightResult{Decision: PreflightAsyncReload, TargetNCtx: target}
	}
	if !owned {
		return false, nil
	}
	if ownershipModeOfR910(owner) == modelOwnershipModeSharedR1109 {
		return false, nil
	}
	if !ownershipLeaseActiveR910(owner) {
		// Истёкший lease — chat-владельца больше нет; не блокируем по R910.
		return false, nil
	}
	if owner.ChatKey == chat.Key {
		// Владелец копии: штатный preflight/reload разрешён.
		return false, nil
	}

	// Только если preflight действительно собрался перезагружать окно.
	decision := DecidePreflight(meta, state, cfg)
	if decision.Decision != PreflightReload {
		return false, nil
	}
	target := decision.TargetNCtx
	if target <= 0 {
		target = state.effectivePerSeqNCtx()
	}
	loaded := state.effectivePerSeqNCtx()

	// Подходящая по окну копия уже есть (например, занятая): не трогаем чужую
	// модель и просим повторить запрос — выбор копии под окно направит его туда.
	if p.loadedCopyCoversWindowR910(modelName, target) {
		p.writeOwnerWindowGateR910(args.w, http.StatusServiceUnavailable,
			"owner_window_other_copy_available",
			modelName, args.backendID, owner, chat, target, loaded,
			map[string]interface{}{
				"new_copy_started": false,
				"blocking":         []blockingParamR910{windowBlockingParamR910(target, loaded, target)},
				"hint":             "a loaded copy with a covering window is available; repeat the request — it must not reload the owner's copy",
			}, 5)
		setModelRequestDiagOwnerR910(args.r.Context(), owner)
		setModelRequestDiagDecisionR910(args.r.Context(), "owner_window_other_copy_available")
		return true, &PreflightResult{Decision: PreflightAsyncReload, TargetNCtx: target}
	}

	// Пытаемся поднять новую копию. Клиентский чат становится её владельцем:
	// именно он инициировал загрузку.
	parsed := &parsedRequest{Model: modelName, RawBody: args.body}
	spec := p.requestLoadSpecForColdLoadR909(modelName, parsed)
	if spec != nil && chat.Key != "" {
		spec.Owner = &chat
	}
	bt := types.BackendTypeLlamaCpp
	if b := p.GetBackend(args.backendID); b != nil {
		bt = normalizeBackendType(b.Type)
	}
	plan, started := p.maybeStartColdLoadR659(modelName, bt, target, spec)
	if started {
		logger.Get().Infow("R910: окно принадлежит другому чату — запущена новая копия вместо reload владельца",
			"backend", args.backendID, "model", modelName,
			"new_copy_backend", plan.BackendID, "target_window", target,
			"owner_chat", owner.ChatID, "request_chat", chat.ID)
		p.writeOwnerWindowGateR910(args.w, http.StatusServiceUnavailable,
			"owner_window_new_copy_loading",
			modelName, args.backendID, owner, chat, target, loaded,
			map[string]interface{}{
				"new_copy_started": true,
				"new_copy_backend": plan.BackendID,
				"blocking":         []blockingParamR910{windowBlockingParamR910(target, loaded, target)},
				"hint":             "a new copy with the required window is loading; repeat the request after it becomes ready",
			}, 30)
		setModelRequestDiagOwnerR910(args.r.Context(), owner)
		setModelRequestDiagDecisionR910(args.r.Context(), "owner_window_new_copy_loading")
		return true, &PreflightResult{Decision: PreflightAsyncReload, TargetNCtx: target}
	}

	rejections := p.backendRejectionsR460(modelName, bt, &backendRejectionMoveR480{
		Need: target, NeedSource: "owner_window",
	})
	blocking := blockingParamsFromRejectionsR910(rejections)
	blocking = append([]blockingParamR910{windowBlockingParamR910(target, loaded, target)}, blocking...)
	logger.Get().Warnw("R910: окно принадлежит другому чату, новую копию поднять нельзя",
		"backend", args.backendID, "model", modelName,
		"target_window", target, "owner_chat", owner.ChatID,
		"request_chat", chat.ID, "rejections", len(rejections))
	p.writeOwnerWindowGateR910(args.w, http.StatusServiceUnavailable,
		"owner_window_locked",
		modelName, args.backendID, owner, chat, target, loaded,
		map[string]interface{}{
			"new_copy_started":   false,
			"blocking":           blocking,
			"backend_rejections": rejections,
			"hint":               "wait for capacity/free slots, or ask the owning chat/operator to change the window",
		}, 30)
	setModelRequestDiagOwnerR910(args.r.Context(), owner)
	setModelRequestDiagDecisionR910(args.r.Context(), "owner_window_locked")
	return true, &PreflightResult{Decision: PreflightAsyncReload, TargetNCtx: target}
}

// ownerWindowLockedJSONR910 — JSON-отказ для legacy-пути
// preflightNCtxReloadIfNeeded, который не пишет ответ сам, а возвращает
// errMsg/statusCode вызывающему. Формат совпадает с owner_window_locked
// основного preflight-пути (blocking[] с num_ctx/preferred).
func ownerWindowLockedJSONR910(modelName, backendID string, owner modelOwnershipR910, chat ChatIdentityR910, requested, loaded int) string {
	errorText := "context window of the owned model cannot be changed by another chat"
	reason := "owner_window_locked"
	if ownershipModeOfR910(owner) == modelOwnershipModeSharedR1109 {
		errorText = "shared model copy: window changes are operator-only"
		reason = "shared_slot_plan_operator_only"
	}
	body := map[string]interface{}{
		"error":            errorText,
		"reason":           reason,
		"model":            modelName,
		"backend_id":       backendID,
		"owner":            map[string]interface{}{"chat_id": owner.ChatID, "chat_key": owner.ChatKey},
		"request_chat":     map[string]interface{}{"chat_id": chat.ID, "chat_key": chat.Key},
		"requested_window": requested,
		"loaded_window":    loaded,
		"blocking":         []blockingParamR910{windowBlockingParamR910(requested, loaded, loaded)},
		"retry_after_sec":  30,
	}
	raw, _ := json.Marshal(body)
	return string(raw)
}

func (p *Proxy) writeOwnerWindowGateR910(
	w http.ResponseWriter, status int,
	reason, modelName, backendID string,
	owner modelOwnershipR910, chat ChatIdentityR910,
	target, loaded int,
	extra map[string]interface{},
	retryAfterSec int,
) {
	body := map[string]interface{}{
		"error":      "context window of the owned model cannot be changed by another chat",
		"reason":     reason,
		"model":      modelName,
		"backend_id": backendID,
		"owner": map[string]interface{}{
			"chat_id": owner.ChatID, "chat_key": owner.ChatKey,
			"chat_source": owner.ChatSource, "backend_id": backendID,
			"model": modelName,
		},
		"request_chat": map[string]interface{}{
			"chat_id": chat.ID, "chat_key": chat.Key, "chat_source": chat.Source,
		},
		"requested_window": target,
		"loaded_window":    loaded,
		"retry_after_sec":  retryAfterSec,
	}
	for k, v := range extra {
		body[k] = v
	}
	if retryAfterSec > 0 {
		w.Header().Set("Retry-After", fmt.Sprintf("%d", retryAfterSec))
	}
	writeJSON(w, status, body)
}
