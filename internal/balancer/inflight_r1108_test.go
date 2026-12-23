package balancer

import (
	"net/http/httptest"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

func TestR1108_InflightRegistryTracksNonStreamAndChat(t *testing.T) {
	reg := newInflightRegistry()
	reg.Begin(types.InflightRequest{
		RequestID:  "req-1",
		ClientName: "Python/3.11 aiohttp/3.13.2",
		ClientIP:   "172.19.0.1",
		Model:      "Qwen4-35B-A3B-UD-Q4_K_M",
		Stream:     false,
	})
	reg.SetSession("req-1", "sess-1")
	reg.SetChat("req-1", ChatIdentityR910{ID: "chat-1", Key: "ck-1", Source: "conversation"})
	reg.SetPhase("req-1", stageUpstreamR477)

	if !reg.HasSession("sess-1") {
		t.Fatal("HasSession=false для active non-stream запроса")
	}
	snap := reg.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("Snapshot len=%d, want 1", len(snap))
	}
	if snap[0].SessionID != "sess-1" || snap[0].ChatKey != "ck-1" || snap[0].Phase != stageUpstreamR477 {
		t.Fatalf("неполная запись: %+v", snap[0])
	}
	act := reg.SessionActivity()["sess-1"]
	if act.ActiveRequests != 1 || act.ActiveStreams != 0 || act.Phase != stageUpstreamR477 {
		t.Fatalf("SessionActivity=%+v", act)
	}
	cl := reg.ClientActivity()["172.19.0.1::Python/3.11 aiohttp/3.13.2"]
	if cl.Requests != 1 || cl.Streams != 0 {
		t.Fatalf("ClientActivity=%+v", cl)
	}
	reg.Finish("req-1")
	if reg.ActiveCount() != 0 || reg.HasSession("sess-1") {
		t.Fatal("запись не снята Finish")
	}
}

func TestR1108_StageChangeUpdatesInflightPhase(t *testing.T) {
	reg := newInflightRegistry()
	reg.Begin(types.InflightRequest{RequestID: "req-stage", Model: "m"})
	req := httptest.NewRequest("POST", "/api/chat", nil)
	req = withInflightRequestR1108(req, reg, "req-stage")
	req = withStageTrackerR477(req, newStageTrackerR477())
	SetStageR477(req.Context(), stageUpstreamR477)
	snap := reg.Snapshot()
	if len(snap) != 1 || snap[0].Phase != stageUpstreamR477 {
		t.Fatalf("phase не обновился из SetStageR477: %+v", snap)
	}
}

func TestR1108_NonStreamVisibleInRecentClientsPastTTL(t *testing.T) {
	reg := newInflightRegistry()
	p := &Proxy{
		recentClients: map[string]*types.RecentClient{
			"172.19.0.1::Python/3.11 aiohttp/3.13.2": {
				ClientName:    "Python/3.11 aiohttp/3.13.2",
				ClientIP:      "172.19.0.1",
				UserAgent:     "Python/3.11 aiohttp/3.13.2",
				RequestCount:  1,
				LastRequestAt: time.Now().Add(-2 * time.Minute),
			},
		},
		inflight: reg,
	}
	reg.Begin(types.InflightRequest{
		RequestID:  "req-long",
		ClientName: "Python/3.11 aiohttp/3.13.2",
		ClientIP:   "172.19.0.1",
		Model:      "Qwen4-35B-A3B-UD-Q4_K_M",
		Stream:     false,
	})
	got := p.getRecentClients()
	if len(got) != 1 {
		t.Fatalf("recentClients=%d, want 1: %+v", len(got), got)
	}
	if got[0].ActiveRequests != 1 || got[0].ActiveStreams != 0 {
		t.Fatalf("active fields=%+v", got[0])
	}
	if time.Since(got[0].LastRequestAt) > time.Minute {
		t.Fatalf("LastRequestAt не обновлён активным запросом: %v", got[0].LastRequestAt)
	}
	reg.Finish("req-long")
	if got = p.getRecentClients(); len(got) != 0 {
		t.Fatalf("после Finish старый клиент должен скрыться, got=%+v", got)
	}
}

func TestR1108_SessionCleanupKeepsActiveNonStreamSession(t *testing.T) {
	reg := newInflightRegistry()
	sm := NewSessionManagerWithTTL(15*time.Minute, 5*time.Minute)
	defer sm.Stop()
	sm.Set("sess-active", "bk-1", "m", "Python/3.11 aiohttp/3.13.2", "172.19.0.1", "ua")
	sm.mu.Lock()
	if s := sm.sessions["sess-active"]; s != nil {
		s.LastRequestAt = time.Now().Add(-10 * time.Minute)
	}
	sm.mu.Unlock()

	reg.Begin(types.InflightRequest{RequestID: "req-active", Model: "m", Stream: false})
	reg.SetSession("req-active", "sess-active")
	sm.SetActiveChecker(reg.HasSession)
	sm.cleanup()
	if _, ok := sm.GetSnapshot("sess-active"); !ok {
		t.Fatal("cleanup удалил сессию с active non-stream запросом")
	}

	reg.Finish("req-active")
	sm.cleanup()
	if _, ok := sm.GetSnapshot("sess-active"); ok {
		t.Fatal("cleanup не удалил простаивающую сессию после завершения запроса")
	}
}
