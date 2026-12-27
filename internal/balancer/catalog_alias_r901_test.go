package balancer

import (
	"testing"
	"time"
)

// R901: clients and profiles often name a model without its quantization suffix.
// Catalog lookups must resolve that unique alias, otherwise reclaim/R900 skip the
// model as "size unknown" and fail to account for freeable VRAM.
func TestR1210_CatalogGeometrySkipsDisabledBackend(t *testing.T) {
	mc := newModelCatalog()
	mc.storeEntries("b-live", []catalogModelMeta{{
		Name:         "r1210-model.Q4_K_M.gguf",
		SizeBytes:    100,
		NLayers:      10,
		KVPlanSource: "worker",
		KVLayers:     10,
		KVSlots:      10,
	}}, "", time.Now())
	mc.storeEntries("b-disabled", []catalogModelMeta{{
		Name:         "r1210-model.Q4_K_M.gguf",
		SizeBytes:    999,
		NLayers:      99,
		KVPlanSource: "worker",
		KVLayers:     99,
		KVSlots:      99,
	}}, "", time.Now())
	excluded := map[string]bool{"b-disabled": true}
	if size, ok := mc.sizeForModelEligible("r1210-model", excluded); !ok || size != 100 {
		t.Fatalf("eligible size = %d, %v; disabled geometry leaked", size, ok)
	}
	if layers, ok := mc.layersForModelEligible("r1210-model", excluded); !ok || layers != 10 {
		t.Fatalf("eligible layers = %d, %v; disabled geometry leaked", layers, ok)
	}
	kp, ok := mc.kvPlanForModelR900Eligible("r1210-model", excluded)
	if !ok || kp.Slots != 10 {
		t.Fatalf("eligible KV plan = %+v, %v; disabled geometry leaked", kp, ok)
	}
}

func TestR901_CatalogAliasResolvesSizeAndLayers(t *testing.T) {
	mc := newModelCatalog()
	mc.storeEntries("b1", []catalogModelMeta{{
		Name:      "Qwen3.8-9B-Distill-uncensored-heretic.Q4_K_M.gguf",
		SizeBytes: 5780091232,
		NLayers:   33,
	}}, "", time.Now())

	size, ok := mc.sizeForModel("Qwen3.8-9B-Distill-uncensored-heretic")
	if !ok || size != 5780091232 {
		t.Fatalf("sizeForModel(alias) = %d, %v; want 5780091232, true", size, ok)
	}
	layers, ok := mc.layersForModel("Qwen3.8-9B-Distill-uncensored-heretic")
	if !ok || layers != 33 {
		t.Fatalf("layersForModel(alias) = %d, %v; want 33, true", layers, ok)
	}

	mc.storeEntries("b2", []catalogModelMeta{{
		Name:      "Qwen3.8-9B-Other.Q4_K_M.gguf",
		SizeBytes: 123,
		NLayers:   10,
	}}, "", time.Now())
	if _, ok := mc.sizeForModel("Qwen3.8-9B"); ok {
		t.Fatal("ambiguous alias must not resolve by guessing")
	}
}
