// prompt_channel_r1065.go — P1/R1065: model-facing bridge policy has one
// channel. Operator/bridge instructions are appended to the system message;
// they are never disguised as user messages or tool results.
//
// Client messages and tool results remain untouched. This helper only makes
// the existing system-policy injection points explicit and idempotent.
package main

import "strings"

// appendSystemPolicyR1065 appends policy to the current system message (or
// creates one) and returns both the updated messages and the resulting system
// text. Existing content is preserved; a policy already present is not
// duplicated.
func appendSystemPolicyR1065(msgs []chatMessage, system, policy string) ([]chatMessage, string) {
	policy = strings.TrimSpace(policy)
	if policy == "" {
		return msgs, system
	}
	system = strings.TrimSpace(system)
	if system == "" {
		system = strings.TrimSpace(extractSystemFromMessages(msgs))
	}
	if system == "" {
		system = policy
	} else if !strings.Contains(system, policy) {
		system += "\n\n" + policy
	}
	return upsertSystemMessage(msgs, system), system
}
