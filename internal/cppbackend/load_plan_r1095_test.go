//go:build llama_stub

package cppbackend

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"

	"ollama-loadbalancer/c/bridge"
)

func localPlanBackendR1095(t *testing.T, gpuMB uint64, ramBytes int64) *Backend {
	t.Helper()
	t.Setenv("CPPWORKER_AVAILABLE_RAM_BYTES", strconv.FormatInt(ramBytes, 10))
	b := NewBackend(Config{})
	if b == nil {
		t.Fatal("NewBackend returned nil")
	}
	gpu := bridge.GPUDevice{Index: 0, Name: "test", VRAMTotalMB: gpuMB, VRAMFreeMB: gpuMB}
	b.mu.Lock()
	b.gpuCount = 1
	b.gpuDevices = []bridge.GPUDevice{gpu}
	b.mu.Unlock()
	b.gpuManager.InitGPU([]bridge.GPUDevice{gpu})
	return b
}

func TestR1095_LocalOnlyPlanIsExplicitAndLocal(t *testing.T) {
	dir := t.TempDir()
	kv, ffn := nemotronLayersR1095()
	path := writeGGUFR707(t, dir, "nemotron_h.gguf", map[string]interface{}{
		"general.architecture":               "nemotron_h",
		"nemotron_h.block_count":             uint32(52),
		"nemotron_h.attention.head_count":    uint32(32),
		"nemotron_h.attention.head_count_kv": kv,
		"nemotron_h.embedding_length":        uint32(4096),
		"nemotron_h.context_length":          uint32(131072),
		"nemotron_h.attention.key_length":    uint32(128),
		"nemotron_h.feed_forward_length":     ffn,
	})
	b := localPlanBackendR1095(t, 16384, 16<<30)
	opts, err := b.checkVRAMForModel("nemotron_h", path, LoadModelOpts{
		GPULayers: -2, ContextSize: 8192, Parallel: 1, KVCacheType: "q8_0",
		LocalOnlyR1095: true,
	})
	if err != nil {
		t.Fatalf("checkVRAMForModel: %v", err)
	}
	if opts.GPULayers == -2 || !opts.TierPlanSet || opts.RemoteCPULayers != 0 {
		t.Fatalf("local-only plan not explicit: %+v", opts)
	}
	if opts.PlanSourceR1095 != "local" || !opts.GeometryKnownR1095 {
		t.Fatalf("plan source/geometry = %q/%v", opts.PlanSourceR1095, opts.GeometryKnownR1095)
	}
}

func TestR1095_LocalOnlyInsufficientFailsWithNumbers(t *testing.T) {
	dir := t.TempDir()
	kv, ffn := nemotronLayersR1095()
	path := writeGGUFR707(t, dir, "nemotron_h.gguf", map[string]interface{}{
		"general.architecture":               "nemotron_h",
		"nemotron_h.block_count":             uint32(52),
		"nemotron_h.attention.head_count":    uint32(32),
		"nemotron_h.attention.head_count_kv": kv,
		"nemotron_h.embedding_length":        uint32(4096),
		"nemotron_h.context_length":          uint32(131072),
		"nemotron_h.attention.key_length":    uint32(128),
		"nemotron_h.feed_forward_length":     ffn,
	})
	b := localPlanBackendR1095(t, 1, 1<<20)
	opts, err := b.checkVRAMForModel("nemotron_h", path, LoadModelOpts{
		GPULayers: -2, ContextSize: 8192, Parallel: 1, KVCacheType: "q8_0",
		LocalOnlyR1095: true,
	})
	if err == nil {
		t.Fatalf("expected local insufficiency, got opts=%+v", opts)
	}
	var planErr *LoadPlanErrorR1095
	if !errors.As(err, &planErr) || planErr.Code != LoadPlanCodeInsufficientLocal {
		t.Fatalf("error = %v, want %s", err, LoadPlanCodeInsufficientLocal)
	}
	for _, k := range []string{"local_vram_mb", "local_ram_mb", "model_size_mb", "gpu_layers"} {
		if _, ok := planErr.Details[k]; !ok {
			t.Errorf("diagnostics missing %q: %+v", k, planErr.Details)
		}
	}
}

