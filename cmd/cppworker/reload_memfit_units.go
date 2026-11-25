// reload_memfit_units_r760.go — раскладка слоёв при reload в АВТО-режиме (R760).
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ ФАЙЛ. На пути `gpuLayers=-2` (АВТО) решение о числе слоёв
// принимал SelectStrategy (adaptive_loader): он считает KV по «block_count × n_ctx»
// без раскладки по классам слоёв и без loop-схемы. Его число уходило в загрузку как
// есть, и на живом втором стенде дало 30 «слоёв» на Inkling-2 — при llama.cpp это
// 5 блоков с весами из 24, то есть модель фактически осталась на CPU при 9 GB
// свободной VRAM (GPU занят на 16 %).
//
// ПРАВИЛО ТЕПЕРЬ ОДНО. Strategy оставляет за собой выбор типа KV-кэша и
// override-тензоров (это его работа), а ЧИСЛО СЛОЁВ берётся из memfit — того же
// расчёта, что и на пути без strategy, и в тех же единицах (n_gpu_layers llama.cpp:
// визиты + выходной слой). Расхождение не молчит: оно пишется в лог с обоими
// числами и с физическим покрытием блоков.
package main

import (
	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/logger"
)

// reloadGPULayersFromMemfitR760 — число единиц оффлоада по вердикту memfit.
//
// ok=false — memfit судить не может (нет метаданных/бэкенда): вызывающий обязан
// оставить число strategy как есть, а не выдумывать своё. strategyGPULayers
// передаётся только для лога: расхождение двух оценок — это факт, который надо
// видеть, а не сглаживать.
func reloadGPULayersFromMemfitR760(name string, m cppbackend.ModelInfo, kvCacheType string,
	strategyGPULayers int) (int, bool) {
	v, ok := memfitPlanForModel(m, kvCacheType)
	if !ok {
		return strategyGPULayers, false
	}
	if v.GPULayers != strategyGPULayers {
		logger.Get().Infow("reload: gpu_layers from memfit instead of strategy (R760)",
			"name", name,
			"strategy_gpu_layers", strategyGPULayers,
			"memfit_gpu_layers", v.GPULayers,
			"n_ctx", m.ContextSize,
			"visits", v.Visits,
			"weight_blocks_on_gpu", v.GPUPhysicalLayers,
			"weight_blocks_total", v.PhysicalLayers,
			"stage", string(v.Stage))
	}
	return v.GPULayers, true
}
