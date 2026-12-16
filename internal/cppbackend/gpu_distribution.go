// Package cppbackend — multi-GPU распределение для llama.cpp
//
// GPUManager отвечает за:
// - Автоматическое распределение моделей по GPU
// - Расчёт tensor split пропорций на основе VRAM
// - Выбор оптимального GPU для новой модели
// - Мониторинг занятой VRAM с учётом загруженных моделей
package cppbackend

import (
	"fmt"
	"math"
	"sort"
	"sync"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/pkg/logger"
)

// GPUManager управляет multi-GPU распределением
type GPUManager struct {
	mu       sync.RWMutex
	devices  []bridge.GPUDevice
	strategy string // "vram-ratio", "manual", "round-robin"

	// Отслеживание загрузки GPU
	gpuUsage map[int]uint64 // gpuIndex → estimatedUsedMB (включая загруженные модели)
}

// NewGPUManager создаёт новый GPU менеджер
func NewGPUManager(strategy string) *GPUManager {
	return &GPUManager{
		devices:  make([]bridge.GPUDevice, 0),
		strategy: strategy,
		gpuUsage: make(map[int]uint64),
	}
}

// InitGPU инициализирует GPU менеджер с информацией о GPU
func (m *GPUManager) InitGPU(devices []bridge.GPUDevice) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.devices = make([]bridge.GPUDevice, len(devices))
	copy(m.devices, devices)

	// Инициализируем usage нулями
	for _, dev := range devices {
		m.gpuUsage[dev.Index] = 0
	}

	log := logger.Get()
	log.Infow("GPUManager initialized",
		"strategy", m.strategy,
		"gpuCount", len(devices))
	for _, dev := range devices {
		log.Infow("GPU available",
			"index", dev.Index,
			"name", dev.Name,
			"vramTotalMB", dev.VRAMTotalMB,
			"vramFreeMB", dev.VRAMFreeMB)
	}
}

// GetDeviceCount возвращает количество GPU
func (m *GPUManager) GetDeviceCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.devices)
}

// GetDevices возвращает список GPU
func (m *GPUManager) GetDevices() []bridge.GPUDevice {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make([]bridge.GPUDevice, len(m.devices))
	copy(result, m.devices)
	return result
}

// ============================================================
// Tensor Split Calculation
// ============================================================

// TensorSplit представляет рассчитанные пропорции для multi-GPU
type TensorSplit struct {
	Ratios     []float32 // пропорции для каждого GPU (сумма = 1.0)
	MainGPU    int       // индекс главного GPU
	GPUCount   int       // количество используемых GPU
	NGPULayers int       // количество слоёв на GPU
}

// CalculateTensorSplit рассчитывает tensor split пропорции на основе стратегии
func (m *GPUManager) CalculateTensorSplit(totalVRAMEstimateMB uint64) TensorSplit {
	m.mu.RLock()
	defer m.mu.RUnlock()

	deviceCount := len(m.devices)
	if deviceCount == 0 {
		return TensorSplit{
			Ratios:     []float32{1.0},
			MainGPU:    0,
			GPUCount:   1,
			NGPULayers: -1, // все на CPU (нет GPU)
		}
	}

	switch m.strategy {
	case "manual":
		return m.calculateManual()
	case "round-robin":
		return m.calculateRoundRobin()
	default: // "vram-ratio" (default)
		return m.calculateVRAMRatio(totalVRAMEstimateMB)
	}
}

