// agent_hint_r1099.go — decode the adapter-owned strict-assistant hint.
//
// The R1049 core policy is capability-based and generic. Client-specific
// wording (Cline/PowerShell here-string details) travels in a separate header
// set by the balancer only after a registered agent adapter identified the
// client. Other agents and non-strict loads receive no hint.
package main

import (
	"net/http"
	"strings"

	"ollama-loadbalancer/pkg/types"
)

// assistantAdapterHintForOptionsR1099 returns the hint only for strict
// assistant requests that actually declare tools; otherwise the generic path
// and non-Cline agents are untouched.
func assistantAdapterHintForOptionsR1099(opts chatPromptOptions) string {
	if !opts.StrictAssistant || len(opts.Tools) == 0 {
		return ""
	}
	return strings.TrimSpace(opts.AgentHint)
}

func agentHintFromRequestR1099(r *http.Request) string {
	if r == nil {
		return ""
	}
	h, err := types.DecodeAdapterHintHeader(r.Header.Get(types.AdapterHintHeader))
	if err != nil || h == nil {
		return ""
	}
	return strings.TrimSpace(h.StrictAssistant)
}
