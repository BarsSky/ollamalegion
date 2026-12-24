package cppbackend

import (
	"math"
	"sort"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// demandRingCapR1114 — сколько последних запросов модели хранит кольцо спроса.
// Небольшой размер держит снимок дешёвым и не копит историю сообщений.
const demandRingCapR1114 = 128

type demandSampleR1114 struct {
	at           time.Time
	promptTokens int
	outputBudget int
	need         int
}

type demandRingR1114 struct {
	mu      sync.Mutex
	samples []demandSampleR1114
}

func (r *demandRingR1114) add(promptTokens, outputBudget, need int) {
	if r == nil {
		return
	}
	if promptTokens < 0 {
		promptTokens = 0
	}
	if outputBudget < 0 {
		outputBudget = 0
	}
	if need <= 0 {
		need = promptTokens + outputBudget + 1
	}
	r.mu.Lock()
	r.samples = append(r.samples, demandSampleR1114{
		promptTokens: promptTokens, outputBudget: outputBudget, need: need, at: time.Now(),
	})
	if len(r.samples) > demandRingCapR1114 {
		r.samples = r.samples[len(r.samples)-demandRingCapR1114:]
	}
	r.mu.Unlock()
}

// quantileNearestRankR1114 — ближайший ранг: p=0.5…1.0. Детерминированно и
// совпадает с формулой в WebUI (ceil(p*n)-1).
func quantileNearestRankR1114(sorted []int, p float64) int {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func quantilesR1114(values []int) types.SlotDemandQuantiles {
	if len(values) == 0 {
		return types.SlotDemandQuantiles{}
	}
	sorted := append([]int(nil), values...)
	sort.Ints(sorted)
	return types.SlotDemandQuantiles{
		P50: quantileNearestRankR1114(sorted, 0.50),
		P95: quantileNearestRankR1114(sorted, 0.95),
		P99: quantileNearestRankR1114(sorted, 0.99),
		Max: sorted[len(sorted)-1],
	}
}

// summary возвращает nil при отсутствии наблюдений: фронт не должен путать
// «нет данных» с нулевым спросом.
func (r *demandRingR1114) summary() *types.SlotDemandSummary {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	if len(r.samples) == 0 {
		r.mu.Unlock()
		return nil
	}
	samples := append([]demandSampleR1114(nil), r.samples...)
	r.mu.Unlock()
	prompt := make([]int, 0, len(samples))
	output := make([]int, 0, len(samples))
	need := make([]int, 0, len(samples))
	for _, s := range samples {
		prompt = append(prompt, s.promptTokens)
		output = append(output, s.outputBudget)
		need = append(need, s.need)
	}
	return &types.SlotDemandSummary{
		Samples:      len(samples),
		FirstAt:      samples[0].at,
		LastAt:       samples[len(samples)-1].at,
		PromptTokens: quantilesR1114(prompt),
		OutputBudget: quantilesR1114(output),
		Need:         quantilesR1114(need),
	}
}

func (inst *modelInstance) recordDemandR1114(promptTokens, outputBudget, need int) {
	if inst == nil {
		return
	}
	inst.demand.add(promptTokens, outputBudget, need)
}

// fillModelInfoDemandR1114 — добавить живой агрегат спроса к снимку ModelInfo.
func fillModelInfoDemandR1114(inst *modelInstance, info *ModelInfo) {
	if inst == nil || info == nil {
		return
	}
	info.Demand = inst.demand.summary()
}