// calculateVRAMRatio рассчитывает пропорции на основе VRAM
func (m *GPUManager) calculateVRAMRatio(totalVRAMEstimateMB uint64) TensorSplit {
	if len(m.devices) == 0 {
		return TensorSplit{Ratios: []float32{1.0}, MainGPU: 0, GPUCount: 1, NGPULayers: 0}
	}

	// Сортируем GPU по свободной VRAM (с учётом уже занятой)
	type gpuInfo struct {
		index  int
		freeMB uint64
	}
	gpus := make([]gpuInfo, 0, len(m.devices))
	totalFree := uint64(0)

	for _, dev := range m.devices {
		used := m.gpuUsage[dev.Index]
		free := uint64(0)
		if dev.VRAMTotalMB > used {
			free = dev.VRAMTotalMB - used
		}
		gpus = append(gpus, gpuInfo{index: dev.Index, freeMB: free})
		totalFree += free
	}

	if totalFree == 0 {
		// Все GPU заполнены — используем равномерное распределение
		ratio := 1.0 / float64(len(m.devices))
		ratios := make([]float32, len(m.devices))
		for i := range ratios {
			ratios[i] = float32(ratio)
		}
		return TensorSplit{
			Ratios:     ratios,
			MainGPU:    m.devices[0].Index,
			GPUCount:   len(m.devices),
			NGPULayers: -1,
		}
	}

	// Сортируем по убыванию свободной VRAM
	sort.Slice(gpus, func(i, j int) bool {
		return gpus[i].freeMB > gpus[j].freeMB
	})

	// Рассчитываем пропорции как долю свободной VRAM каждого GPU
	ratios := make([]float32, len(m.devices))
	totalFreeFloat := float64(totalFree)
	for i, gpu := range gpus {
		ratio := float64(gpu.freeMB) / totalFreeFloat
		if ratio < 0.05 {
			ratio = 0.05 // минимум 5% для edge cases
		}
		ratios[i] = float32(ratio)
	}

	// Нормализуем до суммы = 1.0
	sum := float32(0)
	for _, r := range ratios {
		sum += r
	}
	for i := range ratios {
		ratios[i] /= sum
	}

	logger.Get().Infow("tensor split calculated (vram-ratio)",
		"gpuCount", len(gpus),
		"ratios", ratios,
		"totalFreeMB", totalFree,
		"mainGPU", gpus[0].index)

	return TensorSplit{
		Ratios:     ratios,
		MainGPU:    gpus[0].index,
		GPUCount:   len(m.devices),
		NGPULayers: -1,
	}
}

// CalculateTensorSplitWithRPC — раскладка с учётом удалённых RPC-устройств.
//
// Порядок элементов ОБЯЗАН совпадать с порядком, в котором мост отдаёт устройства
// в llama_model_params.devices: локальные карты первыми, затем удалённые
// (c/bridge/bridge.c: bridge_collect_device_list). Поэтому mainGPU остаётся 0 —
// мастер не должен оказаться на чужой машине, а проксировать его активации было
// бы и медленнее, и хрупче.
//
// remote — удалённые устройства в порядке моста; локальные берутся из
// GPUManager (их порядок — индекс CUDA, он же порядок моста).
func (m *GPUManager) CalculateTensorSplitWithRPC(remote []bridge.DeviceInfo) TensorSplit {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if len(remote) == 0 {
		return m.calculateVRAMRatio(0)
	}

	type devInfo struct {
		freeMB uint64
	}
	devs := make([]devInfo, 0, len(m.devices)+len(remote))
	for _, dev := range m.devices {
		used := m.gpuUsage[dev.Index]
		free := uint64(0)
		if dev.VRAMTotalMB > used {
			free = dev.VRAMTotalMB - used
		}
		devs = append(devs, devInfo{freeMB: free})
	}
	for _, dev := range remote {
		devs = append(devs, devInfo{freeMB: dev.MemoryFree / (1024 * 1024)})
	}

	var totalFree uint64
	for _, d := range devs {
		totalFree += d.freeMB
	}
	ratios := make([]float32, len(devs))
	if totalFree == 0 {
		for i := range ratios {
			ratios[i] = 1.0 / float32(len(devs))
		}
	} else {
		sum := float32(0)
		for i, d := range devs {
			r := float32(float64(d.freeMB) / float64(totalFree))
			if r < 0.05 {
				r = 0.05 // минимум 5%: узел не должен выпасть из раскладки
			}
			ratios[i] = r
			sum += r
		}
		for i := range ratios {
			ratios[i] /= sum
		}
	}

	// master всегда первое устройство списка = локальная карта (или, если
	// локальных нет, — удалённый узел, иначе llama.cpp не создаст контекст).
	mainGPU := 0
	logger.Get().Infow("tensor split calculated (local + RPC)",
		"localGPUs", len(m.devices),
		"rpcGPUs", len(remote),
		"ratios", ratios,
		"totalFreeMB", totalFree,
		"mainGPU", mainGPU)

	return TensorSplit{
		Ratios:     ratios,
		MainGPU:    mainGPU,
		GPUCount:   len(devs),
		NGPULayers: -1,
	}
}

