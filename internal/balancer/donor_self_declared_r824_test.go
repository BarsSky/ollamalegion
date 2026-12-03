//go:build llama_stub

// donor_self_declared_r824_test.go — R824 (2026-12-02): донор по ФАКТУ узла.
//
// ЖИВОЙ ФАКТ (стенд). cppworker-cyborg: роль в панели не объявлена (role=""),
// но на машине поднят свой узел раскладки (rpc_server enabled/running/listening),
// поэтому воркер в /api/models отвечает donor=true, can_load_own_models=false,
// donor_reason="rpc_server_enabled" и отказывает в импорте модели
// (`409 donor_cannot_host_models`). Балансер же строил пометку ТОЛЬКО по роли:
// панель показывала donor=false, canLoadOwnModels=true, «Поделиться моделью»
// предлагала этот узел приёмником — и перенос падал уже после открытия потока.
//
// Проверяется:
//  1. узел без роли, но с поднятым узлом → пометка «донор по факту», свои копии
//     запрещены, причина машинная (rpc_server_enabled), пояснение есть;
//  2. узел без роли и без узла → обычный узел (пометки нет, копии разрешены);
//  3. роль donor остаётся ГЛАВНОЙ: у неё своя причина и своё пояснение, а
//     «самометка» не подменяет роль.
package balancer

