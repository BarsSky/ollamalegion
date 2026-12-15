package balancer

import (
	"testing"
	"time"
)

// R901: clients and profiles often name a model without its quantization suffix.
// Catalog lookups must resolve that unique alias, otherwise reclaim/R900 skip the
// model as "size unknown" and fail to account for freeable VRAM.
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
