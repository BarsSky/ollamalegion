// nctx_reload_layers_r835_test.go — R835 (2026-12-03): перезагрузка окна на
// балансере не навязывает число слоёв из своей стратегии.
//
// Живой факт: загрузка, инициированная балансером, встала 30/34 при 8 ГБ и окне
// 32768, а та же загрузка без числа слоёв — 34/34 (R834).
package balancer

import "testing"

// Стадии «влезает на GPU» → -1 (llama.cpp решает).
func TestR835_FitStagesSendAuto(t *testing.T) {
	for _, stage := range []string{"exact_fit", "partial_offload", "gpu_layers_kept"} {
		got := reloadGPULayersR835(&AdaptiveStrategy{Stage: stage, GPULayers: 30}, -2)
		if got != -1 {
			t.Fatalf("stage %s: gpuLayers = %d, ожидалось -1 (auto)", stage, got)
		}
	}
}

// Стадии «в VRAM не влезает» → число стратегии сохраняется.
func TestR835_NoFitStagesKeepPlannedValue(t *testing.T) {
	for _, stage := range []string{"cpu_only", "fallback_no_meta", "fallback_no_fit"} {
		got := reloadGPULayersR835(&AdaptiveStrategy{Stage: stage, GPULayers: 0}, -2)
		if got != 0 {
			t.Fatalf("stage %s: gpuLayers = %d, ожидалось 0 (план стратегии)", stage, got)
		}
	}
}

// Стратегии нет — остаётся дефолт payload (-2 = AUTO на стороне воркера).
func TestR835_NoStrategyKeepsFallback(t *testing.T) {
	if got := reloadGPULayersR835(nil, -2); got != -2 {
		t.Fatalf("без стратегии gpuLayers = %d, ожидалось -2", got)
	}
}

// enrichReloadPayload: слои — auto, а KV-тип/окно/useMmap из стратегии остаются.
func TestR835_EnrichKeepsStrategyFacts(t *testing.T) {
	strategy := &AdaptiveStrategy{
		Stage: "partial_offload", GPULayers: 30, NCtx: 32768,
		KVCacheType: "q8_0", UseMmap: true,
	}
	payload := map[string]interface{}{"name": "m", "contextSize": 16384, "gpuLayers": -2}
	got := enrichReloadPayload(payload, strategy)
	if got["gpuLayers"] != -1 {
		t.Fatalf("gpuLayers = %v, ожидалось -1 (auto)", got["gpuLayers"])
	}
	// R872 (2026-12-11): ОКНО РЕШАЕТ БАЛАНСЕР, А НЕ ВОРКЕР.
	//
	// Раньше здесь стояло `contextSize = strategy.NCtx` (32768), и воркер своей
	// формулой подменял окно, посчитанное балансером. В архиве diag-a1af3c1e
	// это дало окна 200944/237771 при живом потолке q8_0 ≈125508: загрузка шла
	// с окном, которое физически не создаётся. Теперь стратегия даёт только
	// раскладку (gpuLayers/KV/flash/mmap), а contextSize остаётся решением
	// балансера (nctx_plan.go).
	if got["contextSize"] != 16384 {
		t.Fatalf("contextSize = %v, ожидалось 16384 (решение балансера; strategy.NCtx не подменяет окно)",
			got["contextSize"])
	}
	if got["kvCacheType"] != "q8_0" {
		t.Fatalf("kvCacheType = %v, ожидалось q8_0", got["kvCacheType"])
	}
	if got["useMmap"] != true {
		t.Fatalf("useMmap = %v, ожидалось true", got["useMmap"])
	}
}
