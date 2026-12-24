//go:build llama_stub

package balancer

import (
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// TestR1111_ManualSlotPlanBlocksGrowth — ручной slotPlan (даже один слот) не
// должен перетираться авто-ростом/AutoTune и подменяться эвристикой 1M.
func TestR1111_ManualSlotPlanBlocksGrowth(t *testing.T) {
	prof := types.LlamaCppModelProfile{
		Pinned: true, ContextLength: 393216, Parallel: 8, ContextPerSeq: 131072,
		SlotPlan: r1101BalancerPlan(),
	}
	p := &Proxy{config: &types.LoadBalancerConfig{
		Balancing:             types.BalancingSettings{AutoTune: true},
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{"qwen": prof},
	}}

	plan := p.streamGrowthPlanR385("b1", "qwen", 65536)
	if plan.Grow {
		t.Fatalf("stream growth plan allowed for manual slotPlan: %+v", plan)
	}
	if !strings.Contains(plan.Refuse, "operator-only") {
		t.Fatalf("refuse reason = %q, want operator-only", plan.Refuse)
	}
	if got := p.triggerBackgroundGrowthR664(queuedGrowthR664{backendID: "b1", model: "qwen", target: 65536}); got != growthNotNeededR664 {
		t.Fatalf("background growth outcome = %v, want growthNotNeeded", got)
	}
	res := p.triggerAutoTuneReload("b1", "qwen", 0, 0, 0)
	if res == nil || !strings.Contains(res.SkippedReason, "manual slot plan") {
		t.Fatalf("AutoTune reload not blocked by manual slotPlan: %+v", res)
	}
}
