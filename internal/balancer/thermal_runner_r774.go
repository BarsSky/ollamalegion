// thermal_runner_r774.go — R774 (2026-11-26): запуск петли обдува в балансере.
//
// ЧТО ЭТО. Единственное место, где готовые части соединяются: профиль из тома,
// каналы (hwmon + датчики BMC), применение через fanctl, источник температуры —
// снимок кластера (HottestGPUTempR774), расписание — fanctl.LoopRunner.
//
// ПОЧЕМУ ЗДЕСЬ, А НЕ В cmd/balancer. Так соединение тестируется: в тесте
// подкладывается временный root sysfs и «нет каналов», проверяется, что петля
// стартует, пишет решения в журнал и останавливается по контексту. Вызов из
// main — одна строка (`p.StartThermalLoopR774(ctx)`), в которой ошибиться нечем.
//
// БЕЗОПАСНОСТЬ ПОВЕДЕНИЯ ПО УМОЛЧАНИЮ: петля включается только при явном
// LB_THERMAL_AUTO=1/on. Управление вентиляторами — вмешательство в железо, и
// «включилось само после обновления образа» недопустимо: на стенде с BMC это
// могло бы перевести сервер в ручной режим обдува без ведома оператора.
package balancer

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"ollama-loadbalancer/internal/fanctl"
	"ollama-loadbalancer/pkg/logger"
)

// ThermalAutoEnabledR774 — разрешён ли автоматический обход (по умолчанию НЕТ).
func ThermalAutoEnabledR774() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LB_THERMAL_AUTO"))) {
	case "1", "on", "true", "yes":
		return true
	default:
		return false
	}
}

// thermalSysfsRootR774 — корень sysfs (в тестах подменяется).
var thermalSysfsRootR774 = func() string {
	if v := strings.TrimSpace(os.Getenv("LB_FAN_SYSFS_ROOT")); v != "" {
		return v
	}
	return "/sys/class/hwmon"
}

// thermalProfilesPathR774 — файл профиля (в тестах подменяется).
var thermalProfilesPathR774 = func() string {
	if v := strings.TrimSpace(os.Getenv("LB_FAN_PROFILES_PATH")); v != "" {
		return v
	}
	return "data/fan-profiles.json"
}

// thermalIntervalR774 — период обхода.
func thermalIntervalR774() time.Duration {
	raw := strings.TrimSpace(os.Getenv("LB_THERMAL_INTERVAL_SEC"))
	if raw == "" {
		return 5 * time.Second
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 2 {
		// Меньше 2 с — бессмысленно: NVML отдаёт значения с той же гранулярностью.
		return 5 * time.Second
	}
	return time.Duration(n) * time.Second
}

// thermalDetectR774 — каналы обдува (то же правило, что в API-статусе).
func (p *Proxy) thermalDetectR774() []fanctl.Channel {
	ipmi := ""
	if path, err := exec.LookPath("ipmitool"); err == nil {
		ipmi = path
	}
	chans := fanctl.Detect(thermalSysfsRootR774(), ipmi)
	if ipmi != "" {
		chans = append(chans, fanctl.IPMISensorChannels(context.Background(), osExecRunnerR774{}, ipmi)...)
	}
	return chans
}

// StartThermalLoopR774 — собрать и запустить петлю; nil, если автоматика выключена.
//
// Полученный runner отдаётся вызывающему: по нему видно журнал решений и
// последнюю ошибку (для статуса API).
func (p *Proxy) StartThermalLoopR774(ctx context.Context) *fanctl.LoopRunner {
	if p == nil || !ThermalAutoEnabledR774() {
		return nil
	}
	profile, _ := fanctl.NewStore(thermalProfilesPathR774()).Load()
	apply := func(duty int) error {
		var lastErr error
		for _, ch := range p.thermalDetectR774() {
			if !ch.CanSet || ch.Kind != fanctl.SourceHWMON {
				continue
			}
			parts := strings.SplitN(ch.ID, "/", 2)
			if len(parts) != 2 {
				continue
			}
			dir := strings.TrimSuffix(thermalSysfsRootR774(), "/") + "/" + parts[0]
			if err := fanctl.ApplyHWMON(fanctl.OSWriter{}, dir, parts[1], duty); err != nil {
				lastErr = err
			}
		}
		return lastErr
	}
	restore := func() error {
		var lastErr error
		for _, ch := range p.thermalDetectR774() {
			if !ch.CanSet || ch.Kind != fanctl.SourceHWMON {
				continue
			}
			parts := strings.SplitN(ch.ID, "/", 2)
			if len(parts) != 2 {
				continue
			}
			dir := strings.TrimSuffix(thermalSysfsRootR774(), "/") + "/" + parts[0]
			if err := fanctl.RestoreHWMON(fanctl.OSWriter{}, dir, parts[1]); err != nil {
				lastErr = err
			}
		}
		return lastErr
	}
	runner := fanctl.NewLoopRunner(profile, fanctl.LoopConfig{Interval: thermalIntervalR774()},
		func() (temp int, ok bool) {
			// Паника в фоновой петле — SIGSEGV процесса, а снимок кластера
			// собирается из живых структур балансера (ранний старт, неполная
			// инициализация). Поэтому источник температуры обязан быть
			// паникобезопасным: при сбое честно «данных нет» → цикл сам вернёт
			// автоматику (fail-safe), а сервис останется жив.
			defer func() {
				if rec := recover(); rec != nil {
					logger.Get().Errorw("thermal: temperature snapshot panicked (R774)", "panic", rec)
					temp, ok = 0, false
				}
			}()
			tempC, _, ok := p.HottestGPUTempR774()
			if !ok {
				return 0, false
			}
			return tempC, true
		}, apply, restore, nil)
	runner.WithJournal(func(duty int, reason string, err error) {
		if err != nil {
			logger.Get().Warnw("thermal: fan duty step failed (R774)",
				"duty", duty, "reason", reason, "error", err)
			return
		}
		logger.Get().Infow("thermal: fan duty decision (R774)", "duty", duty, "reason", reason)
	})
	go runner.Run(ctx)
	logger.Get().Infow("thermal: automatic fan loop started (R774)",
		"interval", thermalIntervalR774().String(), "sysfs", thermalSysfsRootR774(),
		"profile", thermalProfilesPathR774())
	return runner
}

// osExecRunnerR774 — Runner поверх os/exec для `ipmitool sdr`.
type osExecRunnerR774 struct{}

func (osExecRunnerR774) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}
