// donor_busy_ready.go — R885 (2026-12-12): занятый донор — не мёртвый.
//
// ЖИВОЙ ДЕФЕКТ (стенд, 2026-12-12, после полной раскладки 65/65). Сразу после
// успешной загрузки модель занимает RPC-сессию донора. rpc-server обслуживает
// ОДНО соединение за раз (listen(sockfd, 1) в ggml-rpc), поэтому:
//
//   - TCP-проба балансера на 192.168.13.34:50052 не подключается (соединение
//     занято моделью) → probeRPCNodes считает донора мёртвым;
//   - донор сам на /api/models рапортует rpc_server.listening=false (его
//     локальная проба в свой порт тоже упирается в занятую очередь) → R861
//     перестаёт отдавать его адрес мастеру.
//
// Оба признака — НЕ доказательство смерти: 29 слоёв этой модели реально
// исполняются на доноре (`device_layers` мастера: RPC0 36..64). Тем не менее
// гард выключал раскладку у мастера (`rpcEnabled=false`), и СЛЕДУЮЩАЯ загрузка
// шла локально: 31/64 слоёв, 34 на CPU — ровно симптом «опять раскладка
// маленькая».
//
// ПРАВИЛО. Если модель мастера реально держит слои на узле (device_layers →
// Node), этот узел считается живым для раскладки, даже когда TCP-проба и
// самопроверка донора этого не видят. Тогда:
//   - R861 (готовность узла) не выкидывает такой адрес из состава;
//   - probeRPCNodes не превращает его в dead, и гард не гасит rpcEnabled.
//
// Это НЕ ослабление проверки для первого подключения: пока слоёв на узле нет,
// R861/R118 работают как раньше и мёртвый адрес в загрузку не попадает.
package balancer

import (
	"sort"
	"strconv"
	"strings"

	"ollama-loadbalancer/pkg/types"
)

// activeDonorLayersR885 — слои, которые УЖЕ исполняются на каждом доноре по
// факту device_layers мастера. Только загруженные/обслуживающие модели:
// state="loading" не должен удерживать раскладку (R870).
func (p *Proxy) activeDonorLayersR885(masterID string) map[string]int {
	if p == nil || p.metricsMgr == nil || masterID == "" {
		return nil
	}
	lm, ok := p.metricsMgr.SnapshotLlamaCppMetrics(masterID)
	if !ok || lm == nil {
		return nil
	}
	usable := &types.LlamaCppMetrics{}
	for i := range lm.LoadedModels {
		if types.ModelStateUsable(lm.LoadedModels[i].State) {
			usable.LoadedModels = append(usable.LoadedModels, lm.LoadedModels[i])
		}
	}
	counts, _ := donorLayerBreakdownR882(usable)
	return counts
}

// donorServingLayersR885 — сколько слоёв донор исполняет для любых мастеров.
// Нужно R861-готовности: занятый rpc-server не должен выглядеть неготовым.
//
// В отличие от DonorServesR877 (карточка UI) здесь учитываются только модели в
// обслуживающем состоянии: state="loading" не должен удерживать раскладку
// (R870), иначе тест и живой гард видят «слои» у ещё не загруженной модели.
func (p *Proxy) donorServingLayersR885(donorID string) int {
	if p == nil || p.metricsMgr == nil || donorID == "" {
		return 0
	}
	// R1120: host берём из неизменяемого снимка ролей, а не через GetBackend:
	// функцию зовут под p.mu.RLock через cannotHostModelR304 → isGroupWorkerR92
	// → derivedBackendGroupsFromRolesR1013; вложенный RLock при ожидающем
	// писателе — это живой lock_stuck (архив 2026-12-25).
	return p.donorServingLayersForHostR885(p.donorIndex().hostOf(donorID))
}

// donorServingLayersForHostR885 — то же по уже известному host (без p.mu).
// Нужно путям, у которых есть запись бэкенда под рукой (donorServerAddrR862):
// снимок ролей там может быть ещё не построен, а GetBackend под lock недопустим.
func (p *Proxy) donorServingLayersForHostR885(host string) int {
	if p == nil || p.metricsMgr == nil {
		return 0
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return 0
	}
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()
	total := 0
	for _, lm := range p.metricsMgr.llamaMetrics {
		if lm == nil {
			continue
		}
		for i := range lm.LoadedModels {
			m := &lm.LoadedModels[i]
			if !types.ModelStateUsable(m.State) {
				continue
			}
			for _, dl := range m.DeviceLayers {
				if dl.Node == "" || !strings.Contains(dl.Node, host) {
					continue
				}
				c := dl.Count
				if c <= 0 {
					c = dl.To - dl.From + 1
				}
				if c > 0 {
					total += c
				}
			}
		}
	}
	return total
}

// busyDonorsFromActualR885 — из wanted отобрать узлы, которые проба считает
// мёртвыми, но факт слоёв доказывает, что они работают.
func busyDonorsFromActualR885(wanted []string, actual map[string]int, alive []string) []string {
	if len(wanted) == 0 || len(actual) == 0 {
		return nil
	}
	aliveSet := make(map[string]bool, len(alive))
	for _, a := range alive {
		aliveSet[a] = true
	}
	var busy []string
	for _, srv := range wanted {
		if aliveSet[srv] || donorLayersForServerR882(actual, srv) <= 0 {
			continue
		}
		busy = append(busy, srv)
	}
	sort.Strings(busy)
	return busy
}

// withoutServers — dead без узлов, доказанных фактом слоёв.
func withoutServers(dead, remove []string) []string {
	if len(dead) == 0 || len(remove) == 0 {
		return dead
	}
	drop := make(map[string]bool, len(remove))
	for _, r := range remove {
		drop[r] = true
	}
	out := dead[:0]
	for _, d := range dead {
		if !drop[d] {
			out = append(out, d)
		}
	}
	return out
}

// busyDonorFingerprintR885 — для лога «по изменению», чтобы гард раз в 15 с не
// повторял одну и ту же строку.
func busyDonorFingerprintR885(busy []string, actual map[string]int) string {
	if len(busy) == 0 {
		return ""
	}
	var parts []string
	for _, s := range busy {
		parts = append(parts, s+"="+strconv.Itoa(donorLayersForServerR882(actual, s)))
	}
	return strings.Join(parts, ",")
}
