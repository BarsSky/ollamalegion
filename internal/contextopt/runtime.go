package contextopt

import (
	"sync"
	"time"
)

// RuntimeStats — счётчики работы оптимизатора с момента старта процесса.
// Никакого текста переписки/инструментов здесь нет: только числа и последний
// обезличенный план.
type RuntimeStats struct {
	Calls              int64            `json:"calls"`
	Changed            int64            `json:"changed"`
	Applied            int64            `json:"applied"`
	Shadow             int64            `json:"shadow"`
	TokensBefore       int64            `json:"tokensBefore"`       // только по изменённым планам
	TokensAfter        int64            `json:"tokensAfter"`        // только по применённым
	PlannedTokensSaved int64            `json:"plannedTokensSaved"` // все Changed, включая shadow
	TokensSaved        int64            `json:"tokensSaved"`        // реально применённые
	MessagesRemoved    int64            `json:"messagesRemoved"`
	ToolOutputsTrimmed int64            `json:"toolOutputsTrimmed"`
	LastPlan           *TrimPlan        `json:"lastPlan,omitempty"`
	LastAt             time.Time        `json:"lastAt,omitempty"`
	ByMode             map[string]int64 `json:"byMode,omitempty"`
}

var (
	runtimeMu    sync.Mutex
	runtimeStats = RuntimeStats{ByMode: map[string]int64{}}
)

// RecordTrimPlan — учесть один вызов планировщика. applied=true только если
// результат реально ушёл в запрос (не shadow).
func RecordTrimPlan(mode Mode, plan TrimPlan, applied bool) {
	runtimeMu.Lock()
	defer runtimeMu.Unlock()
	runtimeStats.Calls++
	if runtimeStats.ByMode == nil {
		runtimeStats.ByMode = map[string]int64{}
	}
	runtimeStats.ByMode[string(mode)]++
	if !plan.Changed {
		return
	}
	runtimeStats.Changed++
	runtimeStats.TokensBefore += int64(plan.BeforeTokens)
	runtimeStats.PlannedTokensSaved += int64(plan.BeforeTokens - plan.AfterTokens)
	if applied {
		runtimeStats.Applied++
		runtimeStats.TokensAfter += int64(plan.AfterTokens)
		runtimeStats.TokensSaved += int64(plan.BeforeTokens - plan.AfterTokens)
		runtimeStats.MessagesRemoved += int64(plan.MessagesRemoved)
		runtimeStats.ToolOutputsTrimmed += int64(plan.ToolOutputsTrimmed)
	} else if mode == ModeShadow {
		runtimeStats.Shadow++
	}
	p := plan
	runtimeStats.LastPlan = &p
	runtimeStats.LastAt = time.Now().UTC()
}

// RuntimeSnapshot — копия счётчиков для API/диагностики.
func RuntimeSnapshot() RuntimeStats {
	runtimeMu.Lock()
	defer runtimeMu.Unlock()
	out := runtimeStats
	if runtimeStats.LastPlan != nil {
		p := *runtimeStats.LastPlan
		out.LastPlan = &p
	}
	if runtimeStats.ByMode != nil {
		out.ByMode = make(map[string]int64, len(runtimeStats.ByMode))
		for k, v := range runtimeStats.ByMode {
			out.ByMode[k] = v
		}
	}
	return out
}

// ResetRuntimeStats — тесты/ручной сброс диагностики (не трогает конфиг).
func ResetRuntimeStats() {
	runtimeMu.Lock()
	runtimeStats = RuntimeStats{ByMode: map[string]int64{}}
	runtimeMu.Unlock()
}
