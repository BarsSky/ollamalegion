// lazyload_window_r872.go — R872 (2026-12-11): ЯВНО ЗАДАННОЕ ОКНО НЕ ПЛАНИРУЕТСЯ ВОРКЕРОМ.
//
// Доктрина (владелец проекта): балансер/клиент РЕШАЕТ, какое окно нужно; воркер
// ИСПОЛНЯЕТ и сообщает факты. До этой правки lazy-load брал окно клиента
// (chooseLazyLoadWindow) и затем подменял его `strategy.NCtx` из адаптивной
// стратегии: при нехватке памяти модель молча поднималась с МЕНЬШИМ окном, чем
// просил клиент. Клиент продолжал считать, что у него 131072 (X-Model-Max-Context),
// и упирался в пустые ответы/обрезку уже на своей стороне — это один из путей
// симптома «потеря текста», который искали по архиву diag-a1af3c1e.
//
// ПРАВИЛО.
//  1. Явный num_ctx клиента НЕ уменьшается планом воркера. Он либо исполняется,
//     либо отвергается с числами (413 insufficient_resources) ДО загрузки —
//     ровно то, что видит оператор, вместо тихого «загрузилось на 12k».
//  2. Если клиент окно не задавал, работает прежняя логика (профиль/env +
//     адаптивная стратегия): там планирование уместно, потому что решения
//     клиента нет.
package main

// lazyLoadAppliedWindowR872 — какое окно реально уйдёт в загрузку.
//
// requestedPerClient > 0 → loadTotal (окно клиента, пересчитанное на слоты);
// иначе — план воркера (strategyTotal), иначе — выбранное окно.
func lazyLoadAppliedWindowR872(requestedPerClient, loadTotal, strategyTotal int) int {
	if requestedPerClient > 0 && loadTotal > 0 {
		return loadTotal
	}
	if strategyTotal > 0 {
		return strategyTotal
	}
	return loadTotal
}

// validateExplicitLazyLoadWindowR872 — отказ с числами, если ЯВНО запрошенное
// окно не помещается на этом железе.
//
// Проверка идёт единым предикатом памяти (feasibilityFromMemfitCached →
// memfit.WindowCeilings): «измерено и не влезает ни при каком окне» — это отказ,
// а не повод подставить меньшее окно молча.
//
// useMmap=true: lazy-load по умолчанию поднимает модель с mmap (R834/R396), и
// проверка обязана считать RAM так же, как её посчитает загрузка.
func validateExplicitLazyLoadWindowR872(modelName string, totalNCtx int) error {
	if totalNCtx <= 0 || backend == nil {
		return nil
	}
	spec, ok := backend.MemfitSpec(modelName)
	if !ok {
		// Метаданных нет — судить не о чем (прежнее поведение, не блокируем).
		return nil
	}
	kvType := effectiveKVCacheTypeForLoad(modelName, "")
	f, _, ok := feasibilityFromMemfitCached(spec, backend.MemfitBudgetCached(), kvType, totalNCtx, true)
	if !ok || !f.Known {
		return nil
	}
	if !f.DoesNotFit && (f.HardMaxNCtx <= 0 || totalNCtx <= f.HardMaxNCtx) {
		return nil
	}
	reason := "explicit_window_above_physical_ceiling"
	if f.DoesNotFit {
		reason = "model_does_not_fit_any_window"
	}
	return &InsufficientResourcesError{
		Model:              modelName,
		RequestedNCtx:      totalNCtx,
		MaxViableNCtx:      f.HardMaxNCtx,
		AvailableVRAMMB:    availableVRAMBytes() / (1024 * 1024),
		AvailableRAMMB:     availableRAMBytes() / (1024 * 1024),
		ModelSizeBytes:     int64(spec.SizeBytes),
		GPULayersAttempted: -1,
		Reason:             reason,
		Suggestion:         f.VerdictSuggestion,
	}
}

// lazyLoadWindowIsExplicitR872 — окно пришло от клиента (а не из профиля/env).
func lazyLoadWindowIsExplicitR872(requestedPerClient int) bool {
	return requestedPerClient > 0
}
