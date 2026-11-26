// handlers_thermal_hosts.go — R774p (2026-11-26): обдув ПО ХОСТУ.
//
// ЗАЧЕМ. Несколько воркеров (текст + картинки) часто стоят на ОДНОЙ машине, и
// вентиляторы у них общие. Поэтому решение об обдуве принимается на ХОСТЕ:
// бэкенд — процесс, обдув — свойство железа. Балансер только агрегирует «какие
// бэкенды на каком хосте» и проксирует к агенту этого хоста (агент — единственный,
// у кого есть доступ к sysfs/BMC хозяина).
//
// РУЧКИ:
//
//	GET  /api/v1/thermal/hosts                 — хосты + бэкенды на них + статус обдува
//	GET  /api/v1/thermal/hosts/{host}/profile  — профиль обдува хоста
//	PUT  /api/v1/thermal/hosts/{host}/profile  — сохранить профиль на хосте
//	POST /api/v1/thermal/hosts/{host}/apply    — выставить обороты (duty 1..100)
//	POST /api/v1/thermal/hosts/{host}/restore  — вернуть автоматику (fail-safe)
//
// ТОКЕН. Управление в агенте защищено AGENT_THERMAL_TOKEN; балансер передаёт его
// из LB_THERMAL_AGENT_TOKEN. Не задан — управление честно помечено locked.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// thermalAgentToken — токен управления обдувом на агентах.
func thermalAgentToken() string { return strings.TrimSpace(os.Getenv("LB_THERMAL_AGENT_TOKEN")) }

// thermalAgentCall — HTTP-вызов агента хоста (точка подмены для тестов).
var thermalAgentCall = func(ctx context.Context, host string, port int, method, path string, body []byte) (int, []byte, error) {
	url := "http://" + host + ":" + strconv.Itoa(port) + path
	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := thermalAgentToken(); tok != "" {
		req.Header.Set("X-Agent-Token", tok)
	}
	resp, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, out, nil
}

// thermalHostGroup — бэкенды одного хоста.
type thermalHostGroup struct {
	Host      string          `json:"host"`
	Backends  []types.Backend `json:"backends"`
	AgentPort int             `json:"agentPort"`
	HasAgent  bool            `json:"hasAgent"`
}

// groupThermalHostsR774p — чистая группировка бэкендов по адресу хоста.
func groupThermalHostsR774p(backends []types.Backend) []thermalHostGroup {
	byHost := map[string]*thermalHostGroup{}
	for _, b := range backends {
		host := strings.TrimSpace(b.Host)
		if host == "" {
			continue
		}
		g, ok := byHost[host]
		if !ok {
			g = &thermalHostGroup{Host: host}
			byHost[host] = g
		}
		g.Backends = append(g.Backends, b)
		if b.HasAgent && b.AgentPort > 0 && !g.HasAgent {
			g.HasAgent = true
			g.AgentPort = b.AgentPort
		}
	}
	out := make([]thermalHostGroup, 0, len(byHost))
	for _, g := range byHost {
		sort.Slice(g.Backends, func(i, j int) bool { return g.Backends[i].ID < g.Backends[j].ID })
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out
}

// thermalHostGroupsR774p — точка подмены (тесты подкладывают свои группы).
var thermalHostGroupsR774p = func(s *Server) []thermalHostGroup {
	if s == nil || s.proxy == nil {
		return nil
	}
	return groupThermalHostsR774p(s.proxy.GetAllBackends())
}

// handleThermalHostsR774p — GET /api/v1/thermal/hosts.
func (s *Server) handleThermalHostsR774p(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	groups := thermalHostGroupsR774p(s)
	out := make([]map[string]interface{}, 0, len(groups))
	for _, g := range groups {
		entry := map[string]interface{}{
			"host":      g.Host,
			"backends":  g.Backends,
			"hasAgent":  g.HasAgent,
			"agentPort": g.AgentPort,
		}
		if g.HasAgent {
			ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
			code, body, err := thermalAgentCall(ctx, g.Host, g.AgentPort, http.MethodGet, "/api/thermal/status", nil)
			cancel()
			switch {
			case err != nil:
				entry["agentError"] = err.Error()
			case code == http.StatusOK && json.Valid(body):
				entry["thermal"] = json.RawMessage(body)
			default:
				entry["agentError"] = "agent returned HTTP " + strconv.Itoa(code)
			}
		}
		out = append(out, entry)
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"hosts":         out,
		"controlLocked": thermalAgentToken() == "",
		"hint":          "обдув принадлежит ХОСТУ: на одной машине могут жить несколько воркеров, вентиляторы у них общие",
	})
}

// handleThermalHostActionR774p — /api/v1/thermal/hosts/{host}/{profile|apply|restore}.
func (s *Server) handleThermalHostActionR774p(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/thermal/hosts/")
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "host and action are required"})
		return
	}
	host, action := parts[0], parts[1]
	var group *thermalHostGroup
	for _, g := range thermalHostGroupsR774p(s) {
		if g.Host == host {
			gg := g
			group = &gg
			break
		}
	}
	if group == nil {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "host not found", "host": host})
		return
	}
	if !group.HasAgent || group.AgentPort <= 0 {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "host has no agent: fan control is unavailable",
			"host":  host,
		})
		return
	}
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(io.LimitReader(r.Body, 1<<16))
	}
	method, path := r.Method, ""
	switch action {
	case "profile":
		path = "/api/thermal/profile"
		if method != http.MethodGet && method != http.MethodPut && method != http.MethodPost {
			s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
	case "apply":
		path, method = "/api/thermal/apply", http.MethodPost
	case "restore":
		path, method = "/api/thermal/restore", http.MethodPost
	default:
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown action", "action": action})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	code, out, err := thermalAgentCall(ctx, group.Host, group.AgentPort, method, path, body)
	if err != nil {
		s.writeJSON(w, http.StatusBadGateway, map[string]string{"error": "agent unreachable: " + err.Error(), "host": host})
		return
	}
	if code == 0 {
		code = http.StatusBadGateway
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(out)
}
