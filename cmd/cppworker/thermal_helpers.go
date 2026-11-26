// thermal_helpers.go — R775b: помощники обдува cppworker.
package main

import (
	"context"
	"os/exec"
)

type thermalExecRunner struct{}

func (thermalExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}

func contextBackground() context.Context { return context.Background() }
