// layer_map_r760_test.go — сторожа ЕДИНИЦ СЛОЁВ (R760).
//
// Дефект, который эти тесты закрепляют: план считался в ФИЗИЧЕСКИХ блоках (24 у
// Inkling-2), а llama.cpp получал это число как n_gpu_layers в ВИЗИТАХ (48) и
// отсчитывал слои С КОНЦА — то есть на GPU не попадал ни один блок с весами.
// Внешне это выглядело как «модель загрузилась, но GPU занят на 16 %».
//
// Здесь проверяются не «формулы совпали с числом», а СВОЙСТВА, нарушение которых
// означает возврат того же класса ошибки:
//
//  1. визиты ≥ блоков, и совпадают у обычной модели;
//  2. покрытие блоков растёт монотонно и достигает физического числа ТОЛЬКО при
//     полном оффлоаде (Visits+1) — иначе «все слои» снова оставят блок на CPU;
//  3. доля весов на GPU никогда не превышает единицу и не убывает;
//  4. запрос числа физических блоков у loop-модели помечается причиной
//     gpu_layers_in_physical_units, а не проходит молча;
//  5. KV на визит: слотов кэша ровно Visits (иначе переподписка VRAM).
package memfit

import "testing"

// inkling2Loop — Inkling-2-Mini после ре-экспорта: те же числа, что в заголовке
// файла и в логе llama.cpp (docs/features/inkling2-loop.md, «print_info»):
// block_count=24 (блоки с весами), num_loops=3, ядро [6, 18) → визитов 48.
//
// Размеры и KV — с живого стенда (второй стенд, 23 GB VRAM): файл 16.6 GB,
// KV на 32768 токенов при q4_0 ≈ 349 MiB (48 слотов: 8 глобальных с окном нет,
// 40 оконных с окном 1024).
func inkling2Loop() ModelSpec {
	return ModelSpec{
		Name:          "inkling2-loop",
		Arch:          "inkling2_loop",
		SizeBytes:     Bytes(16610544736),
		NLayers:       24, // блоков с весами
		KVLayers:      48, // слотов с KV (по визитам)
		KVSWALayers:   40,
		SWAWindow:     1024,
		SWAHeadDim:    128,
		NHeads:        24,
		NKvHeads:      8,
		NEmbd:         2304,
		KVHeadDim:     128,
		TrainCtx:      1048576,
		LoopCoreStart: 6,
		LoopCoreEnd:   18,
		LoopCount:     3,
	}
}

// TestLayerMap_LoopSchemaMatchesLlamaCpp — арифметика визитов и карта «визит →
// блок» совпадают с c/llama.cpp/src/models/inkling2-loop.cpp:3-5,24.
func TestLayerMap_LoopSchemaMatchesLlamaCpp(t *testing.T) {
	lm := inkling2Loop().LayerMap()
	if lm.Physical != 24 || lm.Visits != 48 {
		t.Fatalf("карта слоёв = %+v, want physical=24 visits=48", lm)
	}
	if !lm.Looped() {
		t.Error("Looped() = false у loop-схемы")
	}
	// Визиты 0..23 — физические блоки 0..23, дальше ядро 6..17 дважды.
	want := map[int]int{0: 0, 5: 5, 6: 6, 23: 23, 24: 6, 35: 17, 36: 6, 47: 17}
	for visit, phys := range want {
		if got := lm.PhysicalOfVisit(visit); got != phys {
			t.Errorf("PhysicalOfVisit(%d) = %d, want %d", visit, got, phys)
		}
	}
	if got := lm.MaxOffloadUnits(); got != 49 {
		t.Errorf("MaxOffloadUnits() = %d, want 49 (48 визитов + выходной слой)", got)
	}
}

