package memfit

import (
	"fmt"
	"strings"
)

// Stage — итог решения. Явные состояния вместо прежней перегрузки нуля:
// «VRAM неизвестна» и «веса не влезают в VRAM» — РАЗНЫЕ стадии, поэтому их можно
// по-разному показывать и по-разному на них реагировать.
type Stage string

const (
	StageExactFit   Stage = "exact_fit"       // веса + KV целиком в VRAM
	StagePartial    Stage = "partial_offload" // часть слоёв на CPU, всё влезает
	StageCPUOnly    Stage = "cpu_only"        // GPU не участвует, но RAM хватает
	StageDoesNotFit Stage = "does_not_fit"    // не хватает суммы VRAM + RAM
	StageUnknown    Stage = "unknown"         // данных нет; что делать — решает Policy
)

// ReasonCode — машинночитаемая причина. Именно на неё должны опираться HTTP-код,
// уведомление в WebUI и метрика, а не на разбор строк.
type ReasonCode string

const (
	ReasonModelMetaMissing  ReasonCode = "model_metadata_missing"
	ReasonCtxMissing        ReasonCode = "n_ctx_not_specified"
	ReasonBudgetUnknown     ReasonCode = "budget_unknown"
	ReasonVRAMUnknown       ReasonCode = "vram_unknown"
	ReasonRAMUnknown        ReasonCode = "ram_unknown"
	ReasonCtxAboveTrain     ReasonCode = "n_ctx_above_training_context"
	ReasonWeightsExceedVRAM ReasonCode = "weights_exceed_free_vram"
	ReasonRAMShort          ReasonCode = "not_enough_ram_for_cpu_part"
	ReasonRequestedSplit    ReasonCode = "requested_gpu_layers_do_not_fit"
	ReasonKVQuantLever      ReasonCode = "kv_quantization_would_make_it_fit"
	// ReasonLayerUnitsLegacy — запрошенное число совпало с числом ФИЗИЧЕСКИХ
	// блоков у loop-модели, где визитов больше. Это значение из прежних единиц
	// (план в блоках): оно означает не «все слои», а «серединку», и веса при нём
	// почти не попадают на GPU. Код существует, чтобы расхождение единиц было
	// видно в вердикте, логе и диагностике, а не выяснялось по низкому GPU %.
	ReasonLayerUnitsLegacy ReasonCode = "gpu_layers_in_physical_units"
)

type Reason struct {
	Code   ReasonCode
	Detail string
}

// Request — что просят загрузить.
//
// ВАЖНО про нулевые значения: Request{} обязан означать «реши сам», поэтому
// GPULayers <= 0 — это АВТО (максимум слоёв, сколько влезет), а не «ноль слоёв на
// GPU». Явный ноль не нужен: автоматический ответ и есть cpu_only, когда в VRAM не
// влезает ни один слой. Такой семантикой zero value перестаёт быть ловушкой —
// ровно та ошибка (перегруженный ноль), из-за которой в прежнем коде 0 означал
// одновременно «VRAM неизвестна» и «веса не влезают».
type Request struct {
	// Ctx — запрошенный n_ctx.
	Ctx int
	// KVType — тип KV-cache ("" = f16).
	KVType KVType
	// GPULayers > 0 — ограничить число слоёв на GPU (например, при reload с
	// явными параметрами). <= 0 — автоматически, максимум по свободной VRAM.
	GPULayers int
}

