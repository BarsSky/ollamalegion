package balancer

import (
	"ollama-loadbalancer/pkg/logger"
)

// capacity_snapshot_r900.go — R900/R902: один снимок ёмкости для планирования.
//
// R902: источник — свежий planning-контракт воркера, а не кэшированный
// /api/models. Если воркер старый и не умеет capacity/plan, для RPC-настроенного
// бэкенда план НЕ строится по кэшу: загрузка делегируется воркеру, который на
// пути LoadModel сам обновит MemfitBudget. Для локального (RPC off) бэкенда
// допустим прежний путь.
type capacitySnapshotR900 struct {
	workerCapacity
	Source     string
	PlanID     string
	PlanBacked bool
	RPCReady   bool
	Fresh      bool
}

func (p *Proxy) capacitySnapshotR900(backendID, modelName string) (capacitySnapshotR900, bool) {
	b := p.GetBackend(backendID)
	if b == nil {
		return capacitySnapshotR900{}, false
	}
	// Явное планирование: lease=true, чтобы R900-план можно было проверить
	// при загрузке (plan_id).
	plan, ok, err := p.capacityPlanOptionalForBackendR902(backendID, modelName, true)
	if err != nil {
		if logger.Get() != nil {
			logger.Get().Warnw("R902: fresh capacity plan unavailable — R900 plan skipped",
				"backend", backendID, "model", modelName, "error", err)
		}
		// busy/stale/registry_stale: не подменяем свежий контракт кэшем.
		return capacitySnapshotR900{}, false
	}
	if ok && !plan.Fresh {
		if logger.Get() != nil {
			logger.Get().Warnw("R902: planning contract returned non-fresh snapshot — R900 plan skipped",
				"backend", backendID, "model", modelName, "source", plan.Source)
		}
		return capacitySnapshotR900{}, false
	}
	if ok {
		return capacitySnapshotR900{
			workerCapacity: plan.workerCapacity,
			Source:         "plan:" + plan.Source,
			PlanID:         plan.PlanID,
			PlanBacked:     true,
			RPCReady:       plan.RPCReady,
			Fresh:          plan.Fresh,
		}, true
	}

	// Старый воркер без capacity/plan. Смотрим, настроен ли RPC: если да —
	// решения по кэшу запрещены, R900 пропускаем (воркер сам спланирует на
	// загрузке). Если RPC выключен, локальные поля /api/models не RPC-кэш.
	if cap, capOK := p.capacityForLoad(b.Host, b.CppWorkerPort, b.CppWorkerApiToken); capOK {
		if cap.RPCEnabled && len(cap.RPCServersActive) > 0 {
			if logger.Get() != nil {
				logger.Get().Warnw("R902: old worker without capacity/plan — R900 plan skipped for RPC backend",
					"backend", backendID, "model", modelName)
			}
			return capacitySnapshotR900{}, false
		}
		return capacitySnapshotR900{workerCapacity: cap, Source: "worker-local"}, true
	}

	// Worker не ответил/старый формат — используем метрики агента, не
	// выдумываем. R787 умеет добрать RAM через /api/models, но здесь это уже
	// было первой попыткой; остаётся то, что реально известно.
	vram, vok := p.backendVramFreeMB(backendID)
	ram, rok := p.backendRamFreeMBR787(backendID)
	if !vok && !rok {
		return capacitySnapshotR900{}, false
	}
	cap := workerCapacity{}
	if vok {
		cap.AvailableVRAMMB = int64(vram)
		cap.AvailableVRAMKnown = true
	}
	if rok {
		cap.AvailableRAMMB = int64(ram)
		cap.AvailableRAMKnown = true
	}
	return capacitySnapshotR900{workerCapacity: cap, Source: "metrics"}, true
}
