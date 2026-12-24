package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/internal/slotplan"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// Слияние/валидация профиля модели вынесены из handlers_cppworker_profiles.go,
// чтобы файл оставался ниже порога читаемости R628.
func mergeProfileUpdate(existing, values types.LlamaCppModelProfile, presence profilePresence) types.LlamaCppModelProfile {
	out := mergeModelProfile(existing, values)
	if presence.ContextLengthAuto != nil {
		out.ContextLengthAuto = *presence.ContextLengthAuto
	}
	if presence.ContextLengthMax != nil {
		out.ContextLengthMax = *presence.ContextLengthMax
	}
	if presence.Disabled != nil {
		out.Disabled = *presence.Disabled
	}
	if presence.Primary != nil {
		out.Primary = *presence.Primary
	}
	if presence.Pinned != nil {
		out.Pinned = *presence.Pinned
	}
	if presence.IgnoreDefaults != nil {
		out.IgnoreDefaults = *presence.IgnoreDefaults
	}
	// R83/v62 (2026-10-02): reasoning из профиля (галочка WebUI) — переносим в
	// сохранённый профиль. Без этой строки PUT принимал поле (HTTP 200), но оно
	// не сохранялось, и модель поднималась с reasoning_enabled=false, хотя в
	// WebUI галочка была активна (живая жалоба оператора).
	if presence.EnableReasoning != nil {
		out.EnableReasoning = presence.EnableReasoning
	}
	// R119 (2026-10-15): числовые настройки, которые нельзя было СНЯТЬ.
	//
	// mergeModelProfile трактует 0 как «не менять» (чтобы WebUI-форма, шлющая
	// только contextLength/batchSize/numGpuLayers, не обнуляла остальное), из-за
	// чего `"parallel": 0` и `"contextPerSeq": 0` молча игнорировались: оператор,
	// однажды выставивший parallel=3, не мог вернуться к дефолту окружения —
	// настройка оставалась в профиле навсегда.
	//
	// Явно переданный 0 теперь означает «снять» (наследовать значение cppworker).
	// Живое подтверждение необходимости: восстановление профиля после теста
	// потребовало DELETE + PUT — иначе contextPerSeq/parallel оставались в файле.
	if presence.NumGPULayers != nil {
		out.NumGPULayers = *presence.NumGPULayers
	}
	if presence.Parallel != nil {
		out.Parallel = *presence.Parallel
	}
	if presence.ContextPerSeq != nil {
		out.ContextPerSeq = *presence.ContextPerSeq
	}
	// R1101: slot plan is an optional object. Absent = keep; JSON null = clear;
	// an object replaces the plan as a whole. Derived legacy fields are filled
	// later by ApplyToProfileR1101 after validation.
	if raw := bytes.TrimSpace(presence.SlotPlan); len(raw) > 0 {
		if bytes.Equal(raw, []byte("null")) {
			out.SlotPlan = nil
		} else {
			var plan types.SlotPlan
			if err := json.Unmarshal(raw, &plan); err != nil {
				logger.Get().Warnw("model profile: slotPlan parse failed", "error", err)
			} else {
				out.SlotPlan = plan.Clone()
			}
		}
	}
	// R1115 A+: operator-only MoE/MTP block. Absent = keep; JSON null = clear;
	// an object replaces the block as a whole; inner nil pointers mean inherit.
	if raw := bytes.TrimSpace(presence.OperatorLoad); len(raw) > 0 {
		if bytes.Equal(raw, []byte("null")) {
			out.OperatorLoad = nil
		} else {
			var op types.OperatorLoadOptions
			if err := json.Unmarshal(raw, &op); err != nil {
				logger.Get().Warnw("model profile: operatorLoad parse failed", "error", err)
			} else if op.IsZero() {
				out.OperatorLoad = nil
			} else {
				out.OperatorLoad = op.Clone()
			}
		}
	}
	// R1092: sampling recommendations are an optional object. Absent = keep;
	// JSON null = clear; an object replaces the recommendation as a whole (each
	// inner pointer distinguishes explicit 0 from "not set").
	if raw := bytes.TrimSpace(presence.RecommendedSampling); len(raw) > 0 {
		if bytes.Equal(raw, []byte("null")) {
			out.RecommendedSampling = nil
		} else {
			var rec types.ModelSamplingRecommendation
			if err := json.Unmarshal(raw, &rec); err != nil {
				// The outer DisallowUnknownFields decode already validated the
				// shape; keep the existing value on an unexpected parse failure.
				logger.Get().Warnw("model profile: recommendedSampling parse failed",
					"error", err)
			} else if rec.Empty() {
				out.RecommendedSampling = nil
			} else {
				out.RecommendedSampling = &rec
			}
		}
	}
	// R174 (2026-10-18, найдено сценариями настроек): УСТАРЕВШЕЕ ОКНО НА СЛОТ
	// СБРАСЫВАЕТСЯ, когда оператор задал суммарное окно и/или число слотов.
	//
	// Живой дефект: профиль хранил contextPerSeq=4096; оператор выставил в
	// карточке «8192 суммарно» и «parallel=1», нажал «Применить» — WebUI шлёт
	// только изменённые поля, merge оставлял старый perSeq, и cppworker считал
	// слоты от perSeq (8192/4096 = 2) вместо явного parallel=1. Модель
	// поднималась как ctx=4096 / perSeq=2048 / 2 слота — не то, что заказали.
	//
	// Почему сброс, а не пересчёт: R119 разрешает задать окно на слот НАМЕРЕННО
	// (8192 при 3 слотах = 24576 суммарно), и такая пара не обязана совпадать с
	// делением. Явно присланный contextPerSeq (presence.ContextPerSeq != nil)
	// всегда побеждает — это и есть намерение оператора.
	if presence.ContextPerSeq == nil && presence.Parallel != nil {
		if out.ContextPerSeq != 0 {
			logger.Get().Infow(i18n.T("api.cppworker_profiles.per_slot_window_reset"),
				"was_contextPerSeq", out.ContextPerSeq,
				"contextLength", out.ContextLength, "parallel", out.Parallel)
		}
		out.ContextPerSeq = 0
	}
	return out
}

