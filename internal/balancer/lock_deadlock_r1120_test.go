package balancer

// lock_deadlock_r1120_test.go — R1120 (2026-12-25): живой дедлок второго стенда.
//
// ДИАГНОСТИЧЕСКИЙ АРХИВ ollamalegion-diag-1d4539fecb2a-20261225-072102.zip
// (балансер r1112, Qwen4-35B-A3B-UD-Q4_K_M с RPC-раскладкой):
//   - 06:23:35–07:16:19: WARN «health: ping lock probe failed … reason=lock_stuck»
//     ×316; inflight_requests рос 3→12;
//   - /api/v1/ping перестал брать p.mu, Docker пометил контейнер unhealthy;
//   - 07:14:23 shutdown deadline exceeded, active_requests_remaining=32;
//   - на момент дедлока у мастера был включён RPC (donors: A10-126, ASTRA-I9,
//     WIN-I9), то есть доноры заняты слоями и не принимают TCP-пробу.
//
// ПРИЧИНА. Три места вызывают метод, который снова берёт p.mu.RLock, когда
// внешний RLock уже удерживается. Часть путей — через цепочку helpers, поэтому
// прямой статический сторож R284 их не видел:
//   1. cannotHostModelR304 -> isGroupWorkerR92 -> derivedBackendGroupsFromRolesR1013
//      -> donorServingLayersR885 -> GetBackend;
//   2. backendRejectionsR460 -> sessionMoveKeepsWindowNeedR480 -> GetBackend;
//   3. findLessLoadedBackendAnyWhere -> warmupModel -> GetBackend.
// Как только в очередь на p.mu встаёт писатель (метрики/health/state-save),
// ВТОРОЙ RLock не выдают никогда: писатель ждёт первого читателя, читатель ждёт
// писателя. Ровно это и даёт lock_stuck на ping/health.
//
// Тесты детерминированно воспроизводят «внешний RLock + ожидающий писатель»:
// на текущем коде горутина виснет на вложенном RLock и тест падает по таймауту.

