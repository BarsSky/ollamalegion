package memfit

import (
	"strings"
	"testing"
)

// R1108: при отказе из-за запрошенных GPU-слоёв подсказка должна говорить
// о gpuLayers, а не о выдуманном потолке n_ctx; CPU-часть, которая помещается
// в RAM, не должна получать ложный reason=not_enough_ram_for_cpu_part.
func TestR1108_RequestedGpuLayersSuggestionDoesNotBlameNCtx(t *testing.T) {
	b := Budget{
		VRAMTotal: GiBOf(4), VRAMFree: GiBOf(4), VRAMKnown: true,
		RAMTotal: GiBOf(24), RAMAvail: GiBOf(24), RAMKnown: true,
	}
	v := Evaluate(qwen38, Request{
		Ctx:             16368,
		KVType:          KVQ8,
		GPULayers:       30,
		GPULayersLocked: true,
	}, b, Policy{VRAMUtil: 1, RAMUtil: 1})

	if v.Stage != StageDoesNotFit {
		t.Fatalf("Stage=%s, want does_not_fit (suggestion=%q)", v.Stage, v.Suggestion)
	}
	if !v.HasReason(ReasonRequestedSplit) {
		t.Fatal("нет reason=requested_gpu_layers_do_not_fit")
	}
	if v.HasReason(ReasonRAMShort) {
		t.Fatal("ложный reason=not_enough_ram_for_cpu_part: CPU-часть помещается в RAM")
	}
	if !strings.Contains(v.Suggestion, "gpuLayers") {
		t.Fatalf("подсказка не предлагает уменьшить gpuLayers: %q", v.Suggestion)
	}
	if strings.Contains(v.Suggestion, "n_ctx=") {
		t.Fatalf("подсказка снова отправляет к n_ctx при отказе из-за GPU-слоёв: %q", v.Suggestion)
	}
}
