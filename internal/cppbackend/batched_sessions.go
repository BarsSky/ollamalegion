package cppbackend

// fillModelInfoBatchedSessionsR1218 exposes scheduler progress without holding
// modelInstance.mu. ModelInfo already carries SlotClasses; these statuses let
// an operator distinguish "registered but silent", "prefill in progress" and
// "decode advancing" for a long request.
func fillModelInfoBatchedSessionsR1218(inst *modelInstance, info *ModelInfo) {
	if inst == nil || info == nil || inst.batchedScheduler == nil {
		return
	}
	info.BatchedSessions = inst.batchedScheduler.SessionStatusesR1218()
}
