package balancer

// layout_actual_facts_r870_test.go — R870: факт раскладки читается из метрик,
// а не из факта «конфиг отправлен».
//
// Живой архив diag-a1af3c1e (A10-126): модель Ternary-Bonsai-2.5-27B-Q2_0
// загрузилась всеми 65 слоями на CUDA0 (`deviceLayers: CUDA0 0..64 count=65`),
// при этом `rpcEnabled=true` и активный узел раскладки — маркер в панели зелёный.
// Оператор не мог узнать, что донор не держит ни одного слоя.

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func metricsWithModelR870(enabled bool, servers []string, layers []types.DeviceLayerRange) *types.LlamaCppMetrics {
	return &types.LlamaCppMetrics{
		RPCEnabled:       enabled,
		RPCServersActive: servers,
		LoadedModels: []types.LlamaCppModel{{
			Name:              "Ternary-Bonsai-2.5-27B-Q2_0",
			NumGPULayers:      65,
			DeviceLayersExact: layers,
		}},
	}
}

func TestR870_LayoutAllLocalIsDetectable(t *testing.T) {
	lm := metricsWithModelR870(true, []string{"192.168.151.103:50052"}, []types.DeviceLayerRange{
		{Device: "CUDA0", From: 0, To: 64, Count: 65},
	})
	enabled, servers, model, local, remote, cpu, ok := layoutActualFactsR870(lm)
	if !ok {
		t.Fatal("факты должны читаться: модель загружена")
	}
	if !enabled || len(servers) != 1 {
		t.Fatalf("раскладка: enabled=%v servers=%v, want enabled=true servers=[...]", enabled, servers)
	}
	if model != "Ternary-Bonsai-2.5-27B-Q2_0" {
		t.Fatalf("model=%q", model)
	}
	if local != 65 || remote != 0 || cpu != 0 {
		t.Fatalf("слои local/remote/cpu = %d/%d/%d, want 65/0/0 (донор не держит ни слоя)", local, remote, cpu)
	}
}

func TestR870_LayoutRemoteLayersCounted(t *testing.T) {
	lm := metricsWithModelR870(true, []string{"192.168.151.103:50052"}, []types.DeviceLayerRange{
		{Device: "CUDA0", From: 0, To: 36, Count: 37},
		{Device: "RPC0", From: 37, To: 63, Count: 27, Node: "192.168.151.103:50052"},
	})
	_, _, _, local, remote, cpu, ok := layoutActualFactsR870(lm)
	if !ok {
		t.Fatal("факты должны читаться")
	}
	if local != 37 || remote != 27 || cpu != 0 {
		t.Fatalf("local/remote/cpu = %d/%d/%d, want 37/27/0", local, remote, cpu)
	}
}

func TestR870_LayoutPartialCpuCounted(t *testing.T) {
	lm := metricsWithModelR870(false, nil, []types.DeviceLayerRange{
		{Device: "CUDA0", From: 0, To: 20, Count: 21},
		{Device: "CPU", From: 21, To: 63, Count: 43},
	})
	_, _, _, local, remote, cpu, ok := layoutActualFactsR870(lm)
	if !ok {
		t.Fatal("факты должны читаться")
	}
	if local != 21 || remote != 0 || cpu != 43 {
		t.Fatalf("local/remote/cpu = %d/%d/%d, want 21/0/43", local, remote, cpu)
	}
}

func TestR870_NoMetricsNoFacts(t *testing.T) {
	if _, _, _, _, _, _, ok := layoutActualFactsR870(nil); ok {
		t.Fatal("без метрик судить о раскладке нельзя")
	}
	empty := &types.LlamaCppMetrics{RPCEnabled: true, RPCServersActive: []string{"x:50052"}}
	if _, _, _, _, _, _, ok := layoutActualFactsR870(empty); ok {
		t.Fatal("без загруженных моделей раскладку по устройствам не определить")
	}
}

func TestR870_NoteDoesNotPanicWithNilProxy(t *testing.T) {
	var p *Proxy
	p.noteLayoutActualR870("A10-126") // не должно паниковать
}
