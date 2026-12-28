package cppbackend

// R1154: helper-status/acceptance for /api/models. The C helper keeps atomic
// counters; reading them must not take inst.mu, otherwise /api/models would
// block behind an active long generation.
func fillModelInfoMTPStatsR1154(inst *modelInstance, info *ModelInfo) {
	if inst == nil || inst.handle == nil || info == nil {
		return
	}
	st, err := inst.handle.GetMTPStats()
	if err != nil {
		return
	}
	if st.Active || st.Requests > 0 {
		info.MTPStats = &st
	}
}
