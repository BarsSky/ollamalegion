// llama_advanced.go — R861 (2026-12-07): расширенные параметры llama.cpp.
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ ФАЙЛ В pkg/types. До R861 WebUI умел менять только
// curated-набор (contextLength, batchSize, numGpuLayers, flashAttn, useMmap,
// kvCacheType, parallel, contextPerSeq, override-tensors). Остальные
// параметры llama.cpp — n_ubatch, offload_kqv, op_offload, kv_unified, swa_full,
// ctx_type, pooling_type, rope/yarn — задавались только пересборкой
// C-моста/образа. Теперь они идут по цепочке
// WebUI → balancer → cppworker → bridge.ModelConfig.
//
// ПОЧЕМУ ТИП ЖИВЁТ ЗДЕСЬ, А НЕ В internal/cppbackend. Его одновременно видят:
//   - pkg/types.LlamaCppModelProfile (профиль модели, config.json);
//   - internal/balancer.ModelOpRequest (тело POST /api/models/load*);
//   - cmd/cppworker (декодер тела загрузки);
//   - internal/cppbackend (перенос в bridge.ModelConfig).
//
// Если бы тип лежал в internal/cppbackend, балансеру пришлось бы импортировать
// cgo-пакет моста только ради одной структуры. Поэтому здесь — чистые данные и
// валидация (без cgo), а маппинг в bridge — в internal/cppbackend
// (advanced_options.go).
package types

import (
	"fmt"
	"sort"
	"strings"
)

// LlamaAdvanced — расширенные model/context параметры. JSON-имена намеренно
// совпадают с полями llama.h / флагами llama-server (-ub, --no-kv-offload,
// --op-offload, --kv-unified, --swa-full, --ctx-type, --pooling, --rope-*,
// --yarn-*), чтобы значения можно было переносить из документации.
//
// Все поля — указатели: nil = «не задано», и тогда C-мост не трогает свой
// дефолт. Заданное, но невалидное значение — ошибка загрузки, а не молчаливый
// дефолт: оператор должен видеть, что настройка не применилась.
type LlamaAdvanced struct {
	// NUbatch — размер физического батча (-ub). 0/не задано = как n_batch.
	// Влияет на пик VRAM при prefill.
	NUbatch *int `json:"n_ubatch,omitempty"`
	// NThreadsBatch — потоки на prefill (-tb). 0 = как n_threads.
	NThreadsBatch *int `json:"n_threads_batch,omitempty"`
	// LoadMode — способ загрузки весов: auto|none|mmap|mlock|mmap_mlock|direct_io.
	LoadMode *string `json:"load_mode,omitempty"`
	// OffloadKQV — offload KQV-операций на GPU (-kvo/--no-kv-offload).
	OffloadKQV *bool `json:"offload_kqv,omitempty"`
	// OpOffload — offload тензорных операций (-o/--no-op-offload).
	OpOffload *bool `json:"op_offload,omitempty"`
	// KVUnified — единый KV-cache на все слоты (экономит VRAM при parallel>1,
	// но слоты делят окно) (--kv-unified).
	KVUnified *bool `json:"kv_unified,omitempty"`
	// SWAFull — полный SWA-cache вместо кольцевого (--swa-full). Только для
	// моделей со sliding-window attention.
	SWAFull *bool `json:"swa_full,omitempty"`
	// NoPerf — без perf-таймеров (--no-perf): меньше шума в логах.
	NoPerf *bool `json:"no_perf,omitempty"`
	// NRsSeq — число последовательностей для recurrent-state (mamba/deltanet),
	// 0 = по числу слотов (--n-rs-seq).
	NRsSeq *int `json:"n_rs_seq,omitempty"`
	// CtxType — тип ctx: default|mtp (--ctx-type).
	CtxType *string `json:"ctx_type,omitempty"`
	// PoolingType — pooling для embedding/rerank: none|mean|cls|last|rank.
	PoolingType *string `json:"pooling_type,omitempty"`
	// RopeScaling — none|linear|yarn|longrope (--rope-scaling).
	RopeScaling *string `json:"rope_scaling_type,omitempty"`
	// RopeFreqBase / RopeFreqScale — базовые/масштабные частоты RoPE.
	RopeFreqBase  *float32 `json:"rope_freq_base,omitempty"`
	RopeFreqScale *float32 `json:"rope_freq_scale,omitempty"`
	// YaRN-параметры (только при rope_scaling=yarn).
	YarnExt      *float32 `json:"yarn_ext_factor,omitempty"`
	YarnAttn     *float32 `json:"yarn_attn_factor,omitempty"`
	YarnBetaFast *float32 `json:"yarn_beta_fast,omitempty"`
	YarnBetaSlow *float32 `json:"yarn_beta_slow,omitempty"`
	YarnOrigCtx  *int     `json:"yarn_orig_ctx,omitempty"`
}

