// potential_placement.go — R908.1/R908.2: живые замеры и shadow-рекомендация
// узла по потенциалу.
//
// ГРАНИЦА. В R908.2 режим только наблюдает: фактический выбор бэкенда не
// меняется. Рекомендация строится по уже допущенным кандидатам (после слотов,
// каталога, fit и duplicate-policy), сравнивается с выбранным узлом и пишется
// в лог на переход. Это материал для калибровки и проверки, а не новая политика
// размещения.
//
// ФЛАГ: LB_POTENTIAL_PLACEMENT
//
//	off    (по умолчанию) — ничего не считать;
//	shadow — считать рекомендацию и писать отличие от фактического выбора;
//	soft/on — зарезервированы на следующий этап; сейчас отклоняются в off с
//	          предупреждением, чтобы оператор не думал, что включил политику.
package balancer

import (
	"fmt"
	"os"
	"strings"
	"sync"

	"ollama-loadbalancer/internal/backendplacement"
	"ollama-loadbalancer/internal/backendpotential"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

const (
	potentialPlacementEnvR908    = "LB_POTENTIAL_PLACEMENT"
	potentialPlacementOffR908    = "off"
	potentialPlacementShadowR908 = "shadow"

	// defaultBurdenContextR908 — контекст для оценки веса модели, когда в
	// профиле его нет. Это только shadow-оценка; загрузка по-прежнему берёт
	// фактическое окно из запроса/профиля.
	defaultBurdenContextR908 = 8192
)

var (
	potentialPlacementWarnMuR908 sync.Mutex
	potentialPlacementWarnedR908 = map[string]bool{}
)

// potentialPlacementModeR908 — действующий режим. Неизвестное значение — off:
// опечатка в .env не должна молча включать новую политику. Одно предупреждение
// на значение за процесс.
func potentialPlacementModeR908() string {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(potentialPlacementEnvR908)))
	switch raw {
	case "", potentialPlacementOffR908:
		return potentialPlacementOffR908
	case potentialPlacementShadowR908:
		return potentialPlacementShadowR908
	default:
		potentialPlacementWarnOnceR908(raw)
		return potentialPlacementOffR908
	}
}

func potentialPlacementWarnOnceR908(value string) {
	potentialPlacementWarnMuR908.Lock()
	seen := potentialPlacementWarnedR908[value]
	potentialPlacementWarnedR908[value] = true
	potentialPlacementWarnMuR908.Unlock()
	if seen {
		return
	}
	logger.Get().Warnw("unknown LB_POTENTIAL_PLACEMENT value, using off",
		"value", value,
		"valid", potentialPlacementOffR908+"|"+potentialPlacementShadowR908,
		"hint", "R908.2: soft/on ещё не реализованы; см. docs/architecture/backend-potential.ru.md")
}

// resetPotentialPlacementWarningsR908 — только для тестов.
func resetPotentialPlacementWarningsR908() {
	potentialPlacementWarnMuR908.Lock()
	potentialPlacementWarnedR908 = map[string]bool{}
	potentialPlacementWarnMuR908.Unlock()
}

// modelBurdenR908 — оценка памяти модели для shadow-рекомендации. В отличие от
// load-плана это не решение о загрузке: weights + KV по профилю/каталогу.
// Отсутствие KV-плана помечается KVKnown=false и не подменяется нулём-фактом.
func (p *Proxy) modelBurdenR908(model string) backendplacement.ModelBurden {
	if p == nil || model == "" {
		return backendplacement.ModelBurden{}
	}
	sizeBytes := p.getModelSizeBytes(model)
	b := backendplacement.ModelBurden{
		WeightsMB: sizeBytes / bytesPerMB,
		Context:   defaultBurdenContextR908,
		KVType:    "q8_0",
	}
	ctx := defaultBurdenContextR908
	parallel := 1
	if prof, ok := p.GetModelProfile(model); ok {
		if prof.ContextLength > 0 {
			ctx = prof.ContextLength
		}
		if prof.Parallel > 1 {
			parallel = prof.Parallel
		}
		if prof.KVCacheType != "" {
			b.KVType = prof.KVCacheType
		}
	}
	b.Context = ctx
	if p.modelCatalog != nil {
		if kp, ok := p.modelCatalog.kvPlanForModelR900(model); ok {
			b.KVMB = kvMBForPlanR900(kp, b.KVType, ctx, parallel)
			b.KVKnown = true
		}
	}
	return b
}

