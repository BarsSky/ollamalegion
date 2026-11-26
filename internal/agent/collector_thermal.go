// collector_thermal.go — R774o (2026-11-26): обдув НА ХОСТЕ, а не в балансере.
//
// ПОЧЕМУ ЗДЕСЬ. Балансер работает в контейнере: его `/sys/class/hwmon` — это sysfs
// контейнера/его машины, а не той, где стоит конкретный воркер. Управлять
// вентиляторами другого хоста из балансера нельзя (кроме BMC по сети, но и его
// адресует владелец железа). Агент уже стоит на каждой машине и имеет доступ к
// sysfs хозяина и к `ipmitool` — поэтому решения об обдуве принимаются здесь, а
// балансер только агрегирует и проксирует (как метрики и RPC).
//
// БЕЗОПАСНОСТЬ. Управление вентиляторами — вмешательство в железо, а HTTP-API
// агента доступен по сети. Поэтому:
//   - включение требует явного AGENT_THERMAL_TOKEN (пустой = управление заперто,
//     статус читается, POST-ручки отвечают 403 thermal_control_locked);
//   - 0 % не передаётся никогда; duty зажимается в границы профиля;
//   - профиль валидируется ДО записи (minDuty=0 запрещён).
package agent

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
	agentFanRoot = func() string {
		if v := strings.TrimSpace(os.Getenv("AGENT_FAN_SYSFS_ROOT")); v != "" {
			return v
		}
		return "/sys/class/hwmon"
	}
	agentFanProfilePath = func() string {
		if v := strings.TrimSpace(os.Getenv("AGENT_FAN_PROFILES_PATH")); v != "" {
			return v
		}
		return "data/fan-profiles.json"
	}
	agentFanDetect = func() []fanctl.Channel {
		ipmi := ""
		if p, err := exec.LookPath("ipmitool"); err == nil {
			ipmi = p
		}
		chans := fanctl.Detect(agentFanRoot(), ipmi)
		if ipmi != "" {
			chans = append(chans, fanctl.IPMISensorChannels(contextBackground(), osExecRunner{}, ipmi)...)
		}
		return chans
	}
	agentFanApply = func(ch fanctl.Channel, duty int) error {
		dir, pwm := splitAgentFanChannel(ch)
		if dir == "" {
			return fanctlError("channel " + ch.ID + " is not controllable via hwmon")
		}
		return fanctl.ApplyHWMON(fanctl.OSWriter{}, dir, pwm, duty)
	}
	agentFanRestore = func(ch fanctl.Channel) error {
		dir, pwm := splitAgentFanChannel(ch)
		if dir == "" {
			return fanctlError("channel " + ch.ID + " is not controllable via hwmon")
		}
		return fanctl.RestoreHWMON(fanctl.OSWriter{}, dir, pwm)
	}
)

type fanctlError string

func (e fanctlError) Error() string { return string(e) }

func splitAgentFanChannel(ch fanctl.Channel) (string, string) {
	if ch.Kind != fanctl.SourceHWMON {
		return "", ""
	}
	parts := strings.SplitN(ch.ID, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", ""
	}
	return filepath.Join(agentFanRoot(), parts[0]), parts[1]
}

// thermalAuthorized — разрешено ли управление: токен задан и совпал.
func thermalAuthorized(r *http.Request) bool {
	want := strings.TrimSpace(os.Getenv("AGENT_THERMAL_TOKEN"))
	if want == "" {
		return false
	}
	got := strings.TrimSpace(r.Header.Get("X-Agent-Token"))
	return got != "" && subtleEqual(got, want)
}

// thermalProfileStore — хранилище профиля обдува агента.
func thermalProfileStore() *fanctl.Store { return fanctl.NewStore(agentFanProfilePath()) }

