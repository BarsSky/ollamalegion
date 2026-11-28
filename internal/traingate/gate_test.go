package traingate

// gate_test.go — R-Train (2026-11-27): измерение и кэш гейта.
//
// Тесты не требуют GPU и nvidia-smi: измерение подменяется функцией Probe, а
// вывод nvidia-smi разбирается отдельной чистой функцией. Именно поэтому
// сквозной сценарий (scripts/trainer-e2e-smoke.ps1) может проверить отказ 503
// на машине без карты — через TRAINER_FREE_VRAM_MB.

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFromEnv_Defaults(t *testing.T) {
	s := FromEnv(func(string) string { return "" })
	if !s.Enabled {
		t.Fatal("гейт обязан быть включён по умолчанию (мягкий режим)")
	}
	if s.Strict {
		t.Fatal("строгий режим по умолчанию выключен: стенд без nvidia-smi иначе не работает")
	}
	if s.HeadroomMB <= 0 {
		t.Fatalf("HeadroomMB = %d, want > 0", s.HeadroomMB)
	}
	if s.FreeMBSet {
		t.Fatal("FreeMBSet не должен быть взведён по умолчанию")
	}
}

func TestFromEnv_Overrides(t *testing.T) {
	env := map[string]string{
		"TRAINER_VRAM_GATE":        "false",
		"TRAINER_VRAM_STRICT":      "true",
		"TRAINER_VRAM_REQUIRED_MB": "9000",
		"TRAINER_VRAM_HEADROOM_MB": "2048",
		"TRAINER_FREE_VRAM_MB":     "24000",
		"TRAINER_NVIDIA_SMI":       "/usr/bin/nvidia-smi-custom",
	}
	s := FromEnv(func(k string) string { return env[k] })
	if s.Enabled {
		t.Fatal("TRAINER_VRAM_GATE=false не выключил гейт")
	}
	if !s.Strict || s.RequiredMB != 9000 || s.HeadroomMB != 2048 {
		t.Fatalf("числа из env не разобраны: %+v", s)
	}
	if !s.FreeMBSet || s.FreeMB != 24000 {
		t.Fatalf("подмена свободной VRAM не разобрана: %+v", s)
	}
	if s.SmiBinary != "/usr/bin/nvidia-smi-custom" {
		t.Fatalf("SmiBinary = %q", s.SmiBinary)
	}
}

func TestParseSmiFreeMB(t *testing.T) {
	// Одна карта.
	if n, err := parseSmiFreeMB("7801\n"); err != nil || n != 7801 {
		t.Fatalf("одна карта: n=%d err=%v", n, err)
	}
	// Две карты: берём МИНИМУМ — прогон по умолчанию идёт на первую, и «на
	// второй свободно 20 ГБ» не повод разрешать работу на занятой.
	if n, err := parseSmiFreeMB("1200\n20000\n"); err != nil || n != 1200 {
		t.Fatalf("две карты: n=%d err=%v", n, err)
	}
	// Пустой вывод — ошибка, а не 0 МБ: ноль означал бы «карта занята целиком».
	if _, err := parseSmiFreeMB("  \n\n"); err == nil {
		t.Fatal("пустой вывод обязан быть ошибкой")
	}
	if _, err := parseSmiFreeMB("N/A\n"); err == nil {
		t.Fatal("нечисло обязано быть ошибкой, а не 0 МБ")
	}
}

func TestGate_OverrideAllowsAndRefuses(t *testing.T) {
	mk := func(required, free int) *Gate {
		s := Settings{
			Enabled: true, RequiredMB: required, HeadroomMB: 1024,
			FreeMB: free, FreeMBSet: true,
		}
		return New(s, nil)
	}

	// Хватает: 6000 + 1024 <= 24000.
	if v := mk(6000, 24000).Verdict(context.Background()); !v.Allowed {
		t.Fatalf("должно хватать: %+v", v)
	}
	// Не хватает: 6000 + 1024 > 5000.
	v := mk(6000, 5000).Verdict(context.Background())
	if v.Allowed || v.ReasonCode != "insufficient_vram" {
		t.Fatalf("должен отказать: %+v", v)
	}
	if v.Source != "override" {
		t.Fatalf("Source = %q, want override", v.Source)
	}
}

