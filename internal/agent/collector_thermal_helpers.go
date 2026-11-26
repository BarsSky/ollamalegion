// collector_thermal_helpers.go — R774o: assistant-функции для обдува агента.
package agent

import (
	"context"
	"crypto/subtle"
	"os/exec"
)

type osExecRunner struct{}

func (osExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}

func contextBackground() context.Context { return context.Background() }

// subtleEqual — сравнение токена без утечки длины по времени.
func subtleEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
