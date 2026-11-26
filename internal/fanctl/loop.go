// loop.go — R774 (2026-11-26): фоновый обход «температура → обороты».
//
// ЗАЧЕМ. До этого модуль умел считать решение и применять его по кнопке. Живая
// жалоба владельца — «есть уведомления о перегреве, но непонятно, как их
// обрабатывать»: строка в логе остаётся строкой, пока никто не превратит рост
// температуры в рост оборотов. Loop делает ровно это, и делает с двумя
// предохранителями: при потере данных о температуре вентиляторы возвращаются к
// автоматике (fail-safe), при ошибке применения прошлое решение сохраняется и
// повторяется на следующем шаге (не «забываем» про незакрытый перегрев).
package fanctl

import "time"

// Thermometer — источник температуры (°C). ok=false означает «данных нет»
// (нет сенсора, ошибка NVML, узел не ответил) — это НЕ ошибка профиля.
type Thermometer func() (tempC int, ok bool)

// DutyApplier — применение оборотов (hwmon или BMC).
type DutyApplier func(duty int) error

// Restorer — возврат автоматики (fail-safe).
type Restorer func() error

// LoopConfig — настройки обхода.
type LoopConfig struct {
	// Interval — период опроса температуры. 0 = 5 с: быстрее не нужно, NVML
	// отдаёт значения с той же гранулярностью, а чаще — лишняя нагрузка.
	Interval time.Duration
	// MaxUnknownTicks — сколько подряд «нет данных» терпеть до возврата
	// автоматики. 0 = 3 (15 с при интервале 5 с): короткая потеря связи с
	// сенсором не должна дёргать вентиляторы, долгая — не должна оставлять
	// ручной режим без присмотра.
	MaxUnknownTicks int
}

func (c LoopConfig) interval() time.Duration {
	if c.Interval > 0 {
		return c.Interval
	}
	return 5 * time.Second
}

func (c LoopConfig) maxUnknown() int {
	if c.MaxUnknownTicks > 0 {
		return c.MaxUnknownTicks
	}
	return 3
}

// Loop — состояние автоматического обхода.
type Loop struct {
	Profile Profile
	Config  LoopConfig

	ctl      *Controller
	unknown  int
	restored bool
	lastErr  string
}

// NewLoop — обход с профилем и настройками.
func NewLoop(p Profile, cfg LoopConfig) *Loop {
	return &Loop{Profile: p, Config: cfg, ctl: NewController(p)}
}

// Step — один шаг: решить, применить, объяснить.
//
// Возвращает решение (duty, -1 = ничего не применять), машинную причину для
// журнала и ошибку применения (уже учтённую в состоянии цикла). Step не блокирует
// и не спит — поэтому тестируется без таймеров; Run только зацикливает его.
func (l *Loop) Step(tempC int, ok bool, currentDuty int, apply DutyApplier, restore Restorer) (int, string, error) {
	if l == nil {
		return -1, "no_loop", nil
	}
	if !ok {
		l.unknown++
		if l.unknown >= l.Config.maxUnknown() && !l.restored {
			l.restored = true
			if restore != nil {
				if err := restore(); err != nil {
					l.lastErr = err.Error()
					return -1, "sensor_lost_restore_failed", err
				}
			}
			return -1, "sensor_lost_restore_auto", nil
		}
		return -1, "sensor_lost", nil
	}
	if l.restored {
		// Сенсор вернулся: следующий шаг начнёт кривую заново, а не продолжит
		// старое решение (после автоматики обороты могли измениться).
		l.restored = false
		l.ctl = NewController(l.Profile)
	}
	l.unknown = 0
	duty, reason := l.ctl.Tick(tempC, currentDuty, time.Now())
	// Гистерезис/шаг уже учтены; если решение не меняет текущее значение —
	// применение не нужно (лишние записи в sysfs на каждом шаге).
	if currentDuty >= 0 && duty == currentDuty {
		return -1, reason + "_unchanged", nil
	}
	if apply != nil {
		if err := apply(duty); err != nil {
			// Ошибку возвращаем, но последнее решение сохраняется в контроллере:
			// перегрев не «забыт», следующий шаг повторит применение.
			l.lastErr = err.Error()
			return duty, reason + "_apply_failed", err
		}
	}
	l.lastErr = ""
	return duty, reason, nil
}

// LastError — последняя ошибка применения (для статуса API).
func (l *Loop) LastError() string {
	if l == nil {
		return ""
	}
	return l.lastErr
}

// Interval — период опроса.
func (l *Loop) Interval() time.Duration {
	if l == nil {
		return 5 * time.Second
	}
	return l.Config.interval()
}
