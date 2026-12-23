// load_plan.go — R900: единый элементарный план загрузки GGUF.
//
// Это не полная замена KV-планировщику: здесь считается безопасный режим
// (full_gpu / partial_cpu / reject) и явное число GPU-слоёв по сумме shards и
// доступной RAM. Нужен, чтобы auto-load не отправлял Qwen4 на одну A10 с
// gpuLayers=AUTO и не получал CUDA OOM: 35 GB весов при 22.5 GB VRAM обязаны
// дать partial_cpu с явным числом слоёв либо честный отказ.
package balancer

import "ollama-loadbalancer/internal/cppbackend"

const (
	loadPlanFullGPU    = "full_gpu"
	loadPlanPartialCPU = "partial_cpu"
	loadPlanMultiNode  = "multi_node_rpc"
	loadPlanReject     = "reject"

	// Оценка KV/буферов для первичного плана: 5% на 8k, до 15% на 131k.
	// Цена ложного full_gpu — CUDA OOM и 503, поэтому VRAM/RAM safety < 1.
	// 0.95, а не 0.90: точный KV уже содержит реальный расчёт, а 512 MB
	// reserve — накладные. 0.90 поверх этого отправлял Qwen3.8-9B с 7.1 GB
	// free на partial (31/32) и превращал 72k prefill в много минут CPU.
	loadPlanVramSafety = 0.95
	loadPlanRamSafety  = 0.80
	// R988: compute/process reserve сверх весов и KV, когда часть модели
	// уезжает в RAM. Прежний план учитывал только CPU-веса + KV-margin.
	loadPlanRamReserveMB = 2048
)

type loadPlanR900 struct {
	Mode         string
	Reason       string
	WeightsMB    int64
	GPUWeightsMB int64
	CPUWeightsMB int64
	KVMarginMB   int64
	RAMReserveMB int64
	FreeVRAMMB   int64
	FreeRAMMB    int64
	GPULayers    int
	NLayers      int
	NumCtx       int
}

// planLoadR900WithLayout — сначала пробует общую ёмкость мастер+доноры,
// если воркер реально отчитался RPCEnabled/RPCServersActive и доноры прошли
// readiness. Full-план по общей ёмкости получает отдельный режим
// multi_node_rpc; иначе считается локальный partial/reject.
func planLoadR900WithLayoutKV(sizeBytes int64, nLayers int, localVRAMMB, layoutVRAMMB, freeRAMMB int64, requestedCtx int, kvMB int64, rpcReady bool) (loadPlanR900, bool) {
	if rpcReady && layoutVRAMMB > localVRAMMB {
		if plan, ok := planLoadR900WithKV(sizeBytes, nLayers, layoutVRAMMB, freeRAMMB, requestedCtx, kvMB); ok {
			if plan.Mode == loadPlanFullGPU {
				plan.Mode = loadPlanMultiNode
				plan.GPULayers = nLayers
				plan.Reason = "веса + точный KV помещаются в общую VRAM мастер+готовые доноры"
			} else if plan.Mode == loadPlanPartialCPU {
				plan.Reason = "часть слоёв в RAM; VRAM-слои рассчитаны по общей VRAM мастер+готовые доноры"
			}
			return plan, true
		}
	}
	return planLoadR900WithKV(sizeBytes, nLayers, localVRAMMB, freeRAMMB, requestedCtx, kvMB)
}

func planLoadR900WithLayout(sizeBytes int64, nLayers int, localVRAMMB, layoutVRAMMB, freeRAMMB int64, requestedCtx int, rpcReady bool) (loadPlanR900, bool) {
	if rpcReady && layoutVRAMMB > localVRAMMB {
		if plan, ok := planLoadR900(sizeBytes, nLayers, layoutVRAMMB, freeRAMMB, requestedCtx); ok {
			if plan.Mode == loadPlanFullGPU {
				plan.Mode = loadPlanMultiNode
				plan.GPULayers = nLayers
				plan.Reason = "веса + запас KV помещаются в общую VRAM мастер+готовые доноры"
			} else if plan.Mode == loadPlanPartialCPU {
				plan.Reason = "часть слоёв в RAM; VRAM-слои рассчитаны по общей VRAM мастер+готовые доноры"
			}
			return plan, true
		}
	}
	return planLoadR900(sizeBytes, nLayers, localVRAMMB, freeRAMMB, requestedCtx)
}

