package cppbackend

import (
	"strings"

	"ollama-loadbalancer/c/bridge"
)

// annotateDeviceLayersMemoryTypeR909 — проставить фактический тип памяти
// (VRAM/RAM) каждому диапазону слоёв.
//
// Локальные устройства определяются по имени (CUDA/CPU). Для RPC тип берётся
// из последнего снимка устройств: R901 применяет к нему манифест rpc-server
// (CUDA0=GPU, CPU=RAM), иначе RPC-устройство всегда выглядело GPU.
func (b *Backend) annotateDeviceLayersMemoryTypeR909(layers []bridge.DeviceLayerRange) []bridge.DeviceLayerRange {
	out := append([]bridge.DeviceLayerRange(nil), layers...)
	if len(out) == 0 {
		return out
	}
	byName := map[string]string{}
	if b != nil {
		b.rpcDevMu.Lock()
		for _, dev := range b.rpcDevices {
			name := strings.ToUpper(strings.TrimSpace(dev.Name))
			if name == "" {
				continue
			}
			if dev.Type == 0 {
				byName[name] = "RAM"
			} else {
				byName[name] = "VRAM"
			}
		}
		b.rpcDevMu.Unlock()
	}
	for i := range out {
		name := strings.ToUpper(strings.TrimSpace(out[i].Device))
		if kind, ok := byName[name]; ok {
			out[i].MemoryType = kind
			continue
		}
		switch {
		case strings.HasPrefix(name, "CUDA"):
			out[i].MemoryType = "VRAM"
		case strings.HasPrefix(name, "CPU"):
			out[i].MemoryType = "RAM"
		}
	}
	return out
}
