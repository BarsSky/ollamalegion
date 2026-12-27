package balancer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// rpc_layout_guard.go — R118.2 (2026-10-14): раскладка слоёв не должна ронять
// загрузку модели, если узел-донор недоступен.
//
// ЖИВОЙ ДЕФЕКТ. Раскладка задаётся конфигом cppworker'а главного (`rpcEnabled` +
// список адресов rpc-server'ов) и живёт там, пока её не сменят. Если донор
// выключили/перезапустили/у него упал rpc-server, cppworker главного всё равно
// идёт по сети за слоями:
//
//	ggml-rpc.cpp:345: Remote RPC server crashed or returned malformed response
//	SIGABRT
//
// То есть загрузка модели (и, что важнее, сам процесс cppworker) падает из-за
// недоступного узла — вместо того чтобы просто загрузиться локально. Оператор
// видел «модель не загрузилась» без внятной причины.
//
// ЧТО ДЕЛАЕТ ГАРД. Перед применением раскладки (и перед каждой загрузкой) он
// проверяет TCP-доступность узлов и приводит конфиг главного к ФАКТИЧЕСКИ живому
// набору:
//
//	все узлы живы        → rpcEnabled=true, полный список (как просил оператор)
//	часть узлов умерла   → rpcEnabled=true, только живые + WARN с причиной
//	все узлы умерли      → rpcEnabled=false, грузим ЛОКАЛЬНО + WARN с причиной
//
// Когда узел возвращается, следующий проход (раз в 15 c, см.
// reapplyBackendRolesOnce) сам возвращает полный список — оператору не нужно
// ничего перенастраивать. Лишних записей в конфиг cppworker'а нет: конфиг
// отправляется только когда фактическое состояние отличается от последнего
// применённого (cppworker сохраняет его на диск, см. handlers_config.go).

// rpcNodeDialTimeout — сколько ждём ответа TCP от узла раскладки при проверке.
// Значение маленькое осознанно: это горячий путь загрузки модели, а «занятый»
// rpc-server отвечает на connect мгновенно (он слушает порт).
const rpcNodeDialTimeout = 700 * time.Millisecond

// RPCNodeReachable — доступен ли rpc-server узла (TCP connect).
//
// Проверяем именно TCP, а не HTTP: rpc-server говорит по собственному
// бинарному протоколу ggml-rpc, HTTP-пробы к нему неприменимы.
func RPCNodeReachable(addr string, timeout time.Duration) bool {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return false
	}
	if timeout <= 0 {
		timeout = rpcNodeDialTimeout
	}
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return false
	}
	// R862: RST-закрытие (SO_LINGER=0). rpc-server обслуживает одно соединение
	// за раз и, пока модель держит сессию, не вызывает accept — запись от
	// обычного close() осталась бы в его очереди (backlog = 1) навсегда, и
	// следующие пробы висели бы до таймаута (живой узел выглядел мёртвым).
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
	_ = conn.Close()
	return true
}

// RPCLayoutStatus — состояние раскладки глазами оператора (для API/WebUI).
type RPCLayoutStatus struct {
	// Degraded — раскладка работает не в том составе, который задал оператор.
	Degraded bool `json:"degraded"`
	// Reason — человекочитаемая причина (пусто, если всё в порядке).
	Reason string `json:"reason,omitempty"`
	// Enabled — раскладка включена у главного ПРЯМО СЕЙЧАС.
	Enabled bool `json:"enabled"`
	// Servers — фактически применённый список узлов.
	Servers []string `json:"servers,omitempty"`
}

// LayoutGuardStatus — последнее применённое состояние раскладки (без похода в сеть).
func (p *Proxy) LayoutGuardStatus(backendID string) RPCLayoutStatus {
	if p == nil || backendID == "" {
		return RPCLayoutStatus{}
	}
	p.mu.RLock()
	reason := ""
	if p.rpcLayoutReason != nil {
		reason = p.rpcLayoutReason[backendID]
	}
	p.mu.RUnlock()
	st := RPCLayoutStatus{Degraded: reason != "", Reason: reason}
	if enabled, servers, known := p.cppworkerRPCLayout(backendID); known {
		st.Enabled = enabled
		st.Servers = servers
	}
	return st
}

