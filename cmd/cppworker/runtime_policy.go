package main

// runtime_policy_r1061.go — per-request runtime policy from the balancer.
//
// The balancer is the source of truth for the per-backend policy. The worker
// only applies fields present in the internal policy header; everything else
// falls back to the existing env defaults. No global state is mutated.

import (
	"net/http"
	"strings"

	"ollama-loadbalancer/pkg/types"
)

func runtimePolicyFromRequestR1061(r *http.Request) *types.RuntimePolicy {
	if r == nil {
		return nil
	}
	p, err := types.DecodeRuntimePolicyHeader(r.Header.Get(types.RuntimePolicyHeader))
	if err != nil {
		return nil
	}
	return p
}

// runtimeToolLoopPolicyForRequestR1061 returns effective R776 mode/limit for
// this request. Without a valid policy field it reproduces the old env
// behavior: limit 0/negative disables the guard.
func runtimeToolLoopPolicyForRequestR1061(r *http.Request) (mode string, limit int) {
	limit = toolLoopLimitR776()
	mode = types.ToolLoopGuardModeOn
	if limit <= 0 {
		mode = types.ToolLoopGuardModeOff
	}
	p := runtimePolicyFromRequestR1061(r)
	if p == nil || p.ToolLoopGuard == nil {
		return mode, limit
	}
	if m := types.NormalizeToolLoopGuardMode(p.ToolLoopGuard.Mode); m != "" {
		mode = m
	}
	if p.ToolLoopGuard.Limit != nil {
		n := *p.ToolLoopGuard.Limit
		if n >= 1 && n <= 50 {
			limit = n
		}
	}
	if limit <= 0 {
		mode = types.ToolLoopGuardModeOff
	}
	return mode, limit
}

// runtimeClientGuidanceForRequestR1061 returns the explicit per-backend
// client-guidance mode (on|off), or "" when the worker env default applies.
func runtimeClientGuidanceForRequestR1061(r *http.Request) string {
	p := runtimePolicyFromRequestR1061(r)
	if p == nil {
		return ""
	}
	return types.NormalizeClientGuidanceMode(strings.TrimSpace(p.ClientGuidance))
}
