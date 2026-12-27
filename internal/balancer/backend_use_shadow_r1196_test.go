package balancer

import (
	"os"
	"reflect"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR1196_BackendUseShadowClassification(t *testing.T) {
	cases := []struct {
		name           string
		status         types.BackendStatus
		disabled       bool
		donorRole      bool
		groupWorker    bool
		layoutReserved bool
		excluded       bool
		reasons        []string
	}{
		{"enabled healthy", types.StatusHealthy, false, false, false, false, false, nil},
		{"disabled healthy", types.StatusHealthy, true, false, false, false, true, []string{exclusionReasonDisabledByOperator}},
		{"enabled unhealthy", types.StatusUnhealthy, false, false, false, false, true, []string{exclusionReasonNotHealthy}},
		{"disabled unhealthy", types.StatusUnhealthy, true, false, false, false, true, []string{exclusionReasonDisabledByOperator, exclusionReasonNotHealthy}},
		{"empty status", "", false, false, false, false, true, []string{exclusionReasonEmptyStatus}},
		{"donor role", types.StatusHealthy, false, true, false, false, true, []string{exclusionReasonDonorRole}},
		{"group worker", types.StatusHealthy, false, false, true, false, true, []string{exclusionReasonGroupWorker}},
		{"layout reserved", types.StatusHealthy, false, true, false, true, true, []string{exclusionReasonDonorRole, exclusionReasonLayoutReserved}},
	}
	for _, tc := range cases {
		excluded, reasons := classifyBackendUseShadow(tc.status, tc.disabled, tc.donorRole, tc.groupWorker, tc.layoutReserved)
		if excluded != tc.excluded || !reflect.DeepEqual(reasons, tc.reasons) {
			t.Fatalf("%s: got (%v, %v), want (%v, %v)", tc.name, excluded, reasons, tc.excluded, tc.reasons)
		}
	}
}

// R1198: these data-plane/selector functions must consider Backend.Disabled.
// The list is explicit so a rename or a new bypass fails loudly.
var r1198DisabledSites = []struct{ file, fn string }{
	{"slot_manager.go", "tryAcquireSlotForModel"},
	{"slot_manager.go", "findModelOnAnyBackendNoVRAMCheck"},
	{"slot_manager.go", "selectAnyHealthy"},
	{"model_catalog.go", "findLeastLoadedOnDisk"},
	{"ollama_router.go", "getHealthyBackends"},
	{"ollama_router.go", "findBackendWithModel"},
	{"ollama_router.go", "findBackendsWithModel"},
	{"ollama_router.go", "selectAnyHealthy"},
	{"llamacpp_backend_helpers.go", "getLlamaCppBackends"},
	{"llamacpp_backend_helpers.go", "findModelOnLlamaCppBackend"},
	{"llamacpp_backend_helpers.go", "selectLlamaCppBackendExcluding"},
	{"llamacpp_backend_helpers.go", "selectAnyLlamaCppHealthy"},
	{"backend_registry.go", "findHealthyBackendForModel"},
	{"proxy.go", "serveHTTP"},
	{"auto_pull.go", "findBackendWithModelReady"},
	{"auto_pull.go", "findBestBackendForPull"},
	{"placement_fit.go", "placementFitForModel"},
	{"setup_plan.go", "planCandidatesR96"},
}

func TestR1198_DataPlaneSitesCheckDisabled(t *testing.T) {
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	funcs := parseBalancerFuncsR304(t, dir)
	for _, site := range r1198DisabledSites {
		fn, ok := funcs[site.file+"."+site.fn]
		if !ok {
			t.Errorf("%s: %s not found (renamed?)", site.file, site.fn)
			continue
		}
		if !fn.callsDisabledGuard {
			t.Errorf("%s: %s does not check Backend.Disabled — data-plane bypass", site.file, site.fn)
		}
	}
}
