package balancer

// placement_sharded_roles.go — R1013 (2026-12-20): P2 на выбранном
// транспорте llama.cpp RPC. Если балансировщик уже знает роль main и
// привязанных к нему donor-узлов, sharded-fit и маршрутизация на мастера
// должны работать без ручной таблицы balancing.backendGroups[].
//
// Это первый срез: группы из ролей используются только как fallback, когда
// для модели нет явно настроенной группы. Ручной backendGroups[] остаётся
// приоритетным; живая проверка двух узлов с CUDA ещё впереди.

import (
	"sort"

	"ollama-loadbalancer/internal/backendgroup"
	"ollama-loadbalancer/pkg/types"
)

// derivedBackendGroupsFromRolesR1013 строит временный реестр логических
// бэкендов из снимка ролей R304: один мастер + его доноры.
func (p *Proxy) derivedBackendGroupsFromRolesR1013() *backendgroup.Registry {
	if p == nil {
		return nil
	}
	idx := p.donorIndex()
	if idx == nil || idx.masterID == "" || len(idx.donors) == 0 {
		return nil
	}
	// R1014: без реального RPC-транспорта раскладка не «исполнима». Требуем
	// RPCEnabled у мастера и отбрасываем доноров, про которых уже известно, что
	// их rpc-server не running/listening (неизвестный старый образ не режем).
	if p.metricsMgr == nil {
		return nil
	}
	// R1014/R1044: RPCEnabled приходит из llama.cpp-метрик поллера
	// (`llamaMetrics`), а не из агентских `metrics`; читаем тот же снимок,
	// что и остальные RPC-потребители.
	masterMetrics, masterOK := p.metricsMgr.SnapshotLlamaCppMetrics(idx.masterID)
	if !masterOK || masterMetrics == nil || !masterMetrics.RPCEnabled {
		return nil
	}
	donors := make([]string, 0, len(idx.donors))
	for donor, master := range idx.donors {
		if master != idx.masterID {
			continue
		}
		running, listening, _, known := p.cppworkerRPCNode(donor)
		if known && (!running || (!listening && p.donorServingLayersR885(donor) == 0)) {
			continue
		}
		donors = append(donors, donor)
	}
	if len(donors) == 0 {
		return nil
	}
	sort.Strings(donors)
	members := make([]types.BackendGroupMemberConfig, 0, len(donors)+1)
	members = append(members, types.BackendGroupMemberConfig{
		BackendID: idx.masterID,
		Role:      types.BackendGroupRoleMaster,
	})
	for _, donor := range donors {
		members = append(members, types.BackendGroupMemberConfig{
			BackendID: donor,
			Role:      types.BackendGroupRoleWorker,
		})
	}
	groups := []types.BackendGroupConfig{{
		ID:       "rpc-" + idx.masterID,
		Model:    "*",
		Strategy: "layer",
		Reason:   "RPC-раскладка по ролям main + donor (P2)",
		Members:  members,
	}}
	return backendgroup.NewWithModelInfo(groups, p.groupMemberInfoR92, p.groupModelInfoR104)
}

// shardedBackendGroupsR1013 — группы, по которым проверяется и исполняется
// sharded: явно настроенная группа важнее производной от ролей.
func (p *Proxy) shardedBackendGroupsR1013(model string) *backendgroup.Registry {
	bg := p.backendGroupsR92()
	if bg != nil && bg.HasGroupForModel(model) {
		return bg
	}
	if derived := p.derivedBackendGroupsFromRolesR1013(); derived != nil && derived.HasGroupForModel(model) {
		return derived
	}
	return bg
}

// DerivedBackendGroupStatusesR1013 — состояния групп, выведенных из ролей
// main+donor (R1013/R1014), для /api/v1/placement. Это не конфиг и не
// заменяет `groups`: производная группа не редактируется через PUT, но
// оператору видно, что именно sharded собирается исполнять в P2.
func (p *Proxy) DerivedBackendGroupStatusesR1013() []backendgroup.GroupState {
	derived := p.derivedBackendGroupsFromRolesR1013()
	if derived == nil {
		return nil
	}
	return derived.States()
}