// Verdict — структурированный результат. Один и тот же объект питает HTTP-ответ,
// лог, /api/models, load_failure.diagnostics и уведомление в WebUI.
type Verdict struct {
	// Сначала поля с указателями (slice/string), затем 8-байтные, затем bool —
	// порядок держит govet fieldalignment (R760: добавлены поля единиц слоёв).
	Reasons []Reason

	Stage  Stage
	KVType KVType

	Suggestion string

	KVPerToken Bytes
	KVTotal    Bytes
	Weights    Bytes

	GPUWeights Bytes
	CPUWeights Bytes
	GPUKV      Bytes
	CPUKV      Bytes

	UsableVRAM Bytes
	UsableRAM  Bytes

	// GPULayers — сколько ЕДИНИЦ ОФФЛОАДА просить у llama.cpp. Это n_gpu_layers
	// как он есть: визиты + выходной слой, отсчёт с конца. Ровно это число уходит
	// в загрузку, поэтому в вердикте оно обязано быть в тех же единицах.
	GPULayers int
	// TotalLayers — максимум для GPULayers (LayerMap.MaxOffloadUnits): визиты + 1.
	TotalLayers int
	// PhysicalLayers — блоков С ВЕСАМИ (<arch>.block_count). У обычной модели
	// совпадает с TotalLayers-1, у loop-схемы меньше визитов.
	PhysicalLayers int
	// Visits — послойных исполнений (llama.cpp n_layer_all).
	Visits int
	// GPUPhysicalLayers — сколько блоков с весами реально окажется на GPU при
	// этом GPULayers. Именно их веса и попали в GPUWeights; при GPULayers больше
	// Visits все блоки уже на GPU, и расти может только KV.
	GPUPhysicalLayers int

	// MaxExactFitCtx — потолок n_ctx для загрузки ЦЕЛИКОМ в VRAM.
	// MaxHardCtx — наибольший n_ctx, который реально помещается на этом железе.
	// Оба посчитаны тем же предикатом, что и сам вердикт (см. Ceilings).
	//
	// ВАЖНО: ноль здесь означает «не влезает даже с нулевым контекстом» ИЛИ
	// «данных о ресурсах нет» — различает CeilingsKnown. Именно перегруженный ноль
	// в прежнем max_vram_n_ctx не давал починить формулу: 0 одновременно означал
	// «VRAM неизвестна» и «веса не влезают» (план, V1).
	MaxExactFitCtx int
	MaxHardCtx     int

	// Mmap — веса считались как файловый кэш (см. Policy.WeightsMmap). В логе и
	// в диагностике это объясняет, почему cpuWeights не вошли в проверку RAM.
	Mmap          bool
	CeilingsKnown bool
}

func (v Verdict) Fits() bool {
	switch v.Stage {
	case StageExactFit, StagePartial, StageCPUOnly:
		return true
	default:
		return false
	}
}

func (v Verdict) HasReason(code ReasonCode) bool {
	for _, r := range v.Reasons {
		if r.Code == code {
			return true
		}
	}
	return false
}

func (v Verdict) ReasonDetail(code ReasonCode) string {
	for _, r := range v.Reasons {
		if r.Code == code {
			return r.Detail
		}
	}
	return ""
}

// String — одна строка для лога: всё, что нужно для разбора инцидента.
func (v Verdict) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "stage=%s kv=%s weights=%s kv_total=%s", v.Stage, v.KVType, v.Weights, v.KVTotal)
	fmt.Fprintf(&b, " mmap_weights=%v", v.Mmap)
	fmt.Fprintf(&b, " gpu_layers=%d/%d", v.GPULayers, v.TotalLayers)
	// Единицы видны в одной строке: без них «24 из 48» невозможно отличить от
	// «24 визитов из 49» — а это и был дефект слоёв (R760).
	fmt.Fprintf(&b, " gpu_weight_blocks=%d/%d visits=%d", v.GPUPhysicalLayers, v.PhysicalLayers, v.Visits)
	fmt.Fprintf(&b, " vram_used=%s/%s ram_used=%s/%s",
		v.GPUWeights+v.GPUKV, v.UsableVRAM, v.CPUWeights+v.CPUKV, v.UsableRAM)
	fmt.Fprintf(&b, " max_exact_fit_n_ctx=%d max_hard_n_ctx=%d", v.MaxExactFitCtx, v.MaxHardCtx)
	for _, r := range v.Reasons {
		fmt.Fprintf(&b, " reason=%s(%s)", r.Code, r.Detail)
	}
	return b.String()
}

// split — результат ОДНОГО предиката «помещается ли», из которого строятся и
// вердикт, и потолки. Раньше потолок и решение считались разными формулами, и
// они расходились (на A10: потолок 135 648 при фактической нехватке 393 MiB,
// потому что непрерывная формула игнорирует целочисленный сплит слоёв).
type split struct {
	kvPerToken Bytes
	kvTotal    Bytes
	total      Bytes

	g          int // слоёв на GPU
	gpuWeights Bytes
	cpuWeights Bytes
	gpuKV      Bytes
	cpuKV      Bytes

	exactFit bool
	fits     bool
}

