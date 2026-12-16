//go:build !nvml
// +build !nvml

package agent

import (
	"fmt"
	"sync"

	"ollama-loadbalancer/pkg/types"
)

// nvmlInitialized - флаг инициализации NVML (stub для сборки без NVML)
var (
	nvmlInitialized bool
	nvmlMu          sync.Mutex
)

// initNVML - инициализация NVML библиотеки (stub для сборки без NVML)
// При сборке без build tag "nvml" эта функция всегда возвращает false
func initNVML() bool {
	fmt.Println("[NVML] Disabled - build with '-tags nvml' to enable")
	return false
}

// shutdownNVML - освобождение ресурсов NVML (stub для сборки без NVML)
func shutdownNVML() {
	// Nothing to do when NVML is disabled
}

// nvmlAvailable - проверка доступности NVML (stub для сборки без NVML)
func nvmlAvailable() bool {
	return false
}

// collectGPUInfoNVML - сбор информации через NVML (stub для сборки без NVML)
func (a *Agent) collectGPUInfoNVML() GPUInfo {
	fmt.Println("[NVML] Disabled - returning empty GPU info")
	return GPUInfo{Count: 0, Models: []string{}}
}

// collectGPUMemoryBusWidthNVML — R908: без тега nvml ширина шины недоступна.
func collectGPUMemoryBusWidthNVML() int { return 0 }

// collectGPUComputeNVML — R908 v2: без NVML число ядер/архитектура неизвестны;
// nvidia-smi-ветка всё равно может отдать compute_cap.
func collectGPUComputeNVML() (int, string) { return 0, "" }

// collectGPUMetricsNVML - сбор метрик через NVML (stub для сборки без NVML)
func (a *Agent) collectGPUMetricsNVML() types.GPUMetrics {
	fmt.Println("[NVML] Disabled - returning empty metrics")
	return types.GPUMetrics{}
}
