//go:build llama_stub

// rpc_bindings_r862_test.go — R862 (2026-12-07): явная связка «мастер → доноры».
//
// Требование владельца: «переработать следует сразу по варианту точного выбора
// принадлежности к мастеру донора». Здесь проверяются правила выбора состава,
// потому что именно они решают, какие слои уедут на какой узел:
//
//  1. запись в карте — источник истины для ЭТОГО мастера (в т.ч. пустая = «нет
//     доноров»);
//  2. один донор — один мастер;
//  3. без записи мастер получает только НЕпривязанных доноров (обратная
//     совместимость со схемой «только роли»);
//  4. роль donor остаётся условием участия.
package balancer

import (
	"reflect"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// r862BindingsProxy — два мастера и два донора без отчётов RPC-узлов.
//
// Метрик RPCNode нет намеренно: «узел ещё не отчитался» — это НЕ «узел мёртв»
// (R861-проверка живости пропускается, адрес берётся из host записи). Тесты
// состава не должны зависеть от состояния сети.
func r862BindingsProxy(t *testing.T) *Proxy {
	t.Helper()
	p := &Proxy{
		config:     &types.LoadBalancerConfig{},
		backends:   map[string]*BackendState{},
		metricsMgr: NewMetricsManager(),
	}
	add := func(id, host, role string) {
		p.backends[id] = &BackendState{Backend: &types.Backend{
			ID: id, Host: host, Type: types.BackendTypeLlamaCpp,
			Status: types.StatusHealthy, Role: role,
		}}
	}
	add("m1", "10.0.0.1", types.BackendRoleMain)
	add("m2", "10.0.0.2", types.BackendRoleMain)
	add("d1", "10.0.0.11", types.BackendRoleDonor)
	add("d2", "10.0.0.12", types.BackendRoleDonor)
	p.rebuildDonorIndexR304()
	return p
}

// addrOfR862 — адрес узла в том виде, в котором его получает мастер.
func addrOfR862(p *Proxy, id string) string {
	return p.donorServerAddrR862(p.GetBackend(id))
}

// TestR862_BindingWinsOverRoleInference — запись в карте решает, а не «наименьший
// ID мастера»: иначе оба мастера получили бы одних и тех же доноров.
func TestR862_BindingWinsOverRoleInference(t *testing.T) {
	p := r862BindingsProxy(t)
	p.SetRPCBindings(map[string][]string{"m1": {"d1"}, "m2": {"d2"}})

	if got, want := p.layoutDonorServersForR862("m1"), []string{addrOfR862(p, "d1")}; !reflect.DeepEqual(got, want) {
		t.Fatalf("m1 получил %v, ожидалось %v", got, want)
	}
	if got, want := p.layoutDonorServersForR862("m2"), []string{addrOfR862(p, "d2")}; !reflect.DeepEqual(got, want) {
		t.Fatalf("m2 получил %v, ожидалось %v", got, want)
	}
}

// TestR862_EmptyBindingMeansNoDonors — пустой список у мастера это ОСОЗНАННОЕ
// «доноров нет», а не «забыли указать»: иначе снять раскладку было бы невозможно.
func TestR862_EmptyBindingMeansNoDonors(t *testing.T) {
	p := r862BindingsProxy(t)
	p.SetRPCBindings(map[string][]string{"m1": {}})
	if got := p.layoutDonorServersForR862("m1"); len(got) != 0 {
		t.Fatalf("явно пустая связка не должна давать доноров: %v", got)
	}
}

// TestR862_DonorBelongsToOneMasterOnly — донор, привязанный к m1, не попадает к
// m2. Причина физическая: один rpc-server держит одно соединение мастера, и
// второй получал бы слои из чужого процесса (см. listen(sockfd, 1)).
func TestR862_DonorBelongsToOneMasterOnly(t *testing.T) {
	p := r862BindingsProxy(t)
	p.SetRPCBindings(map[string][]string{"m1": {"d1"}})

	if got, want := p.layoutDonorServersForR862("m2"), []string{addrOfR862(p, "d2")}; !reflect.DeepEqual(got, want) {
		t.Fatalf("m2 получил %v, ожидалось %v (d1 принадлежит m1)", got, want)
	}
	// Явная попытка отдать того же донора второму мастеру не должна сработать
	// даже если карту отредактировали руками: побеждает первый по алфавиту.
	p.SetRPCBindings(map[string][]string{"m1": {"d1"}, "m2": {"d1", "d2"}})
	if got := p.layoutDonorServersForR862("m2"); !reflect.DeepEqual(got, []string{addrOfR862(p, "d2")}) {
		t.Fatalf("один донор ушёл двум мастерам: m2 = %v", got)
	}
	if owner := p.masterBoundToDonorR862("d1"); owner != "m1" {
		t.Fatalf("владелец d1 = %q, ожидалось m1", owner)
	}
}

// TestR862_LegacyRolesStillWork — пока связок нет, поведение прежнее: все доноры.
// Без этого уже настроенный стенд после обновления остался бы без доноров.
func TestR862_LegacyRolesStillWork(t *testing.T) {
	p := r862BindingsProxy(t)
	want := []string{addrOfR862(p, "d1"), addrOfR862(p, "d2")}
	for _, master := range []string{"m1", "m2"} {
		if got := p.layoutDonorServersForR862(master); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s без связок получил %v, ожидалось %v", master, got, want)
		}
	}
}