// computeSplit — единственный предикат.
//
// Раскладка ищется по РАЗМЕРУ ОФФЛОАДА в единицах llama.cpp (n_gpu_layers), а не
// «долей блоков»: только так решение о слоях и решение о памяти — одно и то же.
// Внутри сплита две разные величины:
//
//	веса — по ФИЗИЧЕСКИМ блокам (их покрывает оффлоад, см. LayerMap.OffloadedPhysicalLayers);
//	KV   — по ВИЗИТАМ (свой слот кэша на каждое исполнение, inkling2-loop.cpp:66).
//
// Прежняя формула «g = NLayers × VRAM / total» молча предполагала, что оба счёта
// совпадают. У loop-схемы они не совпадают (24 блока против 48 визитов), и план
// уезжал на CPU целиком — живой стенд: GPU 16 %, 9 GB VRAM свободно.
func computeSplit(m ModelSpec, ctx int, kv KVType, b Budget, p Policy) split {
	var s split
	if !m.Complete() {
		return s
	}
	kvPT := KVBytesPerToken(m, kv)
	if kvPT <= 0 || ctx <= 0 {
		return s
	}
	if m.TrainCtx > 0 && ctx > m.TrainCtx {
		return s
	}
	s.kvPerToken = kvPT
	// R83 (2026-10-01): оконные слои (SWA) держат только окно, поэтому
	// «kvPerToken × ctx» для них завышает кэш. KVTotalBytes учитывает окно.
	s.kvTotal = KVTotalBytes(m, kv, ctx)
	s.total = m.SizeBytes + s.kvTotal

	lm := m.LayerMap()
	uv, ur := b.UsableVRAM(p), b.UsableRAM(p)

	if s.total <= uv {
		s.exactFit = true
		s.fits = true
		// Полный оффлоад — это ВСЕ единицы (визиты + выходной слой), а не число
		// физических блоков: при меньшем значении блок 0 и часть визитов остаются
		// на CPU даже когда места хватает с запасом.
		s.g = lm.MaxOffloadUnits()
		s.gpuWeights, s.gpuKV = m.SizeBytes, s.kvTotal
		return s
	}

	// Наибольшая раскладка, которая влезает в VRAM. Граница монотонна по units
	// (покрытие блоков не убывает, KV растёт линейно), поэтому бинарный поиск даёт
	// ровно тот же ответ, что перебор, но за log(units) вместо units.
	lo, hi := 0, lm.MaxOffloadUnits()
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if gw, gk := gpuPart(m, s.kvTotal, mid); gw+gk <= uv {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	s.g = lo
	s.gpuWeights, s.gpuKV = gpuPart(m, s.kvTotal, lo)
	s.cpuWeights = m.SizeBytes.Sub(s.gpuWeights)
	s.cpuKV = s.kvTotal.Sub(s.gpuKV)
	// R396 (2026-11-04): предикат по RAM.
	//
	// cpuWeights считаются РЕЗИДЕНТНЫМИ только без mmap. С mmap веса на CPU —
	// файловый кэш: страницы вытесняются, обязательны только KV и буферы. Без
	// этого условия отказ получала загрузка, которую llama.cpp выполняет: живой
	// случай A10 — 27B Q4_K_M (16.4 GB) при RAM 20 GB и n_ctx=131072 с q4_0
	// упирался в «max_ram_n_ctx=82824» и 422, хотя веса читаются с диска.
	residentCPUWeights := s.cpuWeights
	if p.WeightsMmap {
		residentCPUWeights = 0
	}
	s.fits = residentCPUWeights+s.cpuKV <= ur
	return s
}

// gpuPart — что именно уедет на GPU при раскладке из units единиц оффлоада.
//
// Единственное место, где единицы оффлоада превращаются в байты. Веса делятся по
// физическим блокам (веса ядра цикла переиспользуются — «веса × визиты» был бы
// двойной счёт), KV — по визитам.
func gpuPart(m ModelSpec, kvTotal Bytes, units int) (weights, kv Bytes) {
	if units <= 0 {
		return 0, 0
	}
	lm := m.LayerMap()
	num, den := lm.WeightShare(units)
	weights = m.SizeBytes.Scale(num, den)
	kv = kvTotal.Scale(int64(units), int64(lm.Visits))
	if kv > kvTotal {
		kv = kvTotal
	}
	return weights, kv
}

// Ceilings — потолки n_ctx для этой модели и этого железа.
//
// exactFit — чистая формула (все слои на GPU, гранулярность не важна):
//
//	(usableVRAM − weights) / kvPerToken
//
// hard — наибольший ctx, который помещается ПО ТОМУ ЖЕ предикату, что и вердикт
// (двоичный поиск). Параллельная «непрерывная» формула здесь запрещена: она
// расходится с целочисленным сплитом слоёв, и тогда «рекомендуем ≤ X» противоречит
// «на X не помещается».
func Ceilings(m ModelSpec, kv KVType, b Budget, p Policy) (exactFitCtx, hardCtx int) {
	kvPT := KVBytesPerToken(m, kv)
	if !m.Complete() || kvPT <= 0 {
		return 0, 0
	}

	if uv := b.UsableVRAM(p); uv > m.SizeBytes {
		avail := uv.Sub(m.SizeBytes)
		// R707: обратная к KVTotalBytes формула живёт в KVShape.MaxCtxForBudget
		// (классы слоёв: до окна растут все, после — только глобальные). Здесь
		// остаётся только выбор бюджета: доступная VRAM минус веса. Потолок по
		// обучающему контексту применяется ниже, как и раньше.
		exactFitCtx = m.KVShape().MaxCtxForBudget(kv, avail, 0)
	}
	if m.TrainCtx > 0 && exactFitCtx > m.TrainCtx {
		exactFitCtx = m.TrainCtx
	}

	// Верхняя граница поиска: обучающий контекст, если известен, иначе заведомо
	// недостижимое значение (память кончится гораздо раньше).
	hi := m.TrainCtx
	if hi <= 0 {
		hi = 1 << 30
	}
	if s := computeSplit(m, hi, kv, b, p); s.fits {
		return exactFitCtx, hi
	}
	lo := 0
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if computeSplit(m, mid, kv, b, p).fits {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return exactFitCtx, lo
}

// Evaluate — единственное место, где принимается решение.
//
// Функция чистая: ни окружения, ни побочных эффектов, ни логов. Ровно поэтому её
// поведение проверяется golden-тестами на реальных числах железа.
func Evaluate(m ModelSpec, req Request, b Budget, p Policy) Verdict {
	kvType := req.KVType.Normalize()
	lm := m.LayerMap()
	v := Verdict{
		KVType:         kvType,
		TotalLayers:    lm.MaxOffloadUnits(),
		PhysicalLayers: lm.Physical,
		Visits:         lm.Visits,
		Weights:        m.SizeBytes,
		UsableVRAM:     b.UsableVRAM(p),
		UsableRAM:      b.UsableRAM(p),
		Mmap:           p.WeightsMmap,
	}

	if !m.Complete() {
		v.Stage = StageUnknown
		v.Reasons = append(v.Reasons, Reason{ReasonModelMetaMissing,
			"нет метаданных модели (size/n_layers/n_embd/n_heads/n_kv_heads) — оценивать нечего"})
		v.Suggestion = "Дождитесь сканирования моделей или укажите существующий GGUF-файл."
		return v
	}
	v.KVPerToken = KVBytesPerToken(m, kvType)
	if v.KVPerToken <= 0 {
		v.Stage = StageUnknown
		v.Reasons = append(v.Reasons, Reason{ReasonModelMetaMissing, "не удалось вычислить KV-cache на токен"})
		return v
	}
	v.MaxExactFitCtx, v.MaxHardCtx = Ceilings(m, kvType, b, p)
	v.CeilingsKnown = b.VRAMKnown || b.RAMKnown

	if req.Ctx <= 0 {
		v.Stage = StageUnknown
		v.Reasons = append(v.Reasons, Reason{ReasonCtxMissing, "n_ctx не задан"})
		return v
	}

	// Неопределённость ресурсов — отдельное состояние, а не тихий «пропуск проверки».
	if !b.VRAMKnown && !b.RAMKnown {
		if p.UnknownIsFatal {
			v.Stage = StageDoesNotFit
			v.Reasons = append(v.Reasons, Reason{ReasonBudgetUnknown,
				"данные о VRAM и RAM недоступны, политика fail-closed → загрузка отклонена"})
			v.Suggestion = "Проверьте, что cppworker видит GPU (nvidia-smi/runtime) и /proc/meminfo доступен."
		} else {
			v.Stage = StageUnknown
			v.Reasons = append(v.Reasons, Reason{ReasonBudgetUnknown, "данные о VRAM и RAM недоступны"})
		}
		return v
	}
	if !b.VRAMKnown {
		v.Reasons = append(v.Reasons, Reason{ReasonVRAMUnknown, "свободная VRAM неизвестна — расчёт только по RAM"})
	}
	if !b.RAMKnown {
		v.Reasons = append(v.Reasons, Reason{ReasonRAMUnknown, "доступная RAM неизвестна — расчёт только по VRAM"})
	}

	// Обучающий контекст модели — жёсткая граница, здесь ничего не «упирается в железо».
	if m.TrainCtx > 0 && req.Ctx > m.TrainCtx {
		v.Stage = StageDoesNotFit
		v.Reasons = append(v.Reasons, Reason{ReasonCtxAboveTrain,
			fmt.Sprintf("n_ctx=%d выше обучающего контекста модели %d", req.Ctx, m.TrainCtx)})
		v.Suggestion = fmt.Sprintf("Укажите n_ctx <= %d (обучающий контекст модели).", m.TrainCtx)
		return v
	}

	s := computeSplit(m, req.Ctx, kvType, b, p)
	v.KVTotal = s.kvTotal
	v.GPULayers = s.g
	v.GPUWeights, v.CPUWeights = s.gpuWeights, s.cpuWeights
	v.GPUKV, v.CPUKV = s.gpuKV, s.cpuKV

	// Явное ограничение числа слоёв: считаем именно запрошенный вариант.
	if req.GPULayers > 0 && req.GPULayers < s.g {
		g := req.GPULayers
		if max := lm.MaxOffloadUnits(); g > max {
			g = max
		}
		v.GPULayers = g
		v.GPUWeights, v.GPUKV = gpuPart(m, s.kvTotal, g)
		v.CPUWeights = m.SizeBytes.Sub(v.GPUWeights)
		v.CPUKV = s.kvTotal.Sub(v.GPUKV)
		s.gpuWeights, s.cpuWeights, s.gpuKV, s.cpuKV = v.GPUWeights, v.CPUWeights, v.GPUKV, v.CPUKV
		residentCPUWeights := v.CPUWeights
		if p.WeightsMmap {
			residentCPUWeights = 0
		}
		s.fits = residentCPUWeights+v.CPUKV <= v.UsableRAM
		v.Reasons = append(v.Reasons, Reason{ReasonRequestedSplit,
			fmt.Sprintf("запрошено %d единиц оффлоада из %d (по VRAM помещается %d)", g, v.TotalLayers, s.g)})
		// Миграционная защита (R760): у loop-модели «все слои» в прежних единицах —
		// это число ФИЗИЧЕСКИХ блоков, и как визиты оно означает лишь часть
		// раскладки. Не переинтерпретируем запрос, но фиксируем расхождение.
		if g == lm.Physical && lm.Looped() {
			v.Reasons = append(v.Reasons, Reason{ReasonLayerUnitsLegacy,
				fmt.Sprintf("%d — это число блоков с весами, а слоёв-исполнений %d: на GPU уйдёт %d блок(ов); полный оффлоад — %d",
					g, lm.Visits, lm.OffloadedPhysicalLayers(g), lm.MaxOffloadUnits())})
		}
	}
	v.GPUPhysicalLayers = lm.OffloadedPhysicalLayers(v.GPULayers)

	if s.exactFit {
		v.Stage = StageExactFit
		v.Suggestion = fmt.Sprintf("n_ctx=%d помещается целиком в VRAM (запас %s).", req.Ctx, v.UsableVRAM.Sub(s.total))
		return v
	}

	if m.SizeBytes > v.UsableVRAM {
		v.Reasons = append(v.Reasons, Reason{ReasonWeightsExceedVRAM,
			fmt.Sprintf("веса %s больше доступной VRAM %s — полный GPU-оффлоад невозможен", m.SizeBytes, v.UsableVRAM)})
	}

	if s.fits {
		// R83 C1 (2026-09-27): «CPU-only» — это утверждение о VRAM, поэтому его
		// нельзя делать, когда VRAM НЕИЗВЕСТНА.
		//
		// ЧТО БЫЛО: при неизвестной VRAM UsableVRAM(p) = 0, computeSplit давал
		// gMax=0, и вердикт объявлял cpu_only — хотя на самом деле про VRAM мы
		// ничего не знаем. Cppworker сообщал оператору честный
		// reason=vram_unknown, но РЕШЕНИЕ всё равно принимал за него: на живом
		// GPU-стенде это означало бы «модель поехала на CPU, потому что NVML
		// отвалился». Настоящая причина cpu_only — «VRAM известна и в неё не
		// влезает ни один слой», и только тогда это cpu_only.
		//
		// ТЕПЕРЬ: при неизвестной VRAM стадия — partial_offload с нулём слов,
		// то есть раскладку оставляем прежней/на усмотрение C-стороны
		// (checkVRAMForModel), а не понижаем её сами. Причина vram_unknown уже
		// добавлена выше (стр. ~295), поэтому оператор видит, почему решение
		// неполное.
		if v.GPULayers == 0 && b.VRAMKnown {
			v.Stage = StageCPUOnly
			v.Suggestion = fmt.Sprintf("n_ctx=%d обслуживается только CPU (веса %s + KV %s в RAM, доступно %s). Ответ будет медленным.",
				req.Ctx, v.CPUWeights, v.CPUKV, v.UsableRAM)
		} else if v.GPULayers == 0 {
			v.Stage = StagePartial
			v.Suggestion = fmt.Sprintf("VRAM неизвестна — раскладка не понижается до CPU-only: "+
				"n_ctx=%d обслуживается CPU-частью (веса %s + KV %s в RAM, доступно %s), "+
				"слои на GPU определит C-сторона при загрузке.",
				req.Ctx, v.CPUWeights, v.CPUKV, v.UsableRAM)
		} else {
			v.Stage = StagePartial
			v.Suggestion = fmt.Sprintf("n_ctx=%d помещается с частичным оффлоадом: %d/%d единиц на GPU (блоков с весами на GPU %d из %d), остальное в RAM.",
				req.Ctx, v.GPULayers, v.TotalLayers, v.GPUPhysicalLayers, v.PhysicalLayers)
		}
		return v
	}

	// Не влезает. Считаем, что именно предложить.
	v.Stage = StageDoesNotFit
	cpuPart := v.CPUWeights + v.CPUKV
	v.Reasons = append(v.Reasons, Reason{ReasonRAMShort,
		fmt.Sprintf("CPU-части нужно %s (веса %s + KV %s), доступно %s — не хватает %s",
			cpuPart, v.CPUWeights, v.CPUKV, v.UsableRAM, cpuPart.Sub(v.UsableRAM))})

	if kvType != KVQ4 {
		if s4 := computeSplit(m, req.Ctx, KVQ4, b, p); s4.fits {
			v.Reasons = append(v.Reasons, Reason{ReasonKVQuantLever,
				fmt.Sprintf("с kvCacheType=q4_0 KV снижается с %s до %s на токен — запрос становится выполнимым",
					v.KVPerToken, s4.kvPerToken)})
		}
	}

	switch {
	case v.CeilingsKnown && v.MaxHardCtx > 0 && req.Ctx > v.MaxHardCtx:
		v.Suggestion = fmt.Sprintf("Физический потолок n_ctx на этом железе — %d. Уменьшите n_ctx до %d или используйте kvCacheType=q4_0.",
			v.MaxHardCtx, v.MaxHardCtx)
	case v.CeilingsKnown && v.MaxHardCtx > 0:
		v.Suggestion = fmt.Sprintf("Суммарной памяти (VRAM+RAM) хватает лишь на n_ctx=%d.", v.MaxHardCtx)
	default:
		v.Suggestion = "Веса модели не помещаются ни в VRAM, ни в RAM — нужен меньший квант или больше памяти."
	}
	return v
}
