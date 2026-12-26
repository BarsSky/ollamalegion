package memfit

import "testing"

func TestR1144_GPUWeightsExcludeHostExperts(t *testing.T) {
	m := ModelSpec{
		SizeBytes:   1 << 30,
		HostExperts: 256 << 20,
		NLayers:     4,
		KVLayers:    4,
		NHeads:      8,
		NKvHeads:    8,
		NEmbd:       1024,
		KVHeadDim:   128,
		TrainCtx:    4096,
	}
	lm := m.LayerMap()
	w, _ := gpuPart(m, 0, lm.MaxOffloadUnits())
	if want := Bytes(1<<30 - 256<<20); w != want {
		t.Fatalf("full-offload GPU weights = %d, want %d (host experts must stay CPU)", w, want)
	}
	b := Budget{
		VRAMKnown: true, VRAMFree: 2 << 30, VRAMTotal: 2 << 30,
		RAMKnown: true, RAMAvail: 2 << 30, RAMTotal: 2 << 30,
	}
	v := Evaluate(m, Request{Ctx: 1024, KVType: KVQ8}, b, DefaultPolicy())
	if v.Stage == StageExactFit {
		t.Fatalf("host experts must prevent exact-fit verdict: %+v", v)
	}
	if v.CPUWeights != m.HostExperts {
		t.Fatalf("CPU weights = %d, want host experts %d (stage=%s)", v.CPUWeights, m.HostExperts, v.Stage)
	}
}
