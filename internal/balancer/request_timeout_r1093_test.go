//go:build llama_stub

package balancer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

type timeoutErrR1093 struct{}

func (timeoutErrR1093) Error() string   { return "i/o timeout" }
func (timeoutErrR1093) Timeout() bool   { return true }
func (timeoutErrR1093) Temporary() bool { return true }

func TestR1093RequestTimeoutDoesNotMarkBackendUnhealthy(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"deadline exceeded", context.DeadlineExceeded, true},
		{"wrapped deadline", fmt.Errorf("upstream: %w", context.DeadlineExceeded), true},
		{"awaiting headers", errors.New("net/http: timeout awaiting response headers"), true},
		{"net timeout", timeoutErrR1093{}, true},
		{"first byte marker", errors.New("first byte timeout"), true},
		{"connection refused", errors.New("dial tcp: connect: connection refused"), false},
		{"client cancel is separate", context.Canceled, false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		if got := isRequestTimeBudgetErr(c.err); got != c.want {
			t.Errorf("%s: isRequestTimeBudgetErr(%v)=%v, want %v", c.name, c.err, got, c.want)
		}
	}
}

func TestR1093HeartbeatDoesNotSpamCapacityLog(t *testing.T) {
	p := bareProxyR501()
	p.backends["b"] = &BackendState{Backend: &types.Backend{
		ID:                           "b",
		Type:                         types.BackendTypeLlamaCpp,
		Status:                       types.StatusHealthy,
		RuntimeModelSlots:            2,
		RuntimeCapacityOperatorSet:   true,
		RuntimeMaxConcurrentRequests: 0,
		NodeClaimedCapacity:          1,
	}}
	buf := logger.NewCaptureBuffer()
	restore := logger.CaptureToBuffer(buf)
	defer restore()
	for i := 0; i < 5; i++ {
		p.AdoptCapacityFromNode("b", 1)
	}
	if strings.Contains(buf.String(), "зафиксирована заявка узла о вместимости") {
		t.Fatalf("unchanged node claim logged on every heartbeat: %s", buf.String())
	}
	b, _ := p.GetBackendSnapshot("b")
	if b.RuntimeMaxConcurrentRequests != 0 || !b.RuntimeCapacityOperatorSet {
		t.Fatalf("heartbeat overwrote auto: runtime=%d operatorSet=%v", b.RuntimeMaxConcurrentRequests, b.RuntimeCapacityOperatorSet)
	}
}

func TestR1093FirstByteWarnIsAdvisory(t *testing.T) {
	t.Setenv("LB_FIRST_BYTE_WARN_SEC", "")
	if got := firstByteWarnAfter(); got != 120*time.Second {
		t.Fatalf("default warn=%v, want 120s", got)
	}
	t.Setenv("LB_FIRST_BYTE_WARN_SEC", "42")
	if got := firstByteWarnAfter(); got != 42*time.Second {
		t.Fatalf("warn override=%v, want 42s", got)
	}
	t.Setenv("LB_FIRST_BYTE_WARN_SEC", "0")
	if got := firstByteWarnAfter(); got != 0 {
		t.Fatalf("warn disabled=%v, want 0", got)
	}
}
