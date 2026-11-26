// apply.go — R774 (2026-11-26): исполнение решений обдува.
//
// ЯДРО НЕ ВЫПОЛНЯЕТ КОМАНДЫ САМО. Всё внешнее действие идёт через интерфейсы
// (Writer / Runner), которые подставляет слой исполнения. Причины:
//   - тестируемость: правило «шаг ограничен» проверяется без root, без sysfs и
//     без ipmitool;
//   - безопасность: единственные места, где пишется sysfs и зовётся BMC, видны
//     в одном файле, а не размазаны по обработчикам;
//   - обратимость: у каждого действия есть обратное (Restore*), и оно живёт
//     рядом — иначе fail-safe забывается при первой же правке.
package fanctl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"
)

// Writer — запись в sysfs (реализация по умолчанию — osFS).
type Writer interface {
	WriteFile(path string, data []byte, perm os.FileMode) error
}

// Runner — вызов внешней команды (ipmitool / nvidia-smi).
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// OSWriter — запись в реальную файловую систему.
type OSWriter struct{}

func (OSWriter) WriteFile(path string, data []byte, perm os.FileMode) error {
	return os.WriteFile(path, data, perm)
}

// IPMIManualRaw — команда Supermicro: включить ручное управление вентиляторами.
// 0x30 0x30 — OEM-команда, 0x01 — «режим», 0x00 — ручной.
func IPMIManualRaw() []string { return []string{"raw", "0x30", "0x30", "0x01", "0x00"} }

// IPMIAutoRaw — команда Supermicro: вернуть АВТОМАТИЧЕСКОЕ управление.
//
// Это и есть fail-safe: если оператор или контроллер оставил ручной режим, при
// перезапуске/остановке сервиса вентиляторы обязаны вернуться к политике BMC,
// иначе сервер останется на фиксированных оборотах и перегреется молча.
func IPMIAutoRaw() []string { return []string{"raw", "0x30", "0x30", "0x01", "0x01"} }

// IPMISetZoneRaw — команда Supermicro: обороты зоны.
//
// 0x02 — «установить», 0xff — все зоны, dutyHex — 0..0x64 (0..100 %).
// Синтаксис сверен с живой практикой работы с Supermicro BMC (raw 0x30 0x30
// 0x02 0xff 0x40 = 25 % на всех зонах).
func IPMISetZoneRaw(duty int) []string {
	duty = clampInt(duty, 1, 100) // 0 % не передаём никогда — см. Validate
	return []string{"raw", "0x30", "0x30", "0x02", "0xff", fmt.Sprintf("0x%02x", duty)}
}

// ApplyHWMON — выставить обороты канала hwmon (duty 1..100).
//
// Порядок важен: сначала pwm_enable=1 (ручной режим), затем pwm. Обратный
// порядок на многих чипах игнорируется: авторежим перезаписывает pwm сразу после
// записи, и оператор видит «команда прошла, обороты не изменились».
func ApplyHWMON(w Writer, sysfsDir, pwmName string, duty int) error {
	if w == nil {
		return errors.New("fanctl: writer is nil")
	}
	if duty < 1 || duty > 100 {
		return fmt.Errorf("fanctl: duty %d outside 1..100 (0 stops the fan)", duty)
	}
	raw := duty * 255 / 100
	if raw > 255 {
		raw = 255
	}
	enable := sysfsDir + "/" + pwmName + "_enable"
	if err := w.WriteFile(enable, []byte("1\n"), 0o644); err != nil {
		return fmt.Errorf("fanctl: enable manual mode (%s): %w", enable, err)
	}
	pwmPath := sysfsDir + "/" + pwmName
	if err := w.WriteFile(pwmPath, []byte(strconv.Itoa(raw)+"\n"), 0o644); err != nil {
		return fmt.Errorf("fanctl: write %s: %w", pwmPath, err)
	}
	return nil
}

