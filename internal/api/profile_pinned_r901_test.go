package api

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// R901: pinned is a tri-state for PUT (presence matters); false must unpin.
func TestR901_ProfilePinnedPresenceMerge(t *testing.T) {
	existing := types.LlamaCppModelProfile{ContextLength: 8192, Pinned: true}
	tr, fa := true, false
	out := mergeProfileUpdate(existing, types.LlamaCppModelProfile{}, profilePresence{Pinned: &fa})
	if out.Pinned {
		t.Fatal("explicit pinned=false must unpin")
	}
	out = mergeProfileUpdate(types.LlamaCppModelProfile{ContextLength: 8192}, types.LlamaCppModelProfile{}, profilePresence{Pinned: &tr})
	if !out.Pinned {
		t.Fatal("explicit pinned=true must pin")
	}
	// Без presence pin сохраняется (PATCH-like).
	out = mergeProfileUpdate(existing, types.LlamaCppModelProfile{ContextLength: 16384}, profilePresence{})
	if !out.Pinned || out.ContextLength != 16384 {
		t.Fatalf("partial update lost pin/context: %+v", out)
	}
}
