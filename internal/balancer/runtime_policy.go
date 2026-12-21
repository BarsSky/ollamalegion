package balancer

import (
	"strings"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// runtimePolicyCloneR1061 makes a deep copy because the policy contains a
// pointer and is read under backend state locks.
func runtimePolicyCloneR1061(p types.RuntimePolicy) types.RuntimePolicy {
	out := p
	if p.ToolLoopGuard != nil {
		g := *p.ToolLoopGuard
		if g.Limit != nil {
			n := *g.Limit
			g.Limit = &n
		}
		out.ToolLoopGuard = &g
	}
	return out
}

func normalizeAssistantPolicyR1061(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), types.AssistantPolicyStrict) {
		return types.AssistantPolicyStrict
	}
	return types.AssistantPolicyOff
}

func runtimePolicyEmptyR1061(p types.RuntimePolicy) bool {
	if strings.TrimSpace(p.AssistantPolicy) != "" {
		return false
	}
	if p.ToolLoopGuard != nil {
		return false
	}
	return strings.TrimSpace(p.ClientGuidance) == ""
}

func runtimePolicyForBackendR1061(b *types.Backend) types.RuntimePolicy {
	if b == nil {
		return types.RuntimePolicy{}
	}
	var p types.RuntimePolicy
	if b.RuntimePolicy != nil {
		p = runtimePolicyCloneR1061(*b.RuntimePolicy)
	}
	// Old installations only have AssistantPolicy. Keep it visible in the
	// unified runtime policy without requiring a manual migration.
	if strings.TrimSpace(p.AssistantPolicy) == "" {
		p.AssistantPolicy = normalizeAssistantPolicyR1061(b.AssistantPolicy)
	}
	p.Version = types.RuntimePolicyVersion
	return p
}

// RuntimePolicySnapshotR1061 returns the effective runtime policy and metadata
// for API/UI without exposing mutable backend state.
func (p *Proxy) RuntimePolicySnapshotR1061(backendID string) *types.RuntimePolicyInfo {
	if p == nil || backendID == "" {
		return nil
	}
	b, ok := p.GetBackendSnapshot(backendID)
	if !ok || b == nil {
		return nil
	}
	return runtimePolicyInfoForBackendR1061(b)
}

func runtimePolicyInfoForBackendR1061(b *types.Backend) *types.RuntimePolicyInfo {
	if b == nil {
		return nil
	}
	p := runtimePolicyForBackendR1061(b)
	info := &types.RuntimePolicyInfo{Policy: p}
	if b.RuntimePolicyAt != nil {
		info.UpdatedAt = b.RuntimePolicyAt.UTC().Format(time.RFC3339)
	} else if b.AssistantPolicyAt != nil {
		info.UpdatedAt = b.AssistantPolicyAt.UTC().Format(time.RFC3339)
	}
	info.UpdatedBy = b.RuntimePolicyBy
	if info.UpdatedBy == "" {
		info.UpdatedBy = b.AssistantPolicyBy
	}
	return info
}

// SetBackendRuntimePolicyR1061 stores the unified per-backend policy and keeps
// the legacy AssistantPolicy fields as a compatibility mirror.
func (p *Proxy) SetBackendRuntimePolicyR1061(backendID string, policy types.RuntimePolicy, at time.Time, by string) bool {
	if p == nil || backendID == "" {
		return false
	}
	policy = runtimePolicyCloneR1061(policy)
	policy.AssistantPolicy = normalizeAssistantPolicyR1061(policy.AssistantPolicy)
	policy.Version = types.RuntimePolicyVersion
	p.mu.Lock()
	state, ok := p.backends[backendID]
	if !ok || state == nil || state.Backend == nil {
		p.mu.Unlock()
		return false
	}
	state.mu.Lock()
	state.Backend.RuntimePolicy = &policy
	state.Backend.AssistantPolicy = policy.AssistantPolicy
	if at.IsZero() {
		state.Backend.RuntimePolicyAt = nil
		state.Backend.AssistantPolicyAt = nil
	} else {
		t := at.UTC()
		state.Backend.RuntimePolicyAt = &t
		state.Backend.AssistantPolicyAt = &t
	}
	state.Backend.RuntimePolicyBy = by
	state.Backend.AssistantPolicyBy = by
	state.mu.Unlock()
	p.mu.Unlock()
	p.scheduleSave()
	return true
}
