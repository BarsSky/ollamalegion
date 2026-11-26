//go:build llama_stub

// handlers_thermal_r774_test.go — R774 (2026-11-26): API обдува не даёт
// остановить вентилятор и не сохраняет опасный профиль.
package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"ollama-loadbalancer/internal/fanctl"
)

// withFakeFanctlR774 — подменить обнаружение/применение на время теста.
func withFakeFanctlR774(t *testing.T, chans []fanctl.Channel, applied *[]string, restored *[]string) {
	t.Helper()
	oldDetect, oldApply, oldRestore, oldPath := fanctlDetectChannels, fanctlApplyDuty, fanctlRestoreChannel, fanctlProfilesPath
	fanctlDetectChannels = func() []fanctl.Channel { return chans }
	fanctlApplyDuty = func(ch fanctl.Channel, duty int) error {
		*applied = append(*applied, ch.ID+":"+strconv.Itoa(duty))
		return nil
	}
	fanctlRestoreChannel = func(ch fanctl.Channel) error {
		*restored = append(*restored, ch.ID)
		return nil
	}
	dir := t.TempDir()
	fanctlProfilesPath = func() string { return filepath.Join(dir, "fan-profiles.json") }
	t.Cleanup(func() {
		fanctlDetectChannels, fanctlApplyDuty, fanctlRestoreChannel, fanctlProfilesPath = oldDetect, oldApply, oldRestore, oldPath
	})
}

func TestR774_ApplyRejectsZeroDuty(t *testing.T) {
	var applied, restored []string
	withFakeFanctlR774(t, []fanctl.Channel{{ID: "hwmon0/pwm1", Kind: fanctl.SourceHWMON, CanSet: true}}, &applied, &restored)
	s := &Server{}
	rec := httptest.NewRecorder()
	s.handleThermalApplyR774(rec, httptest.NewRequest(http.MethodPost, "/api/v1/thermal/apply",
		bytes.NewReader([]byte(`{"duty":0}`))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("duty=0 обязан давать 400, получен %d (%s)", rec.Code, rec.Body.String())
	}
	if len(applied) != 0 {
		t.Fatalf("ни одного применения при отказе: %v", applied)
	}
}

func TestR774_ApplyClampsAndReports(t *testing.T) {
	var applied, restored []string
	withFakeFanctlR774(t, []fanctl.Channel{{ID: "hwmon0/pwm1", Kind: fanctl.SourceHWMON, CanSet: true}}, &applied, &restored)
	s := &Server{}
	rec := httptest.NewRecorder()
	s.handleThermalApplyR774(rec, httptest.NewRequest(http.MethodPost, "/api/v1/thermal/apply",
		bytes.NewReader([]byte(`{"duty":100}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d (%s)", rec.Code, rec.Body.String())
	}
	if len(applied) != 1 {
		t.Fatalf("применение не выполнено: %v", applied)
	}
	var out map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["duty"].(float64) > 100 {
		t.Fatalf("duty вышел за пределы профиля: %v", out["duty"])
	}
}

func TestR774_ProfileRejectsUnsafeAndSavesValid(t *testing.T) {
	var applied, restored []string
	withFakeFanctlR774(t, nil, &applied, &restored)
	s := &Server{}
	bad := fanctl.DefaultProfile()
	bad.MinDuty = 0
	body, _ := json.Marshal(bad)
	rec := httptest.NewRecorder()
	s.handleThermalProfileR774(rec, httptest.NewRequest(http.MethodPut, "/api/v1/thermal/profile", bytes.NewReader(body)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("опасный профиль обязан отвергаться: %d (%s)", rec.Code, rec.Body.String())
	}
	good, _ := json.Marshal(fanctl.DefaultProfile())
	rec = httptest.NewRecorder()
	s.handleThermalProfileR774(rec, httptest.NewRequest(http.MethodPut, "/api/v1/thermal/profile", bytes.NewReader(good)))
	if rec.Code != http.StatusOK {
		t.Fatalf("валидный профиль должен сохраняться: %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestR774_RestoreCallsAutoMode(t *testing.T) {
	var applied, restored []string
	withFakeFanctlR774(t, []fanctl.Channel{{ID: "hwmon0/pwm1", Kind: fanctl.SourceHWMON, CanSet: true}}, &applied, &restored)
	s := &Server{}
	rec := httptest.NewRecorder()
	s.handleThermalRestoreR774(rec, httptest.NewRequest(http.MethodPost, "/api/v1/thermal/restore", nil))
	if rec.Code != http.StatusOK || len(restored) != 1 {
		t.Fatalf("restore не вернул автоматику: %d %v (%s)", rec.Code, restored, rec.Body.String())
	}
}

func TestR774_NoChannelsIsConflictNotSuccess(t *testing.T) {
	var applied, restored []string
	withFakeFanctlR774(t, nil, &applied, &restored)
	s := &Server{}
	rec := httptest.NewRecorder()
	s.handleThermalApplyR774(rec, httptest.NewRequest(http.MethodPost, "/api/v1/thermal/apply",
		bytes.NewReader([]byte(`{"duty":50}`))))
	if rec.Code != http.StatusConflict {
		t.Fatalf("без каналов — 409 с подсказкой, получен %d", rec.Code)
	}
}
