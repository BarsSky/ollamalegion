// handlers_thermal.go — R775b (2026-11-26): обдув хоста внутри cppworker.
//
// ПОЧЕМУ В CPPWORKER, А НЕ В АГЕНТЕ. Агент задуман как оболочка вокруг
// ollama-бэкенда и на каждом воркере свой; как общий сервис обдува он неудобен
// (разные ID агентов на одной машине, лишний контейнер). cppworker — тот, кто уже
// работает на каждом GPU-хосте и имеет доступ к железу; балансер и так ходит к
// нему админ-токеном за load/unload. Поэтому управление вентиляторами живёт здесь,
// а агентские ручки уходят из основного пути.
//
// ЭНДПОИНТЫ (все под authMiddleware — тот же токен, что у load/unload):
//
//	GET  /api/v1/cppworker/thermal/status
//	GET  /api/v1/cppworker/thermal/profile
//	PUT  /api/v1/cppworker/thermal/profile
//	POST /api/v1/cppworker/thermal/apply    {"duty":1..100}
//	POST /api/v1/cppworker/thermal/restore
//
// ЧЕСТНОСТЬ ПРИ НЕДОСТУПЕ. Контейнер может не видеть вентиляторы хозяина (нет
// монтирования /sys/class/hwmon и нет ipmitool). Тогда статус отвечает
// channels=[] и причиной, POST-ручки — 409 с подсказкой. Мёртвых кнопок нет.
package main

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"ollama-loadbalancer/internal/fanctl"
)

// Точки подмены (в тестах переопределяются).
var (
	thermalSysfsRoot = func() string {
		if v := strings.TrimSpace(os.Getenv("CPPWORKER_FAN_SYSFS_ROOT")); v != "" {
			return v
		}
		return "/sys/class/hwmon"
	}
	thermalProfilesPath = func() string {
		if v := strings.TrimSpace(os.Getenv("CPPWORKER_FAN_PROFILES_PATH")); v != "" {
			return v
		}
		return "data/fan-profiles.json"
	}
	thermalDetectChannels = func() []fanctl.Channel {
		ipmi := ""
		if p, err := exec.LookPath("ipmitool"); err == nil {
			ipmi = p
		}
		chans := fanctl.Detect(thermalSysfsRoot(), ipmi)
		if ipmi != "" {
			chans = append(chans, fanctl.IPMISensorChannels(contextBackground(), thermalExecRunner{}, ipmi)...)
		}
		return chans
	}
	thermalApplyDuty = func(ch fanctl.Channel, duty int) error {
		dir, pwm := splitThermalChannel(ch)
		if dir == "" {
			return thermalError("channel " + ch.ID + " is not controllable via hwmon")
		}
		return fanctl.ApplyHWMON(fanctl.OSWriter{}, dir, pwm, duty)
	}
	thermalRestoreChannel = func(ch fanctl.Channel) error {
		dir, pwm := splitThermalChannel(ch)
		if dir == "" {
			return thermalError("channel " + ch.ID + " is not controllable via hwmon")
		}
		return fanctl.RestoreHWMON(fanctl.OSWriter{}, dir, pwm)
	}
)

type thermalError string

func (e thermalError) Error() string { return string(e) }

func splitThermalChannel(ch fanctl.Channel) (string, string) {
	if ch.Kind != fanctl.SourceHWMON {
		return "", ""
	}
	parts := strings.SplitN(ch.ID, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", ""
	}
	return filepath.Join(thermalSysfsRoot(), parts[0]), parts[1]
}

func thermalStore() *fanctl.Store { return fanctl.NewStore(thermalProfilesPath()) }

func thermalHostName() string {
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return "unknown"
}

func writeThermalJSON(w http.ResponseWriter, code int, body interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

// handleThermalStatus — GET /api/v1/cppworker/thermal/status.
func handleThermalStatusR775b(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeThermalJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	profile, perr := thermalStore().Load()
	chans := thermalDetectChannels()
	controllable := 0
	for _, ch := range chans {
		if ch.CanSet {
			controllable++
		}
	}
	out := map[string]interface{}{
		"host":         thermalHostName(),
		"profile":      profile,
		"channels":     chans,
		"controllable": controllable,
	}
	if perr != nil {
		out["warning"] = perr.Error()
	}
	if len(chans) == 0 {
		out["hint"] = "вентиляторы не видны из контейнера: смонтируйте /sys/class/hwmon (rw) " +
			"или установите ipmitool и дайте доступ к BMC; см. docs/webui/monitor/fans.md"
	}
	writeThermalJSON(w, http.StatusOK, out)
}

// handleThermalProfile — GET/PUT /api/v1/cppworker/thermal/profile.
func handleThermalProfileR775b(w http.ResponseWriter, r *http.Request) {
	store := thermalStore()
	switch r.Method {
	case http.MethodGet:
		p, _ := store.Load()
		writeThermalJSON(w, http.StatusOK, map[string]interface{}{"profile": p})
	case http.MethodPut, http.MethodPost:
		var p fanctl.Profile
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			writeThermalJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		if err := store.Save(p); err != nil {
			writeThermalJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeThermalJSON(w, http.StatusOK, map[string]interface{}{"status": "saved", "profile": p})
	default:
		writeThermalJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

// handleThermalApply — POST /api/v1/cppworker/thermal/apply.
func handleThermalApplyR775b(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeThermalJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		Duty int `json:"duty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeThermalJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if req.Duty <= 0 {
		writeThermalJSON(w, http.StatusBadRequest, map[string]string{
			"error": "duty must be in 1..100: 0 stops the fan",
		})
		return
	}
	profile, _ := thermalStore().Load()
	duty := fanctl.Plan(profile, -1, req.Duty)
	applied := make([]string, 0, 4)
	failed := make([]map[string]string, 0, 4)
	for _, ch := range thermalDetectChannels() {
		if !ch.CanSet {
			continue
		}
		if err := thermalApplyDuty(ch, duty); err != nil {
			failed = append(failed, map[string]string{"channel": ch.ID, "error": err.Error()})
			continue
		}
		applied = append(applied, ch.ID)
	}
	if len(applied) == 0 && len(failed) == 0 {
		writeThermalJSON(w, http.StatusConflict, map[string]interface{}{
			"error": "no controllable fan channels found",
			"hint":  "смонтируйте /sys/class/hwmon (rw) или установите ipmitool; см. docs/webui/monitor/fans.md",
		})
		return
	}
	writeThermalJSON(w, http.StatusOK, map[string]interface{}{
		"status": "applied", "duty": duty, "applied": applied, "failed": failed,
	})
}

// handleThermalRestore — POST /api/v1/cppworker/thermal/restore.
func handleThermalRestoreR775b(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeThermalJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	restored := make([]string, 0, 4)
	failed := make([]map[string]string, 0, 4)
	for _, ch := range thermalDetectChannels() {
		if !ch.CanSet {
			continue
		}
		if err := thermalRestoreChannel(ch); err != nil {
			failed = append(failed, map[string]string{"channel": ch.ID, "error": err.Error()})
			continue
		}
		restored = append(restored, ch.ID)
	}
	if len(restored) == 0 && len(failed) == 0 {
		writeThermalJSON(w, http.StatusConflict, map[string]interface{}{"error": "no controllable fan channels found"})
		return
	}
	writeThermalJSON(w, http.StatusOK, map[string]interface{}{"status": "restored", "restored": restored, "failed": failed})
}