// CalculateTensorSplitWithRPCPriority — R906: приоритет VRAM.
//
// В отличие от CalculateTensorSplitWithRPC (исторический расчёт по свободной
// памяти всех устройств), здесь раскладка задаётся двумя классами:
//   - vramUnits — сколько единиц оффлоада должно уйти в GPU-устройства (локальные
//     GPU и удалённые RPC GPU);
//   - remoteUnits — сколько единиц уходит в RPC CPU-устройства (RAM доноров).
//
// Устройства класса GPU получают суммарную долю vramUnits/(vramUnits+remoteUnits),
// RPC CPU — remoteUnits/(vramUnits+remoteUnits). Внутри класса доли делятся по
// свободной памяти. Поэтому свободная VRAM используется первой, а RAM доноров
// получает только остаток и никогда не оттягивает на себя VRAM-слои.
//
// remote — удалённые устройства в порядке моста; локальные GPU идут первыми.
// Тип remote CPU определяется по Type==0 после R901-классификации манифеста.
func (m *GPUManager) CalculateTensorSplitWithRPCPriority(remote []bridge.DeviceInfo, vramUnits, remoteUnits int) TensorSplit {
	m.mu.RLock()
	defer m.mu.RUnlock()

	totalUnits := vramUnits + remoteUnits
	if totalUnits < 0 {
		totalUnits = 0
	}
	if vramUnits < 0 {
		vramUnits = 0
	}
	if remoteUnits < 0 {
		remoteUnits = 0
	}

	// Локальные GPU (их порядок — порядок CUDA, он же порядок моста).
	localFree := make([]uint64, 0, len(m.devices))
	for _, dev := range m.devices {
		used := m.gpuUsage[dev.Index]
		free := uint64(0)
		if dev.VRAMTotalMB > used {
			free = dev.VRAMTotalMB - used
		}
		localFree = append(localFree, free)
	}
	// Удалённые: сохраняем порядок моста, делим на GPU и RPC CPU.
	remoteGPUFree := make([]uint64, 0, len(remote))
	remoteCPUFree := make([]uint64, 0, len(remote))
	for _, dev := range remote {
		free := dev.MemoryFree / (1024 * 1024)
		if dev.Type == 0 {
			remoteCPUFree = append(remoteCPUFree, free)
		} else {
			remoteGPUFree = append(remoteGPUFree, free)
		}
	}

	// Если план не задан (оба класса нулевые), отдаём нули: llama.cpp увидит
	// all_zero и n_gpu_layers=0, то есть ничего не оффлоадит. Не даём fallback
	// «по свободной памяти» выбрать CPU-устройства вместо GPU.
	nDevices := len(localFree) + len(remote)
	ratios := make([]float32, nDevices)
	if totalUnits == 0 || nDevices == 0 {
		return TensorSplit{Ratios: ratios, MainGPU: 0, GPUCount: nDevices, NGPULayers: -1}
	}

	gpuClass := float32(vramUnits) / float32(totalUnits)
	cpuClass := float32(remoteUnits) / float32(totalUnits)

	gpuWeights := make([]uint64, 0, len(localFree)+len(remoteGPUFree))
	gpuWeights = append(gpuWeights, localFree...)
	gpuWeights = append(gpuWeights, remoteGPUFree...)
	gpuTotal := uint64(0)
	for _, w := range gpuWeights {
		gpuTotal += w
	}
	cpuTotal := uint64(0)
	for _, w := range remoteCPUFree {
		cpuTotal += w
	}

	assignClass := func(start int, weights []uint64, total uint64, classShare float32) {
		if classShare <= 0 || len(weights) == 0 {
			return
		}
		if total == 0 {
			// Нет данных о свободной памяти — делим класс поровну между его
			// устройствами, но только внутри класса.
			for i := range weights {
				ratios[start+i] = classShare / float32(len(weights))
			}
			return
		}
		for i, w := range weights {
			ratios[start+i] = classShare * float32(w) / float32(total)
		}
	}

	// Локальные GPU + удалённые GPU — один GPU-класс.
	assignClass(0, gpuWeights, gpuTotal, gpuClass)
	// RPC CPU-устройства — отдельный класс; их позиции идут после всех удалённых
	// GPU в порядке remote. Собираем итоговый массив в порядке моста: сначала
	// локальные GPU, затем удалённые (GPU и CPU в исходном порядке).
	// Выше gpuWeights уже содержит локальные+удалённые GPU подряд, поэтому
	// пересобираем хвост remote по исходному порядку.
	if len(remote) > 0 {
		gpuIdx, cpuIdx := len(localFree), 0
		for i := range remote {
			pos := len(localFree) + i
			if remote[i].Type == 0 {
				if cpuClass <= 0 || len(remoteCPUFree) == 0 {
					ratios[pos] = 0
				} else if cpuTotal == 0 {
					ratios[pos] = cpuClass / float32(len(remoteCPUFree))
				} else {
					ratios[pos] = cpuClass * float32(remoteCPUFree[cpuIdx]) / float32(cpuTotal)
				}
				cpuIdx++
			} else {
				if gpuClass <= 0 || len(gpuWeights) == 0 {
					ratios[pos] = 0
				} else if gpuTotal == 0 {
					ratios[pos] = gpuClass / float32(len(gpuWeights))
				} else {
					ratios[pos] = gpuClass * float32(gpuWeights[gpuIdx]) / float32(gpuTotal)
				}
				gpuIdx++
			}
		}
	}
	// Локальные GPU были назначены assignClass в позициях 0..len(local)-1.
	// При наличии remote GPU выше хвост remote переписан; локальные не затронуты.

	return TensorSplit{Ratios: ratios, MainGPU: 0, GPUCount: nDevices, NGPULayers: -1}
}