// placementMetricsSnapshotR908 — копия сырых метрик под их замком. Potential
// не читается из cluster state: селектор работает с metricsMgr, а не с
// собранным ответом WebUI.
func (p *Proxy) placementMetricsSnapshotR908(backendID string) (*types.BackendMetrics, bool) {
	if p == nil || p.metricsMgr == nil || backendID == "" {
		return nil, false
	}
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()
	m := p.metricsMgr.metrics[backendID]
	if m == nil {
		return nil, false
	}
	copyMetrics := *m
	return &copyMetrics, true
}

func (p *Proxy) placementCandidateR908(backendID string, hasAgent bool) backendplacement.Candidate {
	c := backendplacement.Candidate{BackendID: backendID, Fit: true}
	m, ok := p.placementMetricsSnapshotR908(backendID)
	if !ok {
		return c
	}
	m.HasAgent = hasAgent
	c.Potential = backendpotential.Evaluate(*m)
	return c
}

func (p *Proxy) placementCandidatesByIDR908(ids []string) []backendplacement.Candidate {
	if len(ids) == 0 {
		return nil
	}
	hasAgent := make(map[string]bool, len(ids))
	p.mu.RLock()
	for _, id := range ids {
		if state := p.backends[id]; state != nil && state.Backend != nil {
			hasAgent[id] = state.Backend.HasAgent
		}
	}
	p.mu.RUnlock()
	out := make([]backendplacement.Candidate, 0, len(ids))
	for _, id := range ids {
		out = append(out, p.placementCandidateR908(id, hasAgent[id]))
	}
	return out
}

// logPotentialPlacementShadowR908 — сравнить фактический выбор с рекомендацией
// по потенциалу. Ничего не возвращает и не меняет: только строка в лог на
// переход решения (R813), чтобы не забивать журнал каждым запросом.
func (p *Proxy) logPotentialPlacementShadowR908(model, selected string, candidates []backendplacement.Candidate) {
	if p == nil || model == "" || selected == "" || len(candidates) == 0 {
		return
	}
	if potentialPlacementModeR908() != potentialPlacementShadowR908 {
		return
	}
	burden := p.modelBurdenR908(model)
	rec, ok := backendplacement.Recommend(burden, candidates, backendplacement.Options{
		MinConfidence: backendplacement.DefaultMinConfidence,
	})
	if !ok {
		return
	}

	selectedScore, selectedLevel := -1.0, ""
	recommendedScore, recommendedLevel := -1.0, ""
	for _, c := range candidates {
		if c.BackendID == selected {
			selectedScore, selectedLevel = c.Potential.Score, c.Potential.Level
		}
		if c.BackendID == rec.BackendID {
			recommendedScore, recommendedLevel = c.Potential.Score, c.Potential.Level
		}
	}
	fp := fmt.Sprintf("sel=%s/%s/%.1f;rec=%s/%s/%.1f;class=%s/%d;kv=%t;rank=%s;n=%d;min=%.2f",
		selected, selectedLevel, selectedScore,
		rec.BackendID, recommendedLevel, recommendedScore,
		rec.BurdenClass, rec.BurdenMB, rec.KVKnown, rec.TargetRank, rec.CandidateCount, rec.MinConfidence)
	if !changedR813("potential_shadow:"+model, fp) {
		return
	}
	if rec.BackendID == selected {
		logger.Get().Debugw("R908 placement shadow: recommendation matches current choice",
			"model", model,
			"selected", selected,
			"recommended", rec.BackendID,
			"burden_class", rec.BurdenClass,
			"burden_mb", rec.BurdenMB,
			"kv_known", rec.KVKnown,
			"rank", rec.TargetRank)
		return
	}
	logger.Get().Infow("R908 placement shadow: potential recommends another backend (choice unchanged)",
		"model", model,
		"selected", selected,
		"recommended", rec.BackendID,
		"selected_score", selectedScore,
		"selected_level", selectedLevel,
		"recommended_score", recommendedScore,
		"recommended_level", recommendedLevel,
		"burden_class", rec.BurdenClass,
		"burden_mb", rec.BurdenMB,
		"kv_known", rec.KVKnown,
		"context", rec.Context,
		"rank", rec.TargetRank,
		"candidates", rec.CandidateCount,
		"min_confidence", rec.MinConfidence,
		"mode", potentialPlacementShadowR908)
}
