package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR1202_DisabledDonorLeavesIndexAndLayout(t *testing.T) {
	p, _ := newLayoutGuardTestProxy(t, types.BackendRoleMain, types.BackendRoleDonor)
	p.rebuildDonorIndexR304()
	if !p.isDonorR304("donor-1") {
		t.Fatal("enabled donor must be in donor index")
	}
	if got := p.layoutDonorServers(); len(got) == 0 {
		t.Fatal("enabled donor must be offered to layout")
	}
	if !p.SetBackendDisabled("donor-1", true, "operator test") {
		t.Fatal("SetBackendDisabled failed")
	}
	if p.isDonorR304("donor-1") {
		t.Fatal("disabled donor must leave donor index immediately")
	}
	if got := p.layoutDonorServers(); len(got) != 0 {
		t.Fatalf("disabled donor still offered to layout: %v", got)
	}
	if got := p.layoutDonorServersForR862("main-1"); len(got) != 0 {
		t.Fatalf("disabled donor still offered to bound master: %v", got)
	}
}

func TestR1207_DisabledDonorDrainsLayout(t *testing.T) {
	p, rec := newLayoutGuardTestProxy(t, types.BackendRoleMain, types.BackendRoleDonor)
	setReachability(p, testDonorAddr)
	if degraded, reason := p.EnsureRPCLayout("main-1"); degraded {
		t.Fatalf("initial live donor layout degraded: %s", reason)
	}
	if !rec.enabled() {
		t.Fatal("initial layout was not enabled")
	}
	if !p.SetBackendDisabled("donor-1", true, "operator test") {
		t.Fatal("SetBackendDisabled failed")
	}
	degraded, reason := p.EnsureRPCLayout("main-1")
	if degraded {
		t.Fatalf("no-donor layout should disable cleanly, got degraded: %s", reason)
	}
	if rec.enabled() {
		t.Fatal("disabled donor remained in rpcServers; layout was not drained")
	}
}
