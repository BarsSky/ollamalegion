// Package backendpotential — R908 (2026-12-16): приблизительная оценка
// локального аппаратного потенциала бэкенда.
//
// Пакет намеренно не импортирует balancer: это чистая функция от снимка
// метрик. Так её можно использовать и в состоянии кластера, и в API, и в
// будущем планировщике, не протягивая туда зависимости балансировщика.
//
// Формула v2 — ПРЕДВАРИТЕЛЬНАЯ. Она нужна, чтобы оператор увидел уровень
// бэкенда и сравнил узлы, а не чтобы принимать по ней решения о загрузке.
// Подробный разбор входов, ограничений и плана калибровки — в
// docs/architecture/backend-potential.ru.md.
package backendpotential

import (
	"math"

	"ollama-loadbalancer/pkg/types"
)

const (
	// Version входит в ответ API. Меняйте её при изменении формулы или
	// семантики компонентов: старые и новые значения нельзя сравнивать молча.
	Version = "v2-provisional"

	// MaxScore — сумма весов всех компонентов.
	MaxScore = 100.0

	// Веса компонентов. Вместе дают 100 баллов.
	VRAMMaxPoints        = 40.0
	RAMMaxPoints         = 15.0
	MemorySpeedMaxPoints = 20.0
	GPUComputeMaxPoints  = 15.0
	CPUMaxPoints         = 10.0

	// Шкалы нормализации. Значения ниже low дают 0 баллов, выше high —
	// максимум. Шкалы подобраны под типовой парк узлов (8–48 GiB VRAM,
	// 32–256 GiB RAM, 448–2000 ГБ/с памяти) и НЕ являются физическими
	// пределами оборудования.
	vramLowGiB     = 4.0
	vramHighGiB    = 64.0
	ramLowGiB      = 8.0
	ramHighGiB     = 256.0
	memLowGBs      = 100.0
	memHighGBs     = 2000.0
	clockLowMHz    = 700.0
	clockHighMHz   = 1800.0
	cpuLowThreads  = 4.0
	cpuHighThreads = 128.0

	// gpuReferenceCores — опорное число ядер для перевода core*clock в
	// «эффективную частоту». Выбрано под типовой парк 8–24 GiB; это
	// предварительная шкала v2, а не физическая константа. При cores=0
	// используется физическая частота (совместимость со старыми агентами).
	gpuReferenceCores = 6144.0
)

// Level thresholds. Это границы буквенных уровней для Score; они не меняют
// Score и не используются в маршрутизации в v1.
const (
	LevelSMin = 80.0
	LevelAMin = 55.0
	LevelBMin = 40.0
	LevelCMin = 25.0
)

