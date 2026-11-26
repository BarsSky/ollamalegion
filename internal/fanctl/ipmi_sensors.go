// ipmi_sensors.go — R774 (2026-11-26): датчики вентиляторов BMC.
//
// ЗАЧЕМ. Канал BMC до сих пор был один общий («ipmi»), и оператор не видел, КАКОЙ
// вентилятор крутится и с какой скоростью. На Supermicro обороты по зонам меняются
// командой raw 0x30 0x30, а фактическая скорость и имена — только в `ipmitool sdr`.
// Разбор SDR отделён от вызова команды: он строка → число, и его можно проверить
// на живом примере без BMC.
package fanctl

import (
	"context"
	"strconv"
	"strings"
)

// SensorReading — одна запись `ipmitool sdr`.
type SensorReading struct {
	// ID — машинное имя датчика (FAN1, FAN2, CPU_FAN…).
	ID string `json:"id"`
	// Value — измеренное значение.
	Value int `json:"value"`
	// Unit — единица из строки: RPM, degrees C, Volts, Percent, …
	Unit string `json:"unit"`
	// Status — состояние из строки (ok, ns, nc, cr, …). «nc» = нет связи.
	Status string `json:"status"`
}

// IsFan — датчик похож на вентилятор: единица RPM или имя вида FAN*.
func (r SensorReading) IsFan() bool {
	u := strings.ToLower(r.Unit)
	if strings.Contains(u, "rpm") || u == "percent" || u == "%" {
		return true
	}
	id := strings.ToUpper(r.ID)
	return strings.HasPrefix(id, "FAN") || strings.Contains(id, "FAN")
}

// ParseSDRR774 — разобрать вывод `ipmitool sdr` (или `sdr type Fan`).
//
// Формат строк: `NAME | value unit | status`, например
// `FAN1             | 3400 RPM          | ok`
// `CPU Temp         | 45 degrees C      | ok`
// `FAN3             | no reading        | ns`
//
// Неизвестное значение («no reading», «disabled») даёт Value=-1, а не 0: ноль
// оборотов — это остановленный вентилятор, и путать его с «нет данных» нельзя.
func ParseSDRR774(out string) []SensorReading {
	lines := strings.Split(out, "\n")
	res := make([]SensorReading, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "ID ") || strings.HasPrefix(line, "SDR") {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 2 {
			continue
		}
		name := strings.TrimSpace(parts[0])
		if name == "" {
			continue
		}
		rest := strings.TrimSpace(parts[1])
		status := ""
		if len(parts) >= 3 {
			status = strings.TrimSpace(parts[2])
		}
		reading := SensorReading{ID: name, Value: -1, Status: status}
		// «3400 RPM» / «45 degrees C» / «no reading».
		fields := strings.Fields(rest)
		if len(fields) > 0 {
			if v, err := strconv.Atoi(fields[0]); err == nil {
				reading.Value = v
				reading.Unit = strings.TrimSpace(strings.TrimPrefix(rest, fields[0]))
			} else {
				reading.Unit = rest // «no reading»: значения нет
			}
		}
		res = append(res, reading)
	}
	return res
}

// FansFromSDR — только вентиляторы из разобранного вывода.
func FansFromSDR(out string) []SensorReading {
	var fans []SensorReading
	for _, r := range ParseSDRR774(out) {
		if r.IsFan() {
			fans = append(fans, r)
		}
	}
	return fans
}

// IPMISensorChannels — каналы-датчики BMC для статуса (только чтение).
//
// Управление по-прежнему идёт ЗОНАМИ (raw 0x30 0x30 0x02 0xff): Supermicro не
// даёт адресовать отдельный вентилятор через raw без знания модели BMC, поэтому
// каждый вентилятор виден как датчик (RPM), но `CanSet=false` с объяснением —
// чтобы оператор не ждал «кнопки на каждый вентилятор», которой нет.
func IPMISensorChannels(ctx context.Context, r Runner, ipmiPath string) []Channel {
	if r == nil || ipmiPath == "" {
		return nil
	}
	out, err := r.Run(ctx, ipmiPath, "sdr")
	if err != nil {
		return nil
	}
	fans := FansFromSDR(string(out))
	chans := make([]Channel, 0, len(fans))
	for _, f := range fans {
		ch := Channel{
			ID:     "ipmi/" + f.ID,
			Kind:   SourceIPMI,
			Label:  f.ID,
			TempC:  -1,
			Duty:   -1,
			CanSet: false,
			Why:    "per-fan control is not exposed by BMC raw: duty is set per zone",
		}
		if f.Value >= 0 {
			// RPM не переводим в проценты: на BMC нет шкалы «% от максимума»,
			// а выдуманная шкала хуже отсутствия.
			ch.Label = f.ID + " (" + strconv.Itoa(f.Value) + " " + f.Unit + ")"
		}
		chans = append(chans, ch)
	}
	return chans
}
