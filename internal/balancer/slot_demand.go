package balancer

import "ollama-loadbalancer/pkg/types"

// SlotDemandSnapshotsR1114 — снимок измеренного спроса по загруженным моделям.
// Ключ нормализован как ключ профиля. При нескольких копиях одной модели
// выбирается копия с большим числом наблюдений (затем более свежая).
func (p *Proxy) SlotDemandSnapshotsR1114() map[string]*types.SlotDemandSummary {
	if p == nil || p.metricsMgr == nil {
		return nil
	}
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()
	out := make(map[string]*types.SlotDemandSummary)
	for _, lm := range p.metricsMgr.llamaMetrics {
		if lm == nil {
			continue
		}
		for _, m := range lm.LoadedModels {
			if m.Demand == nil {
				continue
			}
			key := NormalizeModelProfileKey(m.Name)
			if key == "" {
				continue
			}
			if prev := out[key]; prev == nil || m.Demand.Samples > prev.Samples ||
				(m.Demand.Samples == prev.Samples && m.Demand.LastAt.After(prev.LastAt)) {
				out[key] = m.Demand
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// SlotDemandForModelR1114 — спрос одной модели по нормализованному имени.
func (p *Proxy) SlotDemandForModelR1114(modelName string) *types.SlotDemandSummary {
	key := NormalizeModelProfileKey(modelName)
	if key == "" {
		return nil
	}
	snaps := p.SlotDemandSnapshotsR1114()
	if snaps == nil {
		return nil
	}
	return snaps[key]
}
