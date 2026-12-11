// handlers_model_dir_caps_r881_test.go — R881: возможности модели в карточке
// «Модели на диске» (/api/models/files).
//
// ПОЛИТИКА. Возможности модели — ЖЁСТКИЕ ограничения планирования (R881), поэтому
// они обязаны быть видны ДО загрузки. Контракт:
//  1. у модели с метаданными есть блок capabilities: maxContext, nLayers,
//     kvLayers, architecture, reasoning;
//  2. kvLayers совпадает с тем же KVPlan, что уходит в /api/models;
//  3. у файла без метаданных блока НЕТ (не выдумываем нули).
//go:build llama_stub

package main

import "testing"

func TestR881_ModelsDirPublishesCapabilities(t *testing.T) {
	be := r708FilesBackend(t)
	body := filesPayloadR708(t)

	entry := fileEntryR708(t, body, "gemma-4-E4B-it-Q4_K_M.gguf")
	raw, present := entry["capabilities"]
	if !present {
		t.Fatal("у модели с метаданными нет capabilities — карточка диска не покажет ограничения")
	}
	caps, ok := raw.(map[string]interface{})
	if !ok {
		t.Fatalf("capabilities не объект: %T", raw)
	}
	if v, _ := caps["maxContext"].(float64); v <= 0 {
		t.Errorf("capabilities.maxContext = %v, want >0 (n_ctx_train модели)", caps["maxContext"])
	}
	if v, _ := caps["nLayers"].(float64); v <= 0 {
		t.Errorf("capabilities.nLayers = %v, want >0", caps["nLayers"])
	}
	if _, ok := caps["architecture"].(string); !ok {
		t.Errorf("capabilities.architecture = %v, want строку", caps["architecture"])
	}
	if _, ok := caps["reasoning"].(bool); !ok {
		t.Errorf("capabilities.reasoning = %v, want bool (capability, а не дефолт)", caps["reasoning"])
	}

	// kvLayers — тот же источник, что KVPlan (иначе UI и /api/models разойдутся).
	if plan, ok := be.KVPlanForModel("gemma-4-E4B-it-Q4_K_M.gguf"); ok && plan.KVLayers() > 0 {
		if got, _ := caps["kvLayers"].(float64); int(got) != plan.KVLayers() {
			t.Errorf("capabilities.kvLayers = %v, want %d (из KVPlan)", caps["kvLayers"], plan.KVLayers())
		}
	}

	// Файл без метаданных: блока быть не должно (нет данных — нет ключа).
	old := fileEntryR708(t, body, "old-worker-model.gguf")
	if _, present := old["capabilities"]; present {
		t.Fatal("у файла без метаданных появился capabilities — нельзя выдумывать ограничения")
	}
}
