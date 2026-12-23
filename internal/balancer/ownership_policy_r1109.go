// ownership_policy_r1109.go — R1109: явные уровни владения копией модели.
//
// До R1109 ownership был одним флагом «чат, который инициировал загрузку» и
// одновременно давал права на shape/window/reasoning/lease всей копии. На
// смешанном slotPlan это неверно: копию обслуживают несколько чатов, и
// «владелец» одного чата не должен управлять чужим слотом.
//
// Здесь вводится режим:
//   - exclusive — один слот, chat может быть владельцем (legacy R910);
//   - shared — смешанный slotPlan (несколько слотов/классов), Chat* хранит только loadInitiator,
//     конфигурацией управляет оператор/профиль, а не чат.
package balancer

import (
	"strings"
	"time"

	"ollama-loadbalancer/pkg/types"
)

const (
	modelOwnershipModeExclusiveR1109 = "exclusive"
	modelOwnershipModeSharedR1109    = "shared"

	modelConfigAuthorityOperatorR1109 = "operator"
	modelConfigAuthorityChatR1109     = "chat"
)

// ownershipModeOfR910 — нормализованный режим записи. Старые записи без Mode
// считаются exclusive: до R1101 смешанных планов в ownership не было.
func ownershipModeOfR910(rec modelOwnershipR910) string {
	if strings.TrimSpace(rec.Mode) == modelOwnershipModeSharedR1109 {
		return modelOwnershipModeSharedR1109
	}
	return modelOwnershipModeExclusiveR1109
}

// ownershipLeaseActiveR910 — lease реально ограничивает права. Пустой/истёкший
// lease не даёт chat-владельцу эксклюзивных действий; запись остаётся только
// исторической/диагностической.
func ownershipLeaseActiveR910(rec modelOwnershipR910) bool {
	return !rec.LeaseUntil.IsZero() && time.Now().Before(rec.LeaseUntil)
}

// ownershipChatPrivilegesActiveR910 — чат является эксклюзивным владельцем:
// режим exclusive, lease жив, ChatKey совпал.
func ownershipChatPrivilegesActiveR910(rec modelOwnershipR910, chatKey string) bool {
	return chatKey != "" &&
		ownershipModeOfR910(rec) == modelOwnershipModeExclusiveR1109 &&
		rec.ChatKey == chatKey &&
		ownershipLeaseActiveR910(rec)
}

func slotPlanIsSharedR1109(plan *types.SlotPlan) bool {
	if plan == nil {
		return false
	}
	return plan.SlotCount() > 1 || len(plan.Classes) > 1
}

func profileIsSharedR1109(prof types.LlamaCppModelProfile) bool {
	// R1109: shared — это именно смешанный slotPlan (несколько слотов/классов).
	// Legacy parallel>1 без плана сохраняет R910-семантику одного owner-чата.
	return slotPlanIsSharedR1109(prof.SlotPlan)
}

// loadedCopyIsSharedR1109 — копия реально загружена как многослотовая. Это
// главный источник истины: оператор мог применить план, а профиль — уже
// изменить/удалить. Если метрик ещё нет (claim до load), caller передаёт план
// явно.
func (p *Proxy) loadedCopyIsSharedR1109(backendID, modelName string) bool {
	if p == nil || backendID == "" || modelName == "" {
		return false
	}
	if p.metricsMgr != nil {
		if lm, ok := p.metricsMgr.SnapshotLlamaCppMetrics(backendID); ok && lm != nil {
			for _, m := range lm.LoadedModels {
				if !modelNameMatches(m.Name, modelName) {
					continue
				}
				// R1109: shared определяется явным смешанным планом, а не
				// просто числом слотов: uniform parallel=2 без plan — legacy
				// R910-режим с chat-owner (совместимость существующих сценариев).
				if len(m.SlotClasses) > 1 {
					return true
				}
				if m.SlotPlan != nil && slotPlanIsSharedR1109(m.SlotPlan) {
					return true
				}
			}
		}
	}
	if prof, ok := p.GetModelProfile(modelName); ok && profileIsSharedR1109(prof) {
		return true
	}
	if dp, ok := p.GetDefaultModelProfile(); ok && profileIsSharedR1109(dp) {
		return true
	}
	return false
}

// ownershipModeForLoadR1109 — режим для только что инициируемой загрузки.
// plan — план из запроса/opReq, если он уже известен.
func (p *Proxy) ownershipModeForLoadR1109(backendID, modelName string, plan *types.SlotPlan) string {
	if slotPlanIsSharedR1109(plan) || p.loadedCopyIsSharedR1109(backendID, modelName) {
		return modelOwnershipModeSharedR1109
	}
	return modelOwnershipModeExclusiveR1109
}

// EffectiveOwnershipModeR1109 — публичный режим для API/монитора.
func (p *Proxy) EffectiveOwnershipModeR1109(backendID, modelName string) string {
	if p != nil && p.loadedCopyIsSharedR1109(backendID, modelName) {
		return modelOwnershipModeSharedR1109
	}
	return modelOwnershipModeExclusiveR1109
}

// EffectiveConfigAuthorityR1109 — кто владеет конфигурацией копии.
func (p *Proxy) EffectiveConfigAuthorityR1109(backendID, modelName string) string {
	if p == nil || p.EffectiveOwnershipModeR1109(backendID, modelName) == modelOwnershipModeSharedR1109 {
		return modelConfigAuthorityOperatorR1109
	}
	if owner, ok := p.ModelOwnershipR910(backendID, modelName); ok &&
		ownershipModeOfR910(owner) == modelOwnershipModeExclusiveR1109 &&
		ownershipLeaseActiveR910(owner) {
		if owner.ConfigAuthority != "" {
			return owner.ConfigAuthority
		}
		return modelConfigAuthorityChatR1109
	}
	return modelConfigAuthorityOperatorR1109
}
