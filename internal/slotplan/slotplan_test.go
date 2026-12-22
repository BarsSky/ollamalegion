package slotplan

import (
	"context"
	"errors"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

func testPlan(classes ...types.SlotPlanClass) *types.SlotPlan {
	total := 0
	for _, c := range classes {
		total += c.Count * c.Ctx
	}
	return &types.SlotPlan{
		Version:  types.SlotPlanVersion,
		TotalCtx: total,
		Classes:  classes,
	}
}

func TestR1101_CompileArbitraryPlan(t *testing.T) {
	// Не 8 слотов и не зашитые 2/6: произвольная форма должна работать.
	p := testPlan(
		types.SlotPlanClass{Name: "a", Count: 1, Ctx: 32768},
		types.SlotPlanClass{Name: "b", Count: 3, Ctx: 4096},
	)
	p.Reserve = 8192
	p.TotalCtx += p.Reserve
	comp, err := Compile(p, Limits{ModelMaxCtx: 131072})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if got := comp.SlotCount(); got != 4 {
		t.Fatalf("SlotCount = %d, want 4", got)
	}
	if got := comp.MaxSlotCtx(); got != 32768 {
		t.Fatalf("MaxSlotCtx = %d, want 32768", got)
	}
	if len(comp.Slots) != 4 || comp.Slots[0].Class != "a" || comp.Slots[3].Class != "b" {
		t.Fatalf("unexpected slots: %+v", comp.Slots)
	}
}

func TestR1101_CompileRejectsInvalidPlans(t *testing.T) {
	cases := []struct {
		name string
		plan *types.SlotPlan
		lim  Limits
	}{
		{"nil", nil, Limits{}},
		{"version", &types.SlotPlan{Version: 2, TotalCtx: 16384, Classes: []types.SlotPlanClass{{Name: "a", Count: 1, Ctx: 16384}}}, Limits{}},
		{"empty classes", &types.SlotPlan{Version: 1, TotalCtx: 16384}, Limits{}},
		{"ctx not 256", testPlan(types.SlotPlanClass{Name: "a", Count: 1, Ctx: 16385}), Limits{}},
		{"count zero", testPlan(types.SlotPlanClass{Name: "a", Count: 0, Ctx: 16384}), Limits{}},
		{"duplicate class", &types.SlotPlan{Version: 1, TotalCtx: 32768, Classes: []types.SlotPlanClass{{Name: "a", Count: 1, Ctx: 16384}, {Name: "a", Count: 1, Ctx: 16384}}}, Limits{}},
		{"over total", &types.SlotPlan{Version: 1, TotalCtx: 16384, Classes: []types.SlotPlanClass{{Name: "a", Count: 1, Ctx: 16384}, {Name: "b", Count: 1, Ctx: 16384}}}, Limits{}},
		{"over reserve", &types.SlotPlan{Version: 1, TotalCtx: 32768, Reserve: 24576, Classes: []types.SlotPlanClass{{Name: "a", Count: 1, Ctx: 16384}}}, Limits{}},
		{"reserve step", &types.SlotPlan{Version: 1, TotalCtx: 32768, Reserve: 100, Classes: []types.SlotPlanClass{{Name: "a", Count: 1, Ctx: 16384}}}, Limits{}},
		{"over model ctx", testPlan(types.SlotPlanClass{Name: "a", Count: 1, Ctx: 32768}), Limits{ModelMaxCtx: 16384}},
		{"over total limit", testPlan(types.SlotPlanClass{Name: "a", Count: 1, Ctx: 32768}), Limits{MaxTotalCtx: 16384}},
		{"over slots", testPlan(types.SlotPlanClass{Name: "a", Count: 3, Ctx: 1024}), Limits{MaxSlots: 2}},
		{"policy", &types.SlotPlan{Version: 1, TotalCtx: 16384, Policy: "bogus", Classes: []types.SlotPlanClass{{Name: "a", Count: 1, Ctx: 16384}}}, Limits{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := Validate(tc.plan, tc.lim); err == nil {
				t.Fatalf("Validate() = nil, want error")
			}
		})
	}
}

// R1101: малый запрос не занимает большой слот, даже если он свободен, и ждёт
// свой минимальный класс. Большой запрос тем временем занимает большой слот.
func TestR1101_BestFitNoSpillPrefersSmallAndWaits(t *testing.T) {
	plan := testPlan(
		types.SlotPlanClass{Name: "chat", Count: 2, Ctx: 16384},
		types.SlotPlanClass{Name: "agent", Count: 1, Ctx: 131072},
	)
	comp, err := Compile(plan, Limits{ModelMaxCtx: 262144})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	m := NewManager(comp)

	l1, err := m.Acquire(context.Background(), 8192, "")
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}
	l2, err := m.Acquire(context.Background(), 8192, "")
	if err != nil {
		t.Fatalf("acquire 2: %v", err)
	}
	if l1.Cap != 16384 || l2.Cap != 16384 {
		t.Fatalf("small requests used caps %d,%d, want 16384", l1.Cap, l2.Cap)
	}

	// Третий малый запрос не должен получить свободный 131k-слот.
	ctx, cancel := context.WithCancel(context.Background())
	thirdCh := make(chan *Lease, 1)
	errCh := make(chan error, 1)
	go func() {
		l, err := m.Acquire(ctx, 8192, "")
		if err != nil {
			errCh <- err
			return
		}
		thirdCh <- l
	}()
	select {
	case l := <-thirdCh:
		t.Fatalf("small request got cap=%d while 16k slots are busy (must wait, not spill)", l.Cap)
	case <-time.After(50 * time.Millisecond):
	}

	// Большой запрос получает большой слот, пока малый ждёт.
	big, err := m.Acquire(context.Background(), 32768, "")
	if err != nil {
		t.Fatalf("big acquire: %v", err)
	}
	if big.Cap != 131072 {
		t.Fatalf("big cap = %d, want 131072", big.Cap)
	}
	l1.Release()

	select {
	case l := <-thirdCh:
		if l.Cap != 16384 {
			t.Fatalf("waiting small request got cap=%d, want 16384", l.Cap)
		}
		l.Release()
	case err := <-errCh:
		t.Fatalf("waiting small request failed: %v", err)
	case <-time.After(time.Second):
		t.Fatal("small request was not woken after 16k slot released")
	}
	cancel()
	big.Release()
	l2.Release()
}

