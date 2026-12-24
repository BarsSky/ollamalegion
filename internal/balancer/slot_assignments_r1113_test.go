package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// TestR1113_SlotAssignmentsReachInflightAndSessions — снимок воркера
// (SlotClasses[].ActiveSlots) должен привязываться к activeRequestList и
// /api/v1/sessions, чтобы WebUI показывал, какая сессия какой слот заняла.
func TestR1113_SlotAssignmentsReachInflightAndSessions(t *testing.T) {
	p := &Proxy{metricsMgr: NewMetricsManager(), inflight: newInflightRegistry()}
	p.metricsMgr.mu.Lock()
	p.metricsMgr.llamaMetrics["backend-1"] = &types.LlamaCppMetrics{
		LoadedModels: []types.LlamaCppModel{{
			Name: "Qwen4",
			SlotClasses: []types.SlotClassStatus{{
				Name: "agent1", Count: 1, Ctx: 131072, Active: 1,
				ActiveSlots: []types.SlotAssignment{{
					Slot: 0, Class: "agent1", Ctx: 131072,
					RequestID: "req-1", SessionID: "sess-1", ChatID: "chat-1", Client: "node",
				}},
			}},
		}},
	}
	p.metricsMgr.mu.Unlock()
	p.inflight.Begin(types.InflightRequest{RequestID: "req-1", SessionID: "sess-1", ChatID: "chat-1", Model: "Qwen4"})

	reqs := p.GetActiveRequestListR1108()
	if len(reqs) != 1 || reqs[0].Slot == nil {
		t.Fatalf("activeRequestList lost slot mapping: %+v", reqs)
	}
	if reqs[0].Slot.Slot != 0 || reqs[0].Slot.Class != "agent1" || reqs[0].Slot.SessionID != "sess-1" {
		t.Fatalf("unexpected slot mapping: %+v", reqs[0].Slot)
	}

	activity := p.GetSessionActivityR1108()
	act := activity["sess-1"]
	if len(act.Slots) != 1 || act.Slots[0].RequestID != "req-1" || act.Slots[0].Ctx != 131072 {
		t.Fatalf("session activity lost slot mapping: %+v", act)
	}
}
