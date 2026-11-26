// thermal_source_r774.go — R774 (2026-11-26): температуры узлов для цикла обдува.
//
// ЗАЧЕМ. Цикл fanctl принимает Thermometer, а балансер держит температуру в
// снимке кластера (`types.ClusterState.Backends[].GPU.Temperature`, °C — то же
// поле, по которому R757 считает порог и показывает бейдж в Monitor). Здесь
// ОДНО отображение «снимок кластера → fanctl.TempSample»: правило выбора (самый
// горячий, недостоверные игнорируются) живёт в fanctl.Hottest, поэтому подключение
// к петле — это две строки, а не второй набор решений.
package balancer

import "ollama-loadbalancer/internal/fanctl"

// ThermalTempSamplesR774 — снимок температур по всем узлам кластера.
//
// Valid=false при температуре <= 0: «не измерено» (старый агент, карта без
// NVML) — это НЕ 0 °C, и путать нельзя: по нулю цикл сбросил бы обороты.
func (p *Proxy) ThermalTempSamplesR774() []fanctl.TempSample {
	if p == nil {
		return nil
	}
	state := p.GetClusterState()
	if state == nil {
		return nil
	}
	out := make([]fanctl.TempSample, 0, len(state.Backends))
	for _, b := range state.Backends {
		temp := b.GPU.Temperature
		out = append(out, fanctl.TempSample{
			BackendID: b.ID,
			TempC:     temp,
			Valid:     temp > 0,
		})
	}
	return out
}

// HottestGPUTempR774 — самый горячий узел кластера.
//
// Возвращает (tempC, backendID, ok); ok=false означает «нет достоверных
// измерений» — цикл обдува трактует это как потерю сенсора и возвращает
// автоматику (fail-safe), а не «холодно».
func (p *Proxy) HottestGPUTempR774() (int, string, bool) {
	return fanctl.Hottest(p.ThermalTempSamplesR774())
}
