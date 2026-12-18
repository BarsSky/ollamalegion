// capacity_refusals.go — R910 (2026-12-18): структурированные блокирующие
// параметры в отказах ёмкости.
//
// Живой запрос оператора: «мало места» должно отвечать не только числом
// свободной VRAM, но и тем, какой параметр мешает, что есть у бэкенда и какое
// значение предпочтительно (например, num_ctx не больше окна готовой копии).
// Здесь — единый преобразователь из уже существующих backend_rejections/окна.
package balancer

import "fmt"

// blockingParamR910 — одна строка блокировки. Requested/Available/Preferred
// намеренно interface{}: у окна это токены, у VRAM/диска — мегабайты, у слотов
// — число активных запросов.
type blockingParamR910 struct {
	Param     string      `json:"param"`
	Requested interface{} `json:"requested,omitempty"`
	Available interface{} `json:"available,omitempty"`
	Preferred interface{} `json:"preferred,omitempty"`
	BackendID string      `json:"backend_id,omitempty"`
	Reason    string      `json:"reason,omitempty"`
}

// blockingParamsFromRejectionsR910 — что именно мешает поставить запрос в
// очередь к каждому бэкенду. Строится из тех же numbers, что и уведомления,
// поэтому текст и структура не могут разойтись.
func blockingParamsFromRejectionsR910(list []backendRejectionR460) []blockingParamR910 {
	out := make([]blockingParamR910, 0, len(list))
	for _, r := range list {
		n := r.Numbers
		if n == nil {
			out = append(out, blockingParamR910{
				Param: "backend_capacity", BackendID: r.BackendID,
				Reason: r.Reason, Preferred: "wait for a suitable backend/copy",
			})
			continue
		}
		added := false
		if n.WindowNeed > 0 || n.WindowHave > 0 {
			var preferred interface{}
			if n.WindowHave > 0 {
				preferred = n.WindowHave
			}
			out = append(out, blockingParamR910{
				Param: "num_ctx", Requested: n.WindowNeed, Available: n.WindowHave,
				Preferred: preferred, BackendID: r.BackendID, Reason: r.Reason,
			})
			added = true
		}
		if n.NeedMB > 0 || n.FreeMB > 0 || n.MinFreeMB > 0 {
			param := "vram_free_mb"
			if r.Reason == rejectDiskLowR460 {
				param = "disk_free_mb"
			} else if r.Reason == rejectRAMCriticalR460 {
				param = "ram_free_mb"
			}
			requested := n.NeedMB
			if requested == 0 {
				requested = n.MinFreeMB
			}
			out = append(out, blockingParamR910{
				Param: param, Requested: requested, Available: n.FreeMB,
				Preferred: requested, BackendID: r.BackendID, Reason: r.Reason,
			})
			added = true
		}
		if n.SlotsMax > 0 {
			out = append(out, blockingParamR910{
				Param: "active_queries", Requested: n.SlotsActive, Available: n.SlotsMax,
				Preferred: 0, BackendID: r.BackendID, Reason: r.Reason,
			})
			added = true
		}
		if !added {
			out = append(out, blockingParamR910{
				Param: "backend_capacity", BackendID: r.BackendID, Reason: r.Reason,
				Preferred: "wait for the backend to become available",
			})
		}
	}
	return out
}

// windowBlockingParamR910 — одна строка для отказов самого окна (preflight 413,
// context-growth 503). needed — сколько токенов просит запрос, loaded — окно
// слота сейчас; preferred — значение, с которым готовую копию можно
// использовать без reload.
func windowBlockingParamR910(needed, loaded, preferred int) blockingParamR910 {
	if preferred <= 0 && loaded > 0 {
		preferred = loaded
	}
	return blockingParamR910{
		Param: "num_ctx", Requested: needed, Available: loaded, Preferred: preferred,
		Reason: "window_too_small",
	}
}

// blockingSummaryR910 — короткая фраза для логов/подсказок.
func blockingSummaryR910(list []blockingParamR910) string {
	if len(list) == 0 {
		return ""
	}
	first := list[0]
	return fmt.Sprintf("%s: requested=%v available=%v preferred=%v",
		first.Param, first.Requested, first.Available, first.Preferred)
}
