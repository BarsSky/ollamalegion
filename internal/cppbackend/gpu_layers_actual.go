package cppbackend

import (
	"strings"

	"ollama-loadbalancer/c/bridge"
)

// gpuLayersFromDeviceLayersR901 — число слоёв, реально лежащих на GPU/RPC,
// по факту device_layers. Нужен для AUTO/RPC, где C-мост сообщает
// n_gpu_layers отрицательным значением, а Go-слой нормализует его в 0.
// CPU-диапазоны не считаются; результат ограничен NLayers модели.
func gpuLayersFromDeviceLayersR901(layers []bridge.DeviceLayerRange, nLayers int) int {
	count := 0
	for _, dl := range layers {
		dev := strings.ToUpper(strings.TrimSpace(dl.Device))
		if dev == "" || strings.HasPrefix(dev, "CPU") {
			continue
		}
		c := dl.Count
		if c <= 0 {
			c = dl.To - dl.From + 1
		}
		if c > 0 {
			count += c
		}
	}
	if nLayers > 0 && count > nLayers {
		count = nLayers
	}
	return count
}