// Evaluate строит оценку потенциала по снимку метрик.
//
// Важно: оценка локальная. LlamaCpp-поля (в том числе доступная через RPC
// память доноров) здесь не читаются. Для не-агентских снимков, где есть
// только пул воркера, VRAM-компонент может быть неизвестен — это честнее,
// чем приписать мастеру память донора.
func Evaluate(m types.BackendMetrics) types.BackendPotential {
	pot := types.BackendPotential{
		Version:     Version,
		Provisional: true,
		Components:  make([]types.BackendPotentialComponent, 0, 5),
	}

	gpuCount := m.GPU.Count
	if gpuCount <= 0 {
		gpuCount = len(m.GPU.UUIDs)
	}
	if gpuCount <= 0 && (m.GPU.MemoryTotal > 0 || m.GPU.Model != "") {
		gpuCount = 1
	}

	// Наличие GPU-данных. HasAgent — признак того, что снимок вообще пришёл
	// от агента: CPU-only узел тогда честно получает известный ноль VRAM, а
	// не «неизвестно». Без агента и без GPU-полей компонент не оцениваем.
	gpuPresent := m.GPU.MemoryTotal > 0 || m.GPU.Count > 0 ||
		m.GPU.Model != "" || len(m.GPU.UUIDs) > 0
	vramKnown := gpuPresent || m.HasAgent

	var components []types.BackendPotentialComponent
	knownWeight := 0.0

	vramGiB := float64(m.GPU.MemoryTotal) / 1024.0
	vramPoints := logPoints(vramGiB, vramLowGiB, vramHighGiB, VRAMMaxPoints)
	components = append(components, types.BackendPotentialComponent{
		Key:    "vram",
		Max:    VRAMMaxPoints,
		Points: round1(vramPoints),
		Known:  vramKnown,
		Value:  round2(vramGiB),
		Unit:   "GiB",
	})
	if vramKnown {
		knownWeight += VRAMMaxPoints
	}

	ramGiB := float64(m.System.MemoryTotal) / 1024.0
	ramKnown := m.System.MemoryTotal > 0
	ramPoints := logPoints(ramGiB, ramLowGiB, ramHighGiB, RAMMaxPoints)
	components = append(components, types.BackendPotentialComponent{
		Key:    "ram",
		Max:    RAMMaxPoints,
		Points: round1(ramPoints),
		Known:  ramKnown,
		Value:  round2(ramGiB),
		Unit:   "GiB",
	})
	if ramKnown {
		knownWeight += RAMMaxPoints
	}

	// Полоса памяти считается ТОЛЬКО при наличии ширины шины. Частота
	// памяти без шины несравнима между GDDR и HBM, поэтому подменять её
	// «примерной полосой» в v2 нельзя. Если шина неизвестна — компонент
	// известен как отсутствующий, confidence падает, а баллы не выдумываются.
	// R908.1b: для capability-оценки берём максимальную частоту памяти, а не
	// текущую P8-частоту (на холостом ходу 405 МГц вместо 7001). Если агент
	// старый и max не сообщил — откат к текущей.
	memClockForScore := m.GPU.MemClockMax
	if memClockForScore <= 0 {
		memClockForScore = m.GPU.MemClock
	}
	bandwidthGBs := 0.0
	if memClockForScore > 0 && m.GPU.MemoryBusWidthBits > 0 {
		perGPU := float64(memClockForScore) * 2.0 * float64(m.GPU.MemoryBusWidthBits) / 8.0 / 1000.0
		devices := gpuCount
		if devices <= 0 {
			devices = 1
		}
		bandwidthGBs = perGPU * float64(devices)
	}
	memKnown := bandwidthGBs > 0
	memPoints := logPoints(bandwidthGBs, memLowGBs, memHighGBs, MemorySpeedMaxPoints)
	components = append(components, types.BackendPotentialComponent{
		Key:    "memory_speed",
		Max:    MemorySpeedMaxPoints,
		Points: round1(memPoints),
		Known:  memKnown,
		Value:  round2(bandwidthGBs),
		Unit:   "GB/s",
	})
	if memKnown {
		knownWeight += MemorySpeedMaxPoints
	}

	// GPU compute: v2 учитывает число CUDA-ядер и максимальную частоту.
	// Одна частота не различает карты (RTX 3070 2100 МГц и RTX 5060 Laptop
	// 3090 МГц обе упирались в потолок 12), поэтому считаем core*clock и
	// переводим в эффективную частоту через опорное число ядер. Это не FLOPS:
	// после калибровки компонент следует уточнить по prefill/decode.
	gpuClockForScore := m.GPU.GPUClockMax
	if gpuClockForScore <= 0 {
		gpuClockForScore = m.GPU.GPUClock
	}
	gpuComputeMHz := float64(gpuClockForScore)
	if m.GPU.Cores > 0 && gpuClockForScore > 0 {
		gpuComputeMHz = float64(m.GPU.Cores) * float64(gpuClockForScore) / gpuReferenceCores
	}
	gpuClockKnown := gpuComputeMHz > 0
	gpuClockPoints := 0.0
	countBonus := 0.0
	if gpuClockKnown {
		gpuClockPoints = linearPoints(gpuComputeMHz, clockLowMHz, clockHighMHz, 12.0)
		if gpuCount > 1 {
			countBonus = 3.0 * clamp01(float64(gpuCount-1)/3.0)
		}
	}
	gpuCompute := types.BackendPotentialComponent{
		Key:    "gpu_compute",
		Max:    GPUComputeMaxPoints,
		Points: round1(gpuClockPoints + countBonus),
		Known:  gpuClockKnown,
		Value:  round1(gpuComputeMHz),
		Unit:   "MHz-eq",
	}
	components = append(components, gpuCompute)
	if gpuClockKnown {
		knownWeight += GPUComputeMaxPoints
	}

	threads := m.System.CPU.ThreadCount
	if threads <= 0 {
		threads = m.System.CPU.CoreCount
	}
	cpuKnown := threads > 0
	cpuPoints := logPoints(float64(threads), cpuLowThreads, cpuHighThreads, CPUMaxPoints)
	components = append(components, types.BackendPotentialComponent{
		Key:    "cpu",
		Max:    CPUMaxPoints,
		Points: round1(cpuPoints),
		Known:  cpuKnown,
		Value:  float64(threads),
		Unit:   "threads",
	})
	if cpuKnown {
		knownWeight += CPUMaxPoints
	}

	score := 0.0
	for _, c := range components {
		score += c.Points
	}
	score = round1(math.Min(MaxScore, score))

	pot.Known = knownWeight > 0
	pot.Score = score
	pot.Confidence = round2(knownWeight / MaxScore)
	pot.Components = components
	pot.Inputs = types.BackendPotentialInputs{
		VRAMTotalMB:        m.GPU.MemoryTotal,
		RAMTotalMB:         m.System.MemoryTotal,
		GPUModel:           m.GPU.Model,
		GPUCount:           gpuCount,
		GPUClockMHz:        gpuClockForScore,
		GPUCores:           m.GPU.Cores,
		ComputeCapability:  m.GPU.ComputeCapability,
		GPUComputeMHz:      round1(gpuComputeMHz),
		GPUClockCurrentMHz: m.GPU.GPUClock,
		MemClockMHz:        memClockForScore,
		MemClockCurrentMHz: m.GPU.MemClock,
		MemoryBusWidthBits: m.GPU.MemoryBusWidthBits,
		MemoryBandwidthGBs: round2(bandwidthGBs),
		CPUModel:           m.System.CPU.Model,
		CPUCores:           m.System.CPU.CoreCount,
		CPUThreads:         threads,
	}
	if pot.Known {
		pot.Level = levelForScore(score)
	}
	return pot
}

// levelForScore — буквенный уровень по Score. Границы намеренно вынесены в
// константы: при калибровке их меняют вместе с формулой и версией.
func levelForScore(score float64) string {
	switch {
	case score >= LevelSMin:
		return "S"
	case score >= LevelAMin:
		return "A"
	case score >= LevelBMin:
		return "B"
	case score >= LevelCMin:
		return "C"
	default:
		return "D"
	}
}

func logPoints(value, low, high, max float64) float64 {
	if value <= low || high <= low {
		return 0
	}
	if value >= high {
		return max
	}
	return max * math.Log2(value/low) / math.Log2(high/low)
}

func linearPoints(value, low, high, max float64) float64 {
	if value <= low || high <= low {
		return 0
	}
	if value >= high {
		return max
	}
	return max * (value - low) / (high - low)
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
