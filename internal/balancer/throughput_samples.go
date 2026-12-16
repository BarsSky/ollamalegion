// throughput_samples.go — R908.1: разрезы живых замеров по модели и
// запрошенному контексту.
//
// ЗАЧЕМ. Для калибровки потенциала бэкенда нужны не только средние по узлу:
// decode 7B на 8K и decode 27B на 128K — разные измерения. Общий EMA R598
// продолжает работать для существующего монитора; рядом живёт карта
// (backend, model, context), из которой калибровка сможет брать пары
// «железо → факт».
//
// ЭТО ТОЛЬКО ДАННЫЕ. Замеры не влияют на выбор бэкенда; чтение идёт через
// admin-эндпоинт GET /api/v1/admin/throughput.
package balancer

import "sort"

// maxThroughputModelKeysR908 — предел числа разрезов (backend, model, context).
// Защита от неограниченного роста map на произвольных num_ctx от клиентов:
// после предела агрегат по бэкенду продолжает обновляться, а новые редкие
// разрезы не записываются.
const maxThroughputModelKeysR908 = 1024

// throughputModelKeyR908 — ключ разреза. Context — запрошенное клиентом окно;
// 0 означает «не указано» и не смешивается с конкретным окном.
type throughputModelKeyR908 struct {
	BackendID string
	Model     string
	Context   int
}

// ThroughputSampleR908 — опубликованный замер для модели/контекста на узле.
type ThroughputSampleR908 struct {
	BackendID      string  `json:"backendId"`
	Model          string  `json:"model"`
	Context        int     `json:"context"`
	PrefillTPS     float64 `json:"prefillTps"`
	DecodeTPS      float64 `json:"decodeTps"`
	PrefillSamples int64   `json:"prefillSamples"`
	DecodeSamples  int64   `json:"decodeSamples"`
}

// observeDetailedR908 — учесть завершённый запрос в агрегате и в разрезе
// (модель, контекст). Нули/отрицательные значения не попадают ни в один
// счётчик: «не измерено» не равно «медленно» (правило R598).
func (t *throughputEMAR598) observeDetailedR908(backendID, model string, context int, prefillTPS, decodeTPS float64) {
	if t == nil {
		return
	}
	if backendID == "" || (prefillTPS <= 0 && decodeTPS <= 0) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	cur := t.byID[backendID]
	if prefillTPS > 0 {
		cur.PrefillTPS = emaStepR598(cur.PrefillTPS, prefillTPS, cur.PrefillCount)
		cur.PrefillCount++
	}
	if decodeTPS > 0 {
		cur.DecodeTPS = emaStepR598(cur.DecodeTPS, decodeTPS, cur.DecodeCount)
		cur.DecodeCount++
	}
	t.byID[backendID] = cur

	if model == "" {
		return
	}
	if t.byModel == nil {
		t.byModel = make(map[throughputModelKeyR908]throughputSampleR598)
	}
	key := throughputModelKeyR908{BackendID: backendID, Model: model, Context: context}
	detail, exists := t.byModel[key]
	if !exists && len(t.byModel) >= maxThroughputModelKeysR908 {
		// Новый разрез сверх лимита: агрегат по бэкенду уже обновлён выше.
		return
	}
	if prefillTPS > 0 {
		detail.PrefillTPS = emaStepR598(detail.PrefillTPS, prefillTPS, detail.PrefillCount)
		detail.PrefillCount++
	}
	if decodeTPS > 0 {
		detail.DecodeTPS = emaStepR598(detail.DecodeTPS, decodeTPS, detail.DecodeCount)
		detail.DecodeCount++
	}
	t.byModel[key] = detail
}

// snapshotDetailedR908 — детерминированный снимок разрезов. Сортировка нужна
// не для красоты: калибровка и тесты не должны зависеть от порядка map.
func (t *throughputEMAR598) snapshotDetailedR908() []ThroughputSampleR908 {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	if len(t.byModel) == 0 {
		t.mu.Unlock()
		return nil
	}
	out := make([]ThroughputSampleR908, 0, len(t.byModel))
	for k, v := range t.byModel {
		out = append(out, ThroughputSampleR908{
			BackendID:      k.BackendID,
			Model:          k.Model,
			Context:        k.Context,
			PrefillTPS:     v.PrefillTPS,
			DecodeTPS:      v.DecodeTPS,
			PrefillSamples: v.PrefillCount,
			DecodeSamples:  v.DecodeCount,
		})
	}
	t.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].BackendID != out[j].BackendID {
			return out[i].BackendID < out[j].BackendID
		}
		if out[i].Model != out[j].Model {
			return out[i].Model < out[j].Model
		}
		return out[i].Context < out[j].Context
	})
	return out
}

// ThroughputSamplesR908 — снимок живых замеров по (backend, model, context)
// для калибровки. Возвращает копию; пустой список, а не nil, если замеров нет.
func (p *Proxy) ThroughputSamplesR908() []ThroughputSampleR908 {
	if p == nil {
		return []ThroughputSampleR908{}
	}
	p.throughputMuR598.Lock()
	tracker := p.throughputEMA
	p.throughputMuR598.Unlock()
	if tracker == nil {
		return []ThroughputSampleR908{}
	}
	out := tracker.snapshotDetailedR908()
	if out == nil {
		return []ThroughputSampleR908{}
	}
	return out
}
