package balancer

import (
	"fmt"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// TestR1123_CallUsageSlotAndTotals — запрос с токенами и слотом виден в
// activeRequestList, после завершения попадает в recentCalls, а суммы
// складываются по клиенту и сессии. Тексты промпта/ответа в записи не входят.
func TestR1123_CallUsageSlotAndTotals(t *testing.T) {
	p := &Proxy{
		inflight:      newInflightRegistry(),
		metricsMgr:    NewMetricsManager(),
		tokensByModel: make(map[string]*ModelTokenUsage),
	}
	p.metricsMgr.llamaMetrics["bk"] = &types.LlamaCppMetrics{
		LoadedModels: []types.LlamaCppModel{{
			Name:  "m",
			State: "loaded",
			SlotClasses: []types.SlotClassStatus{{
				Name: "agent1", Count: 2, Ctx: 98304, Active: 1,
				ActiveSlots: []types.SlotAssignment{{
					RequestID: "req-1", SessionID: "sess-1", ChatID: "chat-1",
					Client: "OpenWebUI", Class: "agent1", Slot: 1, Ctx: 98304,
				}},
			}},
		}},
	}

	p.inflight.Begin(types.InflightRequest{
		RequestID: "req-1", SessionID: "sess-1", ParentSessionID: "parent-1",
		ChatID: "chat-1", ClientKey: "client-1", ClientName: "OpenWebUI",
		ClientIP: "10.0.0.5", Model: "m", Stream: true,
		PromptTokens: 1000, PromptTokensSource: "estimate",
	})
	active := p.GetActiveRequestListR1108()
	if len(active) != 1 {
		t.Fatalf("activeRequestList = %+v", active)
	}
	if active[0].Slot == nil || active[0].Slot.Class != "agent1" || active[0].Slot.Slot != 1 || active[0].Slot.Ctx != 98304 {
		t.Fatalf("slot не привязан к активному вызову: %+v", active[0].Slot)
	}

	// Usage воркера: фактические prompt/completion заменяют оценку.
	p.recordTokenUsageForRequestR1123("req-1", "m", 1200, 50)
	p.inflight.SetStatusR1123("req-1", 200)
	p.finishInflightRequestR1123("req-1")

	recent := p.GetRecentCallsR1123()
	if len(recent) != 1 {
		t.Fatalf("recentCalls = %+v", recent)
	}
	r := recent[0]
	if r.PromptTokens != 1200 || r.CompletionTokens != 50 || r.TotalTokens != 1250 {
		t.Fatalf("tokens в recentCall = %d/%d/%d, want 1200/50/1250", r.PromptTokens, r.CompletionTokens, r.TotalTokens)
	}
	if r.PromptTokensSource != "worker" {
		t.Fatalf("source = %q, want worker", r.PromptTokensSource)
	}
	if r.Slot == nil || r.Slot.Class != "agent1" || r.Slot.Slot != 1 {
		t.Fatalf("slot потерян в recentCall: %+v", r.Slot)
	}
	if r.Status != 200 || r.FinishedAt == nil {
		t.Fatalf("status/finishedAt не записаны: %+v", r)
	}
	if r.ParentSessionID != "parent-1" {
		t.Fatalf("parentSessionId = %q", r.ParentSessionID)
	}

	clients, sessions := p.GetUsageTotalsR1123()
	if len(clients) != 1 || clients[0].PromptTokens != 1200 || clients[0].CompletionTokens != 50 || clients[0].Requests != 1 {
		t.Fatalf("usage by client = %+v", clients)
	}
	if len(sessions) != 1 || sessions[0].SessionID != "sess-1" || sessions[0].PromptTokens != 1200 {
		t.Fatalf("usage by session = %+v", sessions)
	}
}

// TestR1123_FailedPreflightNotInCostTotals — 413 не должен завышать стоимость:
// попытка видна в recentCalls, но prompt-токены в сумму потребления не идут.
func TestR1123_FailedPreflightNotInCostTotals(t *testing.T) {
	p := &Proxy{inflight: newInflightRegistry()}
	p.inflight.Begin(types.InflightRequest{
		RequestID: "req-413", SessionID: "sess-413", ClientKey: "c-413",
		ClientName: "OpenWebUI", Model: "m", PromptTokens: 5000, PromptTokensSource: "tokenizer",
	})
	p.inflight.SetStatusR1123("req-413", 413)
	p.finishInflightRequestR1123("req-413")

	recent := p.GetRecentCallsR1123()
	if len(recent) != 1 || recent[0].Status != 413 {
		t.Fatalf("recentCalls = %+v", recent)
	}
	clients, sessions := p.GetUsageTotalsR1123()
	if len(clients) != 1 || clients[0].Requests != 1 || clients[0].PromptTokens != 0 {
		t.Fatalf("413 попал в token cost: clients=%+v", clients)
	}
	if len(sessions) != 1 || sessions[0].PromptTokens != 0 {
		t.Fatalf("413 попал в session cost: %+v", sessions)
	}
}

// TestR1123_UsageTotalsBounded — лента и карты ограничены, а не растут без
// предела при долгой работе.
func TestR1123_UsageTotalsBounded(t *testing.T) {
	reg := newInflightRegistry()
	for i := 0; i < maxRecentCallsR1123+20; i++ {
		id := fmt.Sprintf("req-%d", i)
		reg.Begin(types.InflightRequest{RequestID: id})
		_, _ = reg.FinishAndSnapshotR1123(id, nil)
	}
	if got := len(reg.RecentSnapshotR1123()); got != maxRecentCallsR1123 {
		t.Fatalf("recentCalls = %d, want cap %d", got, maxRecentCallsR1123)
	}
}
