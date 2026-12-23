// model_ownership.go — R910 (2026-12-18): владелец загруженной модели.
//
// ВЛАДЕЛЕЦ — ЧАТ, а не пользователь целиком и не внутренний sessionID.
// ChatKey вычисляется в chat_identity.go и переживает смену sessionID/сжатие
// истории (через сохранённый ключ R252). Владелец фиксируется, когда именно
// этот чат инициировал загрузку копии модели. Чат, которому выдали уже
// загруженную копию, владельцем не становится.
//
// Аренда (LeaseUntil) обновляется запросами владельца. Она нужна, чтобы
// отличить «чат ещё работает с моделью» от «модель освободилась»: при
// реализации выбора/вытеснения истёкшая аренда делает копию кандидатом на
// переиспользование. Пока это состояние только наблюдаемо в диагностике.
package balancer

import (
	"sort"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// modelOwnershipLeaseR910 — окно, в течение которого владелец считается
// активным после последнего запроса своего чата. Не env: это продуктовый
// дефолт, который позже можно вынести в настройки WebUI.
const modelOwnershipLeaseR910 = 30 * time.Minute

// modelOwnershipR910 — запись владения одной копией модели на бэкенде.
type modelOwnershipR910 struct {
	BackendID string `json:"backendId"`
	Model     string `json:"model"`
	// R1109: Mode разделяет exclusive (один слот/один чат) и shared
	// (смешанный slotPlan). В shared Chat* — это loadInitiator, а не
	// исключительный владелец. ConfigAuthority — operator|chat.
	Mode            string    `json:"mode,omitempty"`
	ConfigAuthority string    `json:"configAuthority,omitempty"`
	ChatID          string    `json:"chatId,omitempty"`
	ChatKey         string    `json:"chatKey,omitempty"`
	ChatSource      string    `json:"chatSource,omitempty"`
	ClientKey       string    `json:"clientKey,omitempty"`
	ClientSource    string    `json:"clientSource,omitempty"`
	Since           time.Time `json:"since"`
	LastSeenAt      time.Time `json:"lastSeenAt"`
	LeaseUntil      time.Time `json:"leaseUntil"`
	// R910: owner-управляемое состояние reasoning. Меняется явным think/его
	// алиасами от владельца (без перезагрузки) и подмешивается в последующие
	// запросы к этой копии, если клиент не задал reasoning сам.
	ReasoningOverride  *bool     `json:"reasoningOverride,omitempty"`
	ReasoningSource    string    `json:"reasoningSource,omitempty"`
	ReasoningUpdatedAt time.Time `json:"reasoningUpdatedAt,omitempty"`
	// R910: последнее применённое владельцем изменение shape-параметров
	// (batch/kv/flash/mmap/advanced/gpu_layers). Для диагностики «кто и что менял».
	ShapeChangedAt time.Time `json:"shapeChangedAt,omitempty"`
	ShapeParams    []string  `json:"shapeParams,omitempty"`
	// R910: последнее запрошенное владельцем значение gpu_layers. Нужно,
	// чтобы один и тот же запрос не перезагружал модель бесконечно, если
	// воркер снизил фактическое число слоёв из-за памяти (см. owner-shape).
	ShapeGpuLayers *int `json:"shapeGpuLayers,omitempty"`
	// ShapeGpuLayersEffective — фактическое число слоёв после последнего
	// успешного reload. Нужно отличать «воркер снова снизил» от «модель
	// перезагрузил кто-то другой и фактическое значение изменилось».
	ShapeGpuLayersEffective *int `json:"shapeGpuLayersEffective,omitempty"`
}

func modelOwnershipKeyR910(backendID, modelName string) string {
	return modelMissingKey(backendID, modelName)
}

// claimModelOwnershipR910 — совместимая обёртка: режим определяется по
// текущему загруженному составу/профилю. Пути, которые уже знают slotPlan
// загрузки, должны вызывать claimModelOwnershipForLoadR1109.
func (p *Proxy) claimModelOwnershipR910(backendID, modelName string, chat ChatIdentityR910) {
	mode := modelOwnershipModeExclusiveR1109
	if p != nil {
		mode = p.ownershipModeForLoadR1109(backendID, modelName, nil)
	}
	p.claimModelOwnershipWithModeR1109(backendID, modelName, chat, mode)
}

// claimModelOwnershipForLoadR1109 — записать loadInitiator после успешной
// загрузки и выбрать режим по плану/профилю.
func (p *Proxy) claimModelOwnershipForLoadR1109(backendID, modelName string, chat ChatIdentityR910, plan *types.SlotPlan) {
	mode := modelOwnershipModeExclusiveR1109
	if p != nil {
		mode = p.ownershipModeForLoadR1109(backendID, modelName, plan)
	}
	p.claimModelOwnershipWithModeR1109(backendID, modelName, chat, mode)
}

func (p *Proxy) claimModelOwnershipWithModeR1109(backendID, modelName string, chat ChatIdentityR910, mode string) {
	if p == nil || backendID == "" || modelName == "" || chat.Key == "" {
		return
	}
	if mode != modelOwnershipModeSharedR1109 {
		mode = modelOwnershipModeExclusiveR1109
	}
	authority := modelConfigAuthorityChatR1109
	if mode == modelOwnershipModeSharedR1109 {
		authority = modelConfigAuthorityOperatorR1109
	}
	now := time.Now()
	key := modelOwnershipKeyR910(backendID, modelName)
	p.modelOwnersMu.Lock()
	if p.modelOwners == nil {
		p.modelOwners = make(map[string]modelOwnershipR910, 8)
	}
	old := p.modelOwners[key]
	rec := modelOwnershipR910{
		BackendID:       backendID,
		Model:           modelName,
		Mode:            mode,
		ConfigAuthority: authority,
		ChatID:          chat.ID,
		ChatKey:         chat.Key,
		ChatSource:      chat.Source,
		ClientKey:       chat.ClientKey,
		ClientSource:    chat.ClientSource,
		Since:           now,
		LastSeenAt:      now,
		LeaseUntil:      now.Add(modelOwnershipLeaseR910),
	}
	// Одна и та же копия перезагружается тем же чатом — сохраняем исходный
	// Since, чтобы UI не показывал ложную смену инициатора. Owner-only
	// reasoning переносим только для exclusive-режима: в shared-копии один
	// чат не должен наследовать глобальный reasoning-дефолт.
	if old.ChatKey == chat.Key && !old.Since.IsZero() {
		rec.Since = old.Since
		if ownershipModeOfR910(old) == modelOwnershipModeExclusiveR1109 {
			rec.ReasoningOverride = old.ReasoningOverride
			rec.ReasoningSource = old.ReasoningSource
			rec.ReasoningUpdatedAt = old.ReasoningUpdatedAt
		}
	}
	p.modelOwners[key] = rec
	p.modelOwnersMu.Unlock()
	p.markModelOwnersChangedR910(true)
}

// AssignModelOwnershipR910 — R910: ручное назначение владельца оператором
// через WebUI Monitor/API. В отличие от claim при загрузке, запись создаётся
// или меняется без ожидания новой загрузки копии. Вызывающий код (API) обязан
// убедиться, что чат активен именно на этой копии backend+model: иначе ключ
// чата не совпадёт с будущими запросами и владение останется мёртвым.
func (p *Proxy) AssignModelOwnershipR910(backendID, modelName string, chat ChatIdentityR910) bool {
	if p == nil || backendID == "" || modelName == "" || chat.Key == "" {
		return false
	}
	// R1109: общая копия (смешанный slotPlan) не имеет chat-владельца;
	// оператор управляет конфигурацией через профиль. Ручное назначение
	// «владельца чата» на shared-копии запрещено, чтобы не вернуть хаос.
	if p.loadedCopyIsSharedR1109(backendID, modelName) {
		return false
	}
	now := time.Now()
	key := modelOwnershipKeyR910(backendID, modelName)
	p.modelOwnersMu.Lock()
	if p.modelOwners == nil {
		p.modelOwners = make(map[string]modelOwnershipR910, 8)
	}
	if old, ok := p.modelOwners[key]; ok && old.ChatKey == chat.Key && !old.Since.IsZero() {
		// Оператор повторно подтвердил того же владельца: это не смена
		// владения, поэтому не сбрасываем его reasoning и shape-историю.
		old.BackendID = backendID
		old.Model = modelName
		old.Mode = modelOwnershipModeExclusiveR1109
		old.ConfigAuthority = modelConfigAuthorityChatR1109
		old.ChatID = chat.ID
		old.ChatSource = chat.Source
		old.ClientKey = chat.ClientKey
		old.ClientSource = chat.ClientSource
		old.LastSeenAt = now
		old.LeaseUntil = now.Add(modelOwnershipLeaseR910)
		p.modelOwners[key] = old
		p.modelOwnersMu.Unlock()
		p.markModelOwnersChangedR910(true)
		return true
	}
	p.modelOwnersMu.Unlock()

	p.claimModelOwnershipWithModeR1109(backendID, modelName, chat, modelOwnershipModeExclusiveR1109)
	return true
}

// touchOwnerForChatModelR910 — обновить аренду, если этот чат уже владеет
// моделью. Вызывается на каждом запросе после разрешения ChatKey; backend не
// обязателен (обновляются все копии этой модели, принадлежащие чату).
func (p *Proxy) touchOwnerForChatModelR910(chatKey, modelName string) {
	if p == nil || chatKey == "" || modelName == "" {
		return
	}
	now := time.Now()
	changed := false
	p.modelOwnersMu.Lock()
	for key, rec := range p.modelOwners {
		if rec.ChatKey != chatKey || !strings.EqualFold(strings.TrimSpace(rec.Model), strings.TrimSpace(modelName)) {
			continue
		}
		// R1109: чужой/просроченный lease не продлеваем и shared-копию не
		// превращаем в chat-owned. Истёкший владелец должен быть назначен
		// заново оператором или новым claim после загрузки.
		if ownershipModeOfR910(rec) != modelOwnershipModeExclusiveR1109 ||
			!ownershipLeaseActiveR910(rec) {
			continue
		}
		rec.LastSeenAt = now
		rec.LeaseUntil = now.Add(modelOwnershipLeaseR910)
		p.modelOwners[key] = rec
		changed = true
	}
	p.modelOwnersMu.Unlock()
	if changed {
		p.markModelOwnersChangedR910(false)
	}
}

// touchModelOwnershipIfOwnedR910 — точечное обновление для (backend, model)
// после того, как бэкенд уже выбран/готов.
func (p *Proxy) touchModelOwnershipIfOwnedR910(backendID, modelName, chatKey string) {
	if p == nil || backendID == "" || modelName == "" || chatKey == "" {
		return
	}
	now := time.Now()
	key := modelOwnershipKeyR910(backendID, modelName)
	changed := false
	p.modelOwnersMu.Lock()
	if rec, ok := p.modelOwners[key]; ok && rec.ChatKey == chatKey &&
		ownershipModeOfR910(rec) == modelOwnershipModeExclusiveR1109 &&
		ownershipLeaseActiveR910(rec) {
		rec.LastSeenAt = now
		rec.LeaseUntil = now.Add(modelOwnershipLeaseR910)
		p.modelOwners[key] = rec
		changed = true
	}
	p.modelOwnersMu.Unlock()
	if changed {
		p.markModelOwnersChangedR910(false)
	}
}

// ModelOwnershipR910 — текущий владелец копии (backend, model).
func (p *Proxy) ModelOwnershipR910(backendID, modelName string) (modelOwnershipR910, bool) {
	if p == nil || backendID == "" || modelName == "" {
		return modelOwnershipR910{}, false
	}
	key := modelOwnershipKeyR910(backendID, modelName)
	p.modelOwnersMu.RLock()
	rec, ok := p.modelOwners[key]
	p.modelOwnersMu.RUnlock()
	return rec, ok
}

// ModelOwnershipsR910 — снимок владений для диагностики/API, стабильно
// упорядоченный. Компенсирует отсутствие живой связи с worker: запись
// считается живой, пока модель числится загруженной (проверку делает UI/вызов).
func (p *Proxy) ModelOwnershipsR910() []modelOwnershipR910 {
	if p == nil {
		return nil
	}
	p.modelOwnersMu.RLock()
	out := make([]modelOwnershipR910, 0, len(p.modelOwners))
	for _, rec := range p.modelOwners {
		out = append(out, rec)
	}
	p.modelOwnersMu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].BackendID == out[j].BackendID {
			return out[i].Model < out[j].Model
		}
		return out[i].BackendID < out[j].BackendID
	})
	// R1109: старые записи без Mode получают фактический режим для
	// диагностики/UI. Хранилище при этом не переписывается до следующего claim.
	for i := range out {
		if out[i].Mode == "" {
			out[i].Mode = p.EffectiveOwnershipModeR1109(out[i].BackendID, out[i].Model)
		}
		if out[i].ConfigAuthority == "" {
			if out[i].Mode == modelOwnershipModeSharedR1109 {
				out[i].ConfigAuthority = modelConfigAuthorityOperatorR1109
			} else {
				out[i].ConfigAuthority = modelConfigAuthorityChatR1109
			}
		}
	}
	return out
}

