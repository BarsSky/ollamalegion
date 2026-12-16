// gpu_layers_pin_notice.go — R906: предупреждение при загрузке новой модели,
// если уже загружена модель с жёстко зафиксированными GPU-слоями.
//
// ЗАЧЕМ. R906 разрешает автоматике менять GPU-слои только у моделей без
// пользовательской фиксации. Но оператор, загружая вторую модель, может не
// помнить, что первая закреплена на конкретном числе слоёв и её VRAM-бюджет
// нельзя перераспределять. Предупреждение в логе и в колокольчике WebUI
// объясняет, почему автоматика не трогает эту модель.
package balancer

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// fixedGPULayersLoadedR906 возвращает загруженные модели (кроме target) с
// жёстко заданным numGpuLayers в профиле. Источник фиксации — профиль модели:
// явный положительный слой, -1 («все слои») или Pinned-профиль. Значение -2
// (AUTO) и 0 («не задано») фиксацией не считаются.
func (p *Proxy) fixedGPULayersLoadedR906(target string) []string {
	if p == nil {
		return nil
	}
	snapshot := p.ModelProfilesSnapshot()
	if len(snapshot) == 0 {
		return nil
	}
	out := make([]string, 0, len(snapshot))
	for name, prof := range snapshot {
		if !prof.HasFixedGPULayers() || modelNameMatches(name, target) {
			continue
		}
		if !p.modelLoadedSomewhereR493(name, nil) {
			continue
		}
		out = append(out, fmt.Sprintf("%s (numGpuLayers=%d)", name, prof.NumGPULayers))
	}
	sort.Strings(out)
	return out
}

// warnPinnedGPULayersOnLoadR906 напоминает при загрузке новой модели о
// загруженных моделях с фиксированными GPU-слоями. Событие дедуплицируется по
// (backend, загружаемая модель, набор зафиксированных моделей), чтобы повторные
// попытки загрузки не засыпали колокольчик.
func (p *Proxy) warnPinnedGPULayersOnLoadR906(backendID, target string) {
	if p == nil {
		return
	}
	fixed := p.fixedGPULayersLoadedR906(target)
	if len(fixed) == 0 {
		return
	}
	signature := strings.Join(fixed, ", ")
	dedupKey := "gpu-layers-pinned|" + backendID + "|" + target
	p.loadFailureMu.Lock()
	if p.loadFailureSeen == nil {
		p.loadFailureSeen = make(map[string]string)
	}
	if p.loadFailureSeen[dedupKey] == signature {
		p.loadFailureMu.Unlock()
		return
	}
	p.loadFailureSeen[dedupKey] = signature
	p.loadFailureMu.Unlock()

	message := fmt.Sprintf("Загрузка %s: у загруженной модели %s жёстко зафиксированы GPU-слои; автоматика не будет их менять. "+
		"Изменить раскладку можно только вручную в профиле модели.", target, signature)
	if logger.Get() != nil {
		logger.Get().Warnw("R906: при загрузке новой модели есть модель с фиксированными GPU-слоями",
			"backend", backendID, "loading", target, "fixed_models", fixed)
	}
	if p.eventBus != nil {
		p.eventBus.Publish(types.Event{
			Type:      types.EventNotification,
			Timestamp: time.Now(),
			BackendID: backendID,
			Model:     target,
			Severity:  types.SeverityWarning,
			Source:    "load",
			Message:   message,
			Data: map[string]interface{}{
				"event_kind":   "gpu_layers_pinned",
				"loading":      target,
				"fixed_models": fixed,
			},
		})
	}
}