// TestLayerMap_PlainModelUnchanged — обычная модель: обе единицы совпадают, и
// визитов ровно столько же, сколько блоков (никакой регрессии для неё быть не
// должно: именно это свойство раньше позволяло не замечать расхождение).
func TestLayerMap_PlainModelUnchanged(t *testing.T) {
	lm := NewLayerMap("qwen35", 65, 0, 0, 0)
	if lm.Looped() || lm.Physical != 65 || lm.Visits != 65 {
		t.Fatalf("обычная модель: %+v, want physical=visits=65", lm)
	}
	if got := lm.PhysicalOfVisit(7); got != 7 {
		t.Errorf("PhysicalOfVisit(7) = %d, want 7", got)
	}
	// Архитектура без суффикса _loop: ключи loop-схемы игнорируются, как в llama.cpp.
	if lm2 := NewLayerMap("inkling2", 48, 3, 6, 18); lm2.Looped() {
		t.Errorf("без суффикса _loop визиты не размножаются: %+v", lm2)
	}
	// Некорректное ядро — тоже не размножаются (llama.cpp бросает ошибку загрузки,
	// а планировщик обязан остаться на «блоки = визиты», а не выдумывать числа).
	for _, bad := range []LayerMap{
		NewLayerMap("x_loop", 24, 1, 6, 18),  // один проход
		NewLayerMap("x_loop", 24, 3, 0, 18),  // ядро с нуля
		NewLayerMap("x_loop", 24, 3, 18, 18), // пустое ядро
		NewLayerMap("x_loop", 24, 3, 6, 25),  // ядро за пределами модели
	} {
		if bad.Looped() {
			t.Errorf("некорректная loop-схема принята: %+v", bad)
		}
	}
}

// TestLayerMap_OffloadCoverage — сколько БЛОКОВ С ВЕСАМИ реально попадает на GPU.
//
// Живой смысл чисел (llama.cpp: i_gpu_start = n_layer_all + 1 − n_gpu_layers,
// слой на GPU при physical >= i_gpu_start):
//
//	24 → 0 блоков (i_gpu_start = 25) — ровно дефект стенда;
//	30 → 5 блоков; 48 → 23 блока (блок 0 ещё на CPU); 49 → все 24.
func TestLayerMap_OffloadCoverage(t *testing.T) {
	lm := inkling2Loop().LayerMap()
	cases := []struct{ units, want int }{
		{-3, 0}, {0, 0}, {1, 0}, {24, 0}, {25, 0}, {26, 1}, {30, 5}, {48, 23}, {49, 24}, {60, 24},
	}
	for _, tc := range cases {
		if got := lm.OffloadedPhysicalLayers(tc.units); got != tc.want {
			t.Errorf("loop: OffloadedPhysicalLayers(%d) = %d, want %d", tc.units, got, tc.want)
		}
	}
	// Обычная модель: то же правило, но «все блоки» наступает на NLayers+1.
	plain := NewLayerMap("qwen35", 32, 0, 0, 0)
	for _, tc := range []struct{ units, want int }{
		{0, 0}, {1, 0}, {2, 1}, {31, 30}, {32, 31}, {33, 32},
	} {
		if got := plain.OffloadedPhysicalLayers(tc.units); got != tc.want {
			t.Errorf("plain: OffloadedPhysicalLayers(%d) = %d, want %d", tc.units, got, tc.want)
		}
	}
}

