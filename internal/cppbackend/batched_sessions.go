package cppbackend

// fillModelInfoBatchedSessionsR1218 exposes scheduler progress without holding
// modelInstance.mu. ModelInfo already carries SlotClasses; these statuses let
// an operator distinguish "registered but silent", "prefill in progress" and
// "decode advancing" for a long request.
func fillModelInfoBatchedSessionsR1218(inst *modelInstance, info *ModelInfo) {
	// R1254: во время unloading запись остаётся в реестре (/api/models
	// показывает state=unloading), но scheduler/handle уже снимаются —
	// не читаем их из lock-free снимка.
	if inst == nil || inst.unloading.Load() || info == nil || inst.batchedScheduler == nil {
		return
	}
	info.BatchedSessions = inst.batchedScheduler.SessionStatusesR1218()
}