// R1101: AllowSpill — явное разрешение оператора; без него spill вверх запрещён.
func TestR1101_ExplicitSpillPermission(t *testing.T) {
	noSpill := testPlan(
		types.SlotPlanClass{Name: "small", Count: 1, Ctx: 16384, AllowSpill: false},
		types.SlotPlanClass{Name: "large", Count: 1, Ctx: 131072},
	)
	comp, err := Compile(noSpill, Limits{})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	m := NewManager(comp)
	if _, err := m.Acquire(context.Background(), 8192, ""); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	if _, err := m.Acquire(ctx, 8192, ""); !errors.Is(err, ErrAllSlotsBusy) {
		t.Fatalf("no-spill acquire err = %v, want ErrAllSlotsBusy (large slot must remain free)", err)
	}

	spill := testPlan(
		types.SlotPlanClass{Name: "small", Count: 1, Ctx: 16384, AllowSpill: true},
		types.SlotPlanClass{Name: "large", Count: 1, Ctx: 131072},
	)
	comp, err = Compile(spill, Limits{})
	if err != nil {
		t.Fatalf("Compile spill: %v", err)
	}
	m = NewManager(comp)
	if _, err := m.Acquire(context.Background(), 8192, ""); err != nil {
		t.Fatal(err)
	}
	l, err := m.Acquire(context.Background(), 8192, "")
	if err != nil {
		t.Fatalf("spill acquire: %v", err)
	}
	if l.Cap != 131072 {
		t.Fatalf("spill cap = %d, want 131072", l.Cap)
	}
	l.Release()
}

func TestR1101_PriorityWaitersOnFreedLargeSlot(t *testing.T) {
	plan := testPlan(
		types.SlotPlanClass{Name: "high", Count: 1, Ctx: 16384, Priority: 10, AllowSpill: true},
		types.SlotPlanClass{Name: "low", Count: 1, Ctx: 16384, Priority: 0, AllowSpill: true},
		types.SlotPlanClass{Name: "big", Count: 1, Ctx: 131072},
	)
	comp, err := Compile(plan, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(comp)
	highSlot, err := m.Acquire(context.Background(), 8192, "high")
	if err != nil {
		t.Fatal(err)
	}
	lowSlot, err := m.Acquire(context.Background(), 8192, "low")
	if err != nil {
		t.Fatal(err)
	}
	big, err := m.Acquire(context.Background(), 32768, "")
	if err != nil {
		t.Fatal(err)
	}
	highWait := make(chan *Lease, 1)
	lowWait := make(chan *Lease, 1)
	go func() { l, _ := m.Acquire(context.Background(), 8192, "high"); highWait <- l }()
	go func() { l, _ := m.Acquire(context.Background(), 8192, "low"); lowWait <- l }()
	// Дождаться, пока оба waiter'а реально встали в очередь, иначе тест
	// проверяет гонку планировщика, а не приоритет.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		n := len(m.waiters)
		m.mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	m.mu.Lock()
	n := len(m.waiters)
	m.mu.Unlock()
	if n < 2 {
		t.Fatalf("waiters queued = %d, want 2", n)
	}
	big.Release()
	var highLease *Lease
	select {
	case l := <-highWait:
		if l == nil || l.Class != "big" {
			t.Fatalf("high-priority waiter got %#v, want big spill slot", l)
		}
		highLease = l
	case <-time.After(time.Second):
		t.Fatal("high-priority waiter was not served")
	}
	select {
	case l := <-lowWait:
		if l != nil {
			l.Release()
		}
		t.Fatal("low-priority waiter must not jump ahead of high-priority waiter")
	case <-time.After(20 * time.Millisecond):
	}
	if highLease != nil {
		highLease.Release()
	}
	highSlot.Release()
	lowSlot.Release()
}

func TestR1101_ClassHintAndUnknownClass(t *testing.T) {
	plan := testPlan(
		types.SlotPlanClass{Name: "chat", Count: 1, Ctx: 16384},
		types.SlotPlanClass{Name: "agent", Count: 1, Ctx: 131072, Priority: 10},
	)
	comp, err := Compile(plan, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(comp)
	l, err := m.Acquire(context.Background(), 8192, "agent")
	if err != nil {
		t.Fatalf("hint acquire: %v", err)
	}
	if l.Class != "agent" || l.Cap != 131072 {
		t.Fatalf("hint lease = %+v, want agent/131072", l)
	}
	l.Release()
	if _, err := m.Acquire(context.Background(), 8192, "missing"); !errors.Is(err, ErrUnknownClass) {
		t.Fatalf("unknown class err = %v, want ErrUnknownClass", err)
	}
	if _, err := m.Acquire(context.Background(), 131072, "chat"); err == nil {
		t.Fatal("chat class with 16k accepted 131k need")
	}
}