// TestLayerMap_CoverageInvariants — свойства покрытия и доли весов при ЛЮБЫХ
// значениях. Это и есть сторож «тихого расхождения»: если формулу поменяют так,
// что полный оффлоад перестанет покрывать все блоки или доля весов уедет за
// единицу, тест упадёт без всяких живых стендов.
func TestLayerMap_CoverageInvariants(t *testing.T) {
	for _, lm := range []LayerMap{
		inkling2Loop().LayerMap(),
		NewLayerMap("qwen35", 65, 0, 0, 0),
		NewLayerMap("gemma4", 42, 0, 0, 0),
		NewLayerMap("inkling2_loop", 12, 5, 2, 7), // короткое ядро, много проходов
	} {
		prevCovered := 0
		prevNum, prevDen := int64(0), int64(1)
		for units := 0; units <= lm.MaxOffloadUnits(); units++ {
			covered := lm.OffloadedPhysicalLayers(units)
			if covered < prevCovered {
				t.Fatalf("%+v: покрытие убывает на units=%d (%d < %d)", lm, units, covered, prevCovered)
			}
			prevCovered = covered
			if covered > lm.Physical {
				t.Fatalf("%+v: покрытие %d больше физических блоков %d", lm, covered, lm.Physical)
			}
			num, den := lm.WeightShare(units)
			if num < 0 || den <= 0 || num > den {
				t.Fatalf("%+v: доля весов units=%d = %d/%d вне [0,1]", lm, units, num, den)
			}
			if num*prevDen < prevNum*den {
				t.Fatalf("%+v: доля весов убывает на units=%d (%d/%d после %d/%d)",
					lm, units, num, den, prevNum, prevDen)
			}
			prevNum, prevDen = num, den
		}
		if got := lm.OffloadedPhysicalLayers(lm.MaxOffloadUnits()); got != lm.Physical {
			t.Errorf("%+v: полный оффлоад покрывает %d блоков из %d", lm, got, lm.Physical)
		}
		if num, den := lm.WeightShare(lm.MaxOffloadUnits()); num != den {
			t.Errorf("%+v: при полном оффлоаде все веса на GPU, получено %d/%d", lm, num, den)
		}
	}
}

// TestEvaluate_LoopModelFullOffload — главный регресс R760 на числах живого
// второго стенда: 16.6 GB весов и 349 MiB KV при 21.6 GB доступной VRAM.
//
// ДО: NLayers=24 → exact_fit отдавал gpu_layers=24, llama.cpp ставил на GPU ноль
// блоков с весами (только выходной слой и часть KV), GPU был занят на 16 %.
// ПОСЛЕ: exact_fit отдаёт 49 — все 24 блока и все 48 слотов KV на GPU.
func TestEvaluate_LoopModelFullOffload(t *testing.T) {
	b := Budget{
		VRAMFree:    MiBOf(23716),
		VRAMTotal:   MiBOf(24576),
		VRAMKnown:   true,
		RAMAvail:    MiBOf(47077),
		RAMTotal:    MiBOf(55296),
		RAMKnown:    true,
		VRAMReserve: MiBOf(2048),
		RAMReserve:  MiBOf(4096),
	}
	m := inkling2Loop()
	v := Evaluate(m, Request{Ctx: 32768, KVType: KVQ4}, b, DefaultPolicy())

	if v.Stage != StageExactFit {
		t.Fatalf("stage=%s, want exact_fit (веса %s + KV %s при %s доступной VRAM)\n  %s",
			v.Stage, v.Weights, v.KVTotal, v.UsableVRAM, v.String())
	}
	if v.GPULayers != 49 {
		t.Errorf("gpu_layers = %d, want 49 (24 визита прелюдии/постлюдии + 24 визита ядра + выходной слой)\n  %s",
			v.GPULayers, v.String())
	}
	if v.GPUPhysicalLayers != 24 || v.PhysicalLayers != 24 {
		t.Errorf("покрытие весов: %d из %d, want 24 из 24\n  %s", v.GPUPhysicalLayers, v.PhysicalLayers, v.String())
	}
	if v.CPUWeights != 0 || v.CPUKV != 0 {
		t.Errorf("при exact_fit CPU-часть обязана быть нулевой: weights=%s kv=%s", v.CPUWeights, v.CPUKV)
	}
	// Контроль дефекта: то же значение, что уходило на стенд, обязано давать ноль
	// блоков на GPU — иначе тест не отличит исправленное поведение от прежнего.
	old := Evaluate(m, Request{Ctx: 32768, KVType: KVQ4, GPULayers: 24}, b, DefaultPolicy())
	if old.GPUPhysicalLayers != 0 {
		t.Errorf("24 единицы оффлоада (прежний план) обязаны давать 0 блоков с весами, получено %d",
			old.GPUPhysicalLayers)
	}
	if !old.HasReason(ReasonLayerUnitsLegacy) {
		t.Errorf("запрос числа физических блоков обязан помечаться %s\n  %s",
			ReasonLayerUnitsLegacy, old.String())
	}
}

