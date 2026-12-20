package balancer

// placement_sharded_roles_test.go — R1013 (2026-12-20): P2 на llama.cpp RPC:
// sharded-fit и маршрутизация работают по ролям main+donor без ручной
// таблицы balancing.backendGroups[].

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR1013_RpcRolesRequireReadyTransport(t *testing.T) {
	p := shardedProxyR92(t, nil, 6144, 6144, true)
	p.backends[r92MasterID].Backend.Role = types.BackendRoleMain
	p.backends[r92WorkerID].Backend.Role = types.BackendRoleDonor
	p.rebuildDonorIndexR304()

	// Роли есть, но RPC ещё не отчитался — sharded не должен быть исполним.
	if d := p.ResolvePlacement("m-sharded", 8, ""); !d.Degraded {
		t.Fatalf("без RPC readiness ожидалась деградация, получено %+v", d)
	}

	// Продовый путь: GPU-метрики агента и llama.cpp-срез поллера лежат в
	// разных картах metricsMgr; RPC readiness читается из llamaMetrics.
	p.UpdateMetrics(r92MasterID, &types.BackendMetrics{
		GPU: types.GPUMetrics{MemoryTotal: 8192, MemoryFree: 6144},
	})
	p.UpdateMetrics(r92WorkerID, &types.BackendMetrics{
		GPU: types.GPUMetrics{MemoryTotal: 8192, MemoryFree: 6144},
	})
	p.metricsMgr.UpdateLlamaCppMetrics(r92MasterID, &types.LlamaCppMetrics{
		RPCEnabled: true, RPCServersActive: []string{"192.0.2.11:50052"},
	})
	p.metricsMgr.UpdateLlamaCppMetrics(r92WorkerID, &types.LlamaCppMetrics{
		RPCNode: &types.RPCNodeStatus{Enabled: true, Running: true, Listening: true, Port: 50052},
	})

	d := p.ResolvePlacement("m-sharded", 8, "")
	if d.Strategy != types.PlacementSharded || d.Degraded {
		t.Fatalf("decision=%+v, want executable sharded from RPC roles", d)
	}
	if d.GroupID != "rpc-"+r92MasterID || d.GroupMembers != 2 {
		t.Fatalf("group=%q members=%d, want rpc-%s/2", d.GroupID, d.GroupMembers, r92MasterID)
	}
	if master := p.shardedMasterForRequestR92("m-sharded", types.BackendTypeOllama); master != r92MasterID {
		t.Fatalf("sharded master=%q, want %q", master, r92MasterID)
	}
	derived := p.DerivedBackendGroupStatusesR1013()
	if len(derived) != 1 || derived[0].ID != "rpc-"+r92MasterID {
		t.Fatalf("derived groups=%+v, want one rpc-%s group", derived, r92MasterID)
	}
	if !p.isGroupWorkerR92(r92WorkerID) {
		t.Fatal("донор производной RPC-группы должен считаться её воркером")
	}
	if p.isGroupWorkerR92(r92MasterID) {
		t.Fatal("мастер производной RPC-группы не должен считаться воркером")
	}

	// R885 live-check: занятый донор (running=true/listening=false) не должен
	// выкидывать группу из derivedGroups, если мастер реально держит на нём слои.
	p.metricsMgr.UpdateLlamaCppMetrics(r92MasterID, &types.LlamaCppMetrics{
		RPCEnabled: true, RPCServersActive: []string{"127.0.0.1:50052"},
		LoadedModels: []types.LlamaCppModel{{
			Name: "m-sharded", State: "loaded",
			DeviceLayers: []types.DeviceLayerRange{{
				Device: "RPC0", Node: "127.0.0.1:50052", From: 1, To: 2, Count: 2,
			}},
		}},
	})
	p.metricsMgr.UpdateLlamaCppMetrics(r92WorkerID, &types.LlamaCppMetrics{
		RPCNode: &types.RPCNodeStatus{Enabled: true, Running: true, Listening: false, Port: 50052},
	})
	if got := p.DerivedBackendGroupStatusesR1013(); len(got) != 1 {
		t.Fatalf("занятый донор должен остаться в производной группе: %+v", got)
	}
	// Модель уже загружена на мастере: свободной VRAM группы недостаточно
	// для повторного расчёта need, но раскладка исполняется и запросы
	// обязаны маршрутизироваться, а не получать 503.
	p.UpdateMetrics(r92MasterID, &types.BackendMetrics{GPU: types.GPUMetrics{MemoryTotal: 8192, MemoryFree: 512}})
	p.UpdateMetrics(r92WorkerID, &types.BackendMetrics{GPU: types.GPUMetrics{MemoryTotal: 8192, MemoryFree: 512}})
	if d := p.ResolvePlacement("m-sharded", 8, ""); d.Strategy != types.PlacementSharded || d.Degraded || d.GroupID == "" {
		t.Fatalf("уже загруженная sharded-модель не должна деградировать: %+v", d)
	}
}
