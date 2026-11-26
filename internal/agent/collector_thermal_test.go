//go:build llama_stub

// collector_thermal_test.go — R774o (2026-11-26): управление обдувом на хосте.
//
// Правила, которые нельзя нарушить: без AGENT_THERMAL_TOKEN управление заперто;
// duty=0 не передаётся; профиль с minDuty=0 не сохраняется; пустой список
// каналов даёт 409, а не ложный «применено».
package agent

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"ollama-loadbalancer/internal/fanctl"
)

func withFakeAgentFans(t *testing.T, chans []fanctl.Channel, applied *[]string, restored *[]string) {
	t.Helper()
	oldDetect, oldApply, oldRestore, oldPath := agentFanDetect, agentFanApply, agentFanRestore, agentFanProfilePath
	agentFanDetect = func() []fanctl.Channel { return chans }
	agentFanApply = func(ch fanctl.Channel, duty int) error { *applied = append(*applied, ch.ID); return nil }
	agentFanRestore = func(ch fanctl.Channel) error { *restored = append(*restored, ch.ID); return nil }
	dir := t.TempDir()
	agentFanProfilePath = func() string { return filepath.Join(dir, "fan-profiles.json") }
	t.Cleanup(func() {
		agentFanDetect, agentFanApply, agentFanRestore, agentFanProfilePath = oldDetect, oldApply, oldRestore, oldPath
	})
}

func TestR774o_ControlRequiresToken(t *testing.T) {
	var applied, restored []string
	withFakeAgentFans(t, []fanctl.Channel{{ID: "hwmon0/pwm1", Kind: fanctl.SourceHWMON, CanSet: true}}, &applied, &restored)
	t.Setenv("AGENT_THERMAL_TOKEN", "")
	mux := thermalMux()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/thermal/apply", bytes.NewReader([]byte(`{"duty":60}`))))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("без токена управление обязано быть заперто: %d (%s)", rec.Code, rec.Body.String())
	}
	if len(applied) != 0 {
		t.Fatalf("ни одного применения без авторизации: %v", applied)
	}
	// Статус при этом читается — он не меняет железо.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/thermal/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("статус обязан читаться без токена: %d", rec.Code)
	}
	var st map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	if st["controlLocked"] != true {
		t.Fatalf("статус обязан честно говорить, что управление заперто: %v", st["controlLocked"])
	}
}

func TestR774o_ControlWithTokenRejectsZeroDuty(t *testing.T) {
	var applied, restored []string
	withFakeAgentFans(t, []fanctl.Channel{{ID: "hwmon0/pwm1", Kind: fanctl.SourceHWMON, CanSet: true}}, &applied, &restored)
	t.Setenv("AGENT_THERMAL_TOKEN", "tok")
	mux := thermalMux()
	req := httptest.NewRequest(http.MethodPost, "/api/thermal/apply", bytes.NewReader([]byte(`{"duty":0}`)))
	req.Header.Set("X-Agent-Token", "tok")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("duty=0 обязан отвергаться: %d (%s)", rec.Code, rec.Body.String())
	}
	if len(applied) != 0 {
		t.Fatalf("при отказе применять нельзя: %v", applied)
	}
}

func TestR774o_ApplyAndRestoreWithToken(t *testing.T) {
	var applied, restored []string
	withFakeAgentFans(t, []fanctl.Channel{{ID: "hwmon0/pwm1", Kind: fanctl.SourceHWMON, CanSet: true}}, &applied, &restored)
	t.Setenv("AGENT_THERMAL_TOKEN", "tok")
	mux := thermalMux()
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/api/thermal/apply", `{"duty":75}`},
		{"/api/thermal/restore", `{}`},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader([]byte(tc.body)))
		req.Header.Set("X-Agent-Token", "tok")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: HTTP %d (%s)", tc.path, rec.Code, rec.Body.String())
		}
	}
	if len(applied) != 1 || applied[0] != "hwmon0/pwm1" {
		t.Fatalf("применение не выполнено: %v", applied)
	}
	if len(restored) != 1 {
		t.Fatalf("автоматика не возвращена: %v", restored)
	}
}

func TestR774o_ProfileRejectsUnsafeAndNoChannelsIsConflict(t *testing.T) {
	var applied, restored []string
	withFakeAgentFans(t, nil, &applied, &restored)
	t.Setenv("AGENT_THERMAL_TOKEN", "tok")
	mux := thermalMux()

	bad := fanctl.DefaultProfile()
	bad.MinDuty = 0
	body, _ := json.Marshal(bad)
	req := httptest.NewRequest(http.MethodPut, "/api/thermal/profile", bytes.NewReader(body))
	req.Header.Set("X-Agent-Token", "tok")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("профиль minDuty=0 обязан отвергаться: %d (%s)", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/api/thermal/apply", bytes.NewReader([]byte(`{"duty":50}`)))
	req.Header.Set("X-Agent-Token", "tok")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("без каналов — 409, получен %d", rec.Code)
	}
}