// rpcNodePort — порт rpc-server'а узла раскладки (LB_RPC_NODE_PORT, по умолчанию
// 50052 — тот же, что использует api-слой при сборке списка доноров).
func (p *Proxy) rpcNodePort() int {
	if v := strings.TrimSpace(os.Getenv("LB_RPC_NODE_PORT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return 50052
}

// layoutDonorServers — адреса узлов раскладки из ролей бэкендов (host:port).
//
// R862: это ПРЕЖНИЙ путь «все доноры всем мастерам». Он остаётся для тумблера
// оператора RPC=on (там явного адресата нет по смыслу: оператор просит
// раскладку как таковую) и как источник для мастера без явной связки.
// Состав по конкретному мастеру считает layoutDonorServersForR862.
func (p *Proxy) layoutDonorServers() []string {
	var out []string
	for _, b := range p.GetAllBackends() {
		if backendDisabledGloballyBackend(b) {
			continue
		}
		if strings.TrimSpace(b.Role) != types.BackendRoleDonor {
			continue
		}
		if addr := p.donorServerAddrR862(&b); addr != "" {
			out = append(out, addr)
		}
	}
	sort.Strings(out)
	return out
}

// reportedRPCNodeAddr — адрес узла, который СООБЩИЛ сам воркер (если сообщил).
//
// R171: у внешнего узла адрес задаёт оператор (CPPWORKER_RPC_EXTERNAL_ADDR), и он
// может не совпадать с host:rpcNodePort. Правда о том, куда стучаться, — в отчёте
// воркера (rpc_server.addr), и она главнее догадки балансера.
func (p *Proxy) reportedRPCNodeAddr(backendID string) string {
	if p == nil || p.metricsMgr == nil || backendID == "" {
		return ""
	}
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()
	if lm := p.metricsMgr.llamaMetrics[backendID]; lm != nil && lm.RPCNode != nil {
		if addr := strings.TrimSpace(lm.RPCNode.Addr); addr != "" && !strings.HasPrefix(addr, "0.0.0.0") {
			return addr
		}
	}
	return ""
}

// reportedRPCNodePort — порт узла из отчёта воркера (0 = не сообщён).
func (p *Proxy) reportedRPCNodePort(backendID string) int {
	if p == nil || p.metricsMgr == nil || backendID == "" {
		return 0
	}
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()
	if lm := p.metricsMgr.llamaMetrics[backendID]; lm != nil && lm.RPCNode != nil {
		return lm.RPCNode.Port
	}
	return 0
}

// rpcNodeAddrResolved — адрес узла раскладки ЭТОГО бэкенда с проверкой, что он
// реально отвечает, и признаком источника (R350).
//
// ЖИВОЙ ДЕФЕКТ (2026-10-31, двухузловой стенд). Донор переехал: запись бэкенда
// исправлена (`host: 100.64.0.7`), но САМ воркер донора продолжал сообщать
// `rpc_server.addr = 192.168.13.34:50052` (внешний адрес задан
// CPPWORKER_RPC_EXTERNAL_ADDR). По R171 отчёт воркера главнее догадки балансера,
// поэтому мастер получал МЁРТВЫЙ адрес, guard писал «раскладка работает не в
// полном составе», и загрузка шла локально (42/42 на CUDA0) при rpc_enabled=true.
// Снаружи это выглядело как «донор доступен, а раскладка не поднимается».
//
// ПРАВИЛО. Сообщённый адрес по-прежнему приоритетен (только он знает про
// нестандартный порт внешнего узла), но если он НЕ отвечает, а host:port записи
// бэкенда отвечает — берём host:port. Молча не подменяем: расхождение пишется в
// лог, иначе оператор не узнает, что воркер донора врёт про свой адрес.
//
// Возвращает addr ("" = адреса нет) и source: "reported" | "host" |
// "reported_dead_host_ok".
func (p *Proxy) rpcNodeAddrResolved(b *types.Backend, timeout time.Duration) (addr, source string) {
	if p == nil || b == nil {
		return "", ""
	}
	host := strings.TrimSpace(b.Host)
	hostAddr := ""
	if host != "" {
		hostAddr = fmt.Sprintf("%s:%d", host, p.rpcNodePort())
	}
	reported := p.reportedRPCNodeAddr(b.ID)

	switch {
	case reported == "" && hostAddr == "":
		return "", ""
	case reported == "":
		return hostAddr, "host"
	case hostAddr == "" || reported == hostAddr:
		return reported, "reported"
	}

	// R349: пробы — через короткий кэш, иначе один проход guard'а делает несколько
	// TCP-подключений к донору (и это видно в логе rpc-server как шум).
	probe := p.rpcProbeCached
	if probe(reported, timeout) {
		return reported, "reported"
	}
	if probe(hostAddr, timeout) {
		logger.Get().Warnw(i18n.T("balancer.rpc_layout_node.reported_addr_dead_using_host"),
			"backend", b.ID, "reported", reported, "used", hostAddr)
		return hostAddr, "reported_dead_host_ok"
	}
	// Ни тот, ни другой не отвечает: остаёмся на сообщённом адресе (его нельзя
	// молча терять — именно он называет внешний порт), пусть guard деградирует.
	return reported, "reported"
}

// cppworkerRPCLayout — что cppworker главного сообщает о раскладке (метрики
// поллера: /api/models → rpc_enabled + rpc_servers_active).
// known=false, если поллер ещё не собрал эти поля.
func (p *Proxy) cppworkerRPCLayout(backendID string) (enabled bool, servers []string, known bool) {
	if p == nil || p.metricsMgr == nil {
		return false, nil, false
	}
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()
	lm := p.metricsMgr.llamaMetrics[backendID]
	if lm == nil {
		return false, nil, false
	}
	servers = append([]string(nil), lm.RPCServersActive...)
	sort.Strings(servers)
	return lm.RPCEnabled, servers, true
}

// pushRPCLayoutConfig — отправить cppworker'у состав раскладки.
//
// Токен берём из записи бэкенда (cppworker запомнил его при саморегистрации):
// без него защищённый /config/update ответит 401.
func pushRPCLayoutConfig(b *types.Backend, enabled bool, servers []string) error {
	if b == nil {
		return fmt.Errorf("backend is nil")
	}
	if b.CppWorkerPort <= 0 {
		return fmt.Errorf(i18n.T("balancer.rpc_layout.unknown_port"), b.ID)
	}
	if servers == nil {
		servers = []string{}
	}
	body, err := json.Marshal(map[string]interface{}{
		"rpcEnabled": enabled,
		"rpcServers": servers,
		// R304 (2026-10-30): роль едет и с приказом о раскладке, а не только с
		// приказом о собственном узле.
		//
		// ЗАЧЕМ. У главного приказа «подними свой узел» не бывает (узел ему не
		// нужен), поэтому роль main до воркера не доезжала вовсе: в его
		// /api/models стояло `role: ""`, то есть «неизвестно». Для запрета копий
		// это безвредно, но пометка в бэкенде — часть требования оператора, и
		// «неизвестно» на главном узле читается как «роль потерялась».
		"backendRole": strings.TrimSpace(b.Role),
	})
	if err != nil {
		return err
	}
	url := fmt.Sprintf("http://%s:%d/api/v1/cppworker/config/update", b.Host, b.CppWorkerPort)
	req, err := http.NewRequest(http.MethodPut, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if b.CppWorkerApiToken != "" {
		req.Header.Set("X-API-Token", b.CppWorkerApiToken)
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("cppworker %s: %w", b.ID, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("cppworker %s: status %d", b.ID, resp.StatusCode)
	}
	return nil
}

// EnsureRPCLayout — привести раскладку бэкенда к фактически живому составу узлов.
//
// Возвращает degraded=true и причину, если раскладка работает не в полном
// составе (или выключена из-за недоступности узлов). Вызывается:
//   - при применении ролей (applyBackendRoles) и раз в 15 c (reapplyBackendRolesOnce);
//   - ПЕРЕД загрузкой модели на главном (executeLlamaCppLoad / auto-load) — чтобы
//     узел, умерший между тиками, не уронил загрузку.
func (p *Proxy) EnsureRPCLayout(backendID string) (degraded bool, reason string) {
	if p == nil || backendID == "" {
		return false, ""
	}
	b := p.GetBackend(backendID)
	if b == nil {
		return false, ""
	}

	role := strings.TrimSpace(b.Role)
	// R870 (2026-12-11): показать ФАКТ раскладки, а не только «конфиг отправлен».
	//
	// Живой архив diag-a1af3c1e: на A10-126 модель загрузилась всеми 65 слоями на
	// CUDA0 (`deviceLayers: CUDA0 0..64`), а на мастер-узле горел «зелёный маркер
	// раскладки на донора» — маркер означал лишь то, что конфиг отправлен. Числа
	// слоёв по устройствам не писали ни балансер, ни воркер. Теперь при смене
	// факта пишем строку «раскладка фактическая: локально N, на доноре M», а при
	// включённой раскладке и нуле на доноре — предупреждение.
	p.noteLayoutActualR870(backendID)
	// R229 (2026-10-22): решение оператора (WebUI-тумблер «RPC» + «Применить»)
	// важнее роли. Живой дефект: выключенная оператором раскладка возвращалась
	// ролью главного через ~15 с (и перед каждой загрузкой), то есть тумблер
	// молча перезаписывался балансером.
	//
	// Семантика:
	//   auto (nil)  — как раньше, состав берётся из ролей;
	//   on (true)   — включить на донорах, которых видит балансер (доступность
	//                 всё равно проверяется ниже: мёртвый адрес в загрузку отдавать
	//                 нельзя — llama.cpp падает SIGABRT);
	//   off (false) — раскладка выключена, узлы не нужны; это НЕ деградация.
	var wanted []string
	if b.RPCEnabledOverride != nil {
		if *b.RPCEnabledOverride {
			wanted = p.layoutDonorServers()
		} else {
			wanted = nil
		}
	} else {
		switch role {
		case types.BackendRoleMain:
			// R862: состав берётся по ЯВНОЙ связке мастера (если она задана),
			// иначе — прежний вывод из ролей. См. rpc_bindings.go, правила 1-3.
			wanted = p.layoutDonorServersForR862(backendID)
		case types.BackendRoleDonor:
			// Донор — источник слоёв, а не потребитель: свою раскладку он не держит.
			// Если она у него осталась с прежней роли (живой случай: узел был главным,
			// потом стал донором) — гасим.
			wanted = nil
		default:
			// Самодостаточный режим (роль не задана или standalone): раскладки нет.
			wanted = nil
		}
	}

	// R315 (2026-10-30): бэкенду, о котором достоверно известно, что он не в сети,
	// приказ не отправляем вовсе.
	//
	// ЖИВОЙ ФАКТ (стенд, донор выключен): балансер каждые 5 минут (окно
	// ограничителя R299) писал «EnsureRPCLayout: не удалось применить раскладку»
	// и каждый раз ждал сетевой таймаут. Смысла в попытке нет: статус бэкенда
	// уже говорит «не в сети», а сам приказ — это PUT на его же адрес.
	//
	// ВАЖНО: пропускаем ТОЛЬКО когда недоступен сам адресат приказа. Главному
	// (healthy) приказ отправляется всегда, даже если все доноры мертвы: он
	// обязан узнать, что раскладка выключена. Отметка подавления сбрасывается на
	// каждом успешном применении, поэтому возвращение узла снова видно в логе.
	if p.layoutPushHopelessR315(b) {
		key := backendID + "|" + string(b.Status)
		if ok, dropped := layoutSkipLogR315.allow(key); ok {
			logger.Get().Infow("EnsureRPCLayout: приказ не отправляется — бэкенд не в сети",
				"backend", backendID, "role", role, "status", b.Status,
				"suppressed_before", dropped)
		}
		p.setLayoutReason(backendID, i18n.T("balancer.rpc_layout.backend_offline"))
		return true, i18n.T("balancer.rpc_layout.backend_offline")
	}

	// R349 (2026-10-31): тот же короткий кэш проб, что и у решения о приказе.
	// Иначе проход дёргает каждый узел по нескольку раз (см. rpc_probe_cache.go).
	// ВАЖНО: гейт перед генерацией (checkRPCNodesForInference) кэш НЕ использует —
	// там нужна правда сейчас, и это закреплено тестом-сторожем.
	alive, dead := probeRPCNodes(p.rpcProbeCachedFn(), wanted)
	// R885: занятый донор не принимает TCP-пробу (rpc-server держит одно
	// соединение), но факт device_layers доказывает, что он исполняет слои.
	// Без этой поправки гард сразу после успешной загрузки гасил rpcEnabled, и
	// следующая загрузка шла локально (живой дефект 31/64).
	actualDonorLayers := p.activeDonorLayersR885(backendID)
	busyDonors := busyDonorsFromActualR885(wanted, actualDonorLayers, alive)
	if len(busyDonors) > 0 {
		alive = append(alive, busyDonors...)
		dead = withoutServers(dead, busyDonors)
		if changedR813("layout_busy_alive:"+backendID, busyDonorFingerprintR885(busyDonors, actualDonorLayers)) {
			logger.Get().Infow("R885: донор не отвечает на TCP-пробу, но исполняет слои — раскладка остаётся включённой",
				"backend", backendID, "busy_servers", busyDonors,
				"layers", busyDonorFingerprintR885(busyDonors, actualDonorLayers),
				"note", "занятый rpc-server обслуживает одно соединение и не принимает пробу; "+
					"факт слоёв device_layers главнее пробы")
		}
	}
	// R900: TCP-порт ещё не означает готовый rpc-server. Если воркер уже
	// отчитался running/listening=false, донор не должен считаться применённым.
	busySet := make(map[string]bool, len(busyDonors))
	for _, s := range busyDonors {
		busySet[s] = true
	}
	if ready, notReady := p.filterReadyDonorsR900(alive, busySet); len(notReady) > 0 {
		alive = ready
		dead = append(dead, notReady...)
		sort.Strings(dead)
	}
	if len(wanted) > 0 && len(alive) == 0 {
		reason = i18n.T("balancer.rpc_layout.nodes_unreachable",
			strings.Join(dead, ", "))
	} else if len(dead) > 0 {
		reason = i18n.T("balancer.rpc_layout.nodes_partial",
			strings.Join(dead, ", "), strings.Join(alive, ", "))
	}

	enabled := len(alive) > 0
	sort.Strings(alive)
	key := layoutKey(enabled, alive)

	p.mu.Lock()
	if p.rpcLayoutApplied == nil {
		p.rpcLayoutApplied = map[string]string{}
	}
	if p.rpcLayoutReason == nil {
		p.rpcLayoutReason = map[string]string{}
	}
	lastKey := p.rpcLayoutApplied[backendID]
	p.mu.Unlock()

	// Уже применено и cppworker это подтверждает — не трогаем (конфиг cppworker
	// сохраняется на диск, лишние записи не нужны).
	if lastKey == key {
		if repEnabled, repServers, known := p.cppworkerRPCLayout(backendID); !known || layoutKey(repEnabled, repServers) == key {
			p.setLayoutReason(backendID, reason)
			return reason != "", reason
		}
	}

	// R870 (2026-12-11): смену раскладки НЕ отправляем, пока на узле грузится
	// модель.
	//
	// ЖИВОЙ ДЕФЕКТ (архив diag-a1af3c1e, стенд 2). Загрузка стартовала с
	// раскладкой, гард через 15 с отправил rpcEnabled=false (адрес донора на миг
	// выпал из живого состава), и контекст не создался:
	//	08:24:31 RPC-раскладка передана в мост servers=[192.168.151.103:50052]
	//	08:24:46 RPC-режим изменён через API rpc_enabled=false servers=null
	//	08:25:02 ERROR background load failed … failed to create context
	//	08:25:14 RPC-режим изменён через API rpc_enabled=true servers=[...]
	// Дальше цикл повторился (09:03:15→09:03:36, 09:04:20→09:04:30), модель не
	// легла ни локально, ни на донора. Смена состава посреди загрузки — это
	// смена правил на ходу: llama.cpp уже строит контекст по старому составу.
	// Откладываем ровно до конца загрузки (гард ходит раз в 15 с) с пределом
	// rpcLayoutFreezeMaxR870, чтобы зависшая загрузка не заморозила раскладку
	// навсегда.
	if p.layoutChangeDeferredR870(backendID, b, lastKey, key) {
		return false, ""
	}

	if err := pushRPCLayoutConfig(b, enabled, alive); err != nil {
		// R299 (2026-10-29): не спамить одним и тем же предупреждением каждые 20 с.
		//
		// Живой факт (стенд 793db393): недостижимый донор давал эту строку на
		// КАЖДОМ тике гарда (20 с) — лог перестал читаться. Первое сообщение
		// проходит всегда; подавленные считаются, чтобы в следующем было видно,
		// сколько их было; успешное применение снимает отметку, чтобы повторный
		// сбой после восстановления снова был виден оператору.
		if ok, dropped := layoutFailLogR299.allow(backendID); ok {
			logger.Get().Warnw(i18n.T("balancer.rpc_layout.apply_failed_warn"),
				"backend", backendID, "role", role, "enabled", enabled,
				"servers", alive, "error", err,
				"suppressed_since_last", dropped,
				"suppress_window_sec", int(layoutFailLogR299.every.Seconds()))
		}
		return true, i18n.T("balancer.rpc_layout.not_applied", err)
	}

	// Применение удалось — снимаем отметку подавления: следующий сбой должен
	// быть напечатан сразу, а не ждать истечения окна.
	layoutFailLogR299.reset(backendID)

	p.mu.Lock()
	p.rpcLayoutApplied[backendID] = key
	p.mu.Unlock()
	p.setLayoutReason(backendID, reason)

	if reason != "" {
		logger.Get().Warnw(i18n.T("balancer.rpc_layout.degraded_warn"),
			"backend", backendID, "role", role,
			"enabled", enabled, "servers", alive, "reason", reason)
	} else if enabled {
		logger.Get().Infow(i18n.T("balancer.rpc_layout.applied_info"),
			"backend", backendID, "servers", alive)
	} else {
		logger.Get().Infow(i18n.T("balancer.rpc_layout.disabled_info"),
			"backend", backendID)
	}
	return reason != "", reason
}

// setLayoutReason — запомнить/сбросить причину деградации для API и WebUI.
func (p *Proxy) setLayoutReason(backendID, reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.rpcLayoutReason == nil {
		p.rpcLayoutReason = map[string]string{}
	}
	if reason == "" {
		delete(p.rpcLayoutReason, backendID)
		return
	}
	p.rpcLayoutReason[backendID] = reason
}

// rpcLayoutFreezeMaxR870 — предел заморозки смены раскладки на время загрузки.
//
// Зачем предел. Зависшая загрузка (эмуляция, мёртвый узел, долгий диск) не должна
// оставлять раскладку в прежнем составе навсегда: поллер помечает загрузку
// устаревшей за 300 с, и после этого смена состава обязана пройти.
//
// R886 (2026-12-12): предел поднят с 5 до 30 минут. Живой стенд: донор отдаёт
// веса по каналу ~31 Мбит/с, полная загрузка 65/65 занимает больше 5 минут.
// Прежний предел срабатывал ПОСРЕДИ честной загрузки, гард отправлял
// rpcEnabled=false, и загрузка либо падала, либо теряла донора — следующий ход
// шёл локально (31/64). 30 минут покрывают медленный, но живой канал; зависшая
// загрузка всё равно снимается штатным таймаутом загрузки/статусом поллера.
const rpcLayoutFreezeMaxR870 = 30 * time.Minute

// rpcLayoutDeferredReasonR870 — текст причины для API/WebUI.
const rpcLayoutDeferredReasonR870 = "смена раскладки отложена: на узле грузится модель (R870)"

// R901: загруженная модель держит RPC-сессии донора; смена состава под ней
// гарантированно ломает inference и приводит к watchdog-unload.
const rpcLayoutDeferredLoadedReasonR901 = "смена раскладки отложена: на узле загружена модель (R901)"

// layoutActualFactsR870 — факт раскладки из метрик: что включено и сколько слоёв
// на локальных GPU, на узлах раскладки и на CPU.
//
// ok=false — метрик нет или ни одна модель не загружена: судить не о чем.
func layoutActualFactsR870(lm *types.LlamaCppMetrics) (enabled bool, servers []string, model string, local, remote, cpu int, ok bool) {
	if lm == nil {
		return false, nil, "", 0, 0, 0, false
	}
	enabled = lm.RPCEnabled
	servers = append([]string(nil), lm.RPCServersActive...)
	sort.Strings(servers)
	if len(lm.LoadedModels) == 0 {
		return enabled, servers, "", 0, 0, 0, false
	}
	for _, m := range lm.LoadedModels {
		model = m.Name
		for _, d := range m.DeviceLayersExact {
			switch {
			case strings.HasPrefix(strings.ToUpper(strings.TrimSpace(d.Device)), "RPC"):
				remote += d.Count
			case strings.EqualFold(strings.TrimSpace(d.Device), "CPU"):
				cpu += d.Count
			default:
				local += d.Count
			}
		}
	}
	return enabled, servers, model, local, remote, cpu, true
}

// noteLayoutActualR870 — написать в лог ФАКТ раскладки модели по устройствам.
//
// Отличается от строк «EnsureRPCLayout: раскладка применена»: те говорят, что
// конфиг ОТПРАВЛЕН, эта — сколько слоёв реально легло на донора. Пишется только
// при смене факта (иначе гард заспамил бы лог каждые 15 с).
func (p *Proxy) noteLayoutActualR870(backendID string) {
	if p == nil || p.metricsMgr == nil || backendID == "" {
		return
	}
	p.metricsMgr.mu.RLock()
	lm := p.metricsMgr.llamaMetrics[backendID]
	p.metricsMgr.mu.RUnlock()

	enabled, servers, modelName, local, remote, cpu, ok := layoutActualFactsR870(lm)
	if !ok {
		return
	}
	// R882 (2026-12-12): СКОЛЬКО СЛОЁВ ЛЁГ НА КАЖДОГО ДОНОРА.
	//
	// При двух и более узлах одного суммарного remote_layers мало: «29 на
	// донорах» может означать 29 на одном и 0 на втором. Считаем по факту
	// device_layers (Node у диапазона) и пишем в лог; при запрошенном узле с
	// нулём слоёв — WARN на этот узел, чтобы молчаливая деградация была видна.
	donorLayers, donorStr := donorLayerBreakdownR882(lm)
	fp := fmt.Sprintf("enabled=%t servers=%s model=%s local=%d remote=%d cpu=%d donors=%s",
		enabled, strings.Join(servers, ","), modelName, local, remote, cpu, donorStr)
	if !changedR813("layout_actual:"+backendID, fp) {
		return
	}
	if enabled && len(servers) > 0 {
		for _, srv := range servers {
			if donorLayersForServerR882(donorLayers, srv) == 0 {
				logger.Get().Warnw("R882: донор запрошен в раскладке, но слоёв ему не досталось",
					"backend", backendID, "model", modelName, "server", srv,
					"donor_layers", donorStr, "local_layers", local, "remote_layers", remote,
					"hint", "узел в списке есть, но ни один диапазон слоёв на него не указывает — "+
						"смотрите rpcNode/reachable на доноре и split")
			}
		}
	}
	switch {
	case enabled && len(servers) > 0 && remote == 0:
		// Ровно тот живой случай, из-за которого появилась эта строка: маркер
		// «раскладка применена» зелёный, а на доноре ноль слоёв.
		logger.Get().Warnw("раскладка включена, но слоёв на доноре 0 — модель полностью локальна (R870)",
			"backend", backendID, "model", modelName,
			"servers", servers, "local_layers", local, "remote_layers", remote,
			"cpu_layers", cpu,
			"note", "маркер «раскладка применена» означает отправленный конфиг, а не занятые слои донора")
	case remote > 0:
		logger.Get().Infow("раскладка фактическая: слои по устройствам (R870)",
			"backend", backendID, "model", modelName,
			"servers", servers, "local_layers", local, "remote_layers", remote,
			"cpu_layers", cpu, "donor_layers", donorStr)
	}
}

// probeBackendLoadingR870 — идёт ли на узле загрузка модели (живой /api/models).
//
// known=false — ответа нет или формат не разобрался: решение о заморозке в таком
// случае не принимаем (не блокируем раскладку из-за недоступной телеметрии).
func probeBackendLoadingR870(b *types.Backend) (loading bool, known bool) {
	if b == nil || strings.TrimSpace(b.Host) == "" || b.CppWorkerPort <= 0 {
		return false, false
	}
	url := fmt.Sprintf("http://%s:%d/api/models", b.Host, b.CppWorkerPort)
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return false, false
	}
	if b.CppWorkerApiToken != "" {
		req.Header.Set("X-API-Token", b.CppWorkerApiToken)
	}
	client := &http.Client{Timeout: 2500 * time.Millisecond}
	resp, err := client.Do(req)
	if err != nil {
		return false, false
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, false
	}
	var data struct {
		Models []struct {
			Name  string `json:"name"`
			State string `json:"state"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&data); err != nil {
		return false, false
	}
	for _, m := range data.Models {
		if strings.EqualFold(strings.TrimSpace(m.State), "loading") {
			return true, true
		}
	}
	return false, true
}

// backendLoadInProgressR870 — проверка через подменяемую в тестах пробу.
func (p *Proxy) backendLoadInProgressR870(b *types.Backend) (loading bool, known bool) {
	p.mu.RLock()
	probe := p.rpcLoadProbe
	p.mu.RUnlock()
	if probe == nil {
		probe = probeBackendLoadingR870
	}
	return probe(b)
}

// backendModelOccupancyR870 — R901: различает loading и loaded. Пока модель
// загружена, менять rpcServers нельзя: занятые rpc-server'ы доноров не
// принимают TCP-пробу, а llama.cpp держит старый набор устройств.
func (p *Proxy) backendModelOccupancyR870(b *types.Backend) (loading, loaded, known bool) {
	p.mu.RLock()
	probe := p.rpcOccupancyProbe
	legacy := p.rpcLoadProbe
	p.mu.RUnlock()
	if probe != nil {
		return probe(b)
	}
	if legacy != nil {
		// Тесты R870 подменяют только loading-пробу; сохраняем их контракт.
		loading, known = legacy(b)
		return loading, false, known
	}
	return probeBackendOccupancyR870(b)
}

// probeBackendOccupancyR870 — живое состояние моделей на узле.
func probeBackendOccupancyR870(b *types.Backend) (loading, loaded, known bool) {
	if b == nil || strings.TrimSpace(b.Host) == "" || b.CppWorkerPort <= 0 {
		return false, false, false
	}
	url := fmt.Sprintf("http://%s:%d/api/models", b.Host, b.CppWorkerPort)
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return false, false, false
	}
	if b.CppWorkerApiToken != "" {
		req.Header.Set("X-API-Token", b.CppWorkerApiToken)
	}
	client := &http.Client{Timeout: 2500 * time.Millisecond}
	resp, err := client.Do(req)
	if err != nil {
		return false, false, false
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, false, false
	}
	var data struct {
		Models []struct {
			Name  string `json:"name"`
			State string `json:"state"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&data); err != nil {
		return false, false, false
	}
	for _, m := range data.Models {
		switch strings.ToLower(strings.TrimSpace(m.State)) {
		case "loading":
			loading = true
		case "loaded":
			loaded = true
		}
	}
	return loading, loaded, true
}

// clearLayoutFreezeR870 — снять отметку заморозки (загрузка кончилась или предел
// вышел).
func (p *Proxy) clearLayoutFreezeR870(backendID string) {
	p.mu.Lock()
	delete(p.rpcLayoutFrozenSince, backendID)
	p.mu.Unlock()
}

// layoutChangeDeferredR870 — отложить смену состава раскладки на время загрузки.
//
// Возвращает true, если СЕЙЧАС менять нельзя и вызывающий обязан выйти, ничего не
// отправляя. Первое наблюдение загрузки запоминается (первая запись в лог — только
// на входе в заморозку, чтобы 15-секундный гард не спамил).
func (p *Proxy) layoutChangeDeferredR870(backendID string, b *types.Backend, lastKey, key string) bool {
	loading, loaded, known := p.backendModelOccupancyR870(b)
	if !known || (!loading && !loaded) {
		p.clearLayoutFreezeR870(backendID)
		return false
	}
	if loaded {
		// R901: loaded model owns its RPC servers. Do not apply a new layout
		// even after the loading freeze limit — only unload/drain releases it.
		p.setLayoutReason(backendID, rpcLayoutDeferredLoadedReasonR901)
		p.mu.Lock()
		if p.rpcLayoutFrozenSince == nil {
			p.rpcLayoutFrozenSince = map[string]time.Time{}
		}
		if _, frozen := p.rpcLayoutFrozenSince[backendID]; !frozen {
			p.rpcLayoutFrozenSince[backendID] = time.Now()
			p.mu.Unlock()
			logger.Get().Infow("EnsureRPCLayout: смена раскладки отложена — на узле загружена модель (R901)",
				"backend", backendID, "applied_key", lastKey, "wanted_key", key)
			return true
		}
		p.mu.Unlock()
		return true
	}
	p.mu.Lock()
	if p.rpcLayoutFrozenSince == nil {
		p.rpcLayoutFrozenSince = map[string]time.Time{}
	}
	since, frozen := p.rpcLayoutFrozenSince[backendID]
	if !frozen {
		since = time.Now()
		p.rpcLayoutFrozenSince[backendID] = since
	}
	p.mu.Unlock()

	frozenFor := time.Since(since)
	if frozenFor >= rpcLayoutFreezeMaxR870 {
		logger.Get().Warnw("EnsureRPCLayout: загрузка дольше предела заморозки — применяю смену раскладки принудительно (R870)",
			"backend", backendID, "frozen_ms", frozenFor.Milliseconds(),
			"limit_ms", rpcLayoutFreezeMaxR870.Milliseconds(),
			"applied_key", lastKey, "wanted_key", key)
		p.clearLayoutFreezeR870(backendID)
		return false
	}

	p.setLayoutReason(backendID, rpcLayoutDeferredReasonR870)
	if !frozen {
		logger.Get().Infow("EnsureRPCLayout: смена раскладки отложена — на узле грузится модель (R870)",
			"backend", backendID,
			"applied_key", lastKey, "wanted_key", key,
			"max_freeze_ms", rpcLayoutFreezeMaxR870.Milliseconds())
	}
	return true
}

// rpcProbeFunc — функция проверки узла (в тестах подменяется).
//
// R118.21 (2026-10-15): проба обёрнута в проверку «а что об узле знает сам
// балансер». TCP-проба даёт ЛОЖНОПОЛОЖИТЕЛЬНЫЙ результат на хосте с
// docker-proxy: прокси принимает соединение к опубликованному порту даже когда
// контейнер уже мёртв. Живой случай: узел 192.0.2.10 выключен, TCP «отвечала»,
// раскладка ушла на мёртвый узел, клиент получил 503, и лишь через ~9 c guard
// деградировал. При этом у балансера уже была правда: запись узла unhealthy и без
// агента (agent timeout). Теперь она учитывается ДО попытки загрузки.
func (p *Proxy) rpcProbeFunc() func(string, time.Duration) bool {
	p.mu.RLock()
	base := p.rpcProbe
	p.mu.RUnlock()
	if base == nil {
		base = RPCNodeReachable
	}
	return func(server string, timeout time.Duration) bool {
		if p.nodeMarkedUnavailable(server) {
			return false
		}
		return base(server, timeout)
	}
}

// nodeHostOf — host из "host:port" (порт не важен: узел опознаётся по машине).
func nodeHostOf(server string) string {
	server = strings.TrimSpace(server)
	if server == "" {
		return ""
	}
	if i := strings.LastIndex(server, ":"); i > 0 {
		return server[:i]
	}
	return server
}

// nodeMarkedUnavailable — знает ли балансер, что узел раскладки недоступен.
//
// Признак — запись бэкенда с тем же host, помеченная как нездоровая. Второй
// признак — «агент молчит» (AgentSilentSince), но ТОЛЬКО у записи, где агент
// объявлен (HasAgent): у вручную добавленного узла контракта с агентом нет,
// и метка молчания ничего не говорит о доступности.
//
// ЖИВОЙ ДЕФЕКТ (R372, 2026-11-01, двухузловой стенд). Донор зарегистрирован
// вручную (`POST /api/v1/backends`, у его агента CPPWORKER_REGISTER_DISABLE=true,
// то есть агент к балансеру не ходит). Запись при этом осталась с
// `hasAgent=false` и непустым `agentSilentSince` (его ставит
// DetachAgentFromBackend), статус — healthy. Что видел оператор:
//
//	GET /api/v1/backends: node{running=true, listening=true, reachable=false}
//	лог каждые 15 с:      EnsureRPCNodeServing: узел донора недоступен с балансера
//	                      addr=100.64.0.7:50052
//	мастер:               rpc_enabled=false — раскладка не включалась вовсе
//
// При этом TCP-подключение из контейнера балансера к донору проходило
// (curl: "Established connection to 100.64.0.7 port 50052"). То есть проба не
// выполнялась вообще: узел отбрасывался по метке молчания, которую для такой
// записи никто и никогда не снимет (агент не ходит), — раскладка «залипала»
// выключенной навсегда.
//
// Поэтому метка молчания учитывается только вместе с HasAgent: если агента нет,
// решает TCP-проба (и это ровно тот случай, который описан в комментарии ниже).
func (p *Proxy) nodeMarkedUnavailable(server string) bool {
	host := nodeHostOf(server)
	if host == "" {
		return false
	}
	for _, b := range p.GetAllBackends() {
		if !strings.EqualFold(strings.TrimSpace(b.Host), host) {
			continue
		}
		if b.Status != types.StatusHealthy && b.Status != "" {
			return true
		}
		if b.HasAgent && b.AgentSilentSince != nil && !b.AgentSilentSince.IsZero() {
			return true
		}
	}
	return false
}

// probeRPCNodes — разделить узлы на живые и мёртвые (параллельно).
func probeRPCNodes(probe func(string, time.Duration) bool, servers []string) (alive, dead []string) {
	if len(servers) == 0 {
		return nil, nil
	}
	if probe == nil {
		probe = RPCNodeReachable
	}
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		ok  = make([]string, 0, len(servers))
		bad = make([]string, 0, len(servers))
	)
	for _, s := range servers {
		s := s
		wg.Add(1)
		go func() {
			defer wg.Done()
			if probe(s, rpcNodeDialTimeout) {
				mu.Lock()
				ok = append(ok, s)
				mu.Unlock()
				return
			}
			mu.Lock()
			bad = append(bad, s)
			mu.Unlock()
		}()
	}
	wg.Wait()
	sort.Strings(ok)
	sort.Strings(bad)
	return ok, bad
}

// layoutKey — компактный ключ состояния раскладки ("off" | "on:addr1,addr2").
func layoutKey(enabled bool, servers []string) string {
	if !enabled || len(servers) == 0 {
		return "off"
	}
	sorted := append([]string(nil), servers...)
	sort.Strings(sorted)
	return "on:" + strings.Join(sorted, ",")
}

// EnsureRPCLayoutForAll — привести раскладку всех бэкендов с ролью (вызывается
// периодически из reapplyBackendRolesOnce: узел мог вернуться и раскладку нужно
// включить обратно без действий оператора).
//
// R133 (2026-10-16): здесь же приводится к роли СОБСТВЕННЫЙ узел бэкенда —
// донору отправляется приказ поднять rpc-server (см. rpc_layout_node.go).
// Периодичность важна не меньше, чем для главного: донор мог быть пересоздан и
// забыть своё состояние (файл переопределений лежит на его томе), тогда «поднят»
// вернётся в пределах тика без участия оператора.
func (p *Proxy) EnsureRPCLayoutForAll() int {
	if p == nil {
		return 0
	}
	// R304: снимок ролей обновляется на каждом тике. Роль донора приходит из
	// persistent-оверрайдов после старта и меняется оператором; если попадётся
	// точка записи, забывшая rebuildDonorIndexR304, предикат «донор не держит
	// своих копий» молча устареет — а это дороже одного прохода по карте.
	p.rebuildDonorIndexR304()
	// R349 (2026-10-31): ОДИН замер узлов на ТИК, а не на вызов.
	//
	// Внутри тика узел проверяется несколько раз (список для мастера, решение о
	// приказе, доступность узла и разрешение адреса R350), и на каждом бэкенде
	// заново — без кэша донор видел 10-11 TCP-подключений в минуту на простаивающем
	// стенде. Сброс здесь, а не в EnsureRPCLayout: тот зовут и по одному бэкенду
	// (из обработчиков правки/смены роли), и тогда сброс на каждый вызов снова
	// превращался в dial на каждый вызов.
	//
	// Между тиками кэш обязан начинаться заново: иначе вернувшийся узел считался бы
	// мёртвым до истечения TTL, и раскладка восстанавливалась бы не на следующем
	// проходе (R118.2). Тик = 15 с, TTL = 10 с — оба условия держатся.
	p.forgetRPCProbeCache()
	changed := 0
	all := p.GetAllBackends()

	// R861: СНАЧАЛА поднять собственные узлы доноров, и только ПОТОМ раздавать
	// адреса мастерам. Раньше порядок был обратный: мастер получал endpoint,
	// которого ещё нет, и первая же генерация падала с «RPC-узел ... недоступен».
	// Живой архив 2026-12-07: layout применён в 06:36, приказ донору на старт
	// ушёл только в 07:00, а запросы в 06:40 уже отменялись.
	for i := range all {
		b := &all[i]
		if strings.TrimSpace(b.Role) == "" {
			continue
		}
		if b.Type != "" && b.Type != types.BackendTypeLlamaCpp {
			continue
		}
		if mark := p.DonorMarkR304(b.ID); mark.Donor {
			p.noteDonorOwnCopiesR304(b.ID, mark.OwnCopies)
		}
		if did, _ := p.EnsureRPCNodeServing(b.ID); did {
			changed++
		}
	}

	// Теперь раскладка. Гард сам отбросит донора, который ещё не подтвердил
	// running+listening, поэтому мастер не получит мёртвый адрес.
	for i := range all {
		b := &all[i]
		if strings.TrimSpace(b.Role) == "" {
			continue
		}
		if b.Type != "" && b.Type != types.BackendTypeLlamaCpp {
			continue
		}
		before := p.LayoutGuardStatus(b.ID)
		p.EnsureRPCLayout(b.ID)
		after := p.LayoutGuardStatus(b.ID)
		if before.Enabled != after.Enabled || before.Degraded != after.Degraded {
			changed++
		}
	}
	return changed
}