// calculateManual возвращает ручное распределение (равномерное как fallback)
func (m *GPUManager) calculateManual() TensorSplit {
	n := len(m.devices)
	if n == 0 {
		return TensorSplit{Ratios: []float32{1.0}, MainGPU: 0, GPUCount: 1, NGPULayers: 0}
	}

	ratio := 1.0 / float64(n)
	ratios := make([]float32, n)
	for i := range ratios {
		ratios[i] = float32(ratio)
	}

	return TensorSplit{
		Ratios:     ratios,
		MainGPU:    0,
		GPUCount:   n,
		NGPULayers: -1,
	}
}

// calculateRoundRobin распределяет по кругу
func (m *GPUManager) calculateRoundRobin() TensorSplit {
	n := len(m.devices)
	if n == 0 {
		return TensorSplit{Ratios: []float32{1.0}, MainGPU: 0, GPUCount: 1, NGPULayers: 0}
	}

	// Выбираем GPU с наименьшей загрузкой как main
	mainIdx := 0
	minUsage := uint64(math.MaxUint64)
	for i, dev := range m.devices {
		usage := m.gpuUsage[dev.Index]
		if usage < minUsage {
			minUsage = usage
			mainIdx = i
		}
	}

	// Равномерное распределение по всем GPU
	ratio := 1.0 / float64(n)
	ratios := make([]float32, n)
	for i := range ratios {
		ratios[i] = float32(ratio)
	}

	return TensorSplit{
		Ratios:     ratios,
		MainGPU:    mainIdx,
		GPUCount:   n,
		NGPULayers: -1,
	}
}

// ============================================================
// GPU Selection
// ============================================================

