package balancer

import (
	"reflect"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR1196_BackendUseShadowClassification(t *testing.T) {
	cases := []struct {
		name     string
		status   types.BackendStatus
		disabled bool
		excluded bool
		reasons  []string
	}{
		{"enabled healthy", types.StatusHealthy, false, false, nil},
		{"disabled healthy", types.StatusHealthy, true, true, []string{exclusionReasonDisabledByOperator}},
		{"enabled unhealthy", types.StatusUnhealthy, false, true, []string{exclusionReasonNotHealthy}},
		{"disabled unhealthy", types.StatusUnhealthy, true, true, []string{exclusionReasonDisabledByOperator, exclusionReasonNotHealthy}},
	}
	for _, tc := range cases {
		excluded, reasons := classifyBackendUseShadow(tc.status, tc.disabled)
		if excluded != tc.excluded || !reflect.DeepEqual(reasons, tc.reasons) {
			t.Fatalf("%s: got (%v, %v), want (%v, %v)", tc.name, excluded, reasons, tc.excluded, tc.reasons)
		}
	}
}
