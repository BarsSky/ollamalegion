package balancer

import (
	"net/http"

	"ollama-loadbalancer/internal/cppbackend"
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

// manualSlotPlanR1101 — действующий ручной план слотов для копии/модели:
// сначала факт загруженной копии, затем профиль модели, затем default-профиль.
// Нужен guard'ам авто-роста/AutoTune: он не даёт эвристике переписать
// операторский план (в том числе single-slot) к равному окну или 1M.
func (p *Proxy) manualSlotPlanR1101(backendID, modelName string) *types.SlotPlan {
	if p == nil || modelName == "" {
		return nil
	}
	if p.metricsMgr != nil && backendID != "" {
		if lm, ok := p.metricsMgr.SnapshotLlamaCppMetrics(backendID); ok && lm != nil {
			for _, m := range lm.LoadedModels {
				if modelNameMatches(m.Name, modelName) && m.SlotPlan != nil {
					return m.SlotPlan.Clone()
				}
			}
		}
	}
	if prof, ok := p.GetModelProfile(modelName); ok && prof.SlotPlan != nil {
		return prof.SlotPlan.Clone()
	}
	if dp, ok := p.GetDefaultModelProfile(); ok && dp.SlotPlan != nil {
		return dp.SlotPlan.Clone()
	}
	return nil
}

// SlotPlanKVPreviewR1111 — точный KV-preview по классам плана: каждый слот
// получает свой ctx, SWA-слои насыщаются своим окном, q8_0/f16 считаются той
// же memfit-формулой, что и загрузка. Нужен API/WebUI, чтобы не подменять
// расчёт «процентом» и не терять per-class окна.
type SlotPlanKVPreviewR1111 struct {
	F16Bytes   int64   `json:"f16Bytes"`
	F16MiB     float64 `json:"f16MiB"`
	Q8_0Bytes  int64   `json:"q8_0Bytes"`
	Q8_0MiB    float64 `json:"q8_0MiB"`
	Exact      bool    `json:"exact"`
	Available  bool    `json:"available"`
	TotalSlots int     `json:"totalSlots"`
	TotalCtx   int     `json:"totalCtx"`
}

func slotPlanKVBytesR1111(kp cppbackend.KVPlan, plan *types.SlotPlan) (f16, q8 int64) {
	if plan == nil {
		return 0, 0
	}
	for _, cl := range plan.Classes {
		if cl.Count <= 0 || cl.Ctx <= 0 {
			continue
		}
		f16 += int64(cl.Count) * kp.KVBytesAtCtx("f16", cl.Ctx)
		q8 += int64(cl.Count) * kp.KVBytesAtCtx("q8_0", cl.Ctx)
	}
	return f16, q8
}

func (p *Proxy) SlotPlanKVPreviewR1111(modelName string, plan *types.SlotPlan) (SlotPlanKVPreviewR1111, bool) {
	out := SlotPlanKVPreviewR1111{Available: false}
	if p == nil || modelName == "" || plan == nil {
		return out, false
	}
	if p.modelCatalog == nil {
		return out, false
	}
	kp, ok := p.modelCatalog.kvPlanForModelR900Eligible(modelName, p.disabledBackendIDsForGlobal())
	if !ok || kp.KVLayers() <= 0 {
		return out, false
	}
	f16, q8 := slotPlanKVBytesR1111(kp, plan)
	if f16 <= 0 || q8 <= 0 {
		return out, false
	}
	const mib = 1024 * 1024
	out = SlotPlanKVPreviewR1111{
		F16Bytes: f16, F16MiB: float64(f16) / mib,
		Q8_0Bytes: q8, Q8_0MiB: float64(q8) / mib,
		Exact: kp.Exact, Available: true,
		TotalSlots: plan.SlotCount(), TotalCtx: plan.TotalCtx,
	}
	return out, true
}
