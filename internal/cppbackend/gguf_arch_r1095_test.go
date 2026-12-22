//go:build llama_stub

// gguf_arch_r1095_test.go — R1095: new GGUF families must produce complete
// geometry and a layer-accurate KV plan BEFORE llama.cpp load.
//
// Live evidence (diag-105501): Nemotron-Labs-Cascade-3-30B-A3B reached R906
// with n_layers=80 (heuristic), n_heads=0, n_embd=0, kv_layers=0, so R909
// disabled RPC and the worker passed gpuLayers=-2 into the C bridge. These
// tests build synthetic headers with the same metadata shape and assert the
// parser/KV planner no longer treats these families as unknown geometry.
package cppbackend

import (
	"os"
	"path/filepath"
	"testing"

	"ollama-loadbalancer/c/bridge"
)

func nemotronLayersR1095() (kv, ffn []uint32) {
	kv = make([]uint32, 52)
	ffn = make([]uint32, 52)
	for i := range kv {
		if i%4 == 3 {
			kv[i] = 2 // attention layer with KV
			ffn[i] = 8192
		} else {
			kv[i] = 0 // Mamba-2 recurrent layer; llama.cpp also expects n_ff=0
			ffn[i] = 0
		}
	}
	return kv, ffn
}

func TestR1095_NemotronHAndMoEKVPlan(t *testing.T) {
	for _, arch := range []string{"nemotron_h", "nemotron_h_moe"} {
		t.Run(arch, func(t *testing.T) {
			dir := t.TempDir()
			kv, ffn := nemotronLayersR1095()
			path := writeGGUFR707(t, dir, arch+".gguf", map[string]interface{}{
				"general.architecture":            arch,
				arch + ".block_count":             uint32(52),
				arch + ".attention.head_count":    uint32(32),
				arch + ".attention.head_count_kv": kv,
				arch + ".embedding_length":        uint32(4096),
				arch + ".context_length":          uint32(131072),
				arch + ".attention.key_length":    uint32(128),
				arch + ".attention.value_length":  uint32(128),
				arch + ".feed_forward_length":     ffn,
			})
			hdr, err := ReadGGUFHeader(path)
			if err != nil {
				t.Fatalf("ReadGGUFHeader: %v", err)
			}
			if hdr.Architecture != arch || hdr.NLayers != 52 || hdr.NHeads != 32 ||
				hdr.NEmbd != 4096 || hdr.NKvHeads != 2 {
				t.Fatalf("geometry lost: %+v", hdr)
			}
			if len(hdr.KVHeadsPerLayer) != 52 || len(hdr.FFNPerLayer) != 52 {
				t.Fatalf("per-layer arrays lost: kv=%d ffn=%d", len(hdr.KVHeadsPerLayer), len(hdr.FFNPerLayer))
			}
			layers, exact := hdr.KVLayers()
			if layers != 13 || !exact {
				t.Fatalf("KVLayers = %d exact=%v, want 13/true", layers, exact)
			}
			plan := hdr.KVPlan()
			if plan.GlobalLayers != 13 || plan.GlobalKVHeads != 2 ||
				plan.GlobalHeadDim != 128 || plan.Slots != 52 || !plan.Exact {
				t.Fatalf("KV plan = %+v, want 13 global layers, 2 KV heads, dim 128, slots 52, exact", plan)
			}
		})
	}
}

func TestR1095_MuseGlimmerSWADefaultPattern(t *testing.T) {
	dir := t.TempDir()
	path := writeGGUFR707(t, dir, "muse-glimmer.gguf", map[string]interface{}{
		"general.architecture":                  "muse-glimmer",
		"muse-glimmer.block_count":              uint32(52),
		"muse-glimmer.attention.head_count":     uint32(32),
		"muse-glimmer.attention.head_count_kv":  uint32(8),
		"muse-glimmer.embedding_length":         uint32(4096),
		"muse-glimmer.context_length":           uint32(131072),
		"muse-glimmer.attention.key_length":     uint32(128),
		"muse-glimmer.attention.value_length":   uint32(128),
		"muse-glimmer.attention.sliding_window": uint32(4096),
	})

	hdr, err := ReadGGUFHeader(path)
	if err != nil {
		t.Fatalf("ReadGGUFHeader: %v", err)
	}
	plan := hdr.KVPlan()
	if plan.GlobalLayers != 13 || plan.SWALayers != 39 || plan.SWAWindow != 4096 ||
		plan.Slots != 52 || !plan.Exact || plan.Source != KVPlanSourcePlan {
		t.Fatalf("Muse-Glimmer default SWA plan = %+v, want 13 global + 39 SWA, window 4096, exact plan", plan)
	}
}

