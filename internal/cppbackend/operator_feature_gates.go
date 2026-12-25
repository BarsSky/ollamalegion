// operator_feature_gates.go — R1134: перенос API-значений feature gates в
// бэкенд. PUT /config/update меняет currentConfig (пакет cppworker), а загрузка
// читает b.cfg. Без этого сеттера MoE/MTP-гейты «применялись» бы только в
// ответе API, а загрузка продолжала бы использовать старое значение.
package cppbackend

// SetOperatorFeatureGates обновляет operator-only гейты для следующих
// загрузок/перезагрузок. Уже загруженная модель не перезагружается: гейты
// влияют на capability и применение operatorLoad при следующем load.
func (b *Backend) SetOperatorFeatureGates(enableMoECache, enableNCPUMoe, enableMTP, shadow bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.cfg.EnableMoECache = enableMoECache
	b.cfg.EnableNCPUMoe = enableNCPUMoe
	b.cfg.EnableMTP = enableMTP
	b.cfg.OperatorLoadShadow = shadow
	b.mu.Unlock()
}
