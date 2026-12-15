package balancer

// hasLoadedPinnedCopyElsewhereR901 — R901: если закреплённая копия модели уже
// загружена на другом узле, загрузка на пустом узле должна идти с параметрами
// клиента (отдельная копия), а не снова с pinned-профилем. Без этого «отдельная
// копия под запрос клиента» была бы невозможна: pinned-профиль перебивал бы её.
func (p *Proxy) hasLoadedPinnedCopyElsewhereR901(modelName, excludeBackendID string) bool {
	if p == nil || modelName == "" {
		return false
	}
	if _, pinned := p.GetPinnedModelProfile(modelName); !pinned {
		return false
	}
	for _, b := range p.GetAllBackends() {
		if b.ID == excludeBackendID {
			continue
		}
		if p.IsLlamaCppModelLoaded(b.ID, modelName) {
			return true
		}
	}
	return false
}