func TestR1095_MuseGlimmerExplicitScalarPattern(t *testing.T) {
	dir := t.TempDir()
	path := writeGGUFR707(t, dir, "muse-glimmer-pattern2.gguf", map[string]interface{}{
		"general.architecture":                          "muse-glimmer",
		"muse-glimmer.block_count":                      uint32(52),
		"muse-glimmer.attention.head_count":             uint32(32),
		"muse-glimmer.attention.head_count_kv":          uint32(8),
		"muse-glimmer.embedding_length":                 uint32(4096),
		"muse-glimmer.attention.key_length":             uint32(128),
		"muse-glimmer.attention.sliding_window":         uint32(4096),
		"muse-glimmer.attention.sliding_window_pattern": uint32(2),
	})
	hdr, err := ReadGGUFHeader(path)
	if err != nil {
		t.Fatalf("ReadGGUFHeader: %v", err)
	}
	plan := hdr.KVPlan()
	if plan.GlobalLayers != 26 || plan.SWALayers != 26 || !plan.Exact {
		t.Fatalf("explicit scalar pattern=2 plan = %+v, want 26 global + 26 SWA, exact", plan)
	}
}

func TestR1095_CheckVRAMNoLongerUnknownForNewArchs(t *testing.T) {
	cases := []struct {
		arch string
		path string
		kv   map[string]interface{}
	}{
		{arch: "nemotron_h", path: "nemotron.gguf", kv: nil},
		{arch: "muse-glimmer", path: "muse.gguf", kv: nil},
	}
	for _, tc := range cases {
		t.Run(tc.arch, func(t *testing.T) {
			dir := t.TempDir()
			kv, ffn := nemotronLayersR1095()
			var pairs map[string]interface{}
			if tc.arch == "muse-glimmer" {
				pairs = map[string]interface{}{
					"general.architecture":                tc.arch,
					tc.arch + ".block_count":              uint32(52),
					tc.arch + ".attention.head_count":     uint32(32),
					tc.arch + ".attention.head_count_kv":  uint32(8),
					tc.arch + ".embedding_length":         uint32(4096),
					tc.arch + ".context_length":           uint32(131072),
					tc.arch + ".attention.key_length":     uint32(128),
					tc.arch + ".attention.sliding_window": uint32(4096),
				}
			} else {
				pairs = map[string]interface{}{
					"general.architecture":               tc.arch,
					tc.arch + ".block_count":             uint32(52),
					tc.arch + ".attention.head_count":    uint32(32),
					tc.arch + ".attention.head_count_kv": kv,
					tc.arch + ".embedding_length":        uint32(4096),
					tc.arch + ".context_length":          uint32(131072),
					tc.arch + ".attention.key_length":    uint32(128),
					tc.arch + ".feed_forward_length":     ffn,
				}
			}
			writeGGUFR707(t, dir, tc.path, pairs)
			// writeGGUFR707 returns path; resolve it for the call below.
			full := filepath.Join(dir, tc.path)
			if _, err := os.Stat(full); err != nil {
				t.Fatalf("fake model missing: %v", err)
			}
			b := NewBackend(Config{ModelsDir: dir, DefaultCtxSize: 8192, DefaultBatchSize: 512, DefaultKVCacheType: "q8_0"})
			if _, err := b.ModelManager().ScanModels(); err != nil {
				t.Fatalf("ScanModels: %v", err)
			}
			gpu := bridge.GPUDevice{Index: 0, Name: "NVIDIA A10", VRAMTotalMB: 16384, VRAMFreeMB: 16384}
			b.mu.Lock()
			b.gpuCount = 1
			b.gpuDevices = []bridge.GPUDevice{gpu}
			b.mu.Unlock()
			b.gpuManager.InitGPU([]bridge.GPUDevice{gpu})
			opts, err := b.checkVRAMForModel(tc.arch, full, LoadModelOpts{
				GPULayers: -2, ContextSize: 8192, Parallel: 1, KVCacheType: "q8_0",
			})
			if err != nil {
				t.Fatalf("checkVRAMForModel: %v", err)
			}
			if opts.PlanUnknown {
				t.Fatalf("R906 still StageUnknown for %s: %+v", tc.arch, opts)
			}
			if !opts.TierPlanSet || opts.GPULayers == -2 {
				t.Fatalf("plan not resolved for %s: %+v", tc.arch, opts)
			}
		})
	}
}
