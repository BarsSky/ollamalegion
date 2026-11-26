// source_test.go — R774 (2026-11-26): источник температуры не врёт про «холодно».
package fanctl

import "testing"

func TestR774_HottestPicksMax(t *testing.T) {
	got, id, ok := Hottest([]TempSample{
		{BackendID: "a", TempC: 62, Valid: true},
		{BackendID: "b", TempC: 89, Valid: true},
		{BackendID: "c", TempC: 75, Valid: true},
	})
	if !ok || got != 89 || id != "b" {
		t.Fatalf("Hottest = %d/%s/%v, ожидалось 89/b/true", got, id, ok)
	}
}

func TestR774_HottestIgnoresUnknownAndZero(t *testing.T) {
	got, id, ok := Hottest([]TempSample{
		{BackendID: "no-nvml", TempC: 0, Valid: false},
		{BackendID: "zero", TempC: 0, Valid: true}, // 0 °C в работе = нет данных
		{BackendID: "hot", TempC: 84, Valid: true},
	})
	if !ok || got != 84 || id != "hot" {
		t.Fatalf("недостоверные измерения должны игнорироваться: %d/%s/%v", got, id, ok)
	}
}

func TestR774_HottestWithoutData(t *testing.T) {
	if _, _, ok := Hottest(nil); ok {
		t.Fatal("пустой снимок — это «нет данных», а не «холодно»")
	}
	if _, _, ok := Hottest([]TempSample{{BackendID: "a", TempC: 0, Valid: false}}); ok {
		t.Fatal("все измерения недостоверны — «нет данных»")
	}
}

func TestR774_HottestTieIsDeterministic(t *testing.T) {
	got, id, ok := Hottest([]TempSample{
		{BackendID: "zeta", TempC: 80, Valid: true},
		{BackendID: "alpha", TempC: 80, Valid: true},
	})
	if !ok || got != 80 || id != "alpha" {
		t.Fatalf("при равной температуре выбор должен быть детерминирован: %s", id)
	}
}
