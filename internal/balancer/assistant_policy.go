// assistant_policy.go — R1049: per-backend strict-assistant telemetry,
// recommendation and policy helpers.
//
// Policy is operator-controlled and stored by API/overrides; this file only
// classifies request traffic and computes the visible recommendation. The
// hardware score R908 stays untouched.
package balancer

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"ollama-loadbalancer/internal/agentadapter"
	"ollama-loadbalancer/pkg/types"
)

const (
	assistantWindowR1049        = 24 * time.Hour
	assistantLargeArgBytesR1049 = 4 * 1024
	assistantWeakScoreR1049     = 40.0
)

type assistantTelemetryRecR1049 struct {
	WindowStart    time.Time
	ToolRequests   int
	ToolCalls      int
	LargeToolCalls int
	MaxArgBytes    int
	LastToolAt     time.Time
}

// assistantFactsFromRequestR1049 extracts tool workload facts once while the
// request body is already parsed by parseRequestBody.
func assistantFactsFromRequestR1049(req map[string]interface{}) (hasTools bool, toolCalls int, maxArgBytes int) {
	if tools, ok := req["tools"].([]interface{}); ok && len(tools) > 0 {
		hasTools = true
	}
	msgs, _ := req["messages"].([]interface{})
	for _, raw := range msgs {
		m, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		tcs, _ := m["tool_calls"].([]interface{})
		for _, rawTC := range tcs {
			tc, ok := rawTC.(map[string]interface{})
			if !ok {
				continue
			}
			fn, _ := tc["function"].(map[string]interface{})
			args := fn["arguments"]
			size := 0
			switch v := args.(type) {
			case string:
				size = len(v)
			default:
				if b, err := json.Marshal(args); err == nil {
					size = len(b)
				}
			}
			toolCalls++
			if size > maxArgBytes {
				maxArgBytes = size
			}
		}
	}
	return hasTools, toolCalls, maxArgBytes
}

// assistantFactsFromBodyR1049 — fallback for router paths (LlamaCppRouter) where
// the body was read by the handler and no parsedRequest is in the context.
func assistantFactsFromBodyR1049(body []byte) *parsedRequest {
	if len(body) == 0 {
		return nil
	}
	var req map[string]interface{}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil
	}
	hasTools, toolCalls, maxArg := assistantFactsFromRequestR1049(req)
	return &parsedRequest{HasTools: hasTools, ToolCalls: toolCalls, MaxToolArgBytes: maxArg}
}

// prepareAssistantPolicyR1049 — единая точка для router-путей и generic proxy:
// записать tool-нагрузку и выставить/снять заголовок строгого режима по
// фактической политике бэкенда.
func (p *Proxy) prepareAssistantPolicyR1049(r *http.Request, backendID string, body []byte) {
	parsed := parsedRequestOf(r)
	if parsed == nil {
		parsed = assistantFactsFromBodyR1049(body)
	}
	// Если тело уже было разобрано в ServeHTTP, факты там полнее; для router-
	// пути без parsedRequest разбираем bodyBuf. RawBody сохраняет возможность
	// adapter-детектору увидеть Cline-маркер и на generic-пути.
	if parsed == nil {
		return
	}
	if len(body) == 0 && len(parsed.RawBody) > 0 {
		body = parsed.RawBody
	}
	p.recordAssistantTelemetryR1049(backendID, parsed)
	if r == nil {
		return
	}
	// Always clear all policy headers: only the balancer may set per-backend
	// policy, and only an agent adapter may supply agent-specific hints.
	r.Header.Del(types.AssistantPolicyHeader)
	r.Header.Del(types.RuntimePolicyHeader)
	r.Header.Del(types.AdapterHintHeader)
	if !parsed.HasTools && parsed.ToolCalls == 0 {
		return
	}
	b, ok := p.GetBackendSnapshot(backendID)
	if !ok || b == nil {
		return
	}
	if strings.EqualFold(strings.TrimSpace(b.AssistantPolicy), types.AssistantPolicyStrict) {
		r.Header.Set(types.AssistantPolicyHeader, types.AssistantPolicyStrict)
		// R1099: client-specific strict-assistant wording belongs to the agent
		// adapter. The core R1049 policy remains capability-based; only Cline
		// gets the Cline/PowerShell hint and other agents get no hint.
		if agent, hint := agentadapter.AssistantHintForRequest(r, body); hint != "" {
			if encoded := types.EncodeAdapterHintHeader(types.AdapterHint{
				Agent: agent, StrictAssistant: hint,
			}); encoded != "" {
				r.Header.Set(types.AdapterHintHeader, encoded)
			}
		}
	}
	rp := runtimePolicyForBackendR1061(b)
	// Send the new envelope only if there is at least one explicit runtime
	// policy field; assistant-only legacy deployments keep working through the
	// old header above.
	if !runtimePolicyEmptyR1061(rp) && (rp.ToolLoopGuard != nil || strings.TrimSpace(rp.ClientGuidance) != "") {
		if encoded := types.EncodeRuntimePolicyHeader(rp); encoded != "" {
			r.Header.Set(types.RuntimePolicyHeader, encoded)
		}
	}
}

