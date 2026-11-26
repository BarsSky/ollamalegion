//go:build llama_stub

// handlers_thermal_r775b_test.go — R775b (2026-11-26): обдув хоста в cppworker.
package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"ollama-loadbalancer/internal/fanctl"
)

func withFakeThermal(t *testing.T, chans []fanctl.Channel, applied, restored *[]string) {
	t.Helper()
	oldDetect, oldApply, oldRestore, oldPath := thermalDetectChannels, thermalApplyDuty, thermalRestoreChannel, thermalProfilesPath
	thermalDetectChannels = func() []fanctl.Channel { return chans }
	thermalApplyDuty = func(ch fanctl.Channel, duty int) error { *applied = append(*applied, ch.ID); return nil }
	thermalRestoreChannel = func(ch fanctl.Channel) error { *restored = append(*restored, ch.ID); return nil }
	dir := t.TempDir()
	thermalProfilesPath = func() string { return filepath.Join(dir, "fan-profiles.json") }
	t.Cleanup(func() {
		thermalDetectChannels, thermalApplyDuty, thermalRestoreChannel, thermalProfilesPath = oldDetect, oldApply, oldRestore, oldPath
	})
}

func TestR775b_StatusReportsChannelsAndHint(t *testing.T) {
	var applied, restored []string
	withFakeThermal(t, []fanctl.Channel{{ID: "hwmon0/pwm1", Kind: fanctl.SourceHWMON, CanSet: true, TempC: 71}}, &applied, &restored)
	rec := httptest.NewRecorder()
	handleThermalStatusR775b(rec, httptest.NewRequest(http.MethodGet, "/api/v1/cppworker/thermal/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d (%s)", rec.Code, rec.Body.String())
	}
	var out map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["controllable"].(float64) != 1 {
		t.Fatalf("управляемых каналов должно быть 1: %v", out["controllable"])
	}
	if out["host"] == "" {
		t.Fatal("статус должен называть хост")
	}
}

func TestR775b_ApplyRejectsZeroAndApplies(t *testing.T) {
	var applied, restored []string
	withFakeThermal(t, []fanctl.Channel{{ID: "hwmon0/pwm1", Kind: fanctl.SourceHWMON, CanSet: true}}, &applied, &restored)
	rec := httptest.NewRecorder()
	handleThermalApplyR775b(rec, httptest.NewRequest(http.MethodPost, "/api/v1/cppworker/thermal/apply", bytes.NewReader([]byte(`{"duty":0}`))))
	if rec.Code != http.StatusBadRequest || len(applied) != 0 {
		t.Fatalf("duty=0 обязан отвергаться: %d, applied=%v", rec.Code, applied)
	}
	rec = httptest.NewRecorder()
	handleThermalApplyR775b(rec, httptest.NewRequest(http.MethodPost, "/api/v1/cppworker/thermal/apply", bytes.NewReader([]byte(`{"duty":75}`))))
	if rec.Code != http.StatusOK || len(applied) != 1 {
		t.Fatalf("apply не выполнено: %d %v (%s)", rec.Code, applied, rec.Body.String())
	}
	var out map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["duty"].(float64) > 100 {
		t.Fatalf("duty вышел за границы: %v", out["duty"])
	}
}

func TestR775b_ProfileValidationAndRestore(t *testing.T) {
	var applied, restored []string
	withFakeThermal(t, []fanctl.Channel{{ID: "hwmon0/pwm1", Kind: fanctl.SourceHWMON, CanSet: true}}, &applied, &restored)
	bad := fanctl.DefaultProfile()
	bad.MinDuty = 0
	body, _ := json.Marshal(bad)
	rec := httptest.NewRecorder()
	handleThermalProfileR775b(rec, httptest.NewRequest(http.MethodPut, "/api/v1/cppworker/thermal/profile", bytes.NewReader(body)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("minDuty=0 не должен сохраняться: %d", rec.Code)
	}
	good, _ := json.Marshal(fanctl.DefaultProfile())
	rec = httptest.NewRecorder()
	handleThermalProfileR775b(rec, httptest.NewRequest(http.MethodPut, "/api/v1/cppworker/thermal/profile", bytes.NewReader(good)))
	if rec.Code != http.StatusOK {
		t.Fatalf("валидный профиль не сохранён: %d (%s)", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	handleThermalRestoreR775b(rec, httptest.NewRequest(http.MethodPost, "/api/v1/cppworker/thermal/restore", nil))
	if rec.Code != http.StatusOK || len(restored) != 1 {
		t.Fatalf("restore не вернул автоматику: %d %v", rec.Code, restored)
	}
}

func TestR775b_NoChannelsIsConflictWithHint(t *testing.T) {
	var applied, restored []string
	withFakeThermal(t, nil, &applied, &restored)
	rec := httptest.NewRecorder()
	handleThermalApplyR775b(rec, httptest.NewRequest(http.MethodPost, "/api/v1/cppworker/thermal/apply", bytes.NewReader([]byte(`{"duty":50}`))))
	if rec.Code != http.StatusConflict {
		t.Fatalf("без каналов — 409 с подсказкой, получен %d", rec.Code)
	}
	var out map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["hint"] == nil || out["hint"] == "" {
		t.Fatalf("409 обязан объяснять, что монтировать: %v", out)
	}
	rec = httptest.NewRecorder()
	handleThermalStatusR775b(rec, httptest.NewRequest(http.MethodGet, "/api/v1/cppworker/thermal/status", nil))
	var st map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	if st["hint"] == nil || st["hint"] == "" {
		t.Fatal("статус без каналов обязан подсказывать, что делать")
	}
}
