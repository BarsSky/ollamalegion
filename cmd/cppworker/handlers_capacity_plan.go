package main

import (
	"errors"
	"net/http"
	"os"
	"time"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/internal/memfit"
	"ollama-loadbalancer/pkg/types"
)

// R902: POST /api/v1/cppworker/capacity/plan — свежий planning-контракт.
//
// /api/models остаётся справочным и не ходит в RPC. Этот endpoint вызывается
// только под явным намерением загрузки: он собирает свежий RPC-снимок, при
// занятости/неполноте возвращает 409 busy/stale (без last-known), а при успехе
// — доказательство происхождения и одноразовый plan_id. Балансер больше не
// принимает решения о загрузке по кэшированным полям /api/models.
type capacityPlanRequestR902 struct {
	Model string `json:"model,omitempty"`
	// Lease=false — предпроверка (fit/reclaim), которой нужен свежий ответ, но
	// не одноразовый токен для последующей загрузки. По умолчанию true.
	Lease *bool `json:"lease,omitempty"`
	// AllowLastKnown разрешён только вспомогательному reclaim: при занятой
	// раскладке он может взять last-known, чтобы выгрузить idle-копии. Ответ
	// будет явно Fresh=false; R900/loadFit/lease=true его не принимают.
	AllowLastKnown *bool `json:"allow_last_known,omitempty"`
}

func handleCapacityPlanR902(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	var req capacityPlanRequestR902
	if err := types.DecodeJSONRequest(r.Body, types.MaxRequestBodyBytes, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	lease := true
	if req.Lease != nil {
		lease = *req.Lease
	}
	allowLastKnown := false
	if req.AllowLastKnown != nil {
		allowLastKnown = *req.AllowLastKnown
	}
	var ev cppbackend.CapacityPlanEvidenceR902
	var err error
	if allowLastKnown && !lease {
		ev, err = backend.BuildReclaimCapacityPlanR902(req.Model)
	} else {
		ev, err = backend.BuildCapacityPlanR902(req.Model, lease)
	}
	if err != nil {
		var ce *cppbackend.CapacityPlanErrorR902
		if errors.As(err, &ce) {
			writeCapacityPlanErrorR902(w, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	layout := ev.Layout
	budget := ev.Budget

	// Минимальный список моделей нужен R900/reclaim: состояние, размер VRAM и
	// active_queries (неизвестная занятость = не вытесняем).
	models := make([]map[string]interface{}, 0)
	for _, m := range backend.ListModels() {
		size := m.SizeBytes
		if size == 0 && m.Path != "" {
			if fi, statErr := os.Stat(m.Path); statErr == nil {
				size = uint64(fi.Size())
			}
		}
		vram := estimateVRAMSizeForModel(&m, size)
		models = append(models, map[string]interface{}{
			"name":           m.Name,
			"state":          string(m.State),
			"size_vram":      vram,
			"vram_usage":     vram,
			"active_queries": m.ActiveQueries,
		})
	}

	// R1115 A+: тот же worker-visible бюджет, что и в /api/models, чтобы
	// planning-контракт не показывал сырой MemAvailable без cgroup.
	eff := budget.RAMAvail
	if budget.RAMLimitKnown && budget.RAMLimit < eff {
		eff = budget.RAMLimit
	}
	resp := map[string]interface{}{
		"plan_id":                       ev.PlanID,
		"fresh":                         ev.Fresh,
		"capacity_source":               ev.Source,
		"snapshot_age_sec":              ev.SnapshotAgeSec,
		"snapshot_seq":                  ev.SnapshotSeq,
		"capacity_epoch":                ev.CapacityEpoch,
		"rpc_registry_stale":            ev.RegistryStale,
		"rpc_registry_expected_devices": ev.RegistryExpected,
		"rpc_registry_actual_devices":   ev.RegistryActual,
		"device_classification":         ev.DeviceClassification,
		"rpc_ready":                     ev.RPCReady,
		// R1138: версия/протокол RPC исключают узлы независимо от MoE/MTP.
		// Пустая карта = исключённых нет; reason остаётся в /api/models и логах.
		"rpc_servers":  ev.RPCServers,
		"rpc_excluded": ev.RPCExcluded,
		"models":       models,

		// Те же поля ёмкости, что читает балансер из /api/models, но с этой
		// ручки они принадлежат одному свежему снимку.
		"rpc_enabled":          layout.RPCEnabled,
		"rpc_servers_active":   layout.Servers,
		"available_vram_mb":    budget.VRAMFree.MiB(),
		"total_vram_mb":        budget.VRAMTotal.MiB(),
		"available_ram_mb":     budget.RAMAvail.MiB(),
		"ram_local_avail_mb":   budget.RAMAvail.MiB(),
		"total_ram_mb":         budget.RAMTotal.MiB(),
		"ram_local_total_mb":   budget.RAMTotal.MiB(),
		"vram_layout_free_mb":  layout.LayoutFree >> 20,
		"vram_layout_total_mb": layout.LayoutTotal >> 20,
		"vram_local_free_mb":   layout.LocalFree >> 20,
		"vram_local_total_mb":  layout.LocalTotal >> 20,
		"vram_remote_free_mb":  layout.RemoteFree >> 20,
		"vram_remote_total_mb": layout.RemoteTotal >> 20,
		"vram_remote_nodes":    layout.Nodes,
		"ram_remote_free_mb":   layout.RemoteRAMFree >> 20,
		"ram_remote_total_mb":  layout.RemoteRAMTotal >> 20,
		"ram_remote_nodes":     layout.RemoteRAMNodes,
		"ram_remote_known":     budget.RemoteRAMKnown,
		"vram_remote_source":   layout.RemoteSource,
		"vram_known":           budget.VRAMKnown,
		// R1115 A+: effective/usable RAM и swap отдельно от сырого available.
		"ram_effective_avail_mb":   eff.MiB(),
		"ram_usable_mb":            budget.UsableRAM(memfit.DefaultPolicy()).MiB(),
		"ram_limit_mb":             budget.RAMLimit.MiB(),
		"ram_limit_known":          budget.RAMLimitKnown,
		"ram_cgroup_current_known": budget.RAMLimitCurrentKnown,
		"ram_source":               budget.Source,
		"ram_swap_total_mb":        budget.RAMSwapTotal.MiB(),
		"ram_swap_free_mb":         budget.RAMSwapFree.MiB(),
		"ram_swap_known":           budget.RAMSwapKnown,
	}
	if !ev.ExpiresAt.IsZero() {
		resp["expires_at"] = ev.ExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	writeJSON(w, http.StatusOK, resp)
}
