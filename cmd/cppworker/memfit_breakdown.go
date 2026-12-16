// memfit_breakdown.go — R115: отказ по памяти обязан показывать раскладку.
//
// ЧТО БЫЛО. Гейт n_ctx отказывал числом: «physically feasible maximum 0,
// max_vram_n_ctx=0, max_ram_n_ctx=0». Оператор не мог понять, ЧЕГО не хватило:
// весов или KV, локальной VRAM или памяти RPC-узла, RAM или лимита cgroup.
// Диагностика упиралась в чтение логов и пересчёт в уме.
//
// ЧТО ТЕПЕРЬ. Тот же вердикт memfit (никакой второй формулы — это требование
// владельца проекта: «не заплатка, должно быть определяемо по правилам»)
// раскладывается по статьям расхода и уходит в 422 вместе с текстом.
//
// ПРАВИЛО, ПО КОТОРОМУ СЧИТАЕТСЯ РАСКЛАДКА (её и печатаем):
//   - VRAM: свободно локально + свободно на RPC-узлах против весов и KV
//     GPU-слоёв (budget.VRAMFree уже включает RPC — см. MemfitBudget);
//   - RAM: доступно (env → /proc/meminfo → cgroup) минус резерв против весов и
//     KV CPU-слоёв; при use_mmap веса CPU вытесняемы, KV — нет;
//   - потолки n_ctx: MaxExactFitCtx = всё в VRAM, MaxHardCtx = с выгрузкой.
//
// Никакие значения здесь не досчитываются «примерно»: если memfit чего-то не
// знает (VRAM/RAM/cgroup-лимит), поле остаётся нулевым, а Known — false. Ноль в
// отчёте означает «неизвестно», а не «нет памяти», и текст это проговаривает.
package main

import (
	"fmt"
	"strings"

	"ollama-loadbalancer/internal/memfit"
)

// memoryBreakdown — вердикт memfit, разложенный по статьям расхода.
type memoryBreakdown struct {
	VRAMFreeMB    int64
	VRAMTotalMB   int64
	VRAMKnown     bool
	RPCDevices    int
	RAMAvailMB    int64
	RAMTotalMB    int64
	RAMLimitMB    int64
	RAMLimitKnown bool
	RAMSource     string
	// R906: донорская RAM — отдельный fallback-пул после локальной RAM.
	RemoteRAMAvailMB int64
	RemoteRAMTotalMB int64
	RemoteRAMKnown   bool

	WeightsMB    int64
	GPUWeightsMB int64
	CPUWeightsMB int64
	GPUKVMB      int64
	CPUKVMB      int64
	UsableVRAMMB int64
	UsableRAMMB  int64

	GPULayers          int
	VRAMGPULayers      int
	RemoteCPULayers    int
	LocalCPULayers     int
	TotalLayers        int
	KVPerToken         int
	Stage              string
	RemoteCPUWeightsMB int64
	RemoteCPUKVMB      int64
	LocalCPUWeightsMB  int64
	LocalCPUKVMB       int64

	// R760: единицы. Без них «gpu_layers 24 из 48» невозможно разобрать: это
	// 24 визита из 49 единиц, покрывающие 0 блоков с весами (loop-схема).
	Visits          int
	PhysicalLayers  int
	GPUWeightBlocks int
	LayerUnitsNote  string

	// Mmap — веса считались файловым кэшем (R396). Раньше правило в шапке файла
	// («при use_mmap веса CPU вытесняемы, KV — нет») было только текстом: расчёт
	// всё равно требовал резидентности весов и отказывал в окне, которое загрузка
	// с mmap физически выполняет.
	Mmap bool
}