// IsZero — true если ни одно поле не задано (профиль без advanced-настроек).
func (a *LlamaAdvanced) IsZero() bool {
	if a == nil {
		return true
	}
	return a.NUbatch == nil && a.NThreadsBatch == nil && a.LoadMode == nil &&
		a.OffloadKQV == nil && a.OpOffload == nil && a.KVUnified == nil &&
		a.SWAFull == nil && a.NoPerf == nil && a.NRsSeq == nil &&
		a.CtxType == nil && a.PoolingType == nil && a.RopeScaling == nil &&
		a.RopeFreqBase == nil && a.RopeFreqScale == nil &&
		a.YarnExt == nil && a.YarnAttn == nil && a.YarnBetaFast == nil &&
		a.YarnBetaSlow == nil && a.YarnOrigCtx == nil
}

// Clone — глубокая копия: значения полей, а не указатели.
//
// ЗАЧЕМ. Поверхностное копирование структуры (`copy := *adv`) оставляет
// указатели на те же int/string/bool. Живой случай из теста: наследник правил
// `*got.NUbatch`, и это меняло профиль/ModelInfo — настройка «менялась сама»
// после reload. Поля читаются только на чтение, но копия должна быть
// независимой, иначе один потребитель может испортить состояние другого.
func (a *LlamaAdvanced) Clone() *LlamaAdvanced {
	if a == nil {
		return nil
	}
	out := &LlamaAdvanced{}
	if a.NUbatch != nil {
		v := *a.NUbatch
		out.NUbatch = &v
	}
	if a.NThreadsBatch != nil {
		v := *a.NThreadsBatch
		out.NThreadsBatch = &v
	}
	if a.LoadMode != nil {
		v := *a.LoadMode
		out.LoadMode = &v
	}
	if a.OffloadKQV != nil {
		v := *a.OffloadKQV
		out.OffloadKQV = &v
	}
	if a.OpOffload != nil {
		v := *a.OpOffload
		out.OpOffload = &v
	}
	if a.KVUnified != nil {
		v := *a.KVUnified
		out.KVUnified = &v
	}
	if a.SWAFull != nil {
		v := *a.SWAFull
		out.SWAFull = &v
	}
	if a.NoPerf != nil {
		v := *a.NoPerf
		out.NoPerf = &v
	}
	if a.NRsSeq != nil {
		v := *a.NRsSeq
		out.NRsSeq = &v
	}
	if a.CtxType != nil {
		v := *a.CtxType
		out.CtxType = &v
	}
	if a.PoolingType != nil {
		v := *a.PoolingType
		out.PoolingType = &v
	}
	if a.RopeScaling != nil {
		v := *a.RopeScaling
		out.RopeScaling = &v
	}
	if a.RopeFreqBase != nil {
		v := *a.RopeFreqBase
		out.RopeFreqBase = &v
	}
	if a.RopeFreqScale != nil {
		v := *a.RopeFreqScale
		out.RopeFreqScale = &v
	}
	if a.YarnExt != nil {
		v := *a.YarnExt
		out.YarnExt = &v
	}
	if a.YarnAttn != nil {
		v := *a.YarnAttn
		out.YarnAttn = &v
	}
	if a.YarnBetaFast != nil {
		v := *a.YarnBetaFast
		out.YarnBetaFast = &v
	}
	if a.YarnBetaSlow != nil {
		v := *a.YarnBetaSlow
		out.YarnBetaSlow = &v
	}
	if a.YarnOrigCtx != nil {
		v := *a.YarnOrigCtx
		out.YarnOrigCtx = &v
	}
	return out
}

