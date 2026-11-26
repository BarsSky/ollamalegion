// Package fanctl — R774 (2026-11-26): обдув GPU и управление вентиляторами.
//
// ЗАЧЕМ. Владелец проекта: «есть уведомления о перегреве, но непонятно, как их
// обрабатывать; хотелось бы иметь возможность управлять вентиляторами сервера,
// выдавая указания платформе … сформировать отдельный модуль, что будет идти к
// системе linux, искать стандартные управления, определять, какие доступны
// вентиляторы, и командовать ими для обеспечения правильной работы видеокарты».
//
// ЧТО ЗДЕСЬ (ядро без исполнения команд). Обнаружение источников управления и
// правила, по которым принимается решение об оборотах. Исполнение (ipmitool raw,
// запись в /sys/class/hwmon/pwm*) и HTTP-слой подключаются отдельно: ядро должно
// оставаться тестируемым без прав root и без риска «дёрнуть вентилятор в тесте».
//
// ГРАНИЦА ОТВЕТСТВЕННОСТИ (важно для безопасности):
//   - ядро НИКОГДА не отдаёт 0%: полная остановка вентилятора — это не «экономно»,
//     а перегрев через минуты; минимум задаётся профилем и проверяется Validate;
//   - шаг изменения ограничен (Plan): резкий скачок оборотов — шум и износ,
//     а плавный подъём успевает за ростом температуры;
//   - при любой неопределённости (нет датчика, нет канала) решение — «не
//     управлять», а не «покрутить на глаз»: fail-safe важнее эффекта.
//
// КАК ЭТО СВЯЗАНО С ПЕРЕГРЕВОМ. Порог балансера (LB_GPU_MAX_TEMP, default 85 °C)
// и причины троттлинга NVML уже собираются (docs/operations/gpu-temperature-r757.ru.md).
// Ядро принимает ТЕМПЕРАТУРУ и профиль и возвращает целевые обороты: то есть
// уведомление «горячо» превращается в действие, а не остаётся строкой в логе.
package fanctl

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Point — точка кривой «температура → обороты».
type Point struct {
	TempC int `json:"tempC"`
	// Duty — проценты 0..100. Ноль в профиле запрещён (см. Validate), кроме
	// явного случая «канал не управляется» — но такой канал не попадает в план.
	Duty int `json:"duty"`
}

// Profile — кривая обдува и её предохранители.
type Profile struct {
	// Name — человеческое имя профиля («тихий», «стенд 24/7»).
	Name string `json:"name"`
	// Points — кривая, сортируется по температуре; минимум две точки.
	Points []Point `json:"points"`
	// MinDuty/MaxDuty — жёсткие границы, в которые зажимается любое решение.
	// MinDuty НЕ может быть нулём: 0 % останавливает вентилятор.
	MinDuty int `json:"minDuty"`
	MaxDuty int `json:"maxDuty"`
	// StepLimit — максимальное изменение за один шаг (проценты), 0 = без предела.
	StepLimit int `json:"stepLimit"`
	// HysteresisC — на сколько градусов температура должна отойти от границы
	// сегмента, чтобы обороты пошли вниз (защита от «качелей» на пороге).
	HysteresisC int `json:"hysteresisC"`
}

// DefaultProfile — безопасный старт: до 60 °C тихо, к 85 °C максимум.
//
// Числа выбраны по живому стенду (89-90 °C при пороге 85): профиль должен
// выводить вентиляторы на полные обороты ЗАМЕТНО раньше порога, иначе
// предупреждение балансера приходит, когда карта уже греется.
func DefaultProfile() Profile {
	return Profile{
		Name:        "default",
		Points:      []Point{{TempC: 40, Duty: 30}, {TempC: 60, Duty: 40}, {TempC: 75, Duty: 70}, {TempC: 85, Duty: 100}},
		MinDuty:     25,
		MaxDuty:     100,
		StepLimit:   15,
		HysteresisC: 3,
	}
}