import (
	"net/http"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// r1120RPCDonorsProxy — мастер + занятые RPC-доноры (как на втором стенде).
func r1120RPCDonorsProxy(t *testing.T) *Proxy {
	t.Helper()
	p := &Proxy{
		config: &types.LoadBalancerConfig{Balancing: types.BalancingSettings{
			UseEnhancedScoring: false,
		}},
		backends:   map[string]*BackendState{},
		metricsMgr: NewMetricsManager(),
	}
	add := func(id, host, role string) {
		p.backends[id] = &BackendState{Backend: &types.Backend{
			ID: id, Host: host, Type: types.BackendTypeLlamaCpp,
			Status: types.StatusHealthy, Role: role,
			MaxConcurrentReqs: 1, CppWorkerPort: 18092,
		}}
	}
	add("master", "192.168.50.26", types.BackendRoleMain)
	add("a10-126", "192.168.50.126", types.BackendRoleDonor)
	add("astra", "192.168.151.151", types.BackendRoleDonor)
	add("win", "192.168.151.103", types.BackendRoleDonor)

	p.metricsMgr.mu.Lock()
	p.metricsMgr.llamaMetrics["master"] = &types.LlamaCppMetrics{RPCEnabled: true}
	for _, id := range []string{"a10-126", "astra", "win"} {
		// Донор реально держит слои мастера: rpc-server запущен, но listening=false
		// (одно соединение уже занято) — именно эта ветка зовёт
		// donorServingLayersR885.
		p.metricsMgr.llamaMetrics[id] = &types.LlamaCppMetrics{
			RPCNode: &types.RPCNodeStatus{
				Enabled: true, Running: true, Listening: false, Port: 50052,
			},
		}
	}
	p.metricsMgr.mu.Unlock()
	p.rebuildDonorIndexR304()
	return p
}

// r1120RunWithWaitingWriter — удерживает внешний p.mu.RLock, ставит в очередь
// писателя, затем зовёт fn и требует, чтобы она вернулась, не пытаясь взять p.mu
// повторно. Возвратное значение fn не важно: проверяется отсутствие вложенного
// захвата под ожидающим писателем.
func r1120RunWithWaitingWriter(t *testing.T, p *Proxy, fn func()) {
	t.Helper()
	p.mu.RLock()
	writerDone := make(chan struct{})
	go func() {
		p.mu.Lock()
		p.mu.Unlock()
		close(writerDone)
	}()
	// Даём писателю встать в очередь на p.mu. Без ожидающего писателя
	// рекурсивный RLock в Go случайно проходит, и дефект не виден.
	time.Sleep(50 * time.Millisecond)

	done := make(chan struct{})
	go func() {
		fn()
		close(done)
	}()

	select {
	case <-done:
		p.mu.RUnlock()
		select {
		case <-writerDone:
		case <-time.After(2 * time.Second):
			t.Fatal("писатель не получил p.mu после возврата функции — лок остался удержан")
		}
	case <-time.After(2 * time.Second):
		// Снимаем внешний RLock, чтобы зависший вложенный RLock не остался
		// навсегда в процессе теста.
		p.mu.RUnlock()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		select {
		case <-writerDone:
		case <-time.After(2 * time.Second):
		}
		t.Fatal("ДЕДЛОК: функция вызвала метод, снова берущий p.mu, под " +
			"ожидающим писателем — это и есть lock_stuck на ping/health")
	}
}

// TestR1120_CannotHostModelNoNestedLock — RPC-донор занят слоями, поэтому
// isGroupWorkerR92 строит производную группу и считает слои донора. Нельзя
// читать p.backends через GetBackend под уже удерживаемым p.mu.
func TestR1120_CannotHostModelNoNestedLock(t *testing.T) {
	p := r1120RPCDonorsProxy(t)
	r1120RunWithWaitingWriter(t, p, func() {
		if !p.cannotHostModelR304("a10-126") {
			t.Error("донор не может держать свою копию модели")
		}
	})
}

// TestR1120_SessionMoveWindowNoNestedLock — backendRejectionsR460 и
// sessionMoveGateR480 зовут проверку окна из-под p.mu.RLock; проверка типа
// Ollama не должна читать GetBackend (он берёт p.mu заново).
func TestR1120_SessionMoveWindowNoNestedLock(t *testing.T) {
	p := availProxyR493(t, map[string]int{"b1": 1})
	setMetricsR493(p, "b1", []string{"m"}, 20490)
	p.metricsMgr.mu.Lock()
	p.metricsMgr.llamaMetrics["b1"].LoadedModels[0].ContextLength = 65536
	p.metricsMgr.llamaMetrics["b1"].LoadedModels[0].ContextPerSeq = 65536
	p.metricsMgr.mu.Unlock()

	r1120RunWithWaitingWriter(t, p, func() {
		if ok, why := p.sessionMoveKeepsWindowNeedR480("b1", "m", 32768, "test"); !ok {
			t.Errorf("окно 65536 покрывает 32768, получен отказ: %s", why)
		}
	})
}

// TestR1120_FindLessLoadedWarmupOutsideLock — warmupModel зовёт GetBackend,
// поэтому его нельзя запускать под p.mu.RLock. Детерминируемо паркуем читателя
// на metricsMgr.mu (внутри селектора он уже держит p.mu), ставим писателя и
// отпускаем metricsMgr: на старом коде warmupModel виснет на вложенном RLock.
func TestR1120_FindLessLoadedWarmupOutsideLock(t *testing.T) {
	p := availProxyR493(t, map[string]int{"b1": 1})
	p.config.Balancing.UseEnhancedScoring = false
	p.backends["b1"].Backend.Host = "127.0.0.1"
	p.backends["b1"].Backend.CppWorkerPort = 1
	p.client = &http.Client{Timeout: time.Millisecond}
	setMetricsR493(p, "b1", nil, 20490) // модель не загружена → ветка warmup

	p.metricsMgr.mu.Lock() // держим метрики: читатель встанет на них под p.mu.RLock
	readerDone := make(chan struct{})
	go func() {
		_ = p.findLessLoadedBackendAnyWhere("missing-model", "", nil, nil)
		close(readerDone)
	}()
	time.Sleep(50 * time.Millisecond)

	writerDone := make(chan struct{})
	go func() {
		p.UpdateBackendAgentStatus("b1", true)
		close(writerDone)
	}()
	time.Sleep(50 * time.Millisecond)
	p.metricsMgr.mu.Unlock()

	select {
	case <-readerDone:
		select {
		case <-writerDone:
		case <-time.After(2 * time.Second):
			t.Fatal("писатель не получил p.mu после селектора — лок остался удержан")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ДЕДЛОК: findLessLoadedBackendAnyWhere вызвал warmupModel под " +
			"p.mu.RLock; GetBackend внутри warmup не смог взять лок заново")
	}
}
