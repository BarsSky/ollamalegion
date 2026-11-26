//go:build llama_stub

// thermal_runner_r774_test.go — R774 (2026-11-26): петля обдува включается только
// по явному согласию и останавливается по контексту.
package balancer

import (
	"context"
	"testing"
	"time"
)

func TestR774_ThermalAutoDisabledByDefault(t *testing.T) {
	t.Setenv("LB_THERMAL_AUTO", "")
	if ThermalAutoEnabledR774() {
		t.Fatal("управление вентиляторами не должно включаться само")
	}
	var p *Proxy
	if loop := p.StartThermalLoopR774(context.Background()); loop != nil {
		t.Fatal("без явного LB_THERMAL_AUTO петля не стартует")
	}
}

func TestR774_ThermalIntervalParsing(t *testing.T) {
	cases := map[string]time.Duration{
		"":    5 * time.Second,
		"10":  10 * time.Second,
		"1":   5 * time.Second, // меньше 2 с — умолчание
		"abc": 5 * time.Second,
	}
	for env, want := range cases {
		t.Setenv("LB_THERMAL_INTERVAL_SEC", env)
		if got := thermalIntervalR774(); got != want {
			t.Fatalf("LB_THERMAL_INTERVAL_SEC=%q → %v, ожидалось %v", env, got, want)
		}
	}
}

func TestR774_ThermalLoopStartsAndStopsWithoutFanChannels(t *testing.T) {
	t.Setenv("LB_THERMAL_AUTO", "on")
	t.Setenv("LB_THERMAL_INTERVAL_SEC", "2")
	t.Setenv("LB_FAN_SYSFS_ROOT", t.TempDir()) // каналов нет
	t.Setenv("LB_FAN_PROFILES_PATH", t.TempDir()+"/fan-profiles.json")
	p := &Proxy{}
	ctx, cancel := context.WithCancel(context.Background())
	runner := p.StartThermalLoopR774(ctx)
	if runner == nil {
		t.Fatal("при LB_THERMAL_AUTO=on петля обязана собраться")
	}
	// Пустой Proxy не даёт снимка кластера: источник температуры обязан
	// пережить это без паники и честно сообщить «данных нет» — цикл трактует
	// это как потерю сенсора (fail-safe), а не как «холодно».
	duty, reason, _ := runner.Tick()
	if reason == "" {
		t.Fatalf("шаг обязан вернуть причину решения, получено duty=%d", duty)
	}
	if reason != "sensor_lost" && reason != "sensor_lost_restore_auto" {
		t.Fatalf("без температурных данных ожидалась потеря сенсора, получено %q", reason)
	}
	cancel()
	time.Sleep(50 * time.Millisecond)
}