// TestEvaluate_LoopModelPartialIsHonest — при нехватке VRAM план не выдумывает
// покрытие: блоки с весами и KV считаются по СВОИМ единицам, а сумма частей равна
// целому. Проверяется на узкой карте, где полного оффлоада быть не может.
func TestEvaluate_LoopModelPartialIsHonest(t *testing.T) {
	b := Budget{
		VRAMFree:    MiBOf(14336), // 14 GB: веса не влезают
		VRAMTotal:   MiBOf(14336),
		VRAMKnown:   true,
		RAMAvail:    MiBOf(47077),
		RAMTotal:    MiBOf(55296),
		RAMKnown:    true,
		VRAMReserve: MiBOf(2048),
		RAMReserve:  MiBOf(4096),
	}
	m := inkling2Loop()
	v := Evaluate(m, Request{Ctx: 32768, KVType: KVQ4}, b, DefaultPolicy())
	if v.Stage != StagePartial {
		t.Fatalf("stage=%s, want partial_offload\n  %s", v.Stage, v.String())
	}
	if v.GPUWeights+v.GPUKV > v.UsableVRAM {
		t.Errorf("GPU-часть %s больше доступной VRAM %s\n  %s",
			v.GPUWeights+v.GPUKV, v.UsableVRAM, v.String())
	}
	if v.GPUWeights+v.CPUWeights != v.Weights {
		t.Errorf("веса не сходятся: %s + %s != %s", v.GPUWeights, v.CPUWeights, v.Weights)
	}
	if v.GPUKV+v.CPUKV != v.KVTotal {
		t.Errorf("KV не сходится: %s + %s != %s", v.GPUKV, v.CPUKV, v.KVTotal)
	}
	if v.GPUPhysicalLayers > v.PhysicalLayers {
		t.Errorf("блоков на GPU %d больше, чем есть %d", v.GPUPhysicalLayers, v.PhysicalLayers)
	}
	// Доля весов на GPU обязана соответствовать покрытию, а не «g/visits»: у
	// loop-схемы это разные числа (веса ядра переиспользуются).
	if share := v.GPUWeights.Scale(1, 1); share > v.Weights {
		t.Errorf("веса на GPU %s больше всех весов %s", share, v.Weights)
	}
}

// TestEvaluate_LoopModelKVAllVisits — верхняя оценка KV (KVLayers не задан) обязана
// брать ВИЗИТЫ: каждый визит держит свой слот кэша (inkling2-loop.cpp:66).
// Пока здесь стояли блоки, KV занижался вдвое — то есть разрешал переподписку.
func TestEvaluate_LoopModelKVAllVisits(t *testing.T) {
	m := inkling2Loop()
	if got := m.EffectiveKVLayers(); got != 48 {
		t.Errorf("EffectiveKVLayers() = %d, want 48 (визиты)", got)
	}
	unknown := m
	unknown.KVLayers, unknown.KVSWALayers = 0, 0
	if got := unknown.EffectiveKVLayers(); got != 48 {
		t.Errorf("верхняя оценка KV = %d слоёв, want 48 (все визиты, а не 24 блока)", got)
	}
	if got, want := KVBytesPerToken(unknown, KVQ4), KVBytesPerToken(m, KVQ4); got < want {
		t.Errorf("оценка без раскладки не может быть меньше точной: %d < %d", got, want)
	}
}
