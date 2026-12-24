package types

import "time"

// SlotDemandQuantiles — R1114: процентили измеренного запроса/потребности.
// Значения — токены. Пустой SlotDemandSummary означает «наблюдений нет».
type SlotDemandQuantiles struct {
	P50 int `json:"p50"`
	P95 int `json:"p95"`
	P99 int `json:"p99"`
	Max int `json:"max"`
}

// SlotDemandSummary — R1114: агрегат последних запросов к модели, снятый
// воркером до ожидания слота. promptTokens — точный prompt после chat template;
// outputBudget — запрошенный num_predict/max_tokens; need — фактический need
// допуска (включая явный numCtx, если он его увеличил). Тексты не хранятся.
type SlotDemandSummary struct {
	FirstAt      time.Time           `json:"firstAt,omitempty"`
	LastAt       time.Time           `json:"lastAt,omitempty"`
	Samples      int                 `json:"samples"`
	PromptTokens SlotDemandQuantiles `json:"promptTokens"`
	OutputBudget SlotDemandQuantiles `json:"outputBudget"`
	Need         SlotDemandQuantiles `json:"need"`
}
