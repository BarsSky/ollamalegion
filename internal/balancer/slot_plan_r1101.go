package balancer

import (
	"net/http"

	"ollama-loadbalancer/pkg/types"
)

// SlotClassHeaderR1101 — явный выбор класса слота. Балансер не меняет план и
// не выводит класс из имени клиента/текста: он только переносит явный
// операторский/клиентский заголовок до воркера.
const SlotClassHeaderR1101 = "X-OllamaLegion-Slot-Class"

// copySlotClassHeaderR1101 — перенести заголовок на upstream-запрос. Нужно для
// путей, которые собирают upstream-запрос вручную и не копируют все заголовки.
func copySlotClassHeaderR1101(dst, src *http.Request) {
	if dst == nil || src == nil {
		return
	}
	if v := src.Header.Get(SlotClassHeaderR1101); v != "" {
		dst.Header.Set(SlotClassHeaderR1101, v)
	}
}

// applySlotPlanToLoadPayloadR1101 — план слотов в теле load/reload/warmup.
// План важнее legacy contextSize/contextPerSeq/parallel, поэтому поля приводятся
// к нему, а старый contextPerSeq убирается (иначе worker увидит конфликт).
func applySlotPlanToLoadPayloadR1101(payload map[string]interface{}, plan *types.SlotPlan) {
	if payload == nil || plan == nil {
		return
	}
	payload["slotPlan"] = plan.Clone()
	payload["contextSize"] = plan.TotalCtx
	payload["parallel"] = plan.SlotCount()
	delete(payload, "contextPerSeq")
}
