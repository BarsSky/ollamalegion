// handlers_thermal.go — R774 (2026-11-26): API блока «Обдув» (температура →
// обороты вентиляторов).
//
// ЧТО ЭТО. Четыре ручки, которые превращают уведомление о перегреве в действие:
//
//	GET  /api/v1/thermal/status   — профиль, найденные каналы, безопасный вердикт;
//	GET  /api/v1/thermal/profile  — действующий профиль (кривая + границы);
//	PUT  /api/v1/thermal/profile  — сохранить профиль (валидация ДО записи);
//	POST /api/v1/thermal/apply    — выставить обороты (duty), по каналам;
//	POST /api/v1/thermal/restore  — вернуть автоматику (fail-safe).
//
// ПОЧЕМУ ОПЕРАЦИИ ИДУТ ЧЕРЕЗ ПАКЕТНЫЕ ПЕРЕМЕННЫЕ. Обнаружение читает sysfs,
// применение пишет в него и (потенциально) зовёт BMC. В юнит-тестах это
// подменяется одним присваиванием, а не root-правами и живым железом; в бою
// переменные инициализируются реальными функциями fanctl ниже.
package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"ollama-loadbalancer/internal/fanctl"
)

// Точки подмены (в тестах переопределяются).
var (
	fanctlSysfsRoot = func() string {
		if v := strings.TrimSpace(os.Getenv("LB_FAN_SYSFS_ROOT")); v != "" {
			return v
		}
		return "/sys/class/hwmon"
	}
	fanctlProfilesPath = func() string {
		if v := strings.TrimSpace(os.Getenv("LB_FAN_PROFILES_PATH")); v != "" {
			return v
		}
		return "data/fan-profiles.json"
	}
	fanctlDetectChannels = func() []fanctl.Channel {
		ipmi := ""
		if p, err := exec.LookPath("ipmitool"); err == nil {
			ipmi = p
		}
		chans := fanctl.Detect(fanctlSysfsRoot(), ipmi)
		// R774f: датчики вентиляторов BMC (имена и RPM) — только чтение, но
		// оператору нужно видеть, КАКОЙ вентилятор крутится. Без ipmitool каналов
		// нет, и это не ошибка: способ управления просто не найден.
		if ipmi != "" {
			chans = append(chans, fanctl.IPMISensorChannels(context.Background(), fanctlExecRunner{}, ipmi)...)
		}
		return chans
	}
	fanctlStoreFor  = func() *fanctl.Store { return fanctl.NewStore(fanctlProfilesPath()) }
	fanctlApplyDuty = func(ch fanctl.Channel, duty int) error {
		dir, pwm := splitHWMonChannel(ch)
		if dir == "" {
			return errNotControllable(ch)
		}
		return fanctl.ApplyHWMON(fanctl.OSWriter{}, dir, pwm, duty)
	}
	fanctlRestoreChannel = func(ch fanctl.Channel) error {
		dir, pwm := splitHWMonChannel(ch)
		if dir == "" {
			return errNotControllable(ch)
		}
		return fanctl.RestoreHWMON(fanctl.OSWriter{}, dir, pwm)
	}
)

// fanctlExecRunner — Runner поверх os/exec (единственное место, где API-слой
// запускает внешнюю команду обдува; сам вызов живёт в fanctl).
type fanctlExecRunner struct{}

func (fanctlExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}

type fanctlError string

func (e fanctlError) Error() string { return string(e) }

func errNotControllable(ch fanctl.Channel) error {
	return fanctlError("channel " + ch.ID + " is not controllable via hwmon (kind=" + string(ch.Kind) + ")")
}

// splitHWMonChannel — "hwmon1/pwm2" → ("/sys/class/hwmon/hwmon1", "pwm2").
func splitHWMonChannel(ch fanctl.Channel) (string, string) {
	if ch.Kind != fanctl.SourceHWMON {
		return "", ""
	}
	parts := strings.SplitN(ch.ID, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", ""
	}
	return strings.TrimSuffix(fanctlSysfsRoot(), "/") + "/" + parts[0], parts[1]
}

// handleThermalStatusR774 — GET /api/v1/thermal/status.
func (s *Server) handleThermalStatusR774(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	profile, perr := fanctlStoreFor().Load()
	channels := fanctlDetectChannels()
	controllable := 0
	for _, ch := range channels {
		if ch.CanSet {
			controllable++
		}
	}
	out := map[string]interface{}{
		"profile":      profile,
		"channels":     channels,
		"controllable": controllable,
		"profileError": errStringR774(perr),
		"hint": "apply/restore работают только с каналами hwmon (pwmN); BMC (Supermiсro) " +
			"требует ipmitool и отдельного канала — см. docs/webui/monitor/README.ru.md",
	}
	if perr != nil {
		out["warning"] = perr.Error()
	}
	s.writeJSON(w, http.StatusOK, out)
}

// handleThermalProfileR774 — GET/PUT /api/v1/thermal/profile.
func (s *Server) handleThermalProfileR774(w http.ResponseWriter, r *http.Request) {
	store := fanctlStoreFor()
	switch r.Method {
	case http.MethodGet:
		p, err := store.Load()
		if err != nil {
			s.writeJSON(w, http.StatusOK, map[string]interface{}{"profile": p, "warning": err.Error()})
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]interface{}{"profile": p})
	case http.MethodPut, http.MethodPost:
		var p fanctl.Profile
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		if err := store.Save(p); err != nil {
			// Валидация до записи: minDuty=0 и точки вне границ не сохраняются.
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]interface{}{"status": "saved", "profile": p})
	default:
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

// handleThermalApplyR774 — POST /api/v1/thermal/apply {"duty":1..100}.
func (s *Server) handleThermalApplyR774(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		Duty int `json:"duty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	profile, _ := fanctlStoreFor().Load()
	if req.Duty <= 0 {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "duty must be in 1..100: 0 stops the fan (защита R774)",
		})
		return
	}
	duty := fanctl.Plan(profile, -1, req.Duty) // зажимаем в границы профиля
	applied := make([]string, 0, 4)
	failed := make([]map[string]string, 0, 4)
	for _, ch := range fanctlDetectChannels() {
		if !ch.CanSet {
			continue
		}
		if err := fanctlApplyDuty(ch, duty); err != nil {
			failed = append(failed, map[string]string{"channel": ch.ID, "error": err.Error()})
			continue
		}
		applied = append(applied, ch.ID+":"+strconv.Itoa(duty))
	}
	if len(applied) == 0 && len(failed) == 0 {
		s.writeJSON(w, http.StatusConflict, map[string]interface{}{
			"error": "no controllable fan channels found",
			"hint":  "проверьте LB_FAN_SYSFS_ROOT (hwmon) или наличие ipmitool для BMC",
		})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"status": "applied", "duty": duty, "applied": applied, "failed": failed,
	})
}

// handleThermalRestoreR774 — POST /api/v1/thermal/restore (fail-safe: автоматика).
func (s *Server) handleThermalRestoreR774(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	restored := make([]string, 0, 4)
	failed := make([]map[string]string, 0, 4)
	for _, ch := range fanctlDetectChannels() {
		if !ch.CanSet {
			continue
		}
		if err := fanctlRestoreChannel(ch); err != nil {
			failed = append(failed, map[string]string{"channel": ch.ID, "error": err.Error()})
			continue
		}
		restored = append(restored, ch.ID)
	}
	if len(restored) == 0 && len(failed) == 0 {
		s.writeJSON(w, http.StatusConflict, map[string]interface{}{
			"error": "no controllable fan channels found",
		})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"status": "restored", "restored": restored, "failed": failed,
	})
}

func errStringR774(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
