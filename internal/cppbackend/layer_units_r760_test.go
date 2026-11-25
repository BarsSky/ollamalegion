// layer_units_r760_test.go — сторож ЕДИНЫХ ЕДИНИЦ между раскладкой KV и планом
// оффлоада (R760).
//
// ПОЧЕМУ ОТДЕЛЬНЫЙ ТЕСТ. Правило loop-схемы (сколько слотов кэша и какой блок за
// них отвечает) записано в memfit.LayerMap, а используется в ДВУХ местах: здесь,
// в kvPlanFor (сколько KV выделит llama.cpp), и в планировщике памяти (сколько
// блоков с весами и слотов уедет на GPU). Если одно из мест начнёт считать
// по-своему, числа «в логе одно, в решении другое» разойдутся молча — именно так
// и появился дефект: KV считался по 48 слотам, а n_gpu_layers получал 24.
//
// Тест сверяет ДВА независимых источника: KVPlan.Slots и memfit визиты. Он не
// зависит от формул байтов, поэтому ловит расхождение правила, а не арифметики.
package cppbackend

import (
	"testing"

	"ollama-loadbalancer/internal/memfit"
)

// inkling2LoopHeaderR760 — заголовок Inkling-2-Mini после ре-экспорта
// (docs/features/inkling2-loop.md, «Что меняет патч» + лог llama.cpp на стенде):
// inkling2_loop, block_count=24 (блоки с весами), num_loops=3, ядро [6, 18),
// 48 значений head_count/per-visit массивов усечены до 24, окно 1024,
// sliding_window_pattern = 5 оконных + 1 глобальный.
func inkling2LoopHeaderR760() *GGUFHeaderInfo {
	pattern := ""
	for i := 0; i < 4; i++ { // 5 true + 1 false, повторённое 4 раза = 24
		pattern += "111110"
	}
	return &GGUFHeaderInfo{
		Architecture:  "inkling2_loop",
		NLayers:       24,
		NEmbd:         2304,
		NHeads:        24,
		NKvHeads:      8,
		KeyLength:     128,
		ValueLength:   128,
		SlidingWindow: 1024,
		SWAPattern:    pattern,
		LoopCount:     3,
		LoopCoreStart: 6,
		LoopCoreEnd:   18,
		ContextLength: 1048576,
	}
}

// TestKVPlanSlotsMatchOffloadUnitsR760 — слоты кэша и единицы оффлоада считаются
// одним правилом. Проверяются оба конца диапазона: текущий файл (24 блока /
// 48 визитов) и модель без loop-схемы.
func TestKVPlanSlotsMatchOffloadUnitsR760(t *testing.T) {
	h := inkling2LoopHeaderR760()
	plan := h.KVPlan()

	if got := plan.Slots; got != 48 {
		t.Fatalf("KVPlan.Slots = %d, want 48 (n_phys + (n_passes-1)*core = 24 + 2*12)", got)
	}
	if got := plan.KVLayers(); got != 48 {
		t.Errorf("KVPlan.KVLayers() = %d, want 48: у loop-схемы каждый визит держит свой KV", got)
	}
	// Раскладка по классам: 48 слотов окна 1024 → 8 глобальных + 40 оконных
	// (в опубликованном /api/models было ровно так: kv_global_layers=8,
	// kv_swa_layers=40, kv_swa_window=1024, kv_plan_exact=true).
	if plan.GlobalLayers != 8 || plan.SWALayers != 40 {
		t.Errorf("классы KV = %d глобальных + %d оконных, want 8 + 40", plan.GlobalLayers, plan.SWALayers)
	}
	if !plan.Exact || plan.Source != KVPlanSourcePlan {
		t.Errorf("раскладка обязана быть точной: exact=%v source=%s", plan.Exact, plan.Source)
	}

	// Сверка с планировщиком памяти — по ОДНОМУ правилу.
	lm := memfit.NewLayerMap(h.Architecture, h.NLayers, h.LoopCount, h.LoopCoreStart, h.LoopCoreEnd)
	if plan.Slots != lm.Visits {
		t.Errorf("слоты KV (%d) разошлись с визитами планировщика (%d) — единицы снова разные",
			plan.Slots, lm.Visits)
	}
	if plan.Slots != plan.KVLayers() {
		t.Errorf("слоты %d и слои с кэшем %d разошлись без shared_kv", plan.Slots, plan.KVLayers())
	}

	// Обычная модель: слоты = блоки, ничего не размножается.
	plain := &GGUFHeaderInfo{Architecture: "qwen35", NLayers: 65, KeyLength: 256, NKvHeads: 4}
	if got := plain.KVPlan().Slots; got != 65 {
		t.Errorf("обычная модель: Slots = %d, want 65", got)
	}
}

// TestMemfitSpecFromHeaderLoopR760 — спека памяти собирается с loop-картой, и
// число визитов не удваивается повторно: Physical=24 → Visits=48, а не 72.
//
// Последнее — реальный риск: если в спеку положить NLayers из llama.cpp (48 = уже
// визиты) и вдобавок loop-ключи, NewLayerMap размножит визиты ЕЩЁ раз (48+24=72),
// и план будет завышен по KV на 50 %.
func TestMemfitSpecFromHeaderLoopR760(t *testing.T) {
	h := inkling2LoopHeaderR760()
	spec := MemfitSpecFromValues("inkling2-loop", 16610544736, h.NLayers, h.NHeads,
		h.NKvHeads, h.NEmbd, h.ContextLength, 0, 0)
	applyLoopSchemaToSpec(&spec, h.Architecture, h.LoopCount, h.LoopCoreStart, h.LoopCoreEnd)
	applyKVPlanToSpec(&spec, &GGUFModelMeta{
		Architecture:  h.Architecture,
		NLayers:       h.NLayers,
		NEmbd:         h.NEmbd,
		NHeads:        h.NHeads,
		NKvHeads:      h.NKvHeads,
		KeyLength:     h.KeyLength,
		ValueLength:   h.ValueLength,
		SlidingWindow: h.SlidingWindow,
		SWAPattern:    h.SWAPattern,
		LoopCount:     h.LoopCount,
		LoopCoreStart: h.LoopCoreStart,
		LoopCoreEnd:   h.LoopCoreEnd,
	})

	lm := spec.LayerMap()
	if lm.Physical != 24 || lm.Visits != 48 {
		t.Fatalf("спека: physical=%d visits=%d, want 24/48 (повторное размножение?)",
			lm.Physical, lm.Visits)
	}
	if !spec.Complete() {
		t.Fatalf("спека неполная: %+v", spec)
	}
	if got := spec.KVLayers; got != 48 {
		t.Errorf("KVLayers = %d, want 48 (слоты с KV)", got)
	}
	if got := LMVisitsFromSpecForTest(spec); got != 48 {
		t.Errorf("визиты через тестовый шов = %d, want 48", got)
	}
}

// LMVisitsFromSpecForTest — читает визиты так же, как планировщик, но через
// публичный шов (LayerMap), чтобы тест не зависел от внутренних полей.
func LMVisitsFromSpecForTest(spec memfit.ModelSpec) int {
	return spec.LayerMap().Visits
}