// mergeModelProfile — мерж body update поверх existing. Zero-value поля
// в update НЕ перезаписывают поля в existing (это позволяет PATCH-like
// частичные обновления). Для полей без признака «не задано» (auto/max/disabled)
// используйте mergeProfileUpdate + profilePresence.
func mergeModelProfile(existing, update types.LlamaCppModelProfile) types.LlamaCppModelProfile {
	out := existing
	if update.ContextLength != 0 {
		out.ContextLength = update.ContextLength
	}
	if update.BatchSize != 0 {
		out.BatchSize = update.BatchSize
	}
	if update.NumGPULayers != 0 {
		out.NumGPULayers = update.NumGPULayers
	}
	if update.FlashAttn != nil {
		v := *update.FlashAttn
		out.FlashAttn = &v
	}
	if update.NUMA != nil {
		v := *update.NUMA
		out.NUMA = &v
	}
	if update.UseMmap != nil {
		v := *update.UseMmap
		out.UseMmap = &v
	}
	if update.Notes != "" {
		out.Notes = update.Notes
	}
	// Session 16 (2026-06-27): Parallel + KVCacheType.
	// zero-value (Parallel=0 или KVCacheType="") означает "не менять",
	// аналогично NumGPULayers/Notes. Это позволяет PATCH-like частичные
	// обновления без сброса уже настроенного parallel/kv.
	if update.Parallel != 0 {
		out.Parallel = update.Parallel
	}
	if update.KVCacheType != "" {
		out.KVCacheType = update.KVCacheType
	}
	// R906.1: auto — валидное значение для явного снятия require_full_vram.
	if update.PlacementPolicy != "" {
		out.PlacementPolicy = update.PlacementPolicy
	}
	// R67a (2026-09-23): per-model таймауты, maxTokens, AutoTune, Disabled и
	// SizeBytes. Раньше mergeModelProfile их НЕ знал, а upsert теперь работает
	// через мерж — без этого создание/обновление профиля молча теряло таймауты
	// (живая проверка: profile с streamingTimeoutSec=1800 после PUT отдавал 0).
	// Семантика как у BatchSize/Parallel: 0/"" = «не менять», указатели — nil =
	// «не менять».
	if update.StreamingTimeoutSec != 0 {
		out.StreamingTimeoutSec = update.StreamingTimeoutSec
	}
	if update.StreamingIdleTimeoutSec != 0 {
		out.StreamingIdleTimeoutSec = update.StreamingIdleTimeoutSec
	}
	if update.RequestTimeoutSec != 0 {
		out.RequestTimeoutSec = update.RequestTimeoutSec
	}
	if update.FirstByteTimeoutSec != 0 {
		out.FirstByteTimeoutSec = update.FirstByteTimeoutSec
	}
	if update.MaxTokens != 0 {
		out.MaxTokens = update.MaxTokens
	}
	if update.AutoTune != nil {
		v := *update.AutoTune
		out.AutoTune = &v
	}
	// R901: bool без omitempty различаем через presence (mergeProfileUpdate);
	// здесь значение только для прямых вызовов mergeModelProfile.
	if update.Pinned {
		out.Pinned = true
	}
	if update.SizeBytes != 0 {
		out.SizeBytes = update.SizeBytes
	}
	// Round 7 (2026-07-09): override-tensors (parallel arrays).
	// nil в update означает "не менять"; [] в update (явно пустой массив)
	// означает "очистить". Непустой update перезаписывает целиком.
	// Должны быть согласованы по длине, иначе — игнорируем (warning в логе).
	if update.OverrideTensors != nil || update.OverrideTensorBufts != nil {
		if len(update.OverrideTensors) == len(update.OverrideTensorBufts) {
			out.OverrideTensors = update.OverrideTensors
			out.OverrideTensorBufts = update.OverrideTensorBufts
		} else {
			logger.Get().Warnw("mergeModelProfile: override-tensors length mismatch, keeping existing",
				"tensors", len(update.OverrideTensors),
				"bufts", len(update.OverrideTensorBufts))
		}
	}
	// R119 (2026-10-15): ContextPerSeq («окно НА КЛИЕНТА») сохранялся в профиль
	// ТОЛЬКО если его никто не трогал: мерж его не знал, и PUT с
	// contextPerSeq=8192 возвращал 200, а профиль оставался без поля.
	//
	// ЖИВОЙ ДЕФЕКТ (стенд): оператор задавал «16384 суммарно, 8192 на клиента,
	// parallel=3» — cppworker поднимал ctx=16896 / per_seq=5632, то есть окно
	// ДЕЛИЛОСЬ между слотами вместо того, чтобы быть на слот. Причина ровно
	// здесь: поле терялось при сохранении профиля, и на загрузку уходил только
	// contextLength.
	//
	// Семантика как у Parallel/BatchSize: 0 = «не менять» (PATCH-like частичное
	// обновление), >0 = задать окно на слот.
	if update.ContextPerSeq != 0 {
		out.ContextPerSeq = update.ContextPerSeq
	}
	// R861 (2026-12-07): расширенные параметры llama.cpp.
	//
	// Семантика: nil в update = «не менять» (PATCH-like, как у остальных полей),
	// {} = снять все расширенные настройки (вернуть дефолты cppworker),
	// непустой объект = заменить целиком (частичное слияние полей внутри
	// advanced не делаем: оператор присылает весь набор из формы).
	//
	// Почему замена, а не мерж по полям: иначе снять ОДНУ настройку (например
	// offload_kqv) через WebUI было бы нельзя — отсутствие ключа значило бы
	// «оставить прежнее», и значение залипало бы в профиле навсегда.
	if update.Advanced != nil {
		if update.Advanced.IsZero() {
			out.Advanced = nil
		} else {
			out.Advanced = update.Advanced.Clone()
		}
	}
	if update.SlotPlan != nil {
		out.SlotPlan = update.SlotPlan.Clone()
	}
	if update.OperatorLoad != nil {
		if update.OperatorLoad.IsZero() {
			out.OperatorLoad = nil
		} else {
			out.OperatorLoad = update.OperatorLoad.Clone()
		}
	}
	return out
}

