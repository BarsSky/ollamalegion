// donor_layers_r877.go — R877 (2026-12-11): донор в панели показывает, СКОЛЬКО
// СЛОЁВ он реально исполняет, а не только «раздаёт память».
//
// ЗАЧЕМ. В режиме раскладки донор не держит собственных моделей, поэтому в его
// карточке был виден только вклад VRAM; число отданных слоёв было видно лишь на
// карточке МАСТЕРА (device_layers = RPC0 12..31). Оператор не мог ответить на
// вопрос «донор вообще что-то считает или простаивает?» без чтения логов.
//
// ОТКУДА ЧИСЛО. Донор сам его не знает: раскладку называет master, и именно в
// его device_layers у слоёв стоит Node = адрес узла. Считаем по снимку метрик
// балансера: sum(count слоёв с Node, совпадающим с host донора) по всем
// загруженным моделям всех мастеров.
package balancer

import "strings"

// DonorServedModelR877 — одна модель, слои которой считает донор.
type DonorServedModelR877 struct {
	Model   string `json:"model"`
	Backend string `json:"backend"`
	Layers  int    `json:"layers"`
}

// DonorServesR877 — суммарная картина «что донор исполняет».
type DonorServesR877 struct {
	// TotalLayers — сколько слоёв донор реально держит (0 = память раздаётся,
	// но слоёв нет: раскладка включена, а вес не пришёл — тот самый R870-дефект).
	TotalLayers int                    `json:"totalLayers"`
	Models      []DonorServedModelR877 `json:"models,omitempty"`
	// Known=false — метрик ещё нет: 0 нельзя читать как «ничего не считает».
	Known bool `json:"known"`
}

// DonorServesR877 — срез по одному бэкенду (nil-safe, без блокировок дольше RLock).
func (p *Proxy) DonorServesR877(backendID string) DonorServesR877 {
	var out DonorServesR877
	if p == nil || p.metricsMgr == nil || backendID == "" {
		return out
	}
	b := p.GetBackend(backendID)
	if b == nil || b.Host == "" {
		return out
	}
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()
	for masterID, lm := range p.metricsMgr.llamaMetrics {
		if lm == nil {
			continue
		}
		out.Known = true
		for i := range lm.LoadedModels {
			m := &lm.LoadedModels[i]
			layers := 0
			for _, dl := range m.DeviceLayers {
				if dl.Node == "" || !strings.Contains(dl.Node, b.Host) {
					continue
				}
				c := dl.Count
				if c <= 0 {
					c = dl.To - dl.From + 1
				}
				if c > 0 {
					layers += c
				}
			}
			if layers > 0 {
				out.Models = append(out.Models, DonorServedModelR877{
					Model: m.Name, Backend: masterID, Layers: layers,
				})
				out.TotalLayers += layers
			}
		}
	}
	return out
}
