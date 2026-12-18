// model_request_diag_enrich.go — R910 (2026-12-18): обогащение записи
// диагностики после принятия решений (владелец, resolved-параметры, решение).
package balancer

import (
	"context"
	"encoding/json"
)

// updateModelRequestDiagR910Ctx — мутировать ingress-запись запроса и
// синхронно обновить её копию в кольце. Нужно, чтобы поля владельца/решения
// были видны и при LB_REQUEST_TRACE=off (финиш тогда не вызывается).
func updateModelRequestDiagR910Ctx(ctx context.Context, fn func(*ModelRequestDiagR910)) {
	h := modelRequestDiagHolderFromContextR910(ctx)
	if h == nil || fn == nil {
		return
	}
	h.mu.Lock()
	if h.d == nil {
		h.mu.Unlock()
		return
	}
	fn(h.d)
	cp := *h.d
	h.mu.Unlock()
	updateModelRequestDiagR910(&cp)
}

// setModelRequestDiagDecisionR910 — записать машинночитаемое решение хода
// (owner_shape_reload, owner_window_new_copy_loading, preflight_reload, …).
func setModelRequestDiagDecisionR910(ctx context.Context, decision string) {
	if decision == "" {
		return
	}
	updateModelRequestDiagR910Ctx(ctx, func(d *ModelRequestDiagR910) {
		d.Decision = decision
	})
}

func ownershipDiagMapR910(rec modelOwnershipR910) map[string]interface{} {
	raw, err := json.Marshal(rec)
	if err != nil {
		return nil
	}
	var out map[string]interface{}
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out
}

// decorateModelRequestDiagR910 — после выбора backend и ensure-загрузки
// положить в диагностику владельца копии, origin загрузки и финальные
// resolved-параметры с источниками. Если provenance ещё нет (ручная/старая
// загрузка), падаем на request spec — он всё равно полезнее пустоты.
func (p *Proxy) decorateModelRequestDiagR910(
	ctx context.Context, backendID, modelName string, spec *ResolvedLoadSpec,
) {
	if p == nil || ctx == nil {
		return
	}
	var ownerMap map[string]interface{}
	if owner, ok := p.ModelOwnershipR910(backendID, modelName); ok {
		ownerMap = ownershipDiagMapR910(owner)
	}
	prov := p.LoadProvenanceJSON(backendID, modelName)
	resolved := map[string]interface{}{}
	resolvedFrom := map[string]string{}
	if len(prov) > 0 {
		for k, raw := range prov {
			entry, _ := raw.(map[string]interface{})
			if entry == nil {
				continue
			}
			resolved[k] = entry["value"]
			if src, ok := entry["source"].(string); ok && src != "" {
				resolvedFrom[k] = src
			}
		}
	} else if spec != nil {
		resolved = trackedLoadParams(spec.Request)
		if spec.Request.LoadSources != nil {
			for k, v := range spec.Request.LoadSources {
				resolvedFrom[k] = v
			}
		}
	}
	origin := ""
	if spec != nil {
		origin = spec.Origin
	}
	updateModelRequestDiagR910Ctx(ctx, func(d *ModelRequestDiagR910) {
		if ownerMap != nil {
			d.Owner = ownerMap
		}
		if origin != "" {
			d.LoadOrigin = origin
		}
		if len(resolved) > 0 {
			d.Resolved = resolved
		}
		if len(resolvedFrom) > 0 {
			d.ResolvedFrom = resolvedFrom
		}
	})
}

func preflightDecisionNameR910(d PreflightDecision) string {
	switch d {
	case PreflightNoOp:
		return "preflight_noop"
	case PreflightReject:
		return "preflight_reject"
	case PreflightReload:
		return "preflight_reload"
	case PreflightAsyncReload:
		return "preflight_async_reload"
	default:
		return ""
	}
}

// setModelRequestDiagOwnerR910 — точечно записать владельца (для путей, где
// enrich по spec не вызывался).
func setModelRequestDiagOwnerR910(ctx context.Context, rec modelOwnershipR910) {
	if ctx == nil {
		return
	}
	if m := ownershipDiagMapR910(rec); m != nil {
		updateModelRequestDiagR910Ctx(ctx, func(d *ModelRequestDiagR910) {
			d.Owner = m
		})
	}
}
