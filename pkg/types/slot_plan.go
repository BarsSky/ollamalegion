package types

const (
	// SlotPlanVersion — текущая версия схемы slot plan.
	SlotPlanVersion = 1
	// SlotPlanPolicyBestFitNoSpill — минимальный достаточный класс; переход в
	// более крупный класс разрешён только явным AllowSpill класса.
	SlotPlanPolicyBestFitNoSpill = "best_fit_no_spill"
)

// SlotPlanClass — один класс логических слотов одной модели.
//
// Count и Ctx — обязательные положительные величины; Ctx задаётся в токенах и
// должен быть кратен 256. Priority — явная операторская метка приоритета (не
// выводится из имени клиента); AllowSpill — явное разрешение этому классу
// занимать более крупный класс, когда все его собственные слоты заняты.
type SlotPlanClass struct {
	Name       string `json:"name"`
	Count      int    `json:"count"`
	Ctx        int    `json:"ctx"`
	Priority   int    `json:"priority,omitempty"`
	AllowSpill bool   `json:"allow_spill,omitempty"`
}

// SlotPlan — ручное распределение слотов модели по контекстным окнам.
//
// TotalCtx — общий KV-пул в токенах; сумма Count×Ctx и Reserve не может его
// превышать. В отличие от обычного parallel здесь слоты имеют РАЗНЫЕ окна, а
// пул один (kv_unified=true). План задаётся только оператором в профиле модели
// или ручной загрузке; клиентский запрос его не задаёт.
type SlotPlan struct {
	Version  int             `json:"version"`
	TotalCtx int             `json:"total_ctx"`
	Reserve  int             `json:"reserve,omitempty"`
	Classes  []SlotPlanClass `json:"classes"`
	Policy   string          `json:"policy,omitempty"`
}

// SlotCount — число логических слотов плана.
func (p *SlotPlan) SlotCount() int {
	if p == nil {
		return 0
	}
	n := 0
	for _, c := range p.Classes {
		if c.Count > 0 {
			n += c.Count
		}
	}
	return n
}

// SumCtx — сумма окон всех слотов (без reserve).
func (p *SlotPlan) SumCtx() int {
	if p == nil {
		return 0
	}
	n := 0
	for _, c := range p.Classes {
		if c.Count > 0 && c.Ctx > 0 {
			n += c.Count * c.Ctx
		}
	}
	return n
}

// MaxCtx — максимальное окно одного слота. Это совместимое contextPerSeq для
// /api/models: один общий n_ctx_seq больше не описывает разные классы.
func (p *SlotPlan) MaxCtx() int {
	if p == nil {
		return 0
	}
	max := 0
	for _, c := range p.Classes {
		if c.Ctx > max {
			max = c.Ctx
		}
	}
	return max
}

// Clone — глубокая копия, чтобы профиль/запрос не делили срезы.
func (p *SlotPlan) Clone() *SlotPlan {
	if p == nil {
		return nil
	}
	out := *p
	if len(p.Classes) > 0 {
		out.Classes = append([]SlotPlanClass(nil), p.Classes...)
	}
	return &out
}

// NormalizePolicy — пустая политика означает best_fit_no_spill.
func (p *SlotPlan) NormalizePolicy() string {
	if p == nil || p.Policy == "" {
		return SlotPlanPolicyBestFitNoSpill
	}
	return p.Policy
}

// SlotAssignment — R1113: какой запрос/сессия занимает конкретный слот.
// Поля RequestID/SessionID приходят из контекста запроса воркера; пустые
// значения возможны только у прямых вызовов без идентификаторов.
type SlotAssignment struct {
	Class     string `json:"class,omitempty"`
	RequestID string `json:"requestId,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	ChatID    string `json:"chatId,omitempty"`
	Client    string `json:"client,omitempty"`
	Slot      int    `json:"slot"`
	Ctx       int    `json:"ctx,omitempty"`
}

// SlotClassStatus — живая занятость класса для /api/models и WebUI.
type SlotClassStatus struct {
	Name       string `json:"name"`
	Count      int    `json:"count"`
	Ctx        int    `json:"ctx"`
	Priority   int    `json:"priority,omitempty"`
	AllowSpill bool   `json:"allow_spill,omitempty"`
	Active     int    `json:"active"`
	Waiting    int    `json:"waiting"`
	// ActiveSlots — R1113: персональные назначения занятых слотов этого класса.
	ActiveSlots []SlotAssignment `json:"activeSlots,omitempty"`
}
