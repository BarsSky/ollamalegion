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

// thermalWorkerCall — вызов thermal-ручек cppworker хоста (админ-токен воркера).
var thermalWorkerCall = func(ctx context.Context, backendID, host string, port int, token, method, path string, body []byte) (int, []byte, error) {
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
	// Один и тот же токен стека: cppworker закрывает load/unload и thermal
	// одинаковым authMiddleware.
	req.Header.Set("X-API-Token", strings.TrimSpace(token))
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
	Host          string          `json:"host"`
	HostLabel     string          `json:"hostLabel"`
	CppWorkerID   string          `json:"cppWorkerId,omitempty"`
	CppWorkerHost string          `json:"cppWorkerHost,omitempty"`
	CppWorkerPort int             `json:"cppWorkerPort,omitempty"`
	Backends      []types.Backend `json:"backends"`
	AgentPort     int             `json:"agentPort"`
	HasAgent      bool            `json:"hasAgent"`
}

// thermalWorkerTargetHost — адрес cppworker для thermal-вызова.
//
// HostLabel — только подпись группы (самый короткий адрес воркера, например
// imageworker на общей GPU-машине). Ходить по ней к cppworker нельзя: это может
// быть соседний сервис без cppworker-порта. Фактический адрес исполнителя —
// Host выбранного llama_cpp-бэкенда (CppWorkerHost).
func thermalWorkerTargetHost(g thermalHostGroup) string {
	if h := strings.TrimSpace(g.CppWorkerHost); h != "" {
		return h
	}
	if h := strings.TrimSpace(g.HostLabel); h != "" {
		return h
	}
	return strings.TrimSpace(g.Host)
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
		// R775b: исполнитель обдува — cppworker этого хоста (он есть на любом
		// GPU-хосте и уже принимает админ-токен). Берём первый llama_cpp.
		if g.CppWorkerPort == 0 && strings.EqualFold(string(b.Type), "llama_cpp") && b.CppWorkerPort > 0 {
			g.CppWorkerID = b.ID
			g.CppWorkerHost = strings.TrimSpace(b.Host)
			g.CppWorkerPort = b.CppWorkerPort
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

// groupThermalHostsPhysicalR775 — группировка по ФИЗИЧЕСКОМУ хосту.
//
// ЗАЧЕМ. `Backend.Host` — сетевой адрес воркера, а в Docker это имя контейнера:
// cppworker-gpu-bundled-agent и imageworker на ОДНОЙ машине регистрируются
// разными строками, и карточки не объединялись, хотя вентиляторы у них общие.
// Физическую идентичность дают метрики: GPU UUID (одна карта — один UUID у всех
// процессов хоста). Бэкенды, у которых пересекаются UUID, объединяются
// (union-find — на многокарточной машине цепочка общих UUID сводит их вместе).
// Если метрик нет — fallback на Host, как раньше: лучше отдельная карточка, чем
// «объединили разные машины».
func groupThermalHostsPhysicalR775(backends []types.Backend, metrics []types.BackendMetrics) []thermalHostGroup {
	uuids := make(map[string][]string, len(metrics))
	for _, m := range metrics {
		if len(m.GPU.UUIDs) > 0 {
			uuids[m.ID] = append([]string(nil), m.GPU.UUIDs...)
		}
	}
	parent := make([]int, len(backends))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra != rb {
			parent[rb] = ra
		}
	}
	byUUID := map[string]int{}
	for i, b := range backends {
		for _, uuid := range uuids[b.ID] {
			if j, ok := byUUID[uuid]; ok {
				union(i, j)
			} else {
				byUUID[uuid] = i
			}
		}
	}
	// Fallback: одинаковый Host — тоже объединяем. Для контейнеров на одной машине
	// это не сработает (разные имена), но без метрик другого признака нет, а
	// «объединить по адресу» честнее, чем показать две карточки одного Host.
	byHost := map[string]int{}
	for i, b := range backends {
		h := strings.TrimSpace(b.Host)
		if h == "" {
			continue
		}
		if j, ok := byHost[h]; ok {
			union(i, j)
		} else {
			byHost[h] = i
		}
	}
	groups := map[int]*thermalHostGroup{}
	labels := map[int]string{}
	for i, b := range backends {
		if strings.TrimSpace(b.Host) == "" {
			continue
		}
		root := find(i)
		g, ok := groups[root]
		if !ok {
			key := "host:" + strings.TrimSpace(b.Host)
			label := strings.TrimSpace(b.Host)
			if ids := uuids[b.ID]; len(ids) > 0 {
				sort.Strings(ids)
				key = "gpu:" + ids[0]
				// Подпись — самый короткий адрес среди узлов группы (обычно имя машины),
				// UUID остаётся машинным ключом.
				label = ""
			}
			g = &thermalHostGroup{Host: key}
			groups[root] = g
			labels[root] = label
		}
		g.Backends = append(g.Backends, b)
		if b.HasAgent && b.AgentPort > 0 && !g.HasAgent {
			g.HasAgent = true
			g.AgentPort = b.AgentPort
		}
		// R775b: исполнитель обдува — cppworker этого хоста (он есть на любом
		// GPU-хосте и уже принимает админ-токен). Берём первый llama_cpp.
		if g.CppWorkerPort == 0 && strings.EqualFold(string(b.Type), "llama_cpp") && b.CppWorkerPort > 0 {
			g.CppWorkerID = b.ID
			g.CppWorkerHost = strings.TrimSpace(b.Host)
			g.CppWorkerPort = b.CppWorkerPort
		}
		if labels[root] == "" || len(strings.TrimSpace(b.Host)) < len(labels[root]) {
			labels[root] = strings.TrimSpace(b.Host)
		}
	}
	out := make([]thermalHostGroup, 0, len(groups))
	for root, g := range groups {
		sort.Slice(g.Backends, func(i, j int) bool { return g.Backends[i].ID < g.Backends[j].ID })
		g.HostLabel = labels[root]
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
	backends := s.proxy.GetAllBackends()
	var metrics []types.BackendMetrics
	if st := s.proxy.GetClusterState(); st != nil {
		metrics = st.Backends
	}
	return groupThermalHostsPhysicalR775(backends, metrics)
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
			"host":          g.Host,
			"hostLabel":     g.HostLabel,
			"backends":      g.Backends,
			"hasAgent":      g.HasAgent,
			"agentPort":     g.AgentPort,
			"cppWorkerPort": g.CppWorkerPort,
			"cppWorkerId":   g.CppWorkerID,
			"cppWorkerHost": g.CppWorkerHost,
		}
		// R775b: статус берём у cppworker (основной путь), агент — резерв.
		switch {
		case g.CppWorkerPort > 0:
			ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
			code, body, err := thermalWorkerCall(ctx, g.CppWorkerID, thermalWorkerTargetHost(g), g.CppWorkerPort, s.cppWorkerAPIToken(g.CppWorkerID), http.MethodGet, "/api/v1/cppworker/thermal/status", nil)
			cancel()
			switch {
			case err != nil:
				entry["agentError"] = err.Error()
			case code == http.StatusOK && json.Valid(body):
				entry["thermal"] = json.RawMessage(body)
			default:
				entry["agentError"] = "cppworker returned HTTP " + strconv.Itoa(code)
			}
		case g.HasAgent:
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
	if group.CppWorkerPort <= 0 && (!group.HasAgent || group.AgentPort <= 0) {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "host has neither cppworker nor agent: fan control is unavailable",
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
		if group.CppWorkerPort > 0 {
			path = "/api/v1/cppworker/thermal/profile"
		}
		if method != http.MethodGet && method != http.MethodPut && method != http.MethodPost {
			s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
	case "apply":
		path, method = "/api/thermal/apply", http.MethodPost
		if group.CppWorkerPort > 0 {
			path = "/api/v1/cppworker/thermal/apply"
		}
	case "restore":
		path, method = "/api/thermal/restore", http.MethodPost
		if group.CppWorkerPort > 0 {
			path = "/api/v1/cppworker/thermal/restore"
		}
	default:
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown action", "action": action})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	var code int
	var out []byte
	var err error
	targetHost := group.Host
	targetPort := group.AgentPort
	usingWorker := group.CppWorkerPort > 0
	if usingWorker {
		targetHost = thermalWorkerTargetHost(*group)
		targetPort = group.CppWorkerPort
		code, out, err = thermalWorkerCall(ctx, group.CppWorkerID, targetHost, targetPort, s.cppWorkerAPIToken(group.CppWorkerID), method, path, body)
	} else {
		code, out, err = thermalAgentCall(ctx, targetHost, targetPort, method, path, body)
	}
	if err != nil {
		targetKind := "agent"
		if usingWorker {
			targetKind = "cppworker"
		}
		s.writeJSON(w, http.StatusBadGateway, map[string]string{
			"error": targetKind + " unreachable: " + err.Error(),
			"host":  host,
			"target": targetHost + ":" + strconv.Itoa(targetPort),
		})
		return
	}
	if code == 0 {
		code = http.StatusBadGateway
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(out)
}
