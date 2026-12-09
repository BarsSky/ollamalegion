// advanced_options.go — R861 (2026-12-07): перенос расширенных параметров
// llama.cpp в bridge.ModelConfig.
//
// РАНЬШЕ (R861, первая итерация) тип LlamaAdvanced объявлялся здесь же. Тип
// переехал в pkg/types (llama_advanced.go), потому что его одновременно видят
// профиль модели, балансер и cppworker, а тянуть cgo-пакет моста в балансер
// ради структуры нельзя. Здесь остаётся только маппинг в C-структуру:
// валидация — types.LlamaAdvanced.Validate(), таблицы enum — pkg/types.
package cppbackend

import (
	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/pkg/types"
)

// ApplyAdvancedToBridge переносит заданные (не nil) поля в bridge.ModelConfig.
//
// Ошибка возвращается только на невалидном значении — вызывающий (backend_load)
// превращает её в отказ загрузки, чтобы оператор видел неприменённую настройку,
// а не молчаливый дефолт.
func ApplyAdvancedToBridge(a *types.LlamaAdvanced, cfg *bridge.ModelConfig) error {
	if a == nil || cfg == nil || a.IsZero() {
		return nil
	}
	if err := a.Validate(); err != nil {
		return err
	}
	if a.NUbatch != nil {
		cfg.NUbatch = *a.NUbatch
	}
	if a.NThreadsBatch != nil {
		cfg.NThreadsBatch = *a.NThreadsBatch
	}
	if a.NRsSeq != nil {
		cfg.NRsSeq = *a.NRsSeq
	}
	if a.YarnOrigCtx != nil {
		cfg.YarnOrigCtx = *a.YarnOrigCtx
	}
	if a.LoadMode != nil {
		// Validate уже проверил значение, поэтому ошибка здесь недостижима;
		// проверяем на всякий случай, чтобы не потерять её при будущих правках.
		if v, err := types.LlamaLoadModeValue(*a.LoadMode); err != nil {
			return err
		} else {
			cfg.LoadMode = v
		}
	}
	if a.CtxType != nil {
		if v, err := types.LlamaCtxTypeValue(*a.CtxType); err != nil {
			return err
		} else {
			cfg.CtxType = v
		}
	}
	if a.PoolingType != nil {
		if v, err := types.LlamaPoolingTypeValue(*a.PoolingType); err != nil {
			return err
		} else {
			cfg.PoolingType = v
		}
	}
	if a.RopeScaling != nil {
		if v, err := types.LlamaRopeScalingValue(*a.RopeScaling); err != nil {
			return err
		} else {
			cfg.RopeScalingType2 = v
		}
	}
	if a.RopeFreqBase != nil {
		cfg.RopeFreqBase = *a.RopeFreqBase
	}
	if a.RopeFreqScale != nil {
		cfg.RopeFreqScale = *a.RopeFreqScale
	}
	if a.YarnExt != nil {
		cfg.YarnExtFactor = *a.YarnExt
	}
	if a.YarnAttn != nil {
		cfg.YarnAttnFactor = *a.YarnAttn
	}
	if a.YarnBetaFast != nil {
		cfg.YarnBetaFast = *a.YarnBetaFast
	}
	if a.YarnBetaSlow != nil {
		cfg.YarnBetaSlow = *a.YarnBetaSlow
	}
	bridgeBoolToInt(a.OffloadKQV, &cfg.OffloadKQV)
	bridgeBoolToInt(a.OpOffload, &cfg.OpOffload)
	bridgeBoolToInt(a.KVUnified, &cfg.KVUnified)
	bridgeBoolToInt(a.SWAFull, &cfg.SWAFull)
	bridgeBoolToInt(a.NoPerf, &cfg.NoPerf)
	return nil
}

// bridgeBoolToInt — *bool (JSON/профиль) → int (C-bridge: -1 не задано,
// 0 выключено, 1 включено). nil оставляет -1, то есть дефолт llama.cpp.
func bridgeBoolToInt(v *bool, dst *int) {
	if v == nil {
		return
	}
	if *v {
		*dst = 1
	} else {
		*dst = 0
	}
}