func TestGate_ProbeCached(t *testing.T) {
	var calls int32
	probe := func(context.Context) (int, string, error) {
		atomic.AddInt32(&calls, 1)
		return 4096, "test", nil
	}
	g := New(Settings{Enabled: true, RequiredMB: 3000, HeadroomMB: 0}, probe)

	g.Verdict(context.Background())
	g.Verdict(context.Background())
	g.Verdict(context.Background())
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("измерение выполнено %d раз, ожидалось 1 (кэш 5 с)", got)
	}
}

func TestGate_ProbeErrorIsSoftByDefault(t *testing.T) {
	probe := func(context.Context) (int, string, error) {
		return 0, "nvidia_smi_missing", errors.New("nvidia-smi не найден")
	}
	g := New(Settings{Enabled: true, RequiredMB: 6000, HeadroomMB: 1024}, probe)
	v := g.Verdict(context.Background())
	if !v.Allowed {
		t.Fatalf("без измерения мягкий режим обязан разрешать: %+v", v)
	}
	// Тот же случай в строгом режиме — отказ с отдельным кодом.
	g2 := New(Settings{Enabled: true, Strict: true, RequiredMB: 6000, HeadroomMB: 1024}, probe)
	v2 := g2.Verdict(context.Background())
	if v2.Allowed || v2.ReasonCode != "unknown_free_vram" {
		t.Fatalf("строгий режим без измерения: %+v", v2)
	}
}

func TestGate_AdmitForm(t *testing.T) {
	s := Settings{Enabled: true, RequiredMB: 6000, HeadroomMB: 1024, FreeMB: 1000, FreeMBSet: true}
	r := New(s, nil).Admit(context.Background())
	if r == nil {
		t.Fatal("нехватка VRAM обязана дать отказ")
	}
	if r.Status != 503 {
		t.Fatalf("Status = %d, want 503", r.Status)
	}
	if r.Code != "insufficient_vram" {
		t.Fatalf("Code = %q", r.Code)
	}
	if r.RetryAfter <= 0 {
		t.Fatal("без Retry-After клиент будет долбить сервер в цикле")
	}
	if r.Fields["required_mb"] != 6000 || r.Fields["free_mb"] != 1000 {
		t.Fatalf("числа в отказе потеряны: %+v", r.Fields)
	}

	// Выключенный гейт не отказывает никогда.
	off := Settings{Enabled: false, RequiredMB: 6000, FreeMB: 1, FreeMBSet: true}
	if got := New(off, nil).Admit(context.Background()); got != nil {
		t.Fatalf("выключенный гейт отказал: %+v", got)
	}
}

func TestGate_Snapshot(t *testing.T) {
	s := Settings{Enabled: true, Strict: true, RequiredMB: 9000, HeadroomMB: 2048}
	g := New(s, func(context.Context) (int, string, error) {
		return 7000, "nvidia_smi", nil
	})
	// До измерения снимок содержит политику, но не числа карты.
	snap := g.Snapshot()
	for _, k := range []string{"enabled", "strict", "requiredMb", "headroomMb"} {
		if _, ok := snap[k]; !ok {
			t.Fatalf("в снимке нет %q: %v", k, snap)
		}
	}
	if _, ok := snap["freeMb"]; ok {
		t.Fatal("freeMb до измерения не должен появляться: «не измеряли» ≠ «0 МБ»")
	}
	g.Verdict(context.Background())
	snap = g.Snapshot()
	if snap["freeMb"] != 7000 || snap["freeSource"] != "nvidia_smi" {
		t.Fatalf("после измерения: %v", snap)
	}
	if !strings.Contains(strings.ToLower(snap["measuredAt"].(string)), "t") {
		t.Fatalf("measuredAt не ISO-8601: %v", snap["measuredAt"])
	}
}