// Validate — профиль пригоден к применению или объяснимая ошибка.
func Validate(p Profile) error {
	if len(p.Points) < 2 {
		return errors.New("fan profile needs at least two points")
	}
	if p.MinDuty <= 0 || p.MinDuty > 100 {
		return fmt.Errorf("minDuty must be in 1..100 (0 stops the fan), got %d", p.MinDuty)
	}
	if p.MaxDuty < p.MinDuty || p.MaxDuty > 100 {
		return fmt.Errorf("maxDuty must be in minDuty..100, got %d (min %d)", p.MaxDuty, p.MinDuty)
	}
	if p.StepLimit < 0 || p.StepLimit > 100 {
		return fmt.Errorf("stepLimit must be in 0..100, got %d", p.StepLimit)
	}
	if p.HysteresisC < 0 || p.HysteresisC > 30 {
		return fmt.Errorf("hysteresisC must be in 0..30, got %d", p.HysteresisC)
	}
	pts := append([]Point(nil), p.Points...)
	sort.Slice(pts, func(i, j int) bool { return pts[i].TempC < pts[j].TempC })
	for i, pt := range pts {
		if pt.TempC < 0 || pt.TempC > 120 {
			return fmt.Errorf("point %d: tempC %d out of 0..120", i, pt.TempC)
		}
		if pt.Duty < p.MinDuty || pt.Duty > p.MaxDuty {
			return fmt.Errorf("point %d: duty %d outside minDuty..maxDuty (%d..%d)",
				i, pt.Duty, p.MinDuty, p.MaxDuty)
		}
		if i > 0 && pts[i-1].TempC == pt.TempC {
			return fmt.Errorf("duplicate tempC %d — curve must be a function", pt.TempC)
		}
	}
	return nil
}

// DutyFor — целевые обороты для температуры по кривой.
//
// Линейная интерполяция между точками, за краями — крайние значения, результат
// зажимается в minDuty..maxDuty. Профиль обязан быть провалидирован
// (Validate); при некорректном профиле возвращается minDuty — «не гнать на
// максимум из-за битого конфига».
func DutyFor(p Profile, tempC int) int {
	if err := Validate(p); err != nil {
		return maxInt(p.MinDuty, 1)
	}
	pts := append([]Point(nil), p.Points...)
	sort.Slice(pts, func(i, j int) bool { return pts[i].TempC < pts[j].TempC })
	if tempC <= pts[0].TempC {
		return clampInt(pts[0].Duty, p.MinDuty, p.MaxDuty)
	}
	last := pts[len(pts)-1]
	if tempC >= last.TempC {
		return clampInt(last.Duty, p.MinDuty, p.MaxDuty)
	}
	for i := 1; i < len(pts); i++ {
		lo, hi := pts[i-1], pts[i]
		if tempC > hi.TempC {
			continue
		}
		spanT := hi.TempC - lo.TempC
		spanD := hi.Duty - lo.Duty
		if spanT == 0 {
			return clampInt(hi.Duty, p.MinDuty, p.MaxDuty)
		}
		duty := lo.Duty + spanD*(tempC-lo.TempC)/spanT
		return clampInt(duty, p.MinDuty, p.MaxDuty)
	}
	return clampInt(last.Duty, p.MinDuty, p.MaxDuty)
}

// Plan — следующее значение оборотов с учётом предела шага.
//
// current < 0 означает «текущее неизвестно»: тогда шаг не ограничиваем (иначе
// пришлось бы гадать, от чего считать), но всё равно зажимаем в границы профиля.
func Plan(p Profile, currentDuty, targetDuty int) int {
	target := clampInt(targetDuty, p.MinDuty, p.MaxDuty)
	if p.StepLimit <= 0 || currentDuty < 0 {
		return target
	}
	delta := target - currentDuty
	if delta > p.StepLimit {
		delta = p.StepLimit
	}
	if delta < -p.StepLimit {
		delta = -p.StepLimit
	}
	return clampInt(currentDuty+delta, p.MinDuty, p.MaxDuty)
}

// Source — найденный способ управления.
type Source string

const (
	// SourceHWMON — /sys/class/hwmon/*/pwmN (типично для linux-хоста с lm-sensors).
	SourceHWMON Source = "hwmon"
	// SourceIPMI — BMC через ipmitool (Supermicro: raw 0x30 0x30). Работает и
	// из виртуальной машины, если BMC доступен по сети (lanplus).
	SourceIPMI Source = "ipmi"
	// SourceNVSMI — только ЧТЕНИЕ (nvidia-smi fan.speed); управление вентиляторами
	// карты в серверных сборках обычно закрыто, поэтому источник не командует.
	SourceNVSMI Source = "nvidia-smi"
)

