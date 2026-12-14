// load_plan_r900.go — R900: единый элементарный план загрузки GGUF.
//
// Это не полная замена KV-планировщику: здесь считается безопасный режим
// (full_gpu / partial_cpu / reject) и явное число GPU-слоёв по сумме shards и
// доступной RAM. Нужен, чтобы auto-load не отправлял Qwen4 на одну A10 с
// gpuLayers=AUTO и не получал CUDA OOM: 35 GB весов при 22.5 GB VRAM обязаны
// дать partial_cpu с явным числом слоёв либо честный отказ.
package balancer

const (
	loadPlanFullGPU    = "full_gpu"
	loadPlanPartialCPU = "partial_cpu"
	loadPlanReject     = "reject"

	// Оценка KV/буферов для первичного плана. Она намеренно консервативнее
	// R787 (shortfall + 2 GB): полный KV неизвестен до загрузки, а цена
	// ложного full_gpu — CUDA OOM и 503.
	loadPlanOverheadFraction = 0.15
	loadPlanVramSafety       = 0.90
	loadPlanRamSafety        = 0.80
)

type loadPlanR900 struct {
	Mode         string
	Reason       string
	WeightsMB    int64
	GPUWeightsMB int64
	CPUWeightsMB int64
	KVMarginMB   int64
	FreeVRAMMB   int64
	FreeRAMMB    int64
	GPULayers    int
	NLayers      int
	NumCtx       int
}

func planLoadR900(sizeBytes int64, nLayers int, freeVRAMMB, freeRAMMB int64, requestedCtx int) (loadPlanR900, bool) {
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
	// KV/буферы: доля от весов плюс фиксированный запас на контекст/процесс.
	kvMargin := int64(float64(weightsMB)*loadPlanOverheadFraction) + 512
	plan := loadPlanR900{
		WeightsMB:  weightsMB,
		KVMarginMB: kvMargin,
		FreeVRAMMB: freeVRAMMB,
		FreeRAMMB:  freeRAMMB,
		NLayers:    nLayers,
		NumCtx:     requestedCtx,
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
	ramNeed := (weightsMB - gpuWeights) + kvMargin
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
