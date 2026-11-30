// reload_report_r815.go — R815 (2026-11-30): у завершённого reload одно число, и
// это ФАКТ, а не план.
//
// ЖИВОЙ ДЕФЕКТ (ASTRA-I9, 30 ноября 10:34:28). План хендлера говорил
// cpu_only/gpu_layers=0: вердикт memfit считался ДО выгрузки текущей копии, когда
// её VRAM ещё была занята (`usable_vram_mb=0`). Загрузчик после выгрузки
// пересчитал раскладку по освободившейся памяти и поднял 13 слоёв на GPU —
// загрузка прошла штатно. А отчёт остался от плана:
//
//	runAsyncReload: подтверждена деградированная загрузка gpu_layers=0 stage=cpu_only
//	model loaded ... gpuLayers=13
//
// Два разных числа об одной загрузке. Балансер читал «на GPU ничего» (и строил на
// этом раскладку), оператор видел предупреждение о деградации у модели, реально
// работающей на GPU.
//
// ПРАВИЛО. После успешной загрузки отчёт (регистр деградации, подтверждение,
// уведомление балансеру) строится по параметрам ЗАГРУЖЕННОЙ модели. Расхождение с
// планом не прячется: оно называется отдельным полем, потому что само по себе
// является диагностикой (градиент «план посчитан до выгрузки, факт — после»).
package main

import "ollama-loadbalancer/internal/cppbackend"

// reloadReportR815 — числа отчёта о завершённом reload.
type reloadReportR815 struct {
	// Applied* — параметры загруженной модели (факт).
	AppliedGPULayers int
	AppliedNCtx      int
	AppliedKVCache   string
	AppliedUseMmap   bool
	// Planned* — то, что просил план хендлера (может быть до-выгрузочным).
	PlannedGPULayers int
	PlannedNCtx      int
	// Known=false — параметры загруженной модели прочитать не удалось; отчёт
	// обязан сказать об этом, а не выдать план за факт.
	Known bool
	// Discrepancy=true — факт отличается от плана.
	Discrepancy bool
}

// reloadReportForR815 собирает отчёт: факт главнее плана, а расхождение видно.
func reloadReportForR815(planned cppbackend.LoadModelOpts, info *cppbackend.ModelInfo) reloadReportR815 {
	out := reloadReportR815{
		AppliedGPULayers: planned.GPULayers,
		AppliedNCtx:      planned.ContextSize,
		AppliedKVCache:   planned.KVCacheType,
		AppliedUseMmap:   planned.UseMmap,
		PlannedGPULayers: planned.GPULayers,
		PlannedNCtx:      planned.ContextSize,
	}
	if info == nil {
		return out
	}
	out.Known = true
	out.AppliedGPULayers = info.GPULayers
	out.AppliedNCtx = info.ContextSize
	out.AppliedKVCache = info.KVCacheType
	out.AppliedUseMmap = info.UseMmap
	// Расхождение считается только по СРАВНИМЫМ величинам.
	//
	// gpuLayers = -1/-2 значит «реши сам» (auto-offload) — это не план, с которым
	// можно спорить, и предупреждать тут не о чем. Окно 0 значит «не задано».
	// Живой замер на локальном стенде: загрузка с gpuLayers=-1 применила 28 слоёв,
	// и без этой нормализации журнал получал ложное «план и факт разошлись» на
	// каждой автоматической загрузке — то есть R815 сам стал бы шумом (R813).
	autoLayers := planned.GPULayers < 0
	layersDiffer := !autoLayers && out.AppliedGPULayers != out.PlannedGPULayers
	ctxDiffer := planned.ContextSize > 0 && out.AppliedNCtx != out.PlannedNCtx
	out.Discrepancy = layersDiffer || ctxDiffer
	return out
}

// appliedOptsR815 — параметры загрузки, приведённые к факту: их получает
// noteLoadDegradation, чтобы регистр деградации не расходился с реальностью.
func (r reloadReportR815) appliedOptsR815(planned cppbackend.LoadModelOpts) cppbackend.LoadModelOpts {
	out := planned
	if !r.Known {
		return out
	}
	out.GPULayers = r.AppliedGPULayers
	out.ContextSize = r.AppliedNCtx
	out.KVCacheType = r.AppliedKVCache
	out.UseMmap = r.AppliedUseMmap
	return out
}
