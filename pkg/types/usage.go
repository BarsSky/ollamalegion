package types

import "time"

// UsageTotals — R1123: накопленные токены и число вызовов по одному клиенту
// или сессии. Тексты запросов/ответов сюда не попадают; счётчики живут только
// в памяти балансера и обнуляются при его рестарте.
type UsageTotals struct {
	Key              string    `json:"key"`
	Kind             string    `json:"kind"` // client | session
	SessionID        string    `json:"sessionId,omitempty"`
	ParentSessionID  string    `json:"parentSessionId,omitempty"`
	ChatID           string    `json:"chatId,omitempty"`
	ClientKey        string    `json:"clientKey,omitempty"`
	ClientName       string    `json:"clientName,omitempty"`
	ClientIP         string    `json:"clientIP,omitempty"`
	Model            string    `json:"model,omitempty"`
	PromptTokens     int64     `json:"promptTokens"`
	CompletionTokens int64     `json:"completionTokens"`
	TotalTokens      int64     `json:"totalTokens"`
	Requests         int64     `json:"requests"`
	LastSeen         time.Time `json:"lastSeen"`
}