// buildMemoryBreakdown переносит числа вердикта в отчёт. Ничего не вычисляет
// заново: любое расхождение между решением и отчётом было бы дефектом, поэтому
// здесь только присваивания.
func buildMemoryBreakdown(budget memfit.Budget, v memfit.Verdict, rpcDevices int) memoryBreakdown {
	return memoryBreakdown{
		VRAMFreeMB:         budget.VRAMFree.MiB(),
		VRAMTotalMB:        budget.VRAMTotal.MiB(),
		VRAMKnown:          budget.VRAMKnown,
		RPCDevices:         rpcDevices,
		RAMAvailMB:         budget.RAMAvail.MiB(),
		RAMTotalMB:         budget.RAMTotal.MiB(),
		RAMLimitMB:         budget.RAMLimit.MiB(),
		RAMLimitKnown:      budget.RAMLimitKnown,
		RAMSource:          budget.Source,
		RemoteRAMAvailMB:   budget.RemoteRAMAvail.MiB(),
		RemoteRAMTotalMB:   budget.RemoteRAMTotal.MiB(),
		RemoteRAMKnown:     budget.RemoteRAMKnown,
		WeightsMB:          v.Weights.MiB(),
		GPUWeightsMB:       v.GPUWeights.MiB(),
		CPUWeightsMB:       v.CPUWeights.MiB(),
		GPUKVMB:            v.GPUKV.MiB(),
		CPUKVMB:            v.CPUKV.MiB(),
		UsableVRAMMB:       v.UsableVRAM.MiB(),
		UsableRAMMB:        v.UsableRAM.MiB(),
		GPULayers:          v.GPULayers,
		VRAMGPULayers:      v.VRAMGPULayers,
		RemoteCPULayers:    v.RemoteCPULayers,
		LocalCPULayers:     v.LocalCPULayers,
		TotalLayers:        v.TotalLayers,
		KVPerToken:         int(v.KVPerToken),
		Stage:              string(v.Stage),
		Mmap:               v.Mmap,
		RemoteCPUWeightsMB: v.RemoteCPUWeights.MiB(),
		RemoteCPUKVMB:      v.RemoteCPUKV.MiB(),
		LocalCPUWeightsMB:  v.LocalCPUWeights.MiB(),
		LocalCPUKVMB:       v.LocalCPUKV.MiB(),
		// R760: единицы слоёв — в отчёт, а не только в лог.
		Visits:          v.Visits,
		PhysicalLayers:  v.PhysicalLayers,
		GPUWeightBlocks: v.GPUPhysicalLayers,
		LayerUnitsNote:  layerUnitsNoteR760(v),
	}
}

// layerUnitsNoteR760 — одна фраза про единицы, когда они РАСХОДЯТСЯ (loop-схема).
// У обычной модели визиты и блоки совпадают, и пояснять нечего — пустая строка.
func layerUnitsNoteR760(v memfit.Verdict) string {
	if v.Visits <= v.PhysicalLayers {
		return ""
	}
	return fmt.Sprintf("loop-схема: %d блоков с весами, %d слоёв-исполнений (n_gpu_layers считается с выходным слоем: %d); на GPU сейчас %d блок(ов)",
		v.PhysicalLayers, v.Visits, v.TotalLayers, v.GPUPhysicalLayers)
}

// Fields — машинночитаемая раскладка для тела 422 (и для load_failures).
// Ключи с суффиксом _mb всегда в мебибайтах; zero означает «неизвестно», и это
// явно передаётся парными *_known.
func (m memoryBreakdown) Fields() map[string]interface{} {
	return map[string]interface{}{
		"vram_free_mb":          m.VRAMFreeMB,
		"vram_total_mb":         m.VRAMTotalMB,
		"vram_known":            m.VRAMKnown,
		"rpc_devices":           m.RPCDevices,
		"ram_avail_mb":          m.RAMAvailMB,
		"ram_total_mb":          m.RAMTotalMB,
		"ram_limit_mb":          m.RAMLimitMB,
		"ram_limit_known":       m.RAMLimitKnown,
		"ram_source":            m.RAMSource,
		"ram_remote_avail_mb":   m.RemoteRAMAvailMB,
		"ram_remote_total_mb":   m.RemoteRAMTotalMB,
		"ram_remote_known":      m.RemoteRAMKnown,
		"weights_mb":            m.WeightsMB,
		"gpu_weights_mb":        m.GPUWeightsMB,
		"cpu_weights_mb":        m.CPUWeightsMB,
		"gpu_kv_mb":             m.GPUKVMB,
		"cpu_kv_mb":             m.CPUKVMB,
		"usable_vram_mb":        m.UsableVRAMMB,
		"usable_ram_mb":         m.UsableRAMMB,
		"gpu_layers":            m.GPULayers,
		"vram_gpu_layers":       m.VRAMGPULayers,
		"remote_cpu_layers":     m.RemoteCPULayers,
		"local_cpu_layers":      m.LocalCPULayers,
		"total_layers":          m.TotalLayers,
		"remote_cpu_weights_mb": m.RemoteCPUWeightsMB,
		"remote_cpu_kv_mb":      m.RemoteCPUKVMB,
		"local_cpu_weights_mb":  m.LocalCPUWeightsMB,
		"local_cpu_kv_mb":       m.LocalCPUKVMB,
		"kv_per_token":          m.KVPerToken,
		"stage":                 m.Stage,
		"mmap_weights":          m.Mmap,
		// R760: единицы слоёв. Ключи новые, поэтому старые читатели не ломаются.
		"visits":            m.Visits,
		"physical_layers":   m.PhysicalLayers,
		"gpu_weight_blocks": m.GPUWeightBlocks,
		"layer_units_note":  m.LayerUnitsNote,
	}
}

