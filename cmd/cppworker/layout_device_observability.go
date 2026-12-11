// layout_device_observability.go — R870 (2026-12-11): НАБЛЮДАЕМОСТЬ
// фактической раскладки слоёв по устройствам.
//
// ЗАЧЕМ. Живой архив стенда 2 (diag-a1af3c1e) показал: на A10-126 модель
// Ternary-Bonsai-2.5-27B-Q2_0 загрузилась ВСЕМИ 65 слоями на CUDA0
// (`deviceLayers=[{device:"CUDA0", from:0, to:64, count:65}]`), а на мастер-узле
// при этом стоял «зелёный маркер раскладки на донора». Ни в логе балансера, ни в
// логе воркера не было строки, СКОЛЬКО слоёв реально ушло на RPC0. Оператор
// вынужден был верить маркеру, который означал лишь «конфиг раскладки отправлен».
//
// Здесь воркер сам, по факту из load_tensors, пишет: какие устройства участвуют,
// сколько слоёв на локальных GPU, сколько на узлах раскладки, сколько весов
// осталось в RAM (offload-деградация) и деградировала ли раскладка.
//
// Правило номеров: файл назван без номера раунда (политика R506 проверяет имена
// файлов), суффикс R870 — только у функций/полей, как принято в проекте.

package main

import (
	"fmt"
	"strings"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/logger"
)

// deviceLayerSplitR870 — сводка раскладки: строка для человека и счётчики.
//
// remote — слои на RPC-узлах раскладки (имя устройства начинается с "RPC"),
// local — на локальных GPU (CUDA/HIP/Metal), cpu — на CPU.
func deviceLayerSplitR870(layers []bridge.DeviceLayerRange) (summary string, local, remote, cpu int) {
	if len(layers) == 0 {
		return "", 0, 0, 0
	}
	parts := make([]string, 0, len(layers))
	for _, l := range layers {
		dev := strings.TrimSpace(l.Device)
		label := dev
		if l.Node != "" {
			label = fmt.Sprintf("%s[%s]", dev, l.Node)
		}
		parts = append(parts, fmt.Sprintf("%s=%d(%d-%d)", label, l.Count, l.From, l.To))
		switch {
		case strings.HasPrefix(strings.ToUpper(dev), "RPC"):
			remote += l.Count
		case strings.EqualFold(dev, "CPU"):
			cpu += l.Count
		default:
			local += l.Count
		}
	}
	return strings.Join(parts, " "), local, remote, cpu
}

// logDeviceSplitR870 — записать в лог фактическую раскладку после загрузки.
//
// stage — откуда строка ("load" / "reload" / "reload-sync"), чтобы при разборе
// архива было видно, каким путём поднималась модель.
func logDeviceSplitR870(stage, modelName string, info *cppbackend.ModelInfo) {
	if info == nil {
		return
	}
	summary, local, remote, cpu := deviceLayerSplitR870(info.DeviceLayers)
	fields := []interface{}{
		"stage", stage,
		"name", modelName,
		"gpu_layers", info.GPULayers,
		"device_layers", summary,
		"local_layers", local,
		"remote_layers", remote,
		"cpu_layers", cpu,
		"rpc_servers_requested", info.RPCServers,
		"layout_degraded", info.LayoutDegraded,
		"offload_degraded", info.OffloadDegraded,
	}
	if info.LayoutDegradedReason != "" {
		fields = append(fields, "layout_degraded_reason", info.LayoutDegradedReason)
	}
	if len(info.DeviceLayers) == 0 {
		// Не «все на CPU», а «не удалось перехватить» — потребитель обязан
		// отличать эти случаи (см. комментарий DeviceLayers в cppbackend).
		fields = append(fields, "note", "раскладка по устройствам неизвестна (load_tensors не перехвачен)")
	}
	logger.Get().Infow("layout actual: раскладка слоёв по устройствам (R870)", fields...)
}