// kvPlanFromLoadedProfileR900 — построить KVPlan из геометрии уже загруженной
// копии (R659), когда каталог ещё не отдал KVPlan. R900 P1: для первой
// загрузки источник — каталог, для повторной/другого узла — загруженная копия.
func kvPlanFromLoadedProfileR900(prof *ModelProfileInfo) (cppbackend.KVPlan, bool) {
	if prof == nil || prof.HeadDimK <= 0 || prof.NKvHeads <= 0 {
		return cppbackend.KVPlan{}, false
	}
	source := prof.KVPlanSource
	plan := cppbackend.KVPlan{
		GlobalLayers:   prof.KVGlobalLayers,
		GlobalHeadDim:  prof.HeadDimK,
		GlobalHeadDimV: prof.HeadDimV,
		GlobalKVHeads:  prof.NKvHeads,
		SWALayers:      prof.KVSWALayers,
		SWAHeadDim:     prof.HeadDimSWA,
		SWAHeadDimV:    prof.HeadDimSWAV,
		SWAKVHeads:     prof.NKvHeadsSWA,
		SWAWindow:      prof.KVSWAWindow,
		Exact:          source == "plan",
		Source:         source,
		Slots:          prof.NLayers,
	}
	if plan.GlobalLayers == 0 && plan.SWALayers == 0 {
		plan.GlobalLayers = prof.NLayers
	}
	if plan.GlobalLayers <= 0 {
		return cppbackend.KVPlan{}, false
	}
	return plan, true
}

// kvMBForPlanR900 — KV-кэш одного/нескольких параллельных слотов.
//
// ВАЖНО (регресс R900): cppbackend.KVPlan.Slots — не parallel. Это число
// блоков/визитов модели (n_layer_all), в которых llama.cpp считает
// n_gpu_layers; для Qwen3.8-9B оно равно 33 при parallel=1. Раньше это число
// ошибочно умножалось на KVBytesAtCtx → 17.9 GB вместо ~2.1 GB и загрузка
// отклонялась с insufficient RAM. Параллельные слоты приходят только из
// профиля/факта max_slots.
func kvMBForPlanR900(kp cppbackend.KVPlan, kvType string, ctx, parallel int) int64 {
	if ctx <= 0 || parallel < 1 {
		return 0
	}
	bytes := kp.KVBytesAtCtx(kvType, ctx)
	if bytes <= 0 {
		return 0
	}
	return bytes * int64(parallel) / (1024 * 1024)
}

// planLoadR900WithKV — точный KV (МБ), когда каталог/воркер отдал KVPlan.
// Он заменяет процентную оценку; 512 МБ на буферы/процесс остаются.
// contextPerSeqForPlanR900 — окно, которое надо передать воркеру при загрузке.
// Явное окно запроса сохраняется; иначе берётся NumCtx плана (R900 fallback
// 8192). Это закрывает full_gpu-ветку: без него воркер брал свой
// defaultCtxSize (128000 на втором стенде), хотя план считался для 8192.
func contextPerSeqForPlanR900(existing *int, plan loadPlanR900) *int {
	if existing != nil {
		return existing
	}
	if plan.NumCtx > 0 {
		v := plan.NumCtx
		return &v
	}
	return nil
}

func planLoadR900WithKV(sizeBytes int64, nLayers int, freeVRAMMB, freeRAMMB int64, requestedCtx int, kvMB int64) (loadPlanR900, bool) {
	if kvMB < 0 {
		kvMB = 0
	}
	return planLoadWithMarginR900(sizeBytes, nLayers, freeVRAMMB, freeRAMMB, requestedCtx, kvMB+512)
}

func planLoadR900(sizeBytes int64, nLayers int, freeVRAMMB, freeRAMMB int64, requestedCtx int) (loadPlanR900, bool) {
	if requestedCtx <= 0 {
		requestedCtx = 8192
	}
	weightsMB := sizeBytes / (1024 * 1024)
	if weightsMB <= 0 {
		return loadPlanR900{}, false
	}
	// KV/буферы: fallback-оценка, если точной раскладки KV нет. На длинном
	// окне запас больше: линейно от 5% (8k) до 15% (131k).
	ctxFactor := float64(requestedCtx) / 131072.0
	if ctxFactor > 1 {
		ctxFactor = 1
	}
	if ctxFactor < 0 {
		ctxFactor = 0
	}
	kvMargin := int64(float64(weightsMB)*(0.05+0.10*ctxFactor)) + 512
	return planLoadWithMarginR900(sizeBytes, nLayers, freeVRAMMB, freeRAMMB, requestedCtx, kvMargin)
}

