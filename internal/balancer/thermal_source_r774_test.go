//go:build llama_stub

// thermal_source_r774_test.go — R774 (2026-11-26): температуры узлов для обдува.
package balancer

import (
	"os"
	"strings"
	"testing"
)

// TestR774_NilProxyHasNoTemperature — отсутствие прокси не паникует и честно
// сообщает «нет данных» (а не 0 °C).
func TestR774_NilProxyHasNoTemperature(t *testing.T) {
	var p *Proxy
	if samples := p.ThermalTempSamplesR774(); samples != nil {
		t.Fatalf("nil-прокси должен давать пустой снимок: %v", samples)
	}
	if _, _, ok := p.HottestGPUTempR774(); ok {
		t.Fatal("без прокси нет достоверных измерений")
	}
}

// TestR774_AdapterUsesGPUFieldAndValidRule — сторож отображения: берётся
// GPU.Temperature, а не CPU/что-то ещё, и Valid=false при нуле.
func TestR774_AdapterUsesGPUFieldAndValidRule(t *testing.T) {
	// Сторож читает боевой файл по теме (R506: номер раунда в имени боевого
	// файла запрещён, поэтому здесь thermal_source.go, а не *_r774.go).
	raw, err := os.ReadFile("thermal_source.go")
	if err != nil {
		t.Fatalf("не читается: %v", err)
	}
	src := string(raw)
	if !strings.Contains(src, "b.GPU.Temperature") {
		t.Fatal("температура должна браться из GPU.Temperature (иначе обдув смотрит на CPU)")
	}
	if !strings.Contains(src, "Valid:     temp > 0") {
		t.Fatal("ноль обязан означать «нет данных» (Valid=false), а не 0 °C")
	}
	if !strings.Contains(src, "fanctl.Hottest") {
		t.Fatal("правило выбора должно делегироваться fanctl.Hottest, а не дублироваться")
	}
}
