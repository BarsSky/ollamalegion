// loop_test.go — R774 (2026-11-26): автоматический обход и его предохранители.
package fanctl

import (
	"errors"
	"testing"
)

func TestR774_LoopAppliesOnHeat(t *testing.T) {
	l := NewLoop(DefaultProfile(), LoopConfig{})
	var applied []int
	apply := func(d int) error { applied = append(applied, d); return nil }
	duty, reason, err := l.Step(80, true, -1, apply, nil)
	if err != nil {
		t.Fatalf("Step: %v", err)
	}
	if duty != 85 || reason != "initial" || len(applied) != 1 {
		t.Fatalf("первый шаг = %d (%s), применено %v", duty, reason, applied)
	}
	// Та же температура — применять нечего (не дёргаем sysfs зря).
	if duty, reason, _ := l.Step(80, true, 85, apply, nil); duty != -1 || reason != "curve_unchanged" {
		t.Fatalf("повтор без изменений должен быть no-op: %d (%s)", duty, reason)
	}
}

func TestR774_LoopSensorLossRestoresAutoOnce(t *testing.T) {
	l := NewLoop(DefaultProfile(), LoopConfig{MaxUnknownTicks: 2})
	restores := 0
	restore := func() error { restores++; return nil }
	if _, reason, _ := l.Step(0, false, 60, nil, restore); reason != "sensor_lost" || restores != 0 {
		t.Fatalf("первый пропуск не должен возвращать автоматику: %s, restores=%d", reason, restores)
	}
	if _, reason, _ := l.Step(0, false, 60, nil, restore); reason != "sensor_lost_restore_auto" || restores != 1 {
		t.Fatalf("потеря сенсора дольше порога обязана вернуть автоматику: %s, restores=%d", reason, restores)
	}
	// Повторно автоматику не дёргаем на каждом шаге.
	if _, reason, _ := l.Step(0, false, 60, nil, restore); reason != "sensor_lost" || restores != 1 {
		t.Fatalf("повторный restore недопустим: %s, restores=%d", reason, restores)
	}
}

func TestR774_LoopApplyErrorIsVisibleAndRetried(t *testing.T) {
	l := NewLoop(DefaultProfile(), LoopConfig{})
	boom := errors.New("sysfs is read-only")
	apply := func(d int) error { return boom }
	duty, reason, err := l.Step(80, true, -1, apply, nil)
	if err == nil || reason != "initial_apply_failed" || duty != 85 {
		t.Fatalf("ошибка применения обязана быть видна: %d (%s), err=%v", duty, reason, err)
	}
	if l.LastError() != boom.Error() {
		t.Fatalf("LastError = %q", l.LastError())
	}
	// Следующий шаг повторяет решение (перегрев не «забыт»).
	okApply := func(d int) error { return nil }
	if duty, reason, err := l.Step(82, true, -1, okApply, nil); err != nil || duty < 85 {
		t.Fatalf("решение должно повториться: %d (%s), err=%v", duty, reason, err)
	}
}

func TestR774_LoopDefaults(t *testing.T) {
	l := NewLoop(DefaultProfile(), LoopConfig{})
	if l.Interval().Seconds() != 5 {
		t.Fatalf("интервал по умолчанию = %v", l.Interval())
	}
	cfg := LoopConfig{}
	if cfg.maxUnknown() != 3 {
		t.Fatalf("порог потери сенсора по умолчанию = %d", cfg.maxUnknown())
	}
}
