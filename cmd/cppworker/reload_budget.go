package main

// reload_budget_r881.go — R881 (2026-12-11): бюджет планирования reload
// возвращает память ЗАМЕНЯЕМОЙ копии.
//
// ЖИВОЙ ДЕФЕКТ. Reload идёт как unload+load, но решение о gpu_layers
// принимается ДО выгрузки: MemfitBudget() видит свободную VRAM БЕЗ весов уже
// загруженной копии, а memfit вычитает веса модели ещё раз — двойной учёт.
// Итог на стенде: модель 7.67 ГБ, загруженная 65/65 на master+доноре, при
// перезагрузке под 32768 получала 30/64 слоёв и 35 слоёв на CPU.
//
// Для загруженной модели возвращаем в бюджет её GPU-часть весов (доля
// оффлоада × размер): к моменту фактической загрузки эта память освободится.
// KV не возвращаем намеренно: оно освобождается вместе с копией, а память под
// новое KV считает сам memfit; возврат старого KV завысил бы бюджет.

import (
	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/internal/memfit"
)

// budgetWithCurrentCopyR881 — бюджет с восстановленной GPU-частью весов
// загруженной копии. Для незагруженной/неполной модели возвращает бюджет как есть.
func budgetWithCurrentCopyR881(b memfit.Budget, m cppbackend.ModelInfo) memfit.Budget {
	if m.State != cppbackend.StateLoaded || m.NLayers <= 0 || m.SizeBytes <= 0 {
		return b
	}
	gpu := m.GPULayers
	if gpu < 0 {
		gpu = m.NLayers
	}
	if gpu > m.NLayers {
		gpu = m.NLayers
	}
	if gpu <= 0 {
		return b
	}
	restore := uint64(float64(m.SizeBytes) * float64(gpu) / float64(m.NLayers))
	if restore == 0 {
		return b
	}
	b.VRAMFree += memfit.Bytes(restore)
	// Источник — для диагностики: видно, что бюджет восстановлен, а не измерен.
	if b.Source != "" {
		b.Source += "+reload_restore"
	} else {
		b.Source = "reload_restore"
	}
	return b
}
