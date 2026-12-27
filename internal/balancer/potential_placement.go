// potential_placement.go — R908.1/R908.2: живые замеры и shadow-рекомендация
// узла по потенциалу.
//
// ГРАНИЦА. off/shadow только наблюдают: фактический выбор бэкенда не
// меняется. soft — тай-брейкер: рекомендация применяется только среди
// кандидатов с одинаковым первичным score (или loadRatio+score в 3c), после
// всех жёстких проверок. on — полная политика: рекомендация по потенциалу
// применяется среди всех кандидатов, уже прошедших жёсткие проверки; тяжёлая
// модель предпочитает сильный узел, лёгкая — слабый.
//
// ФЛАГ: LB_POTENTIAL_PLACEMENT
//
//	off    (по умолчанию) — ничего не считать;
//	shadow — считать рекомендацию и писать отличие от фактического выбора;
//	soft — применять рекомендацию как тай-брейкер среди равных кандидатов;
//	on — применять рекомендацию как фактический выбор среди допущенных.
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
	potentialPlacementSoftR908   = "soft"
	potentialPlacementOnR908     = "on"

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
	case potentialPlacementSoftR908:
		return potentialPlacementSoftR908
	case potentialPlacementOnR908:
		return potentialPlacementOnR908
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
		"valid", potentialPlacementOffR908+"|"+potentialPlacementShadowR908+"|"+potentialPlacementSoftR908+"|"+potentialPlacementOnR908,
		"hint", "R908.2: soft — тай-брейкер; on — полная политика по потенциалу; см. docs/architecture/backend-potential.ru.md")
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
		if kp, ok := p.modelCatalog.kvPlanForModelR900Eligible(model, p.disabledBackendIDsForGlobal()); ok {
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

// potentialSoftTieBreakR908 — выбрать узел по потенциалу среди кандидатов с
// ОДИНАКОВЫМ первичным баллом. Вызывается только после того, как жёсткие
// фильтры и основной выбор уже дали несколько равноценных победителей.
// Рекомендация не может вывести за пределы этого списка.
func (p *Proxy) potentialSoftTieBreakR908(model string, tied []string) (string, bool) {
	if p == nil || model == "" || len(tied) < 2 || potentialPlacementModeR908() != potentialPlacementSoftR908 {
		return "", false
	}
	return p.potentialRecommendationR908(model, tied)
}

// potentialRecommendationR908 — чистая рекомендация по уже допущенным узлам
// (без проверки режима). Общая для soft/on; жёсткие фильтры должен был
// выполнить вызывающий.
func (p *Proxy) potentialRecommendationR908(model string, candidates []string) (string, bool) {
	if p == nil || model == "" || len(candidates) == 0 {
		return "", false
	}
	rec, ok := backendplacement.Recommend(p.modelBurdenR908(model), p.placementCandidatesByIDR908(candidates), backendplacement.Options{
		MinConfidence: backendplacement.DefaultMinConfidence,
	})
	if !ok || rec.BackendID == "" {
		return "", false
	}
	return rec.BackendID, true
}

// logPotentialPlacementSoftR908 — зафиксировать смену выбора именно
// тай-брейкером. Без смены строка не пишется.
func (p *Proxy) logPotentialPlacementSoftR908(model, from, to string, tied []string) {
	if p == nil || model == "" || from == "" || to == "" || from == to {
		return
	}
	if !changedR813("potential_soft:"+model, from+">"+to) {
		return
	}
	logger.Get().Infow("R908 placement soft: potential tie-breaker changed choice",
		"model", model, "from", from, "to", to, "tied", strings.Join(tied, ","))
}

// logPotentialPlacementOnR908 — зафиксировать смену выбора полной политикой
// on (в отличие от soft, выбор может не совпадать по первичному score).
func (p *Proxy) logPotentialPlacementOnR908(model, from, to string, eligible []string) {
	if p == nil || model == "" || from == "" || to == "" || from == to {
		return
	}
	if !changedR813("potential_on:"+model, from+">"+to) {
		return
	}
	logger.Get().Infow("R908 placement on: potential policy changed choice",
		"model", model, "from", from, "to", to,
		"eligible", strings.Join(eligible, ","))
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