// SelectGPUForModel выбирает лучший GPU для загрузки модели
// Возвращает индекс GPU
func (m *GPUManager) SelectGPUForModel(estimatedVRAMMB uint64) int {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if len(m.devices) == 0 {
		return 0 // CPU mode
	}

	type gpuScore struct {
		index int
		score float64
	}

	scores := make([]gpuScore, 0, len(m.devices))
	for _, dev := range m.devices {
		used := m.gpuUsage[dev.Index]
		available := uint64(0)
		if dev.VRAMTotalMB > used {
			available = dev.VRAMTotalMB - used
		}

		// Score: чем больше свободной VRAM, тем выше score
		// Если модель не влезает — штрафуем
		score := float64(available)
		if available < estimatedVRAMMB && estimatedVRAMMB > 0 {
			// Модель не влезает целиком — сильно штрафуем
			score *= 0.1
		}
		scores = append(scores, gpuScore{index: dev.Index, score: score})
	}

	// Выбираем GPU с максимальным score
	bestIdx := scores[0].index
	bestScore := scores[0].score
	for _, s := range scores[1:] {
		if s.score > bestScore {
			bestScore = s.score
			bestIdx = s.index
		}
	}

	return bestIdx
}

// ============================================================
// GPU Usage Tracking
// ============================================================

// ReserveGPUMemory резервирует VRAM для модели на указанном GPU
func (m *GPUManager) ReserveGPUMemory(gpuIndex int, sizeMB uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gpuUsage[gpuIndex] += sizeMB
}

// ReleaseGPUMemory освобождает VRAM
func (m *GPUManager) ReleaseGPUMemory(gpuIndex int, sizeMB uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	usage := m.gpuUsage[gpuIndex]
	if usage >= sizeMB {
		m.gpuUsage[gpuIndex] = usage - sizeMB
	} else {
		m.gpuUsage[gpuIndex] = 0
	}
}

// GetGPUUsage возвращает текущую загрузку VRAM по GPU
func (m *GPUManager) GetGPUUsage() map[int]uint64 {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make(map[int]uint64, len(m.gpuUsage))
	for k, v := range m.gpuUsage {
		result[k] = v
	}
	return result
}

// GetFreeVRAM возвращает свободную VRAM для каждого GPU
func (m *GPUManager) GetFreeVRAM() map[int]uint64 {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make(map[int]uint64, len(m.devices))
	for _, dev := range m.devices {
		used := m.gpuUsage[dev.Index]
		free := dev.VRAMTotalMB
		if free > used {
			free -= used
		} else {
			free = 0
		}
		result[dev.Index] = free
	}
	return result
}

// GetTotalVRAM возвращает общую VRAM
func (m *GPUManager) GetTotalVRAM() uint64 {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var total uint64
	for _, dev := range m.devices {
		total += dev.VRAMTotalMB
	}
	return total
}

// GetVRAMSummary возвращает сводку по VRAM
func (m *GPUManager) GetVRAMSummary() map[string]interface{} {
	m.mu.RLock()
	defer m.mu.RUnlock()

	devices := make([]map[string]interface{}, 0, len(m.devices))
	var total uint64
	var used uint64

	for _, dev := range m.devices {
		usage := m.gpuUsage[dev.Index]
		total += dev.VRAMTotalMB
		used += usage

		devices = append(devices, map[string]interface{}{
			"index":       dev.Index,
			"name":        dev.Name,
			"vramTotalMB": dev.VRAMTotalMB,
			"vramUsedMB":  usage,
			"vramFreeMB": func() uint64 {
				if dev.VRAMTotalMB > usage {
					return dev.VRAMTotalMB - usage
				}
				return 0
			}(),
		})
	}

	return map[string]interface{}{
		"gpuCount":    len(m.devices),
		"vramTotalMB": total,
		"vramUsedMB":  used,
		"vramFreeMB":  total - used,
		"devices":     devices,
		"strategy":    m.strategy,
	}
}

// ============================================================
// String representation
// ============================================================

func (ts TensorSplit) String() string {
	return fmt.Sprintf("TensorSplit{GPUs=%d, MainGPU=%d, Ratios=%v, GPULayers=%d}",
		ts.GPUCount, ts.MainGPU, ts.Ratios, ts.NGPULayers)
}
