// handlers_model_dir_moe_r1134_test.go — R1134: MoE/MTP capability в карточке
// модели на диске. Оператор должен видеть до загрузки, что модель MoE и есть ли
// MTP-слой; признаки берутся из фактических GGUF-полей, а не из имени файла.
//go:build llama_stub

package main

import (
	"path/filepath"
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
)

func moeKeysR1134(nextn int) map[string]interface{} {
	return map[string]interface{}{
		"general.architecture":                   "nemotron_h_moe",
		"nemotron_h_moe.block_count":             uint32(52),
		"nemotron_h_moe.embedding_length":        uint32(2688),
		"nemotron_h_moe.attention.head_count":    uint32(40),
		"nemotron_h_moe.attention.head_count_kv": uint32(2),
		"nemotron_h_moe.attention.key_length":    uint32(128),
		"nemotron_h_moe.attention.value_length":  uint32(128),
		"nemotron_h_moe.context_length":          uint32(1048576),
		"nemotron_h_moe.expert_count":            uint32(128),
		"nemotron_h_moe.expert_used_count":       uint32(6),
		"nemotron_h_moe.nextn_predict_layers":    uint32(nextn),
	}
}

func TestR1134_ModelsDirPublishesMoECapabilities(t *testing.T) {
	setupBackendWithKeysR708(t, "cascade3-test", moeKeysR1134(0), 9715461248)
	body := filesPayloadR708(t)
	entry := fileEntryR708(t, body, "cascade3-test.gguf")
	caps, ok := entry["capabilities"].(map[string]interface{})
	if !ok {
		t.Fatalf("нет capabilities: %v", entry)
	}
	if v, _ := caps["moe"].(bool); !v {
		t.Fatalf("capabilities.moe = %v, want true", caps["moe"])
	}
	if v, _ := caps["expertCount"].(float64); int(v) != 128 {
		t.Fatalf("capabilities.expertCount = %v, want 128", caps["expertCount"])
	}
	if v, _ := caps["expertUsedCount"].(float64); int(v) != 6 {
		t.Fatalf("capabilities.expertUsedCount = %v, want 6", caps["expertUsedCount"])
	}
	if v, _ := caps["mtpModel"].(bool); v {
		t.Fatalf("capabilities.mtpModel = %v, want false (nextn=0)", caps["mtpModel"])
	}
	if v, _ := entry["expert_count"].(float64); int(v) != 128 {
		t.Fatalf("entry.expert_count = %v, want 128", entry["expert_count"])
	}
}

func TestR1134_ModelsDirMarksMTPLayer(t *testing.T) {
	setupBackendWithKeysR708(t, "qwen4-like-test", moeKeysR1134(1), 20_000_000_000)
	body := filesPayloadR708(t)
	entry := fileEntryR708(t, body, "qwen4-like-test.gguf")
	caps, ok := entry["capabilities"].(map[string]interface{})
	if !ok {
		t.Fatalf("нет capabilities: %v", entry)
	}
	if v, _ := caps["mtpModel"].(bool); !v {
		t.Fatalf("capabilities.mtpModel = %v, want true при nextn_predict_layers=1", caps["mtpModel"])
	}
	if v, _ := caps["nextnPredictLayers"].(float64); int(v) != 1 {
		t.Fatalf("capabilities.nextnPredictLayers = %v, want 1", caps["nextnPredictLayers"])
	}
}

// R1136: карточка диска не должна зависеть от того, успел ли кто-то до неё
// прочитать GGUF header. ListModels отдаёт копию, снятую сканом (там
// ExpertCount/NextNPredictLayers ещё 0); capabilities обязана получить их из
// лениво резолвленных метаданных. Живой симптом: Cascade 3 Q2/Q4 в
// /api/models/files показывали capabilities.moe=false при expert_count=128.
func TestR1136_ModelsDirLazyMoECapabilities(t *testing.T) {
	dir := t.TempDir()
	writeGGUFKVBlockR708(t, filepath.Join(dir, "lazy-moe.gguf"), moeKeysR1134(0))
	writeGGUFKVBlockR708(t, filepath.Join(dir, "lazy-mtp.gguf"), moeKeysR1134(1))

	be := cppbackend.NewBackend(cppbackend.Config{
		ModelsDir:        dir,
		DefaultCtxSize:   32768,
		DefaultGPULayers: 32,
		DefaultUseMmap:   false,
	})
	if err := be.Init(); err != nil {
		t.Logf("backend.Init warning: %v", err)
	}
	mm := be.ModelManager()
	if mm == nil {
		t.Fatal("ModelManager = nil")
	}
	if _, err := mm.ScanModels(); err != nil {
		t.Fatalf("ScanModels: %v", err)
	}
	// Ключевое: НЕ вызываем GetModelMeta до листинга — воспроизводим ленивый скан.
	oldBackend := backend
	backend = be
	t.Cleanup(func() { backend = oldBackend })

	body := filesPayloadR708(t)
	for _, tc := range []struct {
		name  string
		nextn int
	}{
		{name: "lazy-moe.gguf", nextn: 0},
		{name: "lazy-mtp.gguf", nextn: 1},
	} {
		entry := fileEntryR708(t, body, tc.name)
		caps, ok := entry["capabilities"].(map[string]interface{})
		if !ok {
			t.Fatalf("%s: нет capabilities: %v", tc.name, entry)
		}
		if v, _ := caps["moe"].(bool); !v {
			t.Fatalf("%s: capabilities.moe = %v, want true", tc.name, caps["moe"])
		}
		if v, _ := caps["expertCount"].(float64); int(v) != 128 {
			t.Fatalf("%s: capabilities.expertCount = %v, want 128", tc.name, caps["expertCount"])
		}
		if v, _ := caps["mtpModel"].(bool); v != (tc.nextn > 0) {
			t.Fatalf("%s: capabilities.mtpModel = %v, want %v", tc.name, v, tc.nextn > 0)
		}
	}
}
