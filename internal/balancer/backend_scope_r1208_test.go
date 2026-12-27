package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR1208_BackendDisabledScope(t *testing.T) {
	p := newReplicationFreeProxyR379(t, "b-enabled", "b-disabled")
	p.SetBackendDisabled("b-disabled", true, "operator test")

	t.Setenv("LB_BACKEND_DISABLED_SCOPE", "")
	if !BackendGlobalExclusionEnabled() {
		t.Fatal("default scope must be global")
	}
	fit := p.placementFitForModel("scope-model")
	for _, id := range fit.FitBackends {
		if id == "b-disabled" {
			t.Fatalf("global scope admitted disabled backend into fit: %v", fit.FitBackends)
		}
	}

	t.Setenv("LB_BACKEND_DISABLED_SCOPE", "selection")
	if BackendGlobalExclusionEnabled() {
		t.Fatal("selection scope must disable global exclusion")
	}
	fit = p.placementFitForModel("scope-model")
	found := false
	for _, id := range fit.FitBackends {
		if id == "b-disabled" {
			found = true
		}
	}
	if !found {
		t.Fatalf("selection rollback should return disabled backend to placement: %v", fit.FitBackends)
	}
}

func TestR1208_SelectionRollbackKeepsDonorIndex(t *testing.T) {
	t.Setenv("LB_BACKEND_DISABLED_SCOPE", "selection")
	p, _ := newLayoutGuardTestProxy(t, types.BackendRoleMain, types.BackendRoleDonor)
	p.rebuildDonorIndexR304()
	p.SetBackendDisabled("donor-1", true, "operator test")
	if !p.isDonorR304("donor-1") {
		t.Fatal("selection rollback must keep donor role visible in index")
	}
	if len(p.layoutDonorServers()) == 0 {
		t.Fatal("selection rollback must keep disabled donor in layout list")
	}
}