// normalizeModelProfileSlotPlanR1101 — R1101: план слотов является источником
// n_ctx/parallel/contextPerSeq. Пустые legacy-поля выводятся; явно переданные
// несовпадающие значения отвергаются, а не подменяются молча.
func normalizeModelProfileSlotPlanR1101(p *types.LlamaCppModelProfile, presence profilePresence) error {
	if p == nil || p.SlotPlan == nil {
		return nil
	}
	plan := p.SlotPlan
	if err := slotplan.Validate(plan, slotplan.Limits{MaxSlots: slotplan.MaxEngineSlots}); err != nil {
		return err
	}
	if presence.ContextLength != nil && *presence.ContextLength != 0 && *presence.ContextLength != plan.TotalCtx {
		return fmt.Errorf("slotPlan: contextLength=%d conflicts with total_ctx=%d", *presence.ContextLength, plan.TotalCtx)
	}
	if presence.Parallel != nil && *presence.Parallel != 0 && *presence.Parallel != plan.SlotCount() {
		return fmt.Errorf("slotPlan: parallel=%d conflicts with slot count=%d", *presence.Parallel, plan.SlotCount())
	}
	if presence.ContextPerSeq != nil && *presence.ContextPerSeq != 0 && *presence.ContextPerSeq != plan.MaxCtx() {
		return fmt.Errorf("slotPlan: contextPerSeq=%d conflicts with max class ctx=%d", *presence.ContextPerSeq, plan.MaxCtx())
	}
	p.ContextLength = plan.TotalCtx
	p.Parallel = plan.SlotCount()
	p.ContextPerSeq = plan.MaxCtx()
	return slotplan.ApplyToProfileR1101(p, slotplan.Limits{MaxSlots: slotplan.MaxEngineSlots})
}

