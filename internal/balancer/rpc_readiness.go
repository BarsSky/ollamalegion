package balancer

import (
	"strings"

	"ollama-loadbalancer/pkg/logger"
)

// R900: TCP-проба донора — недостаточный признак готовности. Воркер может
// слушать порт, но отчитываться rpc_server.running/listening=false (узел ещё не
// поднял rpc-server или уже погасил его). Раньше «раскладка применена» значила
// только «конфиг отправлен»; в архивё A10/Qwen4 донор получил 0 слоёв.
//
// Фильтруем только доноров, о которых воркер ОТЧИТАЛСЯ и сказал «не готов».
// Нет metrics.RPCNode (старый образ/ещё не опрошен) — не выдумываем: оставляем
// прежнее поведение, чтобы не ломать стенды без новой телеметрии.
func (p *Proxy) filterReadyDonorsR900(alive []string, busy map[string]bool) (ready, notReady []string) {
	if len(alive) == 0 {
		return nil, nil
	}
	for _, server := range alive {
		if busy != nil && busy[server] {
			ready = append(ready, server)
			continue
		}
		id, ok := p.donorBackendForServerR900(server)
		if !ok {
			ready = append(ready, server)
			continue
		}
		running, listening, _, known := p.cppworkerRPCNode(id)
		if known && (!running || !listening) {
			notReady = append(notReady, server)
			if logger.Get() != nil {
				logger.Get().Warnw("R900: донор не готов к раскладке — rpc_server не listening",
					"backend", id, "server", server,
					"running", running, "listening", listening)
			}
			continue
		}
		ready = append(ready, server)
	}
	return ready, notReady
}

// donorBackendForServerR900 — найти запись бэкенда по адресу донора.
// Сравниваем host:port с адресом из метрик; fallback — по host.
func (p *Proxy) donorBackendForServerR900(server string) (string, bool) {
	if p == nil || server == "" {
		return "", false
	}
	host := server
	if i := strings.LastIndex(server, ":"); i > 0 {
		host = server[:i]
	}
	p.mu.RLock()
	type candidate struct {
		id   string
		host string
		port int
	}
	cands := make([]candidate, 0, len(p.backends))
	for id, st := range p.backends {
		if st == nil || st.Backend == nil {
			continue
		}
		cands = append(cands, candidate{id: id, host: st.Backend.Host, port: st.Backend.CppWorkerPort})
	}
	p.mu.RUnlock()
	for _, c := range cands {
		if c.host == host {
			return c.id, true
		}
	}
	return "", false
}
