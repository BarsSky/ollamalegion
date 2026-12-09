package cppbackend

// rpc_reach.go — R229 (2026-10-22): ИСКЛЮЧЕНИЕ НЕДОСТУПНОГО ДОНОРА на время
// работы с моделью.
//
// ЖИВОЙ СЦЕНАРИЙ. Модель разложена на донора; донор пропадает. Правила R114/R115
// запрещают дозваниваться до узлов RPC-опросом во время загрузки/инференса (опрос
// памяти через RPC роняет мастер на GGML_ABORT), поэтому планирование брало
// последний успешный снимок устройств — ВМЕСТЕ с мёртвым узлом. Дальше:
//
//   - планировщик считал «фантомную» память мёртвого узла и выбирал слишком много
//     GPU-слоёв;
//   - гейт перед загрузкой отменял загрузку ЦЕЛИКОМ (`RPCNodeUnreachableError`),
//     хотя без донора модель влезала и могла работать локально.
//
// Для оператора это выглядело как «донор умер — теперь ничего не грузится», хотя
// исправное поведение — исключить донора и работать на живых узлах.
//
// ЧТО ЗДЕСЬ. TCP-проба порта — БЕЗОПАСНАЯ альтернатива RPC-опросу: она не трогает
// протокол llama.cpp (не может вызвать abort), а различие «живой/мёртвый» уже
// отлажено в R114/R130 (живой узел держит соединение молча; мёртвый закрывает или
// не принимает). Результат кэшируется на rpcReachTTL, чтобы не платить 0.5 c
// тишины на каждый вызов планирования.
//
// Один и тот же отфильтрованный список используется И планированием (снимок
// устройств), И гейтом/мостом загрузки: иначе план считался бы по мёртвому узлу,
// а грузили бы без него.

import (
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
)

// rpcReachTTL — сколько держим результат TCP-пробы. 10 с: донор, поднявшийся
// обратно, возвращается в раскладку в пределах одного-двух тиков сторожевого
// цикла, а планирование не платит за пробу на каждом вызове.
var rpcReachTTL = 10 * time.Second

type rpcReachResult struct {
	at    time.Time
	alive []string
	dead  []string
}

var (
	rpcReachMu    sync.Mutex
	rpcReachCache = map[string]rpcReachResult{}
)

// ResetRPCReachCacheForTest — сброс кэша доступности (только тесты).
func ResetRPCReachCacheForTest() {
	rpcReachMu.Lock()
	rpcReachCache = map[string]rpcReachResult{}
	rpcReachMu.Unlock()
}

// rpcServersInUseR862 — узлы раскладки, с которыми у ЗАГРУЖЕННОЙ модели уже
// установлено RPC-соединение.
//
// ЗАЧЕМ. rpc-server llama.cpp обслуживает РОВНО ОДНО соединение за раз
// (`listen(sockfd, 1)` + последовательный accept в ggml-rpc.cpp): пока модель
// держит сессию, сервер сидит в rpc_serve_client и новые соединения не
// принимает. Очередь listen при этом всего 1, поэтому «проба» порта из того же
// мастера (гейт перед генерацией, watchdog, фильтр узлов перед загрузкой)
// либо висит до таймаута, либо закрывается — и узел выглядит МЁРТВЫМ, хотя
// сессия жива.
//
// ЖИВОЙ ПРОГОН (2026-12-07, один хост: мастер + rpc-server, раскладка 20 CUDA /
// 17 RPC): модель загружена и отвечает, но каждый /api/chat получал 503
// `rpc_node_unreachable` — гейт 2 с пытался подключиться к занятому серверу и
// считал его недоступным; connect из мастера висел > 4 с. На двухузловом
// стенде это выглядело бы как «раскладка поднялась, а чат не работает».
//
// Поэтому узлы, занятые загруженной моделью, пробами НЕ проверяем: их живость —
// это уже установленная сессия. Если узел реально умрёт, ошибку вернёт сама
// генерация (llama.cpp сообщает её из вызова RPC), а не таймаут connect.
func (b *Backend) rpcServersInUseR862() map[string]bool {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	inUse := make(map[string]bool)
	for _, inst := range b.models {
		if inst == nil || inst.info.State != StateLoaded {
			continue
		}
		for _, s := range inst.info.RPCServers {
			if s = strings.TrimSpace(s); s != "" {
				inUse[s] = true
			}
		}
	}
	return inUse
}

// probeRPCServersR862 — оставить только те узлы, которые можно пробовать:
// занятые загруженной моделью исключаются.
func probeRPCServersR862(servers []string, inUse map[string]bool) []string {
	if len(servers) == 0 || len(inUse) == 0 {
		return servers
	}
	out := make([]string, 0, len(servers))
	for _, s := range servers {
		if inUse[strings.TrimSpace(s)] {
			continue
		}
		out = append(out, s)
	}
	return out
}

