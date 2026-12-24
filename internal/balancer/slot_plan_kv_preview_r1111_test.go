//go:build llama_stub

package balancer

import (
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/types"
)

func TestR1111_SlotPlanKVPreviewUsesClassCtxAndQ8(t *testing.T) {
	kp := cppbackend.KVPlan{
		GlobalLayers: 2, GlobalHeadDim: 128, GlobalHeadDimV: 128, GlobalKVHeads: 4,
		SWALayers: 2, SWAHeadDim: 64, SWAHeadDimV: 64, SWAKVHeads: 4, SWAWindow: 4096,
		Exact: true, Source: cppbackend.KVPlanSourcePlan,
	}
	plan := &types.SlotPlan{
		Version: types.SlotPlanVersion, TotalCtx: 393216,
		Classes: []types.SlotPlanClass{
			{Name: "chat", Count: 2, Ctx: 16384},
			{Name: "agent", Count: 1, Ctx: 131072},
		},
	}
	f16, q8 := slotPlanKVBytesR1111(kp, plan)
	wantF16 := int64(2)*(kp.KVBytesAtCtx("f16", 16384)) +
		int64(1)*(kp.KVBytesAtCtx("f16", 131072))
	if f16 != wantF16 {
		t.Fatalf("f16 = %d, want %d", f16, wantF16)
	}
	if q8 <= 0 || q8 >= f16 {
		t.Fatalf("q8 = %d, f16 = %d: ожидалось 0 < q8 < f16", q8, f16)
	}
}
