// image_tool_status.go — R773 (2026-11-26): «работает ли инструмент
// generate_image сейчас и был бы он объявлен вот этому запросу».
//
// ЗАЧЕМ. Владелец проекта: «отдельно стоит проверить, работает ли инструмент по
// умолчанию в балансере … если imageworker поднят и у него есть доступные модели
// … сейчас же стоит ещё раз оценить, как будет работать бэкенд cppworker, когда
// ему предоставят инструмент, и получится ли отдать клиенту картинку в ответ».
//
// РАЗБОР АРХИВА (2026-11-26) показал, что вопрос «работает или нет» нельзя
// решить по логам: в окне не было ни одного `/v1/chat/completions`, а
// `LB_IMAGE_TOOL_INJECT` не задан (действует `auto`) — инструмент закономерно не
// объявлялся, и отличить «не объявлен по политике» от «объявлен, но не
// исполнился» было нечем. Теперь есть один запрос, который отвечает на это
// числами и причиной.
//
// ЭНДПОИНТ: GET /api/v1/image/tool/status?hasTools=1
// (hasTools — сколько tools[] прислал бы клиент; 0 — «клиент без инструментов»).
package balancer

import (
	"context"
	"ollama-loadbalancer/pkg/types"
)

// ImageToolStatusR773 — состояние инструмента для диагностики.
//
// Ничего не меняет и не генерирует: только читает действующие настройки и гейт.
func (p *Proxy) ImageToolStatusR773(ctx context.Context, clientTools int) map[string]interface{} {
	out := map[string]interface{}{
		"clientTools": clientTools,
		"mode": map[string]string{
			"enableEnv": "LB_IMAGE_TOOL",
			"injectEnv": imageToolEnvInject,
			"allowEnv":  imageToolEnvAllowLoad,
			"surface":   "/v1/chat/completions (на /api/chat инструмент не объявляется)",
		},
	}
	if p == nil {
		out["enabled"] = false
		out["gate"] = map[string]interface{}{"ready": false, "reason": imageToolSkipDisabled}
		out["wouldInject"] = false
		return out
	}
	cfg := p.imageToolSettings()
	out["enabled"] = cfg.Enabled
	out["allowLoad"] = cfg.AllowLoad
	out["maxCalls"] = cfg.MaxCalls
	out["injectMode"] = "always"
	switch {
	case cfg.InjectOff:
		out["injectMode"] = "off"
	case cfg.InjectAuto:
		out["injectMode"] = "auto"
	}
	// Живой гейт: здоровый image-бэкенд и модель, которую можно генерать.
	target, reason := p.imageToolDecision(ctx)
	gate := map[string]interface{}{"ready": target != nil}
	if reason != "" {
		gate["reason"] = reason
	}
	if target != nil && target.Model != "" {
		gate["model"] = target.Model
	}
	// Сколько image_cpp слушает балансер — чтобы «нет бэкенда» не путали с
	// «бэкенд есть, но unhealthy».
	if img := p.filterBackendsByType(types.BackendTypeImage); img != nil {
		gate["imageBackends"] = len(img)
	}
	out["gate"] = gate
	would := target != nil && imageToolShouldInject(cfg, clientTools)
	out["wouldInject"] = would
	if !would {
		skip := reason
		switch {
		case target == nil:
			// причина уже в gate.reason
		case cfg.InjectOff:
			skip = imageToolSkipInjectOff
		case cfg.InjectAuto && clientTools == 0:
			skip = imageToolSkipNoClientTools
		}
		if skip == "" {
			skip = "unknown"
		}
		out["skip"] = skip
	}
	return out
}
