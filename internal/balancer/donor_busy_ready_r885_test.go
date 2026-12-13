// donor_busy_ready_r885_test.go — R885 (2026-12-12).
//
// Занятый донор не принимает TCP-пробу (rpc-server держит одно соединение) и
// рапортует listening=false, хотя уже исполняет слои нашей модели. Гард считал
// его мёртвым и гасил раскладку сразу после успешной загрузки; следующая
// загрузка шла локально — живой симптом «опять раскладка маленькая».
package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func setBusyLayoutMetricsR885(p *Proxy, state string) {
	p.metricsMgr.mu.Lock()
	defer p.metricsMgr.mu.Unlock()
	p.metricsMgr.llamaMetrics["main-1"] = &types.LlamaCppMetrics{
		RPCEnabled: true,
		LoadedModels: []types.LlamaCppModel{{
			Name:  "Ternary-Bonsai-2.5-27B-Q2_0",
			State: state,
			DeviceLayers: []types.DeviceLayerRange{{
				Device: "RPC0", Node: testDonorAddr, From: 36, To: 64, Count: 29,
			}},
		}},
	}
}

func setDonorRPCSelfReportR885(p *Proxy, running, listening bool) {
	p.metricsMgr.mu.Lock()
	defer p.metricsMgr.mu.Unlock()
	p.metricsMgr.llamaMetrics["donor-1"] = &types.LlamaCppMetrics{
		RPCNode: &types.RPCNodeStatus{Enabled: true, Running: running, Listening: listening, Port: 50052},
	}
}

func TestR885_BusyDonorStaysInLayout(t *testing.T) {
	p, _ := newLayoutGuardTestProxy(t, types.BackendRoleMain, types.BackendRoleDonor)
	setBusyLayoutMetricsR885(p, "loaded")
	setDonorRPCSelfReportR885(p, false, false)

	// R861 пропускал бы донора (running/listening=false), но 29 слоёв на нём —
	// доказательство, что узел работает. Адрес обязан остаться в составе.
	got := p.layoutDonorServers()
	if len(got) != 1 || got[0] != testDonorAddr {
		t.Fatalf("layoutDonorServers = %v, want [%s]: занятый донор выпал из раскладки",
			got, testDonorAddr)
	}

	// А пока модель грузится (state=loading), факт слоёв не считается: раскладку
	// нельзя удерживать по прошлой/неполной раскладке (R870).
	setBusyLayoutMetricsR885(p, "loading")
	setDonorRPCSelfReportR885(p, false, false)
	if got := p.layoutDonorServers(); len(got) != 0 {
		t.Fatalf("layoutDonorServers = %v при loading, want []: загрузка не должна удерживать раскладку", got)
	}
}

func TestR885_BusyDonorProbeFailKeepsRPCLayoutEnabled(t *testing.T) {
	p, rec := newLayoutGuardTestProxy(t, types.BackendRoleMain, types.BackendRoleDonor)
	// Донор готов по R861 (running+listening) — это состояние ДО захвата
	// соединения; после загрузки проба перестаёт подключаться.
	setDonorRPCSelfReportR885(p, true, true)
	setBusyLayoutMetricsR885(p, "loaded")
	setReachability(p) // проба мертва: ни одного живого адреса
	degraded, reason := p.EnsureRPCLayout("main-1")
	if degraded {
		t.Fatalf("раскладка деградировала при занятом доноре: %s", reason)
	}
	if !rec.enabled() {
		t.Fatal("rpcEnabled=false: гард выключил раскладку у занятого донора — следующая загрузка уйдёт локально")
	}
	if got := rec.servers(); len(got) != 1 || got[0] != testDonorAddr {
		t.Fatalf("rpcServers = %v, want [%s]", got, testDonorAddr)
	}
}

func TestR885_DeadDonorWithoutActualLayersStillDisabled(t *testing.T) {
	// Обратная сторона правила: без фактических слоёв мёртвый донор должен
	// по-прежнему отключать раскладку — иначе вернём SIGABRT на загрузке.
	p, rec := newLayoutGuardTestProxy(t, types.BackendRoleMain, types.BackendRoleDonor)
	setDonorRPCSelfReportR885(p, true, true)
	setReachability(p)

	if degraded, _ := p.EnsureRPCLayout("main-1"); !degraded {
		t.Fatal("мёртвый донор без слоёв не должен считаться живым")
	}
	if rec.enabled() {
		t.Fatal("rpcEnabled=true при мёртвом доноре без фактических слоёв")
	}
}
