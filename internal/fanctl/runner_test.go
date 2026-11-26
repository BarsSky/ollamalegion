// runner_test.go — R774 (2026-11-26): расписание обхода и остановка по контексту.
package fanctl

import (
	"context"
	"testing"
	"time"
)

func TestR774_LoopRunnerTick(t *testing.T) {
	applied := 0
	r := NewLoopRunner(DefaultProfile(), LoopConfig{},
		func() (int, bool) { return 82, true },
		func(d int) error { applied++; return nil },
		nil, nil)
	duty, reason, err := r.Tick()
	if err != nil || duty != 91 || reason != "initial" || applied != 1 {
		t.Fatalf("Tick = %d (%s), применено %d, err=%v", duty, reason, applied, err)
	}
	// Второй тик при той же температуре и текущих 85 — решений нет.
	r.currentDuty = func() int { return 91 }
	if duty, reason, _ := r.Tick(); duty != -1 || reason != "curve_unchanged" {
		t.Fatalf("повтор без изменений должен быть no-op: %d (%s)", duty, reason)
	}
}

func TestR774_LoopRunnerNoThermometerIsSensorLoss(t *testing.T) {
	restores := 0
	r := NewLoopRunner(DefaultProfile(), LoopConfig{MaxUnknownTicks: 1}, nil, nil,
		func() error { restores++; return nil }, nil)
	// MaxUnknownTicks=1: порог достигнут уже на первом шаге, поэтому сразу
	// возвращаем автоматику — без источника температуры ручной режим опасен.
	_, reason, _ := r.Tick()
	if reason != "sensor_lost_restore_auto" || restores != 1 {
		t.Fatalf("при пороге 1 шаг — возврат автоматики: %s (restores=%d)", reason, restores)
	}
	// Повторно режим BMC не переключаем на каждом шаге.
	_, reason, _ = r.Tick()
	if reason != "sensor_lost" || restores != 1 {
		t.Fatalf("повторный restore недопустим: %s (restores=%d)", reason, restores)
	}
}

func TestR774_LoopRunnerRunStopsOnContext(t *testing.T) {
	ticks := 0
	r := NewLoopRunner(DefaultProfile(), LoopConfig{Interval: 10 * time.Millisecond},
		func() (int, bool) { return 50, true },
		func(d int) error { ticks++; return nil }, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	time.Sleep(45 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run не остановился по отмене контекста")
	}
	if ticks == 0 {
		t.Fatal("обход не сделал ни одного шага")
	}
}

func TestR774_LoopRunnerJournal(t *testing.T) {
	var reasons []string
	r := NewLoopRunner(DefaultProfile(), LoopConfig{}, func() (int, bool) { return 90, true },
		func(d int) error { return nil }, nil, nil).
		WithJournal(func(d int, reason string, err error) { reasons = append(reasons, reason) })
	r.Tick()
	if len(reasons) != 1 || reasons[0] != "initial" {
		t.Fatalf("журнал решений не вызван: %v", reasons)
	}
}