import (
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// r824MarkOf — пометка донора для единственного бэкенда node-1.
func r824MarkOf(t *testing.T, role string, nodeUp bool) DonorMarkR304 {
	t.Helper()
	p, _ := newRPCNodeTestProxy(t, role)
	p.rebuildDonorIndexR304()
	if nodeUp {
		reportNodeUp(p, "node-1", 50052)
	}
	return p.DonorMarkR304("node-1")
}

// TestR824_SelfDeclaredDonorIsReported — узел раскладки без роли: копии запрещены.
func TestR824_SelfDeclaredDonorIsReported(t *testing.T) {
	mark := r824MarkOf(t, types.BackendRoleStandalone, true)

	if mark.Donor {
		t.Errorf("роль donor не объявлена — Donor обязан остаться false, получили true")
	}
	if !mark.SelfDeclaredDonor {
		t.Fatalf("узел раскладки поднят, а самометка не выставлена: %+v — панель снова предложит его приёмником", mark)
	}
	if mark.SelfDeclaredReason != donorSelfDeclaredReasonR824 {
		t.Errorf("SelfDeclaredReason = %q, want %q", mark.SelfDeclaredReason, donorSelfDeclaredReasonR824)
	}
	if mark.CanHostOwnModels {
		t.Error("CanHostOwnModels = true при поднятом узле: воркер такой импорт отвергнет")
	}
	if strings.TrimSpace(mark.Note) == "" {
		t.Error("пояснения нет: оператор увидит запрет без причины")
	}
}

// TestR824_PlainNodeIsNotDonor — без роли и без узла поведение прежнее.
func TestR824_PlainNodeIsNotDonor(t *testing.T) {
	mark := r824MarkOf(t, "", false)

	if mark.Donor || mark.SelfDeclaredDonor {
		t.Errorf("обычный узел помечен донором: %+v", mark)
	}
	if !mark.CanHostOwnModels {
		t.Error("обычному узлу запретили свои копии — это сломало бы загрузку")
	}
	if mark.Note != "" {
		t.Errorf("у обычного узла появилось пояснение донора: %q", mark.Note)
	}
}

// TestR824_RoleDonorStaysPrimary — роль donor главнее самометки.
func TestR824_RoleDonorStaysPrimary(t *testing.T) {
	mark := r824MarkOf(t, types.BackendRoleDonor, true)

	if !mark.Donor {
		t.Fatal("роль donor потеряна: пометка обязана называть роль")
	}
	if mark.SelfDeclaredDonor {
		t.Error("у роли donor не должно быть самометки: это другая причина и другой совет оператору")
	}
	if mark.SelfDeclaredReason != "" {
		t.Errorf("SelfDeclaredReason у роли donor = %q, want пусто", mark.SelfDeclaredReason)
	}
}

// TestR824_SelfDeclaredDonorBlocksShareTarget — тот же запрет, каким его видит
// перенос модели: узел-донор приёмником не выбирается (проверка без сети).
func TestR824_SelfDeclaredDonorBlocksShareTarget(t *testing.T) {
	p, _ := newRPCNodeTestProxy(t, types.BackendRoleStandalone)
	reportNodeUp(p, "node-1", 50052)

	mark := p.DonorMarkR304("node-1")
	if !mark.SelfDeclaredDonor || mark.CanHostOwnModels {
		t.Fatalf("приёмник-донор не запрещён: %+v", mark)
	}
	// Снятие узла (оператор погасил rpc-server) возвращает узел в обычные: тот же
	// бэкенд, другой факт — пометка обязана исчезнуть без перезапуска.
	p.metricsMgr.mu.Lock()
	delete(p.metricsMgr.llamaMetrics, "node-1")
	p.metricsMgr.mu.Unlock()
	if after := p.DonorMarkR304("node-1"); after.SelfDeclaredDonor || !after.CanHostOwnModels {
		t.Errorf("после снятия узла пометка осталась: %+v", after)
	}
}

// TestR828_SelfDeclaredDonorIsNotExecutor — донор ПО ФАКТУ исключён из выбора
// исполнителя/загрузки.
//
// ЖИВОЙ ФАКТ (стенд 2026-12-02, тот же час). Балансер выбрал cyborg
// исполнителем для food-1.5b-v4-f16, авто-загрузка получила
// `409 donor_cannot_host_models`, клиент ждал 70 с и получил 503. Причина ровно
// эта: предикат «узел не имеет права держать копию» знал только роль.
func TestR828_SelfDeclaredDonorIsNotExecutor(t *testing.T) {
	p, _ := newRPCNodeTestProxy(t, types.BackendRoleStandalone)
	p.rebuildDonorIndexR304()
	if p.cannotHostModelR304("node-1") {
		t.Fatal("узел без поднятого rpc-server не должен исключаться из выбора")
	}

	reportNodeUp(p, "node-1", 50052)
	p.rebuildDonorIndexR304()
	if !p.isSelfDeclaredDonorR824("node-1") {
		t.Fatal("снимок не увидел поднятый rpc-server — селектор снова выберет донора")
	}
	if !p.cannotHostModelR304("node-1") {
		t.Fatal("донор по факту не исключён из исполнителей — живой 409/503 повторится")
	}

	// Узел погашен (оператор выключил rpc-server) — запрет обязан исчезнуть.
	p.metricsMgr.mu.Lock()
	delete(p.metricsMgr.llamaMetrics, "node-1")
	p.metricsMgr.mu.Unlock()
	p.rebuildDonorIndexR304()
	if p.cannotHostModelR304("node-1") {
		t.Fatal("после снятия узла запрет остался — исправный узел выпал бы из выбора")
	}
}

// TestR828_RoleDonorStillPriority — роль donor остаётся отдельным основанием:
// снимок «по факту» её не подменяет (флаг LB_DONOR_ALLOW_OWN_COPIES действует
// только на роль, как и раньше).
func TestR828_RoleDonorStillPriority(t *testing.T) {
	p, _ := newRPCNodeTestProxy(t, types.BackendRoleDonor)
	reportNodeUp(p, "node-1", 50052)
	p.rebuildDonorIndexR304()

	if !p.isDonorR304("node-1") {
		t.Fatal("роль donor потеряна снимком")
	}
	if p.isSelfDeclaredDonorR824("node-1") {
		t.Fatal("роль donor не должна попадать в «по факту» — это разные основания и разные советы оператору")
	}
	if !p.cannotHostModelR304("node-1") {
		t.Fatal("донор по роли обязан исключаться из исполнителей")
	}
}