// RestoreHWMON — вернуть канал к управлению чипом (pwm_enable=2).
func RestoreHWMON(w Writer, sysfsDir, pwmName string) error {
	if w == nil {
		return errors.New("fanctl: writer is nil")
	}
	enable := sysfsDir + "/" + pwmName + "_enable"
	return w.WriteFile(enable, []byte("2\n"), 0o644)
}

// ApplyIPMI — включить ручной режим BMC и выставить обороты всем зонам.
func ApplyIPMI(ctx context.Context, r Runner, ipmiPath string, duty int) error {
	if r == nil || ipmiPath == "" {
		return errors.New("fanctl: ipmitool is not configured")
	}
	if duty < 1 || duty > 100 {
		return fmt.Errorf("fanctl: duty %d outside 1..100", duty)
	}
	if _, err := r.Run(ctx, ipmiPath, IPMIManualRaw()...); err != nil {
		return fmt.Errorf("fanctl: ipmitool manual mode: %w", err)
	}
	if _, err := r.Run(ctx, ipmiPath, IPMISetZoneRaw(duty)...); err != nil {
		return fmt.Errorf("fanctl: ipmitool set duty %d%%: %w", duty, err)
	}
	return nil
}

// RestoreIPMI — вернуть автоматическое управление BMC (fail-safe).
func RestoreIPMI(ctx context.Context, r Runner, ipmiPath string) error {
	if r == nil || ipmiPath == "" {
		return errors.New("fanctl: ipmitool is not configured")
	}
	_, err := r.Run(ctx, ipmiPath, IPMIAutoRaw()...)
	return err
}

// Controller — гистерезис между решениями по кривой.
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ ТИП. Кривая «температура → обороты» без памяти дёргает
// вентиляторы на каждом градусе у границы сегмента (шум, износ, дребезг отчётов
// NVML, которые приходят раз в несколько секунд). Контроллер помнит ПОСЛЕДНЮЮ
// цель и не опускает обороты, пока температура не уйдёт ниже на hysteresisC.
// Поднимать обороты он вправе сразу: перегрев опаснее шума.
type Controller struct {
	Profile  Profile
	lastDuty int
	lastTemp int
	started  bool
	lastAt   time.Time
}

// NewController — контроллер с профилем (профиль валидируется при первом Tick).
func NewController(p Profile) *Controller { return &Controller{Profile: p} }

// Tick — решение по текущей температуре и фактическим оборотам.
//
// currentDuty — фактические обороты канала (-1 = неизвестно). Возвращает целевые
// обороты (с учётом шага) и машинную причину решения для журнала.
func (c *Controller) Tick(tempC, currentDuty int, now time.Time) (int, string) {
	if c == nil {
		return 0, "no_controller"
	}
	if err := Validate(c.Profile); err != nil {
		// Битый профиль: минимально безопасное значение (1 %), но не 0 —
		// остановка вентилятора из-за опечатки в конфиге недопустима.
		return maxInt(c.Profile.MinDuty, 1), "profile_invalid"
	}
	target := DutyFor(c.Profile, tempC)
	unknown := currentDuty < 0
	if unknown {
		currentDuty = c.lastDuty
	}
	if c.started && target < currentDuty &&
		tempC > c.lastTemp-c.Profile.HysteresisC &&
		tempC < c.lastTemp+c.Profile.HysteresisC {
		// Внутри полосы гистерезиса вниз не идём.
		target = currentDuty
	}
	base := currentDuty
	if unknown {
		// Текущее значение неизвестно — шаг не ограничиваем (гадать не о чем),
		// но цель всё равно зажимается в границы профиля внутри Plan.
		base = -1
	}
	next := Plan(c.Profile, base, target)
	reason := "curve"
	switch {
	case unknown:
		reason = "initial"
	case next > currentDuty:
		reason = "raise"
	case next < currentDuty:
		reason = "lower"
	}
	c.started = true
	c.lastDuty = next
	c.lastTemp = tempC
	c.lastAt = now
	return next, reason
}

// LastDuty — последнее выданное значение (для восстановления после ошибки).
func (c *Controller) LastDuty() int {
	if c == nil {
		return 0
	}
	return c.lastDuty
}