func newAssistantTelemetryRecR1049(now time.Time) *assistantTelemetryRecR1049 {
	return &assistantTelemetryRecR1049{WindowStart: now}
}

// recordAssistantTelemetryR1049 — накопить tool-нагрузку по бэкенду.
// Вызывается на пути proxyRequest, где бэкенд уже выбран.
func (p *Proxy) recordAssistantTelemetryR1049(backendID string, parsed *parsedRequest) {
	if p == nil || backendID == "" || parsed == nil {
		return
	}
	if !parsed.HasTools && parsed.ToolCalls == 0 {
		return
	}
	now := time.Now()
	p.assistantTelemetryMu.Lock()
	defer p.assistantTelemetryMu.Unlock()
	if p.assistantTelemetry == nil {
		p.assistantTelemetry = make(map[string]*assistantTelemetryRecR1049)
	}
	rec := p.assistantTelemetry[backendID]
	if rec == nil || now.Sub(rec.WindowStart) >= assistantWindowR1049 {
		rec = newAssistantTelemetryRecR1049(now)
		p.assistantTelemetry[backendID] = rec
	}
	if parsed.HasTools {
		rec.ToolRequests++
	}
	rec.ToolCalls += parsed.ToolCalls
	if parsed.MaxToolArgBytes > 0 {
		if parsed.MaxToolArgBytes > rec.MaxArgBytes {
			rec.MaxArgBytes = parsed.MaxToolArgBytes
		}
		if parsed.MaxToolArgBytes >= assistantLargeArgBytesR1049 {
			rec.LargeToolCalls++
		}
	}
	rec.LastToolAt = now
}

// AssistantTelemetrySnapshotR1049 — снимок для UI/рекомендации.
func (p *Proxy) AssistantTelemetrySnapshotR1049(backendID string) types.AssistantTelemetry {
	out := types.AssistantTelemetry{WindowHours: int(assistantWindowR1049 / time.Hour)}
	if p == nil || backendID == "" {
		return out
	}
	now := time.Now()
	p.assistantTelemetryMu.Lock()
	defer p.assistantTelemetryMu.Unlock()
	rec := p.assistantTelemetry[backendID]
	if rec == nil {
		return out
	}
	if now.Sub(rec.WindowStart) >= assistantWindowR1049 {
		delete(p.assistantTelemetry, backendID)
		return out
	}
	out.ToolRequests = rec.ToolRequests
	out.ToolCalls = rec.ToolCalls
	out.LargeToolCalls = rec.LargeToolCalls
	out.MaxToolArgBytes = rec.MaxArgBytes
	if !rec.LastToolAt.IsZero() {
		out.LastToolAt = rec.LastToolAt.UTC().Format(time.RFC3339)
	}
	return out
}

func recommendAssistantR1049(potential *types.BackendPotential, t types.AssistantTelemetry) *types.AssistantRecommendation {
	rec := &types.AssistantRecommendation{
		Level: "insufficient",
	}
	if potential != nil && potential.Known {
		rec.PotentialLevel = potential.Level
		rec.PotentialScore = potential.Score
	}
	if potential == nil || !potential.Known || potential.Confidence < 0.5 {
		rec.Reasons = append(rec.Reasons, "potential_unknown")
		return rec
	}
	weak := strings.EqualFold(potential.Level, "C") || strings.EqualFold(potential.Level, "D") ||
		potential.Score < assistantWeakScoreR1049
	if weak {
		rec.Reasons = append(rec.Reasons, "low_potential")
	}
	toolTraffic := t.ToolRequests > 0 || t.ToolCalls > 0
	if toolTraffic {
		rec.Reasons = append(rec.Reasons, "tool_workload")
	}
	if t.LargeToolCalls > 0 {
		rec.Reasons = append(rec.Reasons, "large_tool_calls")
	}
	if weak && toolTraffic {
		rec.Recommended = true
		rec.Level = "recommended"
		return rec
	}
	if toolTraffic {
		rec.Level = "optional"
	} else {
		rec.Level = "insufficient"
		if len(rec.Reasons) == 0 {
			rec.Reasons = append(rec.Reasons, "no_tool_traffic")
		}
	}
	return rec
}

// assistantInfoForR1049 — policy + recommendation + telemetry for one backend.
func (p *Proxy) assistantInfoForR1049(b *types.Backend, potential *types.BackendPotential) *types.AssistantInfo {
	if b == nil {
		return nil
	}
	policy := strings.TrimSpace(b.AssistantPolicy)
	if policy == "" {
		policy = types.AssistantPolicyOff
	}
	info := &types.AssistantInfo{Policy: policy}
	if b.AssistantPolicyAt != nil {
		info.UpdatedAt = b.AssistantPolicyAt.UTC().Format(time.RFC3339)
	}
	info.UpdatedBy = b.AssistantPolicyBy
	telemetry := p.AssistantTelemetrySnapshotR1049(b.ID)
	info.Telemetry = &telemetry
	info.Recommendation = recommendAssistantR1049(potential, telemetry)
	return info
}
