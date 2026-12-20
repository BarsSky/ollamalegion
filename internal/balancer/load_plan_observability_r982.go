package balancer

// load_plan_observability_r982.go — R982 (2026-12-20): последний план загрузки
// для диагностики WebUI. Поля — те же числа, что уходят в лог `R900: load plan`
// и в reject-ошибку; секретов/сырого текста клиента здесь нет.

import (
	"sync"
	"time"
)

// LoadPlanDiagnosticsR982 — снимок последнего построенного плана загрузки.
type LoadPlanDiagnosticsR982 struct {
	At                string `json:"at"`
	Backend           string `json:"backend"`
	Model             string `json:"model"`
	Mode              string `json:"mode"`
	PlanID            string `json:"plan_id,omitempty"`
	GPULayers         int    `json:"gpu_layers"`
	NLayers           int    `json:"n_layers"`
	WeightsMB         int64  `json:"weights_mb"`
	SizeBytes         int64  `json:"size_bytes"`
	SplitParts        int    `json:"split_parts"`
	SplitPartsPresent int    `json:"split_parts_present"`
	SplitComplete     bool   `json:"split_complete"`
	Context           int    `json:"ctx"`
	Parallel          int    `json:"parallel"`
	KVExactMB         int64  `json:"kv_exact_mb"`
	KVMarginMB        int64  `json:"kv_margin_mb"`
	RAMReserveMB      int64  `json:"ram_reserve_mb"`
	GPUWeightsMB      int64  `json:"gpu_weights_mb"`
	CPUWeightsMB      int64  `json:"cpu_weights_mb"`
	ReclaimVRAMMB     int64  `json:"reclaim_vram_mb"`
	FreeVRAMMB        int64  `json:"free_vram_mb"`
	FreeRAMMB         int64  `json:"free_ram_mb"`
	LocalRAMMB        int64  `json:"local_ram_mb"`
	RemoteRAMMB       int64  `json:"remote_ram_mb"`
	RPCReady          bool   `json:"rpc_ready"`
	Donors            int    `json:"donors"`
	CapacitySource    string `json:"capacity_source,omitempty"`
	CapacityFresh     bool   `json:"capacity_fresh"`
	Reason            string `json:"reason,omitempty"`
}

const loadPlanHistoryMaxR997 = 10

var lastLoadPlanR982 = struct {
	sync.RWMutex
	value   *LoadPlanDiagnosticsR982
	history []LoadPlanDiagnosticsR982
}{}

func recordLoadPlanR982(d LoadPlanDiagnosticsR982) {
	d.At = time.Now().UTC().Format(time.RFC3339)
	lastLoadPlanR982.Lock()
	lastLoadPlanR982.value = &d
	lastLoadPlanR982.history = append(lastLoadPlanR982.history, d)
	if len(lastLoadPlanR982.history) > loadPlanHistoryMaxR997 {
		lastLoadPlanR982.history = lastLoadPlanR982.history[len(lastLoadPlanR982.history)-loadPlanHistoryMaxR997:]
	}
	lastLoadPlanR982.Unlock()
}

// LastLoadPlanDiagnosticsR982 — копия последнего плана (nil, если план ещё не
// строился). Копия возвращается, чтобы вызывающий не менял состояние гонкой.
func LastLoadPlanDiagnosticsR982() *LoadPlanDiagnosticsR982 {
	lastLoadPlanR982.RLock()
	defer lastLoadPlanR982.RUnlock()
	if lastLoadPlanR982.value == nil {
		return nil
	}
	v := *lastLoadPlanR982.value
	return &v
}

// LoadPlanHistoryR997 — последние планы (новые первыми, не более 10).
// R997: диагностика показывает не только последний план, но и короткую
// историю предыдущих загрузок; это помогает сравнить исходы.
func LoadPlanHistoryR997() []LoadPlanDiagnosticsR982 {
	lastLoadPlanR982.RLock()
	defer lastLoadPlanR982.RUnlock()
	out := make([]LoadPlanDiagnosticsR982, 0, len(lastLoadPlanR982.history))
	for i := len(lastLoadPlanR982.history) - 1; i >= 0; i-- {
		out = append(out, lastLoadPlanR982.history[i])
	}
	return out
}

// resetLastLoadPlanR982 — только для тестов.
func resetLastLoadPlanR982() {
	lastLoadPlanR982.Lock()
	lastLoadPlanR982.value = nil
	lastLoadPlanR982.history = nil
	lastLoadPlanR982.Unlock()
}
