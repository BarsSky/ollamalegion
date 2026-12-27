package balancer

import (
	"reflect"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR1196_BackendUseShadowClassification(t *testing.T) {
	cases := []struct {
		name        string
		status      types.BackendStatus
		disabled    bool
		donorRole   bool
		groupWorker bool
		excluded    bool
		reasons     []string
	}{
		{"enabled healthy", types.StatusHealthy, false, false, false, false, nil},
		{"disabled healthy", types.StatusHealthy, true, false, false, true, []string{exclusionReasonDisabledByOperator}},
		{"enabled unhealthy", types.StatusUnhealthy, false, false, false, true, []string{exclusionReasonNotHealthy}},
		{"disabled unhealthy", types.StatusUnhealthy, true, false, false, true, []string{exclusionReasonDisabledByOperator, exclusionReasonNotHealthy}},
		{"empty status", "", false, false, false, true, []string{exclusionReasonEmptyStatus}},
		{"donor role", types.StatusHealthy, false, true, false, true, []string{exclusionReasonDonorRole}},
		{"group worker", types.StatusHealthy, false, false, true, true, []string{exclusionReasonGroupWorker}},
	}
	for _, tc := range cases {
		excluded, reasons := classifyBackendUseShadow(tc.status, tc.disabled, tc.donorRole, tc.groupWorker)
		if excluded != tc.excluded || !reflect.DeepEqual(reasons, tc.reasons) {
			t.Fatalf("%s: got (%v, %v), want (%v, %v)", tc.name, excluded, reasons, tc.excluded, tc.reasons)
		}
	}
}
