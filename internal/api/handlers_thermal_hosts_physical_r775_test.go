//go:build llama_stub

// handlers_thermal_hosts_physical_r775_test.go — R775 (2026-11-26): группировка
// по ФИЗИЧЕСКОМУ хосту, а не по сетевому адресу воркера.
package api

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// TestR775_SharedGPUMeansSameHost — cppworker и imageworker на одной машине
// (одна карта) обязаны попасть в ОДНУ карточку, хотя Host у них разный.
func TestR775_SharedGPUMeansSameHost(t *testing.T) {
	backends := []types.Backend{
		{ID: "cppworker-gpu-bundled-agent", Host: "cppworker-gpu", Type: "llama_cpp", CppWorkerPort: 18092, HasAgent: true, AgentPort: 18032},
		{ID: "imageworker", Host: "imageworker", AgentPort: 18033},
	}
	metrics := []types.BackendMetrics{
		{ID: "cppworker-gpu-bundled-agent"},
		{ID: "imageworker"},
	}
	metrics[0].GPU.UUIDs = []string{"GPU-aaaa"}
	metrics[1].GPU.UUIDs = []string{"GPU-aaaa"}

	groups := groupThermalHostsPhysicalR775(backends, metrics)
	if len(groups) != 1 {
		t.Fatalf("одна карта — одна карточка хоста, получено %d: %+v", len(groups), groups)
	}
	if len(groups[0].Backends) != 2 {
		t.Fatalf("в карточке оба воркера: %+v", groups[0].Backends)
	}
	if groups[0].HostLabel != "imageworker" {
		t.Fatalf("подпись — самый короткий адрес группы, получено %q", groups[0].HostLabel)
	}
	if groups[0].CppWorkerHost != "cppworker-gpu" {
		t.Fatalf("цель cppworker — фактический Host бэкенда, получено %q", groups[0].CppWorkerHost)
	}
}

// TestR775_DifferentGPUsAreDifferentHosts — разные карты = разные машины.
func TestR775_DifferentGPUsAreDifferentHosts(t *testing.T) {
	backends := []types.Backend{
		{ID: "a", Host: "node-a"},
		{ID: "b", Host: "node-b"},
	}
	metrics := []types.BackendMetrics{{ID: "a"}, {ID: "b"}}
	metrics[0].GPU.UUIDs = []string{"GPU-aaaa"}
	metrics[1].GPU.UUIDs = []string{"GPU-bbbb"}
	if got := groupThermalHostsPhysicalR775(backends, metrics); len(got) != 2 {
		t.Fatalf("разные UUID — разные хосты, получено %d", len(got))
	}
}

// TestR775_MultiGPUChainOnOneHost — на многокарточной машине цепочка общих UUID
// сводит воркеров в одну группу (union-find).
func TestR775_MultiGPUChainOnOneHost(t *testing.T) {
	backends := []types.Backend{
		{ID: "w1", Host: "w1"}, {ID: "w2", Host: "w2"}, {ID: "w3", Host: "w3"},
	}
	metrics := []types.BackendMetrics{{ID: "w1"}, {ID: "w2"}, {ID: "w3"}}
	metrics[0].GPU.UUIDs = []string{"GPU-1", "GPU-2"}
	metrics[1].GPU.UUIDs = []string{"GPU-2", "GPU-3"}
	metrics[2].GPU.UUIDs = []string{"GPU-3"}
	groups := groupThermalHostsPhysicalR775(backends, metrics)
	if len(groups) != 1 || len(groups[0].Backends) != 3 {
		t.Fatalf("цепочка общих UUID — одна группа из 3, получено %+v", groups)
	}
}

// TestR775_NoMetricsFallsBackToHost — без метрик группируем по Host (честный fallback).
func TestR775_NoMetricsFallsBackToHost(t *testing.T) {
	backends := []types.Backend{
		{ID: "a", Host: "10.0.0.5"}, {ID: "b", Host: "10.0.0.5"}, {ID: "c", Host: "10.0.0.9"},
	}
	groups := groupThermalHostsPhysicalR775(backends, nil)
	if len(groups) != 2 {
		t.Fatalf("без метрик — две карточки по Host, получено %d", len(groups))
	}
}

// TestR775_EmptyHostIgnored — запись без адреса не создаёт фантомную карточку.
func TestR775_EmptyHostIgnored(t *testing.T) {
	groups := groupThermalHostsPhysicalR775([]types.Backend{{ID: "x", Host: ""}}, nil)
	if len(groups) != 0 {
		t.Fatalf("пустой Host игнорируется: %+v", groups)
	}
}
