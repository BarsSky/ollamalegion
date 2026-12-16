// Package backendplacement — R908.2: чистая рекомендация узла под загрузку
// модели по уровню потенциала.
//
// Пакет намеренно не знает о Proxy, HTTP и блокировках. Он получает уже
// собранные кандидаты (прошедшие жёсткие проверки), потенциал каждого и
// оценку «веса» модели. Это позволяет гонять рекомендацию в shadow-режиме,
// тестировать её без стенда и позже включать мягкое размещение, не меняя
// существующие фильтры памяти.
package backendplacement

import (
	"sort"

	"ollama-loadbalancer/pkg/types"
)

const (
	// DefaultMinConfidence — минимальная полнота входных данных потенциала,
	// при которой кандидат вообще рассматривается. Это порог доверия к
	// измерениям, а не к калибровке формулы.
	DefaultMinConfidence = 0.80

	// DefaultLightMaxMB / DefaultHeavyMinMB — предварительные границы классов
	// «веса» модели в мегабайтах. Они не являются истиной: после живых замеров
	// границы должны калиброваться вместе с формулой потенциала.
	DefaultLightMaxMB int64 = 8 * 1024
	DefaultHeavyMinMB int64 = 16 * 1024

	// Классы модели.
	BurdenUnknown = "unknown"
	BurdenLight   = "light"
	BurdenMedium  = "medium"
	BurdenHeavy   = "heavy"

	// Ранги выбора среди подходящих кандидатов.
	RankLowest  = "lowest"
	RankMedian  = "median"
	RankHighest = "highest"
)

// ModelBurden — сколько памяти требует модель. RequiredMB = WeightsMB + KVMB.
// KVKnown=false означает, что KV не посчитан (нет KVPlan/контекста); это не
// повод выдавать ноль за факт: вызывающая сторона должна видеть флаг.
type ModelBurden struct {
	WeightsMB int64
	KVMB      int64
	KVKnown   bool
	Context   int
	KVType    string
}

// TotalMB — суммарная требуемая память модели, без резервов процесса.
func (b ModelBurden) TotalMB() int64 {
	if b.WeightsMB <= 0 {
		return 0
	}
	return b.WeightsMB + b.KVMB
}

// Class — класс «тяжести» модели. При KVKnown=false класс строится по весам и
// может быть занижен; это ожидаемо и видно в Recommendation.KVKnown.
func (b ModelBurden) Class(lightMaxMB, heavyMinMB int64) string {
	total := b.TotalMB()
	if total <= 0 {
		return BurdenUnknown
	}
	if lightMaxMB <= 0 {
		lightMaxMB = DefaultLightMaxMB
	}
	if heavyMinMB <= lightMaxMB {
		heavyMinMB = DefaultHeavyMinMB
	}
	switch {
	case total <= lightMaxMB:
		return BurdenLight
	case total < heavyMinMB:
		return BurdenMedium
	default:
		return BurdenHeavy
	}
}

// Candidate — кандидат, уже прошедший жёсткие проверки (здоровье, слоты,
// каталог, fit по памяти). Fit оставлен в структуре, чтобы ошибка вызывающего
// кода не могла протащить неподходящий узел в рекомендацию.
type Candidate struct {
	BackendID string
	Potential types.BackendPotential
	Fit       bool
}

// Options — пороги рекомендации. Нулевые значения заменяются дефолтами.
type Options struct {
	MinConfidence float64
	LightMaxMB    int64
	HeavyMinMB    int64
}

// Recommendation — результат выбора. BackendID пуст, если Recommend вернул
// false. TargetRank объясняет, какой ранг потенциала соответствовал классу
// модели: lowest для лёгких, median для средних, highest для тяжёлых.
type Recommendation struct {
	BackendID      string
	BurdenClass    string
	BurdenMB       int64
	KVKnown        bool
	Context        int
	TargetRank     string
	CandidateCount int
	MinConfidence  float64
}

// Recommend выбирает узел по потенциалу среди прошедших фильтр кандидатов.
//
// Это НЕ замена выбору по нагрузке и НЕ разрешение на загрузку: жёсткие
// проверки должны быть выполнены до вызова. В режиме shadow результат только
// сравнивается с фактическим выбором.
//
// Правило: лёгкая модель предпочитает самый низкий потенциал, тяжёлая —
// самый высокий, средняя — нижнюю медиану. Так сильные узлы остаются для
// тяжёлых моделей, а не расходуются на всё подряд.
func Recommend(burden ModelBurden, candidates []Candidate, opts Options) (Recommendation, bool) {
	class := burden.Class(opts.LightMaxMB, opts.HeavyMinMB)
	if class == BurdenUnknown {
		return Recommendation{
			BurdenClass: class,
			BurdenMB:    burden.TotalMB(),
			KVKnown:     burden.KVKnown,
			Context:     burden.Context,
		}, false
	}
	minConf := opts.MinConfidence
	if minConf <= 0 {
		minConf = DefaultMinConfidence
	}

	eligible := make([]Candidate, 0, len(candidates))
	for _, c := range candidates {
		if !c.Fit || c.BackendID == "" {
			continue
		}
		p := c.Potential
		if !p.Known || p.Level == "" || p.Confidence < minConf {
			continue
		}
		eligible = append(eligible, c)
	}
	if len(eligible) == 0 {
		return Recommendation{
			BurdenClass:   class,
			BurdenMB:      burden.TotalMB(),
			KVKnown:       burden.KVKnown,
			Context:       burden.Context,
			MinConfidence: minConf,
		}, false
	}

	// Детерминированный порядок: Score, затем ID. При равных Score
	// рекомендация не должна зависеть от порядка map/списка вызовов.
	sort.SliceStable(eligible, func(i, j int) bool {
		if eligible[i].Potential.Score != eligible[j].Potential.Score {
			return eligible[i].Potential.Score < eligible[j].Potential.Score
		}
		return eligible[i].BackendID < eligible[j].BackendID
	})

	idx := 0
	rank := RankLowest
	switch class {
	case BurdenLight:
		idx = 0
		rank = RankLowest
	case BurdenHeavy:
		idx = len(eligible) - 1
		rank = RankHighest
	default:
		idx = (len(eligible) - 1) / 2
		rank = RankMedian
	}
	return Recommendation{
		BackendID:      eligible[idx].BackendID,
		BurdenClass:    class,
		BurdenMB:       burden.TotalMB(),
		KVKnown:        burden.KVKnown,
		Context:        burden.Context,
		TargetRank:     rank,
		CandidateCount: len(eligible),
		MinConfidence:  minConf,
	}, true
}
