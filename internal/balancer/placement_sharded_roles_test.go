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

	p.UpdateMetrics(r92MasterID, &types.BackendMetrics{
		GPU: types.GPUMetrics{MemoryTotal: 8192, MemoryFree: 6144},
		LlamaCpp: types.LlamaCppMetrics{
			RPCEnabled: true, RPCServersActive: []string{"192.0.2.11:50052"},
		},
	})
	p.UpdateMetrics(r92WorkerID, &types.BackendMetrics{
		GPU: types.GPUMetrics{MemoryTotal: 8192, MemoryFree: 6144},
		LlamaCpp: types.LlamaCppMetrics{
			RPCNode: &types.RPCNodeStatus{Enabled: true, Running: true, Listening: true, Port: 50052},
		},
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
}