// TestR862_NormalizeDropsGarbage — мусор в карте не должен доезжать до раскладки.
func TestR862_NormalizeDropsGarbage(t *testing.T) {
	p := r862BindingsProxy(t)
	p.SetRPCBindings(map[string][]string{
		" m1 ": {" d1 ", "", "d1", "m1"}, // пробелы, пустой, дубль, самопривязка
		"":     {"d2"},                   // пустой мастер
	})
	got := p.RPCBindings()
	if !reflect.DeepEqual(got, map[string][]string{"m1": {"d1"}}) {
		t.Fatalf("нормализация карты неверна: %v", got)
	}
}

// TestR862_DonorIndexUsesBinding — от «чей это донор» зависит запрет донору
// держать свою копию модели (R304), поэтому индекс обязан учитывать связку.
func TestR862_DonorIndexUsesBinding(t *testing.T) {
	p := r862BindingsProxy(t)
	p.SetRPCBindings(map[string][]string{"m2": {"d1"}})
	if got := p.donorMasterIDR304("d1"); got != "m2" {
		t.Fatalf("мастер донора d1 = %q, ожидалось m2 (связка важнее вывода)", got)
	}
	if got := p.donorMasterIDR304("d2"); got != "m1" {
		t.Fatalf("непривязанный донор d2 = %q, ожидалось m1 (прежнее правило)", got)
	}
	if got := p.DonorMarkR304("d1").MasterBackendID; got != "m2" {
		t.Fatalf("панель покажет мастера %q, ожидалось m2", got)
	}
}

// TestR862_PreviewCountsPlannedDonor — план (dryRun) обязан показывать адрес
// донора, которому роль donor ещё НЕ выставлена: её выставит применение. Иначе
// оператор видит «серверов нет» и отказывается от правильной связки.
func TestR862_PreviewCountsPlannedDonor(t *testing.T) {
	p := r862BindingsProxy(t)
	if !p.SetBackendRole("d1", types.BackendRoleStandalone) {
		t.Fatal("не удалось выставить standalone")
	}
	p.SetRPCBindings(map[string][]string{"m1": {"d1"}})
	if got := p.layoutDonorServersForR862("m1"); len(got) != 0 {
		t.Fatalf("без роли donor применение не должно включать узел: %v", got)
	}
	if got, want := p.PreviewDonorServersR862("m1", []string{"d1"}), []string{addrOfR862(p, "d1")}; !reflect.DeepEqual(got, want) {
		t.Fatalf("план обязан показать адрес будущего донора: %v, ожидалось %v", got, want)
	}
}