// breakdownFieldsOrNil — раскладка для карт логов/провалов. nil-безопасна: у
// вердикта без бюджета раскладки нет, и подставлять туда нули нельзя (ноль в
// отчёте означает «неизвестно», а не «нет памяти»).
func breakdownFieldsOrNil(b *memoryBreakdown) interface{} {
	if b == nil {
		return nil
	}
	return b.Fields()
}

// Text — та же раскладка одной строкой для "error" и лога. Числа идут в том же
// порядке, что и статьи расхода, чтобы строка читалась как счёт, а не как
// перечисление.
func (m memoryBreakdown) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "memory breakdown: VRAM free %d MB of %d MB", m.VRAMFreeMB, m.VRAMTotalMB)
	if !m.VRAMKnown {
		b.WriteString(" (unknown)")
	}
	if m.RPCDevices > 0 {
		fmt.Fprintf(&b, " including %d RPC node(s)", m.RPCDevices)
	}
	fmt.Fprintf(&b, "; RAM available %d MB of %d MB", m.RAMAvailMB, m.RAMTotalMB)
	if m.RemoteRAMKnown {
		fmt.Fprintf(&b, " (local); donor RAM fallback %d MB of %d MB", m.RemoteRAMAvailMB, m.RemoteRAMTotalMB)
	}
	if m.RAMLimitKnown {
		fmt.Fprintf(&b, " (cgroup headroom %d MB)", m.RAMLimitMB)
	} else {
		b.WriteString(" (cgroup limit unknown)")
	}
	if m.RAMSource != "" {
		fmt.Fprintf(&b, " via %s", m.RAMSource)
	}
	// R218: kv_per_token приходит в БАЙТАХ, а не в мегабайтах. В живом отказе
	// печаталось «at 65536 MB/token», что читается как абсурд и мешает оператору
	// считать бюджет (65536 байт/токен = 64 KB/токен). Показываем обе единицы.
	fmt.Fprintf(&b, "; weights %d MB (GPU %d + CPU %d), KV %d MB (GPU %d + CPU %d) at %d bytes/token (%.0f KB/token)",
		m.WeightsMB, m.GPUWeightsMB, m.CPUWeightsMB,
		m.GPUKVMB+m.CPUKVMB, m.GPUKVMB, m.CPUKVMB, m.KVPerToken, float64(m.KVPerToken)/1024.0)
	fmt.Fprintf(&b, "; usable for KV: VRAM %d MB, RAM %d MB; plan gpu_layers %d/%d (vram %d, remote_cpu %d, local_cpu %d), stage %s",
		m.UsableVRAMMB, m.UsableRAMMB, m.GPULayers, m.TotalLayers,
		m.VRAMGPULayers, m.RemoteCPULayers, m.LocalCPULayers, m.Stage)
	if m.LayerUnitsNote != "" {
		fmt.Fprintf(&b, "; %s", m.LayerUnitsNote)
	}
	if m.Mmap {
		b.WriteString("; weights via mmap (file-backed, RAM counts KV only)")
	}
	return b.String()
}
