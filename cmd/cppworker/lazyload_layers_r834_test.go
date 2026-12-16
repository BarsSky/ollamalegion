// lazyload_layers_r834_test.go — R834 (2026-12-03): раскладка слоёв на ленивой
// загрузке считается тем же типом KV, что применит загрузка, а число слоёв по
// умолчанию выбирает llama.cpp.
//
// Живой факт: план 23/33 (kvType=f16) при фактических 34/34 (q8_0) на одном и
// том же окне 32768 и карте RTX 3070 8 ГБ.
package main

import (
	"os"
	"strings"
	"testing"
)

// По умолчанию (оператор не задал слои) llama.cpp решает сам — и на exact_fit,
// и на partial_offload: его бюджет считается по фактическим буферам.
func TestR834_AutoLayersForFitStages(t *testing.T) {
	for _, stage := range []string{"exact_fit", "partial_offload"} {
		got, auto := lazyLoadAutoLayersR834(-1, LoadStrategyResult{GPULayers: 23, Stage: stage})
		if !auto || got != -1 {
			t.Fatalf("stage %s: got (%d, auto=%v), ожидалось (-1, auto=true)", stage, got, auto)
		}
	}
}

// Явное число слоёв от оператора уважается (даже если план меньше).
func TestR834_ExplicitLayersHonoured(t *testing.T) {
	got, auto := lazyLoadAutoLayersR834(12, LoadStrategyResult{GPULayers: 12, Stage: "partial_offload"})
	if auto || got != 12 {
		t.Fatalf("явные слои: got (%d, auto=%v), ожидалось (12, false)", got, auto)
	}
	// R906: оператор задал 30 — автоматика не имеет права тихо заменить его
	// планом 23. Если 30 не помещается, это проверит memfit/загрузчик и вернёт
	// отказ с числами, а не подменит значение.
	got, auto = lazyLoadAutoLayersR834(30, LoadStrategyResult{GPULayers: 23, Stage: "partial_offload"})
	if auto || got != 30 {
		t.Fatalf("явные 30 слоёв изменены: got (%d, auto=%v), ожидалось (30, false)", got, auto)
	}
}

// cpu_only / fallback: стратегия сознательно говорит «в VRAM не влезает» —
// отдавать это llama.cpp незачем, остаётся план (0 слоёв / cpu-ветка).
func TestR834_CpuOnlyKeepsPlan(t *testing.T) {
	for _, stage := range []string{"cpu_only", "fallback_no_meta", "fallback_no_fit"} {
		got, auto := lazyLoadAutoLayersR834(-1, LoadStrategyResult{GPULayers: 0, Stage: stage})
		if auto || got != 0 {
			t.Fatalf("stage %s: got (%d, auto=%v), ожидалось (0, false)", stage, got, auto)
		}
	}
}

// План раскладки и загрузка обязаны видеть один tipo KV: хинт берётся из
// effectiveKVCacheTypeForLoad (явный → профиль → дефолт cppworker).
func TestR834_PlanKVTypeFromEffective(t *testing.T) {
	t.Setenv("CPPWORKER_KV_CACHE_TYPE", "q8_0")
	// Явный параметр главнее всего.
	if got := lazyLoadStrategyKVTypeR834("qwen3.8", "q4_0"); got != "q4_0" {
		t.Fatalf("явный тип: got %q, ожидалось q4_0", got)
	}
	// Пусто — из дефолта/профиля (значение проверяем на непустоту и валидность).
	got := lazyLoadStrategyKVTypeR834("qwen3.8", "")
	if !isValidKVCacheType(got) {
		t.Fatalf("дефолтный тип невалиден: %q", got)
	}
}

// Проводка: стратегия получает хинт типа KV, тип уходит в загрузку, слои — auto.
func TestR834_Wiring(t *testing.T) {
	raw, err := os.ReadFile("lazyload.go")
	if err != nil {
		t.Fatalf("чтение lazyload.go: %v", err)
	}
	src := string(raw)
	for _, needle := range []string{
		"lazyLoadStrategyKVTypeR834(modelName, \"\")",
		"SelectStrategyWithKV(&env, modelName, *meta, loadNCtx, *gpuLayers, currentConfig, planKV)",
		"lazyLoadAutoLayersR834(*gpuLayers, strategy)",
		"KVCacheType: strategy.KVCacheType",
	} {
		if !strings.Contains(src, needle) {
			t.Errorf("в lazyload.go нет %q — план и загрузка снова разойдутся", needle)
		}
	}
	// Старый вызов без хинта типа KV не должен вернуться.
	if strings.Contains(src, "SelectStrategy(&env, modelName, *meta, loadNCtx, *gpuLayers, currentConfig)") {
		t.Error("lazyload.go снова зовёт SelectStrategy без хинта KV (план начнётся с f16)")
	}
}

// Rationale показывает план и факт в одной строке.
func TestR834_RationaleShowsPlanAndAuto(t *testing.T) {
	r := LazyLoadRationale{
		Source: "partial_offload", RequestedNCtx: 32768, AppliedNCtx: 32768,
		RequestedGPULayers: -1, AppliedGPULayers: -1,
		NLayers: 33, PlannedGPULayers: 23, AutoGPULayers: true, KVCacheType: "q8_0",
	}
	got := r.FormatRationale()
	if !strings.Contains(got, "planned_gpu=23") || !strings.Contains(got, "auto_gpu=true") || !strings.Contains(got, "kv_type=q8_0") {
		t.Fatalf("строка обоснования не показывает план/факт/тип KV: %q", got)
	}
}
