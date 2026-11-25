// autotune_journal_hooks.go — R762: заполнение журнала из решений AutoTune.
//
// Отдельный файл, потому что это ПЕРЕВОД решения в машинную запись: если бы запись
// собиралась в месте решения, любая правка формулы незаметно меняла бы и журнал, и
// статистику. Здесь только чтение готовых структур.
package balancer

import (
	"ollama-loadbalancer/pkg/types"
)

// recordAutoTuneJournalFromPlanR762 — запись по построенному (или отклонённому)
// плану.
//
// Порядок важен: proposed_* берутся из ПЛАНА, current_* — из фактического
// состояния модели. Если план не меняет окно, proposed_n_ctx остаётся нулём —
// и статистика честно видит «окно не предлагалось», а не «предложено то же».
func recordAutoTuneJournalFromPlanR762(current types.LlamaCppModel, plan *AutoTuneReloadPlan,
	event, reason, detail string) {
	entry := AutoTuneJournalEntryR762{
		Model:            current.Name,
		Event:            event,
		Reason:           reason,
		Detail:           detail,
		Mode:             autoTuneApplyModeR444(),
		NLayers:          current.NLayers,
		KVSlots:          current.KVGlobalLayers + current.KVSWALayers,
		CurrentNCtx:      current.ContextLength,
		CurrentGPULayers: current.NumGPULayers,
		CurrentKVType:    current.KvCacheType,
	}
	if plan != nil {
		entry.ProposedNCtx = plan.ContextSize
		entry.ProposedGPULayers = plan.NumGPULayers
		entry.ProposedKVType = plan.KVCacheType
	}
	RecordAutoTuneJournalR762(entry)
}

// recordAutoTuneJournalFromModelR762 — запись без плана (анализ не нашёл проблем).
func recordAutoTuneJournalFromModelR762(current types.LlamaCppModel, event, reason, detail string,
	analysis *AutoTuneAnalysis) {
	entry := AutoTuneJournalEntryR762{
		Model:            current.Name,
		Event:            event,
		Reason:           reason,
		Detail:           detail,
		Mode:             autoTuneApplyModeR444(),
		NLayers:          current.NLayers,
		KVSlots:          current.KVGlobalLayers + current.KVSWALayers,
		CurrentNCtx:      current.ContextLength,
		CurrentGPULayers: current.NumGPULayers,
		CurrentKVType:    current.KvCacheType,
	}
	if analysis != nil && analysis.ModelName != "" && entry.Model == "" {
		entry.Model = analysis.ModelName
	}
	RecordAutoTuneJournalR762(entry)
}

// recordAutoTuneApplyResultR762 — итог применения плана.
//
// Пишется ОТДЕЛЬНОЙ записью, а не обновлением предыдущей: журнал — история, а не
// состояние. Так видно и «план построили», и «применили/не применили».
func recordAutoTuneApplyResultR762(model string, ok bool, detail string) {
	event := AutoTuneEventApplyR762
	reason := AutoTuneReasonApplyModeR762
	if !ok {
		event = AutoTuneEventApplyFailedR762
		reason = "apply_error"
	}
	RecordAutoTuneJournalR762(AutoTuneJournalEntryR762{
		Model:  model,
		Event:  event,
		Reason: reason,
		Detail: detail,
		Mode:   autoTuneApplyModeR444(),
	})
}
