// apply_test.go — R774 (2026-11-26): исполнение и гистерезис.
//
// Проверяем ровно то, что нельзя проверить на живой машине без риска: команды,
// которые уйдут BMC, порядок записи sysfs, и что fail-safe возвращает автоматику.
package fanctl

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

type fakeWriter struct {
	files []string
	fail  bool
}

func (w *fakeWriter) WriteFile(path string, data []byte, perm os.FileMode) error {
	if w.fail {
		return errors.New("write failed")
	}
	w.files = append(w.files, path+"="+strings.TrimSpace(string(data)))
	return nil
}

type fakeRunner struct {
	calls [][]string
	fail  error
}

func (r *fakeRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, append([]string{name}, args...))
	if r.fail != nil {
		return nil, r.fail
	}
	return nil, nil
}

// TestR774_IPMIControlAndRestore — команды Supermicro и возврат авторежима.
func TestR774_IPMIControlAndRestore(t *testing.T) {
	r := &fakeRunner{}
	ctx := context.Background()
	if err := ApplyIPMI(ctx, r, "ipmitool", 70); err != nil {
		t.Fatalf("ApplyIPMI: %v", err)
	}
	if len(r.calls) != 2 {
		t.Fatalf("ожидалось две команды (ручной режим + обороты), получено %d: %v", len(r.calls), r.calls)
	}
	// Первая — ручной режим BMC: без него обороты не применятся.
	if strings.Join(r.calls[0], " ") != "ipmitool raw 0x30 0x30 0x01 0x00" {
		t.Fatalf("первая команда не включает ручной режим: %v", r.calls[0])
	}
	// 70 % = 0x46.
	if got := r.calls[1][len(r.calls[1])-1]; got != "0x46" {
		t.Fatalf("обороты переданы как %q, ожидалось 0x46", got)
	}
	// Fail-safe: возврат автоматики — отдельная команда 0x01.
	r2 := &fakeRunner{}
	if err := RestoreIPMI(ctx, r2, "ipmitool"); err != nil {
		t.Fatalf("RestoreIPMI: %v", err)
	}
	if strings.Join(r2.calls[0], " ") != "ipmitool raw 0x30 0x30 0x01 0x01" {
		t.Fatalf("возврат авторежима неверен: %v", r2.calls[0])
	}
}

// TestR774_IPMINeverSendsZero — 0 % не уходит в BMC даже если попросили.
func TestR774_IPMINeverSendsZero(t *testing.T) {
	r := &fakeRunner{}
	if err := ApplyIPMI(context.Background(), r, "ipmitool", 0); err == nil {
		t.Fatal("duty=0 обязан быть отклонён, а не передан в BMC")
	}
	if len(r.calls) != 0 {
		t.Fatalf("при отказе ни одной команды уходить не должно: %v", r.calls)
	}
	if got := IPMISetZoneRaw(0); got[len(got)-1] != "0x01" {
		t.Fatalf("нулевая защита в IPMISetZoneRaw: %v", got)
	}
}

// TestR774_HWMONOrderEnableThenPwm — сначала ручной режим, потом обороты.
func TestR774_HWMONOrderEnableThenPwm(t *testing.T) {
	w := &fakeWriter{}
	if err := ApplyHWMON(w, "/sys/class/hwmon/hwmon2", "pwm1", 50); err != nil {
		t.Fatalf("ApplyHWMON: %v", err)
	}
	if len(w.files) != 2 {
		t.Fatalf("ожидалось две записи, получено %d: %v", len(w.files), w.files)
	}
	if w.files[0] != "/sys/class/hwmon/hwmon2/pwm1_enable=1" {
		t.Fatalf("первая запись должна включать ручной режим: %q", w.files[0])
	}
	if w.files[1] != "/sys/class/hwmon/hwmon2/pwm1=127" {
		t.Fatalf("обороты записаны как %q, ожидалось 127 (50%% от 255)", w.files[1])
	}
}

// TestR774_RestoreHWMonReturnsAuto — fail-safe возвращает чипу управление.
func TestR774_RestoreHWMonReturnsAuto(t *testing.T) {
	w := &fakeWriter{}
	if err := RestoreHWMON(w, "/sys/class/hwmon/hwmon2", "pwm1"); err != nil {
		t.Fatalf("RestoreHWMON: %v", err)
	}
	if w.files[0] != "/sys/class/hwmon/hwmon2/pwm1_enable=2" {
		t.Fatalf("возврат авторежима неверен: %q", w.files[0])
	}
}

// TestR774_ControllerHysteresis — вниз не идём внутри полосы, вверх — сразу.
func TestR774_ControllerHysteresis(t *testing.T) {
	c := NewController(DefaultProfile()) // гистерезис 3 °C, шаг 15
	now := time.Now()
	// Начальное решение по 80 °C: кривая даёт 85 % (75→70, 85→100).
	if duty, reason := c.Tick(80, -1, now); duty != 85 || reason != "initial" {
		t.Fatalf("первое решение = %d (%s), ожидалось 85 (initial)", duty, reason)
	}
	// Похолодало на 2 °C (внутри полосы 3 °C) — обороты не опускаем.
	if duty, _ := c.Tick(78, 85, now.Add(time.Second)); duty != 85 {
		t.Fatalf("внутри полосы гистерезиса обороты понижены до %d", duty)
	}
	// Похолодало на 6 °C — опускаем, но не больше шага 15: 85 → 70.
	if duty, reason := c.Tick(74, 85, now.Add(2*time.Second)); duty != 70 || reason != "lower" {
		t.Fatalf("при выходе из полосы ожидалось 70 (lower), получено %d (%s)", duty, reason)
	}
	// Резкий нагрев — поднимаем сразу, но в пределах шага: 70 → 85.
	if duty, reason := c.Tick(95, 70, now.Add(3*time.Second)); duty != 85 || reason != "raise" {
		t.Fatalf("при нагреве ожидалось 85 (raise), получено %d (%s)", duty, reason)
	}
}

// TestR774_ControllerInvalidProfileStaysQuiet — битый профиль не гонит на максимум.
func TestR774_ControllerInvalidProfileStaysQuiet(t *testing.T) {
	p := DefaultProfile()
	p.MinDuty = 0 // некорректно: 0 останавливает вентилятор
	c := NewController(p)
	if duty, reason := c.Tick(100, -1, time.Now()); duty != 1 || reason != "profile_invalid" {
		// minDuty=0 в некорректном профиле: решение — минимально безопасное (1 %).
		t.Fatalf("битый профиль дал %d (%s), ожидалось 1 (profile_invalid)", duty, reason)
	}
}
