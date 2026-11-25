package memfit

import "strings"

// LoopArchSuffix — суффикс архитектур GGUF, у которых блоки исполняются несколько
// раз (loop-схема). llama.cpp читает такую модель отдельным классом
// (c/llama.cpp/src/models/inkling2-loop.cpp), поэтому правило одно на весь стек и
// живёт здесь: cppbackend.kvPlanFor и memfit.ModelSpec берут его отсюда.
const LoopArchSuffix = "_loop"

// LayerMap — сколько в модели РАЗНЫХ блоков с весами и сколько РАЗ послойный
// проход их исполняет.
//
// ЗАЧЕМ ДВЕ ЕДИНИЦЫ. У loop-схемы (inkling2_loop) физических блоков меньше, чем
// исполнений: ядро цикла проходит несколько раз, переиспользуя ОДНИ И ТЕ ЖЕ веса
// (c/llama.cpp/src/models/inkling2-loop.cpp:65-70 — «share the physical weights,
// each cache slot keeps its own KV»). У Inkling-2-Mini 24 блока и 48 визитов.
//
// РАЗНЫЕ ЕДИНИЦЫ — РАЗНЫЕ ЧИСЛА, и путать их нельзя:
//   - n_gpu_layers llama.cpp считает в ВИЗИТАХ: n_layer_all + 1, где «+1» — выходной
//     слой (src/llama-model.cpp:2640). Отсчёт идёт С КОНЦА
//     (src/llama-model.cpp:1816 — i_gpu_start = n_layer_all + 1 - n_gpu_layers);
//   - веса размещаются по ФИЗИЧЕСКОМУ номеру блока из имени тензора
//     (src/llama-model.cpp:2594 — buft_list = dev_layer[tn.bid]).
//
// ИМЕННО ЭТО РАСХОЖДЕНИЕ И БЫЛО ДЕФЕКТОМ: план в физических блоках (24) уходил в
// n_gpu_layers как визиты (48), отсчёт с конца давал i_gpu_start = 25, то есть НИ
// ОДИН блок с весами не попадал на GPU — модель считалась на CPU при свободной
// VRAM (живой стенд: GPU 16 %, 9 GB VRAM свободно).
type LayerMap struct {
	// Physical — блоков с весами (<arch>.block_count после ре-экспорта).
	Physical int
	// Visits — сколько раз слои исполняются (llama.cpp n_layer_all).
	Visits int
	// Loop-схема: ядро [LoopCoreStart, LoopCoreEnd) проходится LoopCount раз.
	LoopCoreStart int
	LoopCoreEnd   int
	LoopCount     int
}

// NewLayerMap — единственное место, где loop-схема превращается в числа.
//
// Условия те же, что проверяет llama.cpp при загрузке
// (c/llama.cpp/src/models/inkling2-loop.cpp:19-24): архитектура с суффиксом _loop,
// непустое ядро внутри модели и не меньше двух проходов. Не выполнено — карта
// вырождается в «физических столько же, сколько визитов», как у обычной модели.
func NewLayerMap(arch string, nLayers, loopCount, loopCoreStart, loopCoreEnd int) LayerMap {
	lm := LayerMap{Physical: nLayers, Visits: nLayers}
	if nLayers <= 0 || !strings.HasSuffix(strings.ToLower(arch), LoopArchSuffix) {
		return lm
	}
	if loopCount < 2 || loopCoreStart <= 0 || loopCoreEnd <= loopCoreStart || loopCoreEnd > nLayers {
		return lm
	}
	lm.LoopCoreStart = loopCoreStart
	lm.LoopCoreEnd = loopCoreEnd
	lm.LoopCount = loopCount
	lm.Visits = nLayers + (loopCount-1)*(loopCoreEnd-loopCoreStart)
	return lm
}

// Looped — веса ядра исполняются больше одного раза.
func (lm LayerMap) Looped() bool { return lm.Visits > lm.Physical }

// PhysicalOfVisit — номер блока с весами для il-го исполнения. Правило — с
// llama.cpp: layer_phys (inkling2-loop.cpp:3-5).
func (lm LayerMap) PhysicalOfVisit(il int) int {
	if !lm.Looped() || il < lm.Physical || il < 0 {
		return il
	}
	core := lm.LoopCoreEnd - lm.LoopCoreStart
	if core <= 0 {
		return il
	}
	return lm.LoopCoreStart + (il-lm.Physical)%core
}

// MaxOffloadUnits — максимум единиц оффлоада, который llama.cpp принимает:
// n_layer_all + 1, «плюс один за выходной слой» (src/llama-model.cpp:2640).
//
// Больше этого числа просить бессмысленно, меньше — всегда частичный оффлоад:
// при units = Visits отсчёт с конца начинается с 1, то есть блок 0 остаётся на
// CPU даже у обычной модели.
func (lm LayerMap) MaxOffloadUnits() int {
	if lm.Visits <= 0 {
		return 0
	}
	return lm.Visits + 1
}

// OffloadedPhysicalLayers — сколько блоков С ВЕСАМИ окажется на GPU, если
// llama.cpp получит n_gpu_layers = units.
//
// Вывод из llama.cpp: GPU получает блок p тогда и только тогда, когда
// p >= i_gpu_start = max(n_layer_all + 1 − units, 0) (src/llama-model.cpp:1816,
// 1820 — второй половины условия, «p − i_gpu_start < act_gpu_layers», для
// физических номеров достичь нельзя: их не больше, чем визитов).
func (lm LayerMap) OffloadedPhysicalLayers(units int) int {
	if lm.Physical <= 0 || units <= 0 {
		return 0
	}
	start := lm.MaxOffloadUnits() - units
	if start < 0 {
		start = 0
	}
	n := lm.Physical - start
	if n < 0 {
		return 0
	}
	if n > lm.Physical {
		return lm.Physical
	}
	return n
}

// WeightShare — доля ВЕСОВ на GPU для раскладки из units единиц оффлоада.
//
// Знаменатель — Physical + 1: выходной слой (`output.weight`/`token_embd`, а также
// прочие внеблочные тензоры) уезжает на GPU вместе с любым ненулевым оффлоадом
// (llama-model.cpp:1841 — dev_output считается тем же предикатом с il = n_layer_all).
// Доля нарочно верхняя: занизить веса на GPU опаснее, чем завысить.
func (lm LayerMap) WeightShare(units int) (num, den int64) {
	if units <= 0 || lm.Physical <= 0 {
		return 0, 1
	}
	if covered := lm.OffloadedPhysicalLayers(units); covered < lm.Physical {
		return int64(covered) + 1, int64(lm.Physical) + 1
	}
	return 1, 1
}

// LayerMap — карта слоёв этой модели. Единственный способ получить Visits:
// планировщик не имеет права считать визиты «на глазок», иначе единицы снова
// разойдутся (см. комментарий к LayerMap).
func (m ModelSpec) LayerMap() LayerMap {
	return NewLayerMap(m.Arch, m.NLayers, m.LoopCount, m.LoopCoreStart, m.LoopCoreEnd)
}