// thermalMux — маршруты обдува агента.
func thermalMux() *http.ServeMux {
	mux := http.NewServeMux()

	mux.HandleFunc("/api/thermal/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		profile, perr := thermalProfileStore().Load()
		chans := agentFanDetect()
		controllable := 0
		for _, ch := range chans {
			if ch.CanSet {
				controllable++
			}
		}
		out := map[string]interface{}{
			"host":          agentHostName(),
			"profile":       profile,
			"channels":      chans,
			"controllable":  controllable,
			"controlLocked": strings.TrimSpace(os.Getenv("AGENT_THERMAL_TOKEN")) == "",
		}
		if perr != nil {
			out["warning"] = perr.Error()
		}
		writeAgentJSON(w, http.StatusOK, out)
	})

	mux.HandleFunc("/api/thermal/profile", func(w http.ResponseWriter, r *http.Request) {
		if !thermalAuthorized(r) {
			writeAgentJSON(w, http.StatusForbidden, map[string]string{"error": "thermal_control_locked"})
			return
		}
		store := thermalProfileStore()
		switch r.Method {
		case http.MethodGet:
			p, _ := store.Load()
			writeAgentJSON(w, http.StatusOK, map[string]interface{}{"profile": p})
		case http.MethodPut, http.MethodPost:
			var p fanctl.Profile
			if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
				writeAgentJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
				return
			}
			if err := store.Save(p); err != nil {
				writeAgentJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			writeAgentJSON(w, http.StatusOK, map[string]interface{}{"status": "saved", "profile": p})
		default:
			writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		}
	})

	mux.HandleFunc("/api/thermal/apply", func(w http.ResponseWriter, r *http.Request) {
		if !thermalAuthorized(r) {
			writeAgentJSON(w, http.StatusForbidden, map[string]string{"error": "thermal_control_locked"})
			return
		}
		if r.Method != http.MethodPost {
			writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		var req struct {
			Duty int `json:"duty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeAgentJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		if req.Duty <= 0 {
			writeAgentJSON(w, http.StatusBadRequest, map[string]string{
				"error": "duty must be in 1..100: 0 stops the fan",
			})
			return
		}
		profile, _ := thermalProfileStore().Load()
		duty := fanctl.Plan(profile, -1, req.Duty)
		applied := make([]string, 0, 4)
		failed := make([]map[string]string, 0, 4)
		for _, ch := range agentFanDetect() {
			if !ch.CanSet {
				continue
			}
			if err := agentFanApply(ch, duty); err != nil {
				failed = append(failed, map[string]string{"channel": ch.ID, "error": err.Error()})
				continue
			}
			applied = append(applied, ch.ID)
		}
		if len(applied) == 0 && len(failed) == 0 {
			writeAgentJSON(w, http.StatusConflict, map[string]interface{}{
				"error": "no controllable fan channels found",
				"hint":  "проверьте AGENT_FAN_SYSFS_ROOT (hwmon) или наличие ipmitool для BMC",
			})
			return
		}
		writeAgentJSON(w, http.StatusOK, map[string]interface{}{
			"status": "applied", "duty": duty, "applied": applied, "failed": failed,
		})
	})

	mux.HandleFunc("/api/thermal/restore", func(w http.ResponseWriter, r *http.Request) {
		if !thermalAuthorized(r) {
			writeAgentJSON(w, http.StatusForbidden, map[string]string{"error": "thermal_control_locked"})
			return
		}
		if r.Method != http.MethodPost {
			writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		restored := make([]string, 0, 4)
		failed := make([]map[string]string, 0, 4)
		for _, ch := range agentFanDetect() {
			if !ch.CanSet {
				continue
			}
			if err := agentFanRestore(ch); err != nil {
				failed = append(failed, map[string]string{"channel": ch.ID, "error": err.Error()})
				continue
			}
			restored = append(restored, ch.ID)
		}
		if len(restored) == 0 && len(failed) == 0 {
			writeAgentJSON(w, http.StatusConflict, map[string]interface{}{"error": "no controllable fan channels found"})
			return
		}
		writeAgentJSON(w, http.StatusOK, map[string]interface{}{"status": "restored", "restored": restored, "failed": failed})
	})

	return mux
}

func agentHostName() string {
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return "unknown"
}

func writeAgentJSON(w http.ResponseWriter, code int, body interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}