// Validate проверяет диапазоны и enum-значения. Тот же набор правил действует
// в cppworker (internal/cppbackend) и в WebUI, поэтому новые значения надо
// добавлять здесь, а не в трёх местах.
func (a *LlamaAdvanced) Validate() error {
	if a == nil {
		return nil
	}
	if err := validateMin("n_ubatch", a.NUbatch, 1); err != nil {
		return err
	}
	if err := validateMin("n_threads_batch", a.NThreadsBatch, 1); err != nil {
		return err
	}
	if err := validateMin("n_rs_seq", a.NRsSeq, 0); err != nil {
		return err
	}
	if err := validateMin("yarn_orig_ctx", a.YarnOrigCtx, 0); err != nil {
		return err
	}
	if a.LoadMode != nil {
		if _, err := LlamaLoadModeValue(*a.LoadMode); err != nil {
			return err
		}
	}
	if a.CtxType != nil {
		if v, err := LlamaCtxTypeValue(*a.CtxType); err != nil {
			return err
		} else if v == 1 {
			// R1115 A+ (MTP design gate): ctx_type=MTP на ЦЕЛЕВОМ контексте —
			// не включатель MTP; для него нужен operatorLoad.mtp и отдельный
			// draft-контекст. Старое значение опасно и должно быть явной ошибкой.
			return fmt.Errorf("ctx_type=mtp is not a valid target load setting; use operatorLoad.mtp")
		}
	}
	if a.PoolingType != nil {
		if _, err := LlamaPoolingTypeValue(*a.PoolingType); err != nil {
			return err
		}
	}
	if a.RopeScaling != nil {
		if _, err := LlamaRopeScalingValue(*a.RopeScaling); err != nil {
			return err
		}
	}
	if a.RopeFreqBase != nil && *a.RopeFreqBase <= 0 {
		return fmt.Errorf("rope_freq_base=%g: must be > 0", *a.RopeFreqBase)
	}
	if a.RopeFreqScale != nil && *a.RopeFreqScale < 0 {
		return fmt.Errorf("rope_freq_scale=%g: must be >= 0", *a.RopeFreqScale)
	}
	return nil
}

func validateMin(name string, v *int, min int) error {
	if v == nil {
		return nil
	}
	if *v < min {
		return fmt.Errorf("%s=%d: must be >= %d", name, *v, min)
	}
	return nil
}

// Значения llama.cpp enum'ов. Держим их рядом с валидацией, чтобы мост
// (internal/cppbackend) не дублировал таблицы.
const (
	LlamaLoadModeAuto      = -1
	LlamaLoadModeNone      = 0
	LlamaLoadModeMmap      = 1
	LlamaLoadModeMlock     = 2
	LlamaLoadModeMmapMlock = 3
	LlamaLoadModeDirectIO  = 4
)

var llamaLoadModeValues = map[string]int{
	"auto":       LlamaLoadModeAuto,
	"none":       LlamaLoadModeNone,
	"off":        LlamaLoadModeNone,
	"mmap":       LlamaLoadModeMmap,
	"mlock":      LlamaLoadModeMlock,
	"mmap_mlock": LlamaLoadModeMmapMlock,
	"mmap+mlock": LlamaLoadModeMmapMlock,
	"direct_io":  LlamaLoadModeDirectIO,
	"direct":     LlamaLoadModeDirectIO,
}

var llamaCtxTypeValues = map[string]int{"default": 0, "mtp": 1}

var llamaPoolingTypeValues = map[string]int{
	"none": 0, "mean": 1, "cls": 2, "last": 3, "rank": 4,
}

var llamaRopeScalingValues = map[string]int{
	"none": 0, "linear": 1, "yarn": 2, "longrope": 3,
}

// LlamaLoadModeValue — enum-значение load_mode для llama_model_params.
func LlamaLoadModeValue(raw string) (int, error) {
	return enumValue("load_mode", raw, llamaLoadModeValues)
}

// LlamaCtxTypeValue — enum-значение ctx_type (0=default, 1=mtp).
func LlamaCtxTypeValue(raw string) (int, error) {
	return enumValue("ctx_type", raw, llamaCtxTypeValues)
}

// LlamaPoolingTypeValue — enum-значение pooling_type.
func LlamaPoolingTypeValue(raw string) (int, error) {
	return enumValue("pooling_type", raw, llamaPoolingTypeValues)
}

// LlamaRopeScalingValue — enum-значение rope_scaling_type.
func LlamaRopeScalingValue(raw string) (int, error) {
	return enumValue("rope_scaling_type", raw, llamaRopeScalingValues)
}

func enumValue(name, raw string, allowed map[string]int) (int, error) {
	key := strings.ToLower(strings.TrimSpace(raw))
	if v, ok := allowed[key]; ok {
		return v, nil
	}
	keys := make([]string, 0, len(allowed))
	for k := range allowed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return 0, fmt.Errorf("%s=%q: use one of %s", name, raw, strings.Join(keys, "/"))
}