func planLoadWithMarginR900(sizeBytes int64, nLayers int, freeVRAMMB, freeRAMMB int64, requestedCtx int, kvMargin int64) (loadPlanR900, bool) {
	if sizeBytes <= 0 || nLayers <= 0 {
		return loadPlanR900{}, false
	}
	if requestedCtx <= 0 {
		requestedCtx = 8192
	}
	weightsMB := sizeBytes / (1024 * 1024)
	if weightsMB <= 0 {
		return loadPlanR900{}, false
	}
	plan := loadPlanR900{
		WeightsMB:    weightsMB,
		KVMarginMB:   kvMargin,
		RAMReserveMB: loadPlanRamReserveMB,
		FreeVRAMMB:   freeVRAMMB,
		FreeRAMMB:    freeRAMMB,
		NLayers:      nLayers,
		NumCtx:       requestedCtx,
	}
	if freeRAMMB <= 0 {
		// Нет достоверной RAM — не выбираем partial вслепую. Прежний путь
		// (воркер/профиль) остаётся; отказ только по VRAM был бы неверным.
		plan.Mode = loadPlanFullGPU
		plan.Reason = "RAM неизвестна — план не меняем"
		return plan, false
	}
	fullNeed := int64(float64(weightsMB)*1.0) + kvMargin
	if freeVRAMMB > 0 && fullNeed <= int64(float64(freeVRAMMB)*loadPlanVramSafety) {
		plan.Mode = loadPlanFullGPU
		plan.GPULayers = nLayers
		plan.GPUWeightsMB = weightsMB
		plan.Reason = "веса + запас KV помещаются в VRAM"
		return plan, true
	}
	// partial: сколько слоёв можно положить на GPU, оставив запас на KV и
	// не-GPU веса. Слой считаем равномерным; MoE-слои могут отличаться, запас
	// 10% VRAM и фиксированный KV-margin это компенсируют.
	perLayerMB := float64(weightsMB) / float64(nLayers)
	vramBudget := int64(float64(freeVRAMMB)*loadPlanVramSafety) - kvMargin
	if vramBudget < 0 {
		vramBudget = 0
	}
	gpuLayers := 0
	if perLayerMB > 0 {
		gpuLayers = int(float64(vramBudget) / perLayerMB)
	}
	if gpuLayers > nLayers {
		gpuLayers = nLayers
	}
	if gpuLayers < 0 {
		gpuLayers = 0
	}
	gpuWeights := int64(float64(gpuLayers) * perLayerMB)
	ramNeed := (weightsMB - gpuWeights) + kvMargin + loadPlanRamReserveMB
	ramBudget := int64(float64(freeRAMMB) * loadPlanRamSafety)
	if ramNeed > ramBudget {
		plan.Mode = loadPlanReject
		plan.GPULayers = gpuLayers
		plan.GPUWeightsMB = gpuWeights
		plan.CPUWeightsMB = weightsMB - gpuWeights
		plan.Reason = "веса не помещаются ни в VRAM, ни в RAM с запасом"
		return plan, true
	}
	plan.Mode = loadPlanPartialCPU
	plan.GPULayers = gpuLayers
	plan.GPUWeightsMB = gpuWeights
	plan.CPUWeightsMB = weightsMB - gpuWeights
	plan.Reason = "часть слоёв в RAM (mmap); явный partial-план"
	return plan, true
}

// partialGPULayersForLoadR1109 — какие GPU-слои реально передать воркеру для
// partial/multi-node плана. R900 считает их по снимку capacity; этот снимок
// может разойтись с фактической свободной VRAM воркера в момент загрузки.
//
// advisoryAllowed=true (локальный случай без RPC/доноров): если оператор или
// запрос не зафиксировали положительное число слоёв, план остаётся
// диагностическим, воркер получает AUTO и сам выбирает точную раскладку.
// Если задействованы RPC/доноры, оставляем прежний R900-план слоёв: там
// раскладка VRAM/локальной/донорской RAM уже является частью решения.
func partialGPULayersForLoadR1109(plan loadPlanR900, configured bool, configuredLayers int, advisoryAllowed bool) (gl int, use bool, advisory bool) {
	if plan.Mode != loadPlanPartialCPU && plan.Mode != loadPlanMultiNode {
		return 0, false, false
	}
	if configured && configuredLayers > 0 {
		gl = plan.GPULayers
		if configuredLayers < gl {
			gl = configuredLayers
		}
		return gl, true, false
	}
	if advisoryAllowed {
		return 0, false, true
	}
	return plan.GPULayers, true, false
}
