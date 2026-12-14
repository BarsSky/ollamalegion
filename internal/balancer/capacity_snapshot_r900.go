package balancer

// capacity_snapshot_r900.go — R900: один снимок ёмкости для планирования.
//
// До этого авто-загрузка брала свежий /api/models через capacityForLoad, а
// R787 отдельно читал System.MemoryFree из метрик агента и мог ходить в
// /api/models ещё раз. Один и тот же узел в одном решении видел разные RAM.
// Снимок ниже — единая точка: worker capacity → метрики агента → unknown.
// source пишется в лог плана, чтобы было видно, откуда числа.

type capacitySnapshotR900 struct {
	workerCapacity
	Source string
}

func (p *Proxy) capacitySnapshotR900(backendID string) (capacitySnapshotR900, bool) {
	b := p.GetBackend(backendID)
	if b == nil {
		return capacitySnapshotR900{}, false
	}
	if cap, ok := p.capacityForLoad(b.Host, b.CppWorkerPort, b.CppWorkerApiToken); ok {
		return capacitySnapshotR900{workerCapacity: cap, Source: "worker"}, true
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
