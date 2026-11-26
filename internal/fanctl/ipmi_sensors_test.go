// ipmi_sensors_test.go — R774 (2026-11-26): разбор `ipmitool sdr`.
package fanctl

import (
	"context"
	"testing"
)

const sdrSample = `FAN1             | 3400 RPM          | ok
FAN2             | 3200 RPM          | ok
FAN3             | no reading        | ns
CPU Temp         | 45 degrees C      | ok
PSU1 Status      | 0x01              | ok
`

func TestR774_ParseSDRFans(t *testing.T) {
	fans := FansFromSDR(sdrSample)
	if len(fans) != 3 {
		t.Fatalf("ожидалось 3 вентилятора, получено %d: %+v", len(fans), fans)
	}
	if fans[0].ID != "FAN1" || fans[0].Value != 3400 || fans[0].Unit != "RPM" {
		t.Fatalf("FAN1 разобран неверно: %+v", fans[0])
	}
	// «no reading» — это НЕТ данных, а не 0 RPM: ноль означал бы остановленный
	// вентилятор, и оператор принял бы решение по ложному факту.
	if fans[2].Value != -1 {
		t.Fatalf("нет данных должно быть -1, получено %d (%+v)", fans[2].Value, fans[2])
	}
	if fans[2].Status != "ns" {
		t.Fatalf("статус «нет связи» потерян: %+v", fans[2])
	}
}

func TestR774_ParseSDRSkipsNonFans(t *testing.T) {
	for _, r := range ParseSDRR774(sdrSample) {
		if r.ID == "CPU Temp" && r.IsFan() {
			t.Fatal("датчик температуры не должен считаться вентилятором")
		}
	}
	all := ParseSDRR774(sdrSample)
	if len(all) != 5 {
		t.Fatalf("все датчики обязаны разбираться (5), получено %d", len(all))
	}
	if all[3].Unit != "degrees C" || all[3].Value != 45 {
		t.Fatalf("температура разобрана неверно: %+v", all[3])
	}
}

func TestR774_IPMISensorChannelsAreReadOnlyWithReason(t *testing.T) {
	fake := &fakeRunner{}
	chans := IPMISensorChannels(nil, fake, "ipmitool")
	_ = chans
	fakeOut := &staticRunner{out: sdrSample}
	chans = IPMISensorChannels(nil, fakeOut, "ipmitool")
	if len(chans) != 3 {
		t.Fatalf("ожидалось 3 канала-датчика, получено %d", len(chans))
	}
	for _, ch := range chans {
		if ch.CanSet {
			t.Fatalf("пофанное управление через BMC raw не поддерживается, канал не должен быть CanSet: %+v", ch)
		}
		if ch.Why == "" {
			t.Fatalf("нет причины, почему канал не управляется: %+v", ch)
		}
	}
}

type staticRunner struct{ out string }

func (r *staticRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return []byte(r.out), nil
}