// validateModelProfile — валидация профиля перед сохранением.
// Делегирует balancer.ValidateProfile (single source of truth), но также
// проверяет что contextLength задан (иначе профиль бесполезен для n_ctx).
func validateModelProfile(p types.LlamaCppModelProfile) error {
	if p.SlotPlan != nil {
		if err := slotplan.Validate(p.SlotPlan, slotplan.Limits{MaxSlots: slotplan.MaxEngineSlots}); err != nil {
			return err
		}
	}
	if p.ContextLength <= 0 && p.SlotPlan == nil {
		return fmt.Errorf("contextLength is required and must be > 0")
	}
	if p.ContextLength < 256 || (p.SlotPlan == nil && p.ContextLength > 262144) {
		return fmt.Errorf("contextLength must be in [256, 262144], got %d", p.ContextLength)
	}
	if p.BatchSize != 0 && p.BatchSize < 1 {
		return fmt.Errorf("batchSize must be >= 1, got %d", p.BatchSize)
	}
	// Audit 2026-08-17 fix: было "> -1" — блокировало numGpuLayers=-2 (AUTO).
	// Cppworker `handlers_model.go:1117` принимает gpuLayers >= -2:
	//   -2 = AUTO (балансер решает, сколько влезет в VRAM с учётом KV-cache)
	//   -1 = all layers (full GPU)
	//    0 = CPU only
	//    N>0 = N слоёв на GPU
	// Config.bundled.json использует -2 для MoE моделей (Qwen3.6-35B-A3B-UD и др.),
	// и без этого fix нельзя применить profile из config через API.
	if p.NumGPULayers < -2 {
		return fmt.Errorf("numGpuLayers must be >= -2 (-2 = AUTO, -1 = all layers), got %d", p.NumGPULayers)
	}
	if p.NumGPULayers > 200 {
		return fmt.Errorf("numGpuLayers must be <= 200, got %d", p.NumGPULayers)
	}
	// Session 16 (2026-06-27): валидация Parallel и KVCacheType.
	// Parallel ∈ [0, 8] — cppworker не поддерживает > 8 параллельных слотов.
	// KVCacheType ∈ {"", "f16", "q8_0", "q4_0"} — только эти 4 значения валидны.
	if p.SlotPlan == nil {
		if p.Parallel < 0 || p.Parallel > 8 {
			return fmt.Errorf("parallel must be in [0, 8], got %d", p.Parallel)
		}
	} else if p.Parallel != p.SlotPlan.SlotCount() {
		return fmt.Errorf("parallel=%d conflicts with slot plan count=%d", p.Parallel, p.SlotPlan.SlotCount())
	}
	// R119 (2026-10-15): окно НА КЛИЕНТА. 0 = «не задано» (считать от
	// contextLength), поэтому нижняя граница именно 0, а не 256.
	if p.SlotPlan == nil {
		if p.ContextPerSeq < 0 || p.ContextPerSeq > 262144 {
			return fmt.Errorf("contextPerSeq must be in [0, 262144], got %d", p.ContextPerSeq)
		}
	} else if p.ContextPerSeq != p.SlotPlan.MaxCtx() {
		return fmt.Errorf("contextPerSeq=%d conflicts with slot plan max ctx=%d", p.ContextPerSeq, p.SlotPlan.MaxCtx())
	}
	switch p.KVCacheType {
	case "", "f16", "q8_0", "q4_0":
		// OK
	default:
		return fmt.Errorf("kvCacheType must be one of ['', 'f16', 'q8_0', 'q4_0'], got %q", p.KVCacheType)
	}
	if !types.IsValidPlacementPolicy(p.PlacementPolicy) {
		return fmt.Errorf("placementPolicy must be one of ['auto', 'require_full_vram', 'allow_partial_offload'], got %q", p.PlacementPolicy)
	}
	// Round 7 (2026-07-09): validate override-tensors.
	// Длины должны совпадать (parallel arrays). Каждый buft должен быть
	// одним из поддерживаемых значений (CPU / CUDA<N>).
	// Пустые массивы — допустимы (= inherit default, без override).
	if len(p.OverrideTensors) != len(p.OverrideTensorBufts) {
		return fmt.Errorf("overrideTensors and overrideTensorBufts length mismatch: %d vs %d",
			len(p.OverrideTensors), len(p.OverrideTensorBufts))
	}
	for i, buft := range p.OverrideTensorBufts {
		if buft != "CPU" && !strings.HasPrefix(buft, "CUDA") {
			return fmt.Errorf("overrideTensorBufts[%d]=%q is invalid (must be 'CPU' or 'CUDA<n>')", i, buft)
		}
	}
	if err := p.RecommendedSampling.Validate(); err != nil {
		return err
	}
	if err := p.OperatorLoad.Validate(); err != nil {
		return err
	}
	return nil
}