// Channel — один управляемый канал обдува.
type Channel struct {
	ID     string `json:"id"`     // hwmon1/pwm1 или IPMI/FAN1
	Kind   Source `json:"kind"`   // источник
	Label  string `json:"label"`  // человеческое имя (chip name, sensor id)
	TempC  int    `json:"tempC"`  // текущая температура, -1 = датчика нет
	Duty   int    `json:"duty"`   // текущие обороты в %, -1 = неизвестно
	CanSet bool   `json:"canSet"` // можно ли управлять (не только читать)
	// Why — почему нельзя управлять (заполняется при CanSet=false), чтобы
	// оператор не гадал «почему кнопка неактивна».
	Why string `json:"why,omitempty"`
}

// Detect — какие каналы обдува доступны.
//
// root — корень sysfs (в тестах — t.TempDir(), на живом хосте — "/sys/class/hwmon").
// ipmiPath — путь к ipmitool; пустая строка означает «не проверять» (в тестах).
//
// Функция только ЧИТАЕТ: ни одной команды управления здесь не выполняется.
func Detect(root, ipmiPath string) []Channel {
	out := make([]Channel, 0, 8)
	out = append(out, detectHWMon(root)...)
	if ipmiPath != "" {
		if _, err := os.Stat(ipmiPath); err == nil {
			// Есть чем командовать, но конкретные сенсоры требуют запуска
			// `ipmitool sdr` — это делает слой исполнения (у ядра нет exec).
			out = append(out, Channel{
				ID: "ipmi", Kind: SourceIPMI, Label: "BMC (ipmitool)",
				TempC: -1, Duty: -1, CanSet: true,
			})
		}
	}
	return out
}

// detectHWMon — обход /sys/class/hwmon: chip name, pwmN, tempN_input.
func detectHWMon(root string) []Channel {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []Channel
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		name := strings.TrimSpace(readSmall(filepath.Join(dir, "name")))
		if name == "" {
			name = e.Name()
		}
		pwms := pwmChannels(filepath.Join(dir, "pwm[0-9]*"))
		if len(pwms) == 0 {
			continue
		}
		sort.Strings(pwms)
		tempC := -1
		if temps, _ := filepath.Glob(filepath.Join(dir, "temp[0-9]*_input")); len(temps) > 0 {
			sort.Strings(temps)
			if v, err := parseInt(readSmall(temps[0])); err == nil {
				tempC = v / 1000 // sysfs отдаёт миллиградусы
			}
		}
		for _, pwm := range pwms {
			ch := Channel{
				ID:     e.Name() + "/" + filepath.Base(pwm),
				Kind:   SourceHWMON,
				Label:  name,
				TempC:  tempC,
				Duty:   -1,
				CanSet: true,
			}
			// pwm_enable = 2..7 означает ручной режим; 0/1 — автоматика чипа.
			// Мы НЕ переключаем её сами при обнаружении: сначала оператор видит
			// канал и его состояние, решение — за ним (fail-safe).
			if f := filepath.Join(dir, filepath.Base(pwm)+"_enable"); fileExists(f) {
				if mode, err := parseInt(readSmall(f)); err == nil && (mode < 2 || mode > 7) {
					ch.Why = fmt.Sprintf("chip keeps automatic mode (pwm_enable=%d): manual control is not enabled", mode)
				}
			}
			if duty, err := parseInt(readSmall(pwm)); err == nil && duty >= 0 && duty <= 255 {
				ch.Duty = duty * 100 / 255
			}
			out = append(out, ch)
		}
	}
	return out
}

// pwmChannels — только чистые каналы pwm<N>, без pwmN_enable и pwmN_mode.
//
// Живой прогон R774: glob "pwm[0-9]*" цеплял "pwm1_enable", и каждый канал
// превращался в два (второй — «режим», прочитанный как обороты 0 %). Фильтр по
// остатку имени: после "pwm" обязаны идти только цифры.
func pwmChannels(pattern string) []string {
	all, _ := filepath.Glob(pattern)
	out := make([]string, 0, len(all))
	for _, p := range all {
		rest := strings.TrimPrefix(filepath.Base(p), "pwm")
		if rest == "" || rest == "0" {
			continue // pwm0 не существует; пустое имя — не канал
		}
		digits := true
		for _, r := range rest {
			if r < '0' || r > '9' {
				digits = false
				break
			}
		}
		if digits {
			out = append(out, p)
		}
	}
	return out
}

func readSmall(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if len(b) > 32 {
		b = b[:32]
	}
	return string(b)
}

func parseInt(s string) (int, error) {
	return strconv.Atoi(strings.TrimSpace(s))
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
