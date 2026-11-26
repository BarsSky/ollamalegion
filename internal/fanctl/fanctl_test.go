// fanctl_test.go — R774 (2026-11-26): правила обдува, которые нельзя нарушать.
//
// Живой повод: 90 событий «GPU горячее заданного предела» (89-90 °C при пороге
// 85) в диагностике стенда, и при этом ни одного действия — только строка в логе.
// Эти тесты фиксируют предохранители: 0 % невозможно, шаг ограничен, битый
// профиль не гонит вентиляторы на максимум, обнаружение ничего не ломает и не
// командует.
package fanctl

import (
	"os"
	"path/filepath"
	"testing"
)

func TestR774_DefaultProfileValid(t *testing.T) {
	if err := Validate(DefaultProfile()); err != nil {
		t.Fatalf("профиль по умолчанию не проходит валидацию: %v", err)
	}
}

func TestR774_ZeroDutyRejected(t *testing.T) {
	p := DefaultProfile()
	p.MinDuty = 0
	if err := Validate(p); err == nil {
		t.Fatal("minDuty=0 обязан отвергаться: 0 % останавливает вентилятор")
	}
	p = DefaultProfile()
	p.MaxDuty = 0
	if err := Validate(p); err == nil {
		t.Fatal("maxDuty=0 обязан отвергаться")
	}
	p = DefaultProfile()
	p.Points[0].Duty = 0
	if err := Validate(p); err == nil {
		t.Fatal("точка кривой с duty=0 обязана отвергаться")
	}
}

func TestR774_CurveInterpolatesAndClamps(t *testing.T) {
	p := DefaultProfile() // 40→30, 60→40, 75→70, 85→100
	cases := []struct{ temp, want int }{
		{20, 30}, // ниже первой точки — крайнее значение
		{40, 30},
		{50, 35}, // середина 40..60
		{60, 40},
		{75, 70},
		{85, 100},
		{95, 100}, // выше последней — максимум
	}
	for _, tc := range cases {
		if got := DutyFor(p, tc.temp); got != tc.want {
			t.Fatalf("DutyFor(%d) = %d, ожидалось %d", tc.temp, got, tc.want)
		}
	}
}

func TestR774_InvalidProfileDoesNotMaxOut(t *testing.T) {
	p := DefaultProfile()
	p.Points = []Point{{TempC: 50, Duty: 100}} // одна точка — профиль некорректен
	if got := DutyFor(p, 95); got != p.MinDuty {
		t.Fatalf("битый профиль должен давать minDuty (%d), получено %d", p.MinDuty, got)
	}
}

func TestR774_PlanLimitsStep(t *testing.T) {
	p := DefaultProfile() // stepLimit 15
	if got := Plan(p, 30, 100); got != 45 {
		t.Fatalf("шаг вверх ограничен: ожидалось 45, получено %d", got)
	}
	if got := Plan(p, 80, 10); got != 65 {
		t.Fatalf("шаг вниз ограничен: ожидалось 65, получено %d", got)
	}
	if got := Plan(p, -1, 100); got != 100 {
		t.Fatalf("неизвестное текущее значение — без ограничения шага, получено %d", got)
	}
	if got := Plan(p, 30, 5); got != p.MinDuty {
		t.Fatalf("цель ниже minDuty зажимается: ожидалось %d, получено %d", p.MinDuty, got)
	}
}

func TestR774_DetectHWMonReadsButDoesNotCommand(t *testing.T) {
	root := t.TempDir()
	chip := filepath.Join(root, "hwmon0")
	if err := os.MkdirAll(chip, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(chip, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("name", "nct6775\n")
	write("temp1_input", "72000\n") // 72 °C
	write("pwm1", "128\n")          // ~50 %
	write("pwm1_enable", "2\n")

	chans := Detect(root, "")
	if len(chans) != 1 {
		t.Fatalf("ожидался один канал, получено %d: %+v", len(chans), chans)
	}
	ch := chans[0]
	if ch.Kind != SourceHWMON || ch.Label != "nct6775" {
		t.Fatalf("канал неверно разобран: %+v", ch)
	}
	if ch.TempC != 72 {
		t.Fatalf("температура из sysfs (миллиградусы) разобрана как %d", ch.TempC)
	}
	if ch.Duty != 50 {
		t.Fatalf("обороты 128/255 должны быть ~50 %%, получено %d", ch.Duty)
	}
	if !ch.CanSet {
		t.Fatalf("канал с pwm обязан быть управляемым: %+v", ch)
	}
}

func TestR774_DetectEmptyRootIsNotAnError(t *testing.T) {
	if got := Detect(filepath.Join(t.TempDir(), "нет-такого"), ""); len(got) != 0 {
		t.Fatalf("отсутствие hwmon — не ошибка, а «управления нет»: %+v", got)
	}
}
