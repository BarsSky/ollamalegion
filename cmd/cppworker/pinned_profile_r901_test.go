package main

import (
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/types"
)

// R901: unpinned profile is a template — it must not change a load.
func TestR901_TemplateProfileIsNotApplied(t *testing.T) {
	ps := &profileSyncerT{cache: map[string]types.LlamaCppModelProfile{
		"m": {ContextLength: 65536, KVCacheType: "q4_0", NumGPULayers: -1},
	}}
	if got := ps.applyPinnedProfileOnLoad("m"); got != nil {
		t.Fatalf("template profile applied to load: %+v", got)
	}
	opts := cppbackend.LoadModelOpts{ContextSize: 8192, FlashAttnType: -1}
	old := profileSyncer
	profileSyncer = ps
	defer func() { profileSyncer = old }()
	if err := applySyncedProfileToLazyLoadOpts("m", &opts); err != nil {
		t.Fatalf("template lazy load: %v", err)
	}
	if opts.ContextSize != 8192 || opts.KVCacheType != "" {
		t.Fatalf("template changed lazy-load opts: ctx=%d kv=%q", opts.ContextSize, opts.KVCacheType)
	}
}

func TestR901_PinnedProfileIsApplied(t *testing.T) {
	ps := &profileSyncerT{cache: map[string]types.LlamaCppModelProfile{
		"m": {ContextLength: 65536, KVCacheType: "q4_0", NumGPULayers: -1, Pinned: true},
	}}
	got := ps.applyPinnedProfileOnLoad("m")
	if got == nil || got.ContextLength != 65536 {
		t.Fatalf("pinned profile not applied: %+v", got)
	}
}
