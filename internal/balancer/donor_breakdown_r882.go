// donor_breakdown_r882.go — R882 (2026-12-12): диагностика доноров при раскладке.
//
// ЗАЧЕМ. Одно суммарное `remote_layers` не отвечает на вопрос «на каком доноре
// сколько слоёв»: при двух и более узлах «29 на донорах» может означать 29 на
// одном и 0 на втором. Считаем факт по device_layers (поле Node у диапазона) —
// из того же источника, что и карточка мастера, поэтому расхождений нет.

package balancer

import (
	"fmt"
	"strings"

	"ollama-loadbalancer/pkg/types"
)

// donorLayerBreakdownR882 — слои по КАЖДОМУ донору: map[nodeaddr]count + строка для лога.
func donorLayerBreakdownR882(lm *types.LlamaCppMetrics) (map[string]int, string) {
	counts := map[string]int{}
	if lm == nil {
		return counts, ""
	}
	order := make([]string, 0, 2)
	for i := range lm.LoadedModels {
		for _, dl := range lm.LoadedModels[i].DeviceLayers {
			if strings.TrimSpace(dl.Node) == "" {
				continue
			}
			c := dl.Count
			if c <= 0 {
				c = dl.To - dl.From + 1
			}
			if c <= 0 {
				continue
			}
			if _, seen := counts[dl.Node]; !seen {
				order = append(order, dl.Node)
			}
			counts[dl.Node] += c
		}
	}
	parts := make([]string, 0, len(order))
	for _, node := range order {
		parts = append(parts, fmt.Sprintf("%s=%d", node, counts[node]))
	}
	return counts, strings.Join(parts, ",")
}

// donorLayersForServerR882 — сколько слоёв досталось конкретному узлу из списка
// rpcServers (адрес в Node и в списке может быть записан по-разному: с портом,
// без порта, с обёрткой устройства — сверяем вхождением в обе стороны).
func donorLayersForServerR882(counts map[string]int, server string) int {
	server = strings.TrimSpace(server)
	if server == "" {
		return 0
	}
	for node, c := range counts {
		if node == server || strings.Contains(node, server) || strings.Contains(server, node) {
			return c
		}
	}
	return 0
}
