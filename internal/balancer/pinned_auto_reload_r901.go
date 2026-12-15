package balancer

import (
	"fmt"

	"ollama-loadbalancer/pkg/types"
)

// pinnedPerSeqForProfileR901 — окно на слот из pinned-профиля.
func pinnedPerSeqForProfileR901(prof types.LlamaCppModelProfile) int {
	slots := prof.Parallel
	if slots < 1 {
		slots = 1
	}
	if _, perSeq, _ := resolveDeclaredWindow(prof.ContextLength, prof.ContextPerSeq, slots); perSeq > 0 {
		return perSeq
	}
	return prof.ContextLength
}

// pinnedAutoReloadRefusalR901 — R901: авто-reload (preflight/reactive) не имеет
// права менять окно закреплённой модели. Раньше preflight возвращал 409, но
// нестриминговый путь игнорировал этот статус, ждал «готовности» и затем
// реактивный n_ctx-reload всё равно поднимал pinned-модель на клиентском окне.
// Теперь отказ действует на всех путях автоматической перезагрузки; ручной
// apply/смена профиля выполняются отдельными API-путями.
func (p *Proxy) pinnedAutoReloadRefusalR901(modelName string, targetPerSeq int) string {
	if p == nil {
		return ""
	}
	prof, pinned := p.GetPinnedModelProfile(modelName)
	if !pinned {
		return ""
	}
	have := pinnedPerSeqForProfileR901(prof)
	if targetPerSeq > 0 && have > 0 {
		return fmt.Sprintf("model %q is pinned with n_ctx=%d; automatic reload to n_ctx=%d is disabled for pinned models; unpin the profile to change the window",
			modelName, have, targetPerSeq)
	}
	return fmt.Sprintf("model %q is pinned with n_ctx=%d; automatic reload is disabled for pinned models; unpin the profile to change the window",
		modelName, have)
}