func TestR1095_LocalOnlyDoesNotCountMmapWeightsAsFit(t *testing.T) {
	dir := t.TempDir()
	path := writeGGUFR707(t, dir, "muse.gguf", map[string]interface{}{
		"general.architecture":                  "muse-glimmer",
		"muse-glimmer.block_count":              uint32(52),
		"muse-glimmer.attention.head_count":     uint32(32),
		"muse-glimmer.attention.head_count_kv":  uint32(8),
		"muse-glimmer.embedding_length":         uint32(4096),
		"muse-glimmer.context_length":           uint32(131072),
		"muse-glimmer.attention.key_length":     uint32(128),
		"muse-glimmer.attention.sliding_window": uint32(4096),
	})
	// R1095: UseMmap=true must not make an oversized model look like it fits
	// local RAM. The local admission policy counts resident CPU weights.
	if err := os.Truncate(path, 64<<20); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	b := localPlanBackendR1095(t, 1, 5<<20)
	opts, err := b.checkVRAMForModel("muse", path, LoadModelOpts{
		GPULayers: -2, ContextSize: 4096, Parallel: 1, KVCacheType: "q8_0",
		UseMmap: true, LocalOnlyR1095: true,
	})
	if err == nil {
		t.Fatalf("disk-mmapped oversized model must not pass local admission: %+v", opts)
	}
	var planErr *LoadPlanErrorR1095
	if !errors.As(err, &planErr) || planErr.Code != LoadPlanCodeInsufficientLocal {
		t.Fatalf("error = %v, want %s", err, LoadPlanCodeInsufficientLocal)
	}
}

func TestR1095_GuardRejectsUnresolvedMinusTwo(t *testing.T) {
	b := NewBackend(Config{})
	defer b.ShutdownForTest()
	err := b.LoadModelWithOpts(context.Background(), "guard-model", "/nonexistent-r1095.gguf", LoadModelOpts{
		GPULayers: -2, ContextSize: 512, BatchSize: 64,
	})
	if err == nil {
		t.Fatal("AUTO -2 reached bridge")
	}
	var planErr *LoadPlanErrorR1095
	if !errors.As(err, &planErr) || planErr.Code != LoadPlanCodeUnresolved {
		t.Fatalf("error = %v, want %s", err, LoadPlanCodeUnresolved)
	}
}

func TestR1095_RPCFailureDoesOneLocalRetry(t *testing.T) {
	fb := &LocalFallbackPlanR1095{
		Ready: true, GPULayers: 7, VRAMGPULayers: 7, UseMmap: true,
		Stage: "partial_offload", RPCServers: []string{"rpc-a:50052"},
	}
	opts := LoadModelOpts{GPULayers: -2, FallbackR1095: fb}
	calls := 0
	var retry LoadModelOpts
	err := loadWithLocalFallbackR1095(context.Background(), "m", opts, fb, func(o LoadModelOpts) error {
		calls++
		if calls == 1 {
			o.FallbackR1095.RPCBridgeUsed = true
			return errors.New("bridge rpc failure")
		}
		retry = o
		return nil
	})
	if err != nil {
		t.Fatalf("retry should succeed: %v", err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want exactly 2", calls)
	}
	if !retry.LocalOnlyR1095 || retry.GPULayers != 7 || retry.GPULayersLocked != true ||
		retry.RemoteCPULayers != 0 || retry.PlanSourceR1095 != "local_fallback" {
		t.Fatalf("retry options = %+v", retry)
	}
}

func TestR1095_RPCFailureWithoutLocalPlanFailsFast(t *testing.T) {
	fb := &LocalFallbackPlanR1095{Ready: false, Stage: "does_not_fit", LocalVRAMMB: 22502, LocalRAMMB: 5434}
	opts := LoadModelOpts{GPULayers: -2, FallbackR1095: fb}
	calls := 0
	err := loadWithLocalFallbackR1095(context.Background(), "m", opts, fb, func(o LoadModelOpts) error {
		calls++
		o.FallbackR1095.RPCBridgeUsed = true
		return errors.New("bridge rpc failure")
	})
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (no blind retries)", calls)
	}
	var planErr *LoadPlanErrorR1095
	if !errors.As(err, &planErr) || planErr.Code != LoadPlanCodeRPCLoadFailedLocalInsufficient {
		t.Fatalf("error = %v, want %s", err, LoadPlanCodeRPCLoadFailedLocalInsufficient)
	}
	if planErr.Details["local_vram_mb"] != int64(22502) {
		t.Fatalf("diagnostics lost: %+v", planErr.Details)
	}
}

func TestR1095_ApplyLocalFallbackSetsExplicitPlan(t *testing.T) {
	opts := LoadModelOpts{GPULayers: -2}
	fb := &LocalFallbackPlanR1095{Ready: true, GPULayers: 7, VRAMGPULayers: 7, UseMmap: true, Stage: "partial_offload"}
	if !applyLocalFallbackPlanR1095(&opts, fb) {
		t.Fatal("fallback not applied")
	}
	if opts.GPULayers != 7 || opts.RemoteCPULayers != 0 || !opts.UseMmap ||
		!opts.LocalOnlyR1095 || opts.PlanSourceR1095 != "local_fallback" {
		t.Fatalf("fallback options = %+v", opts)
	}
}