// reachableRPCServerList — R229: разделить узлы раскладки на живые и мёртвые
// TCP-пробой (с кэшем). Порядок сохраняется; пустые адреса пропускаются.
func reachableRPCServerList(servers []string) (alive, dead []string) {
	clean := make([]string, 0, len(servers))
	for _, s := range servers {
		s = strings.TrimSpace(s)
		if s != "" {
			clean = append(clean, s)
		}
	}
	if len(clean) == 0 {
		return nil, nil
	}
	key := strings.Join(clean, ",")

	rpcReachMu.Lock()
	if e, ok := rpcReachCache[key]; ok && time.Since(e.at) < rpcReachTTL {
		a := append([]string(nil), e.alive...)
		d := append([]string(nil), e.dead...)
		rpcReachMu.Unlock()
		return a, d
	}
	rpcReachMu.Unlock()

	// Пробуем БЕЗ общей блокировки: 0.5 c тишины на живой узел не должны
	// сериализовать планирование всех моделей.
	for _, addr := range clean {
		if rpcNodeAnswers(addr, RPCHealthDialTimeout) {
			alive = append(alive, addr)
		} else {
			dead = append(dead, addr)
		}
	}

	rpcReachMu.Lock()
	rpcReachCache[key] = rpcReachResult{
		at:    time.Now(),
		alive: append([]string(nil), alive...),
		dead:  append([]string(nil), dead...),
	}
	rpcReachMu.Unlock()
	return alive, dead
}

// filterReachableRPC — R229: оставить только живые узлы и запомнить исключённые.
//
// Возвращает nil, если живых нет: все потребители (мост, memfit, сторож) трактуют
// nil как «раскладки нет» и планируют по локальным GPU — это и есть «исключить
// недоступного донора и работать без него».
func (b *Backend) filterReachableRPC(servers []string) []string {
	if b == nil || len(servers) == 0 {
		return nil
	}
	// R862: узлы, занятые загруженной моделью, не пробуем — их порт «молчит»,
	// пока сессия активна, и проба дала бы ложное «мёртв» (см.
	// rpcServersInUseR862). Такие узлы считаем живыми по факту сессии.
	inUse := b.rpcServersInUseR862()
	probe := probeRPCServersR862(servers, inUse)
	alive, dead := reachableRPCServerList(probe)
	for _, s := range servers {
		if inUse[strings.TrimSpace(s)] {
			alive = append(alive, strings.TrimSpace(s))
		}
	}
	if len(dead) == 0 {
		b.clearExcludedRPC()
		return alive
	}
	b.rememberExcludedRPC(dead)
	if logger.Get() != nil {
		logger.Get().Warnw(i18n.T("cppbackend.rpc_reach_r229.node_excluded"),
			"excluded", strings.Join(dead, ","),
			"alive", strings.Join(alive, ","),
			"hint", i18n.T("cppbackend.rpc_reach_r229.node_excluded_hint"))
	}
	if len(alive) == 0 {
		return nil
	}
	return alive
}

// rememberExcludedRPC — запомнить исключённые узлы для отчёта /api/models.
// Лог не дублируется: WARN пишется в filterReachableRPC при каждом обновлении
// кэша, а тут только факт для панели.
func (b *Backend) rememberExcludedRPC(dead []string) {
	b.excludedRPCMu.Lock()
	b.excludedRPC = append([]string(nil), dead...)
	b.excludedRPCAt = time.Now()
	b.excludedRPCMu.Unlock()
}

func (b *Backend) clearExcludedRPC() {
	b.excludedRPCMu.Lock()
	b.excludedRPC = nil
	b.excludedRPCAt = time.Time{}
	b.excludedRPCMu.Unlock()
}

// ExcludedRPCServers — узлы, исключённые как недоступные (для /api/models).
func (b *Backend) ExcludedRPCServers() []string {
	if b == nil {
		return nil
	}
	b.excludedRPCMu.Lock()
	defer b.excludedRPCMu.Unlock()
	if len(b.excludedRPC) == 0 {
		return nil
	}
	return append([]string(nil), b.excludedRPC...)
}

// ExcludedRPCAt — когда узел был исключён (для отчёта/тестов).
func (b *Backend) ExcludedRPCAt() time.Time {
	if b == nil {
		return time.Time{}
	}
	b.excludedRPCMu.Lock()
	defer b.excludedRPCMu.Unlock()
	return b.excludedRPCAt
}
