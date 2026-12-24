package slotplan

import (
	"context"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// TestR1113_WaitingVisibleWhenMinClassBusy — до R1113 Status показывал waiting=0
// именно тогда, когда слоты минимального класса заняты (условие было обратным).
func TestR1113_WaitingVisibleWhenMinClassBusy(t *testing.T) {
	comp, err := Compile(testPlan(
		types.SlotPlanClass{Name: "chat", Count: 1, Ctx: 8192},
		types.SlotPlanClass{Name: "agent", Count: 1, Ctx: 65536},
	), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(comp)
	first, err := m.Acquire(context.Background(), 4096, "")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()

	gotCh := make(chan *Lease, 1)
	go func() {
		l, _ := m.Acquire(context.Background(), 4096, "")
		gotCh <- l
	}()
	deadline := time.Now().Add(time.Second)
	var status []types.SlotClassStatus
	for time.Now().Before(deadline) {
		status = m.Status()
		for _, cl := range status {
			if cl.Name == "chat" && cl.Waiting == 1 && cl.Active == 1 {
				goto found
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("waiting was not reported for busy chat class: %+v", status)
found:
	first.Release()
	second := <-gotCh
	if second == nil {
		t.Fatal("waiting acquire did not complete")
	}
	second.Release()
	status = m.Status()
	for _, cl := range status {
		if cl.Name == "chat" && cl.Waiting != 0 {
			t.Fatalf("waiting did not clear: %+v", cl)
		}
	}
}

// TestR1113_StatusReportsSessionSlotMapping — Status отдаёт не только счётчики,
// но и конкретный слот + request/session/chat.
func TestR1113_StatusReportsSessionSlotMapping(t *testing.T) {
	comp, err := Compile(testPlan(
		types.SlotPlanClass{Name: "agent", Count: 1, Ctx: 65536},
		types.SlotPlanClass{Name: "chat", Count: 1, Ctx: 8192},
	), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(comp)
	ctx := WithRequestMeta(context.Background(), RequestMeta{
		RequestID: "req-abc", SessionID: "sess-1", ChatID: "chat-1", Client: "agent-client",
	})
	lease, err := m.Acquire(ctx, 4096, "chat")
	if err != nil {
		t.Fatal(err)
	}
	status := m.Status()
	var found types.SlotAssignment
	for _, cl := range status {
		if cl.Name != "chat" {
			continue
		}
		if len(cl.ActiveSlots) != 1 {
			t.Fatalf("chat ActiveSlots = %+v", cl.ActiveSlots)
		}
		found = cl.ActiveSlots[0]
	}
	if found.RequestID != "req-abc" || found.SessionID != "sess-1" || found.ChatID != "chat-1" ||
		found.Client != "agent-client" || found.Class != "chat" || found.Ctx != 8192 {
		t.Fatalf("slot assignment = %+v", found)
	}
	lease.Release()
	for _, cl := range m.Status() {
		if len(cl.ActiveSlots) != 0 {
			t.Fatalf("assignment not cleared after release: %+v", cl.ActiveSlots)
		}
	}
}
