package balancer

import (
	"path/filepath"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// R83-fix (2026-10-09): «потенциал параллельности не раскрыт».
//
// Живой кейс: cppworker поднял модель с n_parallel=2 (RuntimeModelSlots=2), а
// статический лимит бэкенда MaxConcurrentReqs=1, и авто-привязка вместимости к
// слотам выключена (LB_CAPACITY_FROM_MODEL_SLOTS — opt-in). Балансер честно
// пропускает 1 запрос, но половина слотов воркера простаивает.
//
// WebUI обязан ПРЕДУПРЕДИТЬ оператора и предложить настройки, но не менять их
// сам. Чтобы баннер не был ложным (при включённом флаге вместимость = слотам),
// кластерный ответ отдаёт оба числа: effectiveMaxConcurrentRequests (то, что
// реально применяет резолвер) и runtimeModelSlots (факт от воркера).
// R906.3: операторский лимит и источник вместимости — отдельные поля от
// effective. WebUI редактирует именно намерение (runtimeMax), а не effective;
// поэтому они обязаны доехать до cluster state и пережить merge agent-метрик.
func TestClusterState_CapacitySourceFields_R9063(t *testing.T) {
	t.Setenv("LB_CAPACITY_FROM_MODEL_SLOTS", "true")
	p := newProxyWithCleanup(t, &types.LoadBalancerConfig{
		LoadBalancer: types.LoadBalancerSettings{
			Host: "localhost", Port: 8080, APIPort: 8081,
			StatePath: filepath.Join(t.TempDir(), "state.json"),
		},
		Backends: []types.Backend{{
			ID: "bk-cap", Name: "cap", Host: "127.0.0.1", CppWorkerPort: 18092,
			Type: types.BackendTypeLlamaCpp, Status: types.StatusHealthy,
			MaxConcurrentReqs:            2,
			RuntimeModelSlots:            2,
			RuntimeMaxConcurrentRequests: 1,
		}},
		Balancing: types.BalancingSettings{OperatingMode: "standard"},
	})
	b := clusterBackend(t, p, "bk-cap")
	if b.RuntimeMaxConcurrentRequests != 1 {
		t.Errorf("runtimeMaxConcurrentRequests = %d, want 1", b.RuntimeMaxConcurrentRequests)
	}
	// R1100: runtimeMax остаётся намерением оператора, но effective следует
	// фактическим слотам модели; source обязан это честно показывать.
	if b.EffectiveMaxConcurrentRequests != 2 || b.MaxConcurrentRequestsSource != types.CapacitySourceModelSlots {
		t.Errorf("effective=%d source=%q, want 2/model_slots", b.EffectiveMaxConcurrentRequests, b.MaxConcurrentRequestsSource)
	}
	if b.RuntimeModelSlots != 2 {
		t.Errorf("runtimeModelSlots = %d, want 2", b.RuntimeModelSlots)
	}

	p.metricsMgr.mu.Lock()
	p.metricsMgr.metrics["bk-cap"] = &types.BackendMetrics{
		ID: "bk-cap", Timestamp: time.Now().UTC(), Status: types.StatusHealthy,
	}
	p.metricsMgr.mu.Unlock()
	b2 := clusterBackend(t, p, "bk-cap")
	if b2.RuntimeMaxConcurrentRequests != 1 ||
		b2.EffectiveMaxConcurrentRequests != 2 ||
		b2.MaxConcurrentRequestsSource != types.CapacitySourceModelSlots ||
		b2.RuntimeModelSlots != 2 {
		t.Fatalf("agent merge lost capacity fields: max=%d eff=%d source=%q slots=%d",
			b2.RuntimeMaxConcurrentRequests, b2.EffectiveMaxConcurrentRequests,
			b2.MaxConcurrentRequestsSource, b2.RuntimeModelSlots)
	}
}

// R906.3: лимит 0 = «авто по слотам модели». Установка нулевого лимита
// применяется сразу, без перезагрузки модели, и возвращает допуск к слотам.
func TestUpdateBackendLimits_ZeroReturnsToModelSlots_R9063(t *testing.T) {
	t.Setenv("LB_CAPACITY_FROM_MODEL_SLOTS", "true")
	p := newProxyWithCleanup(t, &types.LoadBalancerConfig{
		LoadBalancer: types.LoadBalancerSettings{
			Host: "localhost", Port: 8080, APIPort: 8081,
			StatePath: filepath.Join(t.TempDir(), "state.json"),
		},
		Backends: []types.Backend{{
			ID: "bk-auto", Name: "auto", Host: "127.0.0.1", CppWorkerPort: 18092,
			Type: types.BackendTypeLlamaCpp, Status: types.StatusHealthy,
			RuntimeModelSlots:            2,
			RuntimeMaxConcurrentRequests: 1,
		}},
		Balancing: types.BalancingSettings{OperatingMode: "standard"},
	})
	before := p.GetBackend("bk-auto")
	if before == nil || before.EffectiveMaxConcurrentRequests() != 2 {
		t.Fatalf("setup: effective=%v, want 2 (model slots are the fact)", before)
	}
	if err := p.UpdateBackendLimits("bk-auto", 0, 0); err != nil {
		t.Fatalf("UpdateBackendLimits: %v", err)
	}
	after := p.GetBackend("bk-auto")
	if after.RuntimeMaxConcurrentRequests != 0 {
		t.Errorf("runtimeMaxConcurrentRequests = %d, want 0 (auto)", after.RuntimeMaxConcurrentRequests)
	}
	if got, src := after.ResolveCapacity(); got != 2 || src != types.CapacitySourceModelSlots {
		t.Errorf("capacity after clear = %d/%q, want 2/%s (model slots)", got, src, types.CapacitySourceModelSlots)
	}
	// Лимит меняет только допуск; слоты модели не трогаются.
	if after.RuntimeModelSlots != 2 {
		t.Errorf("runtimeModelSlots = %d, want 2 (unchanged)", after.RuntimeModelSlots)
	}
}

func TestClusterState_CapacityAdvisoryFields_R83fix(t *testing.T) {
	// Явный false нужен, чтобы проверить именно баннер «потенциал не раскрыт»:
	// по умолчанию (R902-fix) слоты модели уже используются.
	t.Setenv("LB_CAPACITY_FROM_MODEL_SLOTS", "false")
	p := newProxyWithCleanup(t, &types.LoadBalancerConfig{
		LoadBalancer: types.LoadBalancerSettings{
			Host: "localhost", Port: 8080, APIPort: 8081,
			StatePath: filepath.Join(t.TempDir(), "state.json"),
		},
		Backends: []types.Backend{{
			ID: "bk-adv", Name: "adv", Host: "127.0.0.1", CppWorkerPort: 18092,
			Type: types.BackendTypeLlamaCpp, Status: types.StatusHealthy,
			MaxConcurrentReqs: 1,
			// Факт от воркера: модель загружена с двумя слотами.
			RuntimeModelSlots: 2,
		}},
		Balancing: types.BalancingSettings{OperatingMode: "standard"},
	})

	b := clusterBackend(t, p, "bk-adv")
	if b.RuntimeModelSlots != 2 {
		t.Errorf("runtimeModelSlots = %d, ожидалось 2 (факт от воркера)", b.RuntimeModelSlots)
	}
	// Флаг выключен (по умолчанию): вместимость берётся из статического лимита,
	// то есть 1 из 2 слотов — именно этот разрыв и показывает WebUI.
	if b.EffectiveMaxConcurrentRequests != 1 {
		t.Errorf("effectiveMaxConcurrentRequests = %d, ожидалось 1 при выключенном LB_CAPACITY_FROM_MODEL_SLOTS",
			b.EffectiveMaxConcurrentRequests)
	}

	// Флаг включён: резолвер берёт слоты, разрыва нет — WebUI не должен
	// предупреждать (условие баннера: effective < slots).
	t.Setenv("LB_CAPACITY_FROM_MODEL_SLOTS", "true")
	b2 := clusterBackend(t, p, "bk-adv")
	if b2.EffectiveMaxConcurrentRequests != 2 {
		t.Errorf("effectiveMaxConcurrentRequests = %d, ожидалось 2 при LB_CAPACITY_FROM_MODEL_SLOTS=true",
			b2.EffectiveMaxConcurrentRequests)
	}
	if b2.RuntimeModelSlots != 2 {
		t.Errorf("runtimeModelSlots = %d, ожидалось 2 (факт от воркера не зависит от флага)", b2.RuntimeModelSlots)
	}

	// ЖИВОЙ путь: у бэкенда ЕСТЬ agent-метрики. GetClusterState перезаписывает
	// структуру целиком (`metrics = *agentMetrics`) и восстанавливает из
	// конфигурации только перечисленные поля — оба новых обязаны пережить
	// перезапись, иначе /api/v1/cluster их не отдаёт и баннер не появляется
	// (ровно это и было воспроизведено на стенде 2026-10-09).
	t.Setenv("LB_CAPACITY_FROM_MODEL_SLOTS", "false")
	p.metricsMgr.mu.Lock()
	p.metricsMgr.metrics["bk-adv"] = &types.BackendMetrics{
		ID: "bk-adv",
		// Timestamp обязателен: снимок с нулевым временем считаётся устаревшим и
		// SnapshotBackendMetrics его не отдаёт (см. stale_agent_metrics_test.go),
		// то есть ветка merge вообще не выполнялась бы.
		Timestamp: time.Now().UTC(),
		Status:    types.StatusHealthy,
		GPU:       types.GPUMetrics{Temperature: 42},
	}
	p.metricsMgr.mu.Unlock()

	b3 := clusterBackend(t, p, "bk-adv")
	if b3.RuntimeModelSlots != 2 {
		t.Errorf("после merge agent-метрик runtimeModelSlots = %d, ожидалось 2",
			b3.RuntimeModelSlots)
	}
	if b3.EffectiveMaxConcurrentRequests != 1 {
		t.Errorf("после merge agent-метрик effectiveMaxConcurrentRequests = %d, ожидалось 1",
			b3.EffectiveMaxConcurrentRequests)
	}
	if b3.GPU.Temperature != 42 {
		t.Errorf("agent-метрики не применились (temperature = %d, ожидалось 42)", b3.GPU.Temperature)
	}
}