// setModelOwnershipReasoningR910 — обновить owner-default reasoning. Меняет
// только владелец; возвращает false, если запись не найдена/не его.
func (p *Proxy) setModelOwnershipReasoningR910(backendID, modelName, chatKey string, enabled bool, source string) bool {
	if p == nil || backendID == "" || modelName == "" || chatKey == "" {
		return false
	}
	key := modelOwnershipKeyR910(backendID, modelName)
	now := time.Now()
	p.modelOwnersMu.Lock()
	rec, ok := p.modelOwners[key]
	if !ok || rec.ChatKey != chatKey ||
		ownershipModeOfR910(rec) != modelOwnershipModeExclusiveR1109 ||
		!ownershipLeaseActiveR910(rec) {
		p.modelOwnersMu.Unlock()
		return false
	}
	v := enabled
	rec.ReasoningOverride = &v
	rec.ReasoningSource = source
	rec.ReasoningUpdatedAt = now
	rec.LastSeenAt = now
	rec.LeaseUntil = now.Add(modelOwnershipLeaseR910)
	p.modelOwners[key] = rec
	p.modelOwnersMu.Unlock()
	p.markModelOwnersChangedR910(true)
	return true
}

// ReleaseModelOwnershipR910 — снять владельца (ручная выгрузка/переприсвоение).
func (p *Proxy) ReleaseModelOwnershipR910(backendID, modelName string) bool {
	if p == nil || backendID == "" || modelName == "" {
		return false
	}
	key := modelOwnershipKeyR910(backendID, modelName)
	p.modelOwnersMu.Lock()
	_, ok := p.modelOwners[key]
	delete(p.modelOwners, key)
	p.modelOwnersMu.Unlock()
	if ok {
		p.markModelOwnersChangedR910(true)
	}
	return ok
}
