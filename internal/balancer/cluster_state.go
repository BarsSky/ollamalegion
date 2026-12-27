package balancer

import (
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"ollama-loadbalancer/internal/backendpotential"
	"ollama-loadbalancer/pkg/types"
)

// capacityGPUEntry — вклад уникальной GPU-карты в capacity snapshot.
// totalMB/freeMB в МБ, как в метриках агента.
type capacityGPUEntry struct {
	totalMB float64
	freeMB  float64
}

// addCapacityGPU — слить показатели одного GPU UUID-набора без двойного счёта.
// При расхождении берём максимальный total и минимальный положительный free:
// это консервативно и не завышает доступную память.
func addCapacityGPU(dst map[string]capacityGPUEntry, key string, totalMB, freeMB float64) {
	entry, ok := dst[key]
	if !ok {
		dst[key] = capacityGPUEntry{totalMB: totalMB, freeMB: freeMB}
		return
	}
	if totalMB > entry.totalMB {
		entry.totalMB = totalMB
	}
	if freeMB > 0 && (entry.freeMB == 0 || freeMB < entry.freeMB) {
		entry.freeMB = freeMB
	}
	dst[key] = entry
}

// GetClusterState - получение состояния кластера
func (p *Proxy) GetClusterState() *types.ClusterState {
	p.mu.RLock()

	backendsCopy := make(map[string]*BackendState, len(p.backends))
	for id, state := range p.backends {
		backendsCopy[id] = state
	}

	p.mu.RUnlock()

	// R91 (2026-10-08): ЗДЕСЬ БЫЛ DEADLOCK. Раньше функция брала
	// p.metricsMgr.mu.RLock() и держала его до конца, а внутри цикла вызывала
	// p.metricsMgr.SnapshotBackendMetrics/SnapshotLlamaCppMetrics — то есть
	// ПОВТОРНО брала тот же RWMutex на чтение. По документации sync.RWMutex
	// рекурсивный RLock запрещён: если между первым и вторым RLock встанет
	// писатель (Lock), второй RLock не получит блокировку НИКОГДА — писатель
	// ждёт первого читателя, а новые читатели ждут писателя.
	//
	// Живое следствие (нагрузочный прогон 2026-10-08): писателей у этого мьютекса
	// много и они частые (llamaCppMetricsPoller каждые ~2 с, heartbeat агента,
	// updateRunningModelInMetrics), поэтому при нагрузке дедлок наступал быстро и
	// НАВСЕГДА: /api/v1/metrics, /api/v1/backends, /api/v1/cluster, /api/v1/predictions
	// не отвечали (>13 минут, подтверждено дампом горутин по SIGQUIT), панель
	// оператора полностью теряла кластер, а metricsPublishLoop переставал
	// публиковать состояние.
	//
	// Поэтому внешней блокировки здесь НЕТ: каждый Snapshot* сам берёт RLock и
	// возвращает КОПИЮ (metrics_manager.go). Прямое чтение карты llamaMetrics
	// заменено на SnapshotLlamaCppMetrics по той же причине.
	state := &types.ClusterState{
		Timestamp:         time.Now().UTC(),
		TotalBackends:     len(backendsCopy),
		HealthyBackends:   0,
		OperatingMode:     p.config.Balancing.OperatingMode,
		BackendEngine:     p.getBackendEngine(),
		BackendTypeCounts: p.countBackendsByType(),
		Backends:          make([]types.BackendMetrics, 0, len(backendsCopy)),
		// R757: порог температуры GPU — в состояние кластера, чтобы панель
		// показывала тот же порог, по которому балансер пишет soft-WARN.
		GPUMaxTemp: p.config.Resources.GPU.MaxTemperature,
	}

	state.TotalRequests = atomic.LoadInt64(&p.totalRequests)
	// D4.2: попытки (успех + отказ) — иначе при отказах панель показывала 0,
	// хотя клиенты уже получали 503 и ждали в очереди.
	state.TotalAttempts = atomic.LoadInt64(&p.totalAttempts)

	// R1212: physical/eligible VRAM totals are accumulated by unique GPU UUID
	// set so two containers on one card do not double-count hardware.
	physicalGPUs := map[string]capacityGPUEntry{}
	eligibleGPUs := map[string]capacityGPUEntry{}
	for id, backendState := range backendsCopy {

		// R571 (R495 S4): вердикты «во что упёрлась карта» — в снапшот кластера, чтобы
		// карточка бэкенда показывала причину и подсказку, а не только проценты.
		// Взяты из того же трекера, что публикует /api/metrics (один источник).
		bottleneckByIdR571 := p.bottleneckSnapshotR495()
		throughputByIdR598 := p.throughputSnapshotR598()

		backendState.mu.Lock()
		status := backendState.Backend.Status
		hasAgent := backendState.Backend.HasAgent
		prediction := backendState.Prediction
		// R66d (2026-09-22): копию Backend снимаем ЗДЕСЬ, под state.mu.
		// Раньше она снималась ниже (после Unlock), и детектор гонок ловил
		// чтение *state.Backend параллельно с записью state.Backend.HasAgent
		// из фонового agent-timeout-чекера.
		backendConfig := *backendState.Backend
		backendState.mu.Unlock()

		if status == types.StatusHealthy {
			state.HealthyBackends++
		}
		donorRole := strings.TrimSpace(backendConfig.Role) == types.BackendRoleDonor ||
			p.isDonorR304(id) || p.isSelfDeclaredDonorR824(id)
		groupWorker := p.isGroupWorkerR92(id)
		layoutReserved := false
		if master := p.donorMasterIDR304(id); master != "" && p.RPCLayoutActive(master) {
			layoutReserved = true
		}
		shadowExcluded, shadowReasons := classifyBackendUseShadow(status, backendConfig.Disabled, donorRole, groupWorker, layoutReserved)
		if shadowExcluded {
			state.ShadowExcludedBackends++
		} else {
			state.ShadowUsableBackends++
		}

		// R71: единое правило вместимости (нода-саморегистрация → n_parallel,
		// иначе операторский runtime-лимит, иначе статический max).
		maxConcurrent, capacitySource := backendConfig.ResolveCapacity()
		// Адаптивный таймаут
		effectiveTimeout := getEffectiveTimeout(backendState, p.config.Balancing.RequestTimeout)
		runtimeTimeout := getRuntimeRequestTimeout(backendState)

		metrics := types.BackendMetrics{
			ID:        id,
			Timestamp: time.Now().UTC(),
			Status:    status,
			HasAgent:  hasAgent,
			Host:      backendConfig.Host,
			// R-MultiHost (2026-10-07): узел-владелец едет в метрики — по нему
			// де-дупликация различает две машины, объявившие одинаковый host.
			NodeAddr:                     backendConfig.NodeAddr,
			OllamaPort:                   backendConfig.OllamaPort,
			CppWorkerPort:                backendConfig.CppWorkerPort,
			BackendType:                  backendConfig.Type,
			GPU:                          types.GPUMetrics{},
			System:                       types.SystemMetrics{},
			Ollama:                       types.OllamaMetrics{RunningModels: []types.RunningModel{}},
			MaxConcurrentRequests:        maxConcurrent,
			RuntimeMaxConcurrentRequests: backendConfig.OperatorCapacityLimit(),
			MaxModels:                    backendConfig.MaxModels,
			RuntimeMaxModels:             backendConfig.RuntimeMaxModels,
			RuntimeCapacityOperatorSet:   backendConfig.RuntimeCapacityOperatorSet,
			NodeClaimedCapacity:          backendConfig.NodeClaimedCapacity,
			MaxConcurrentRequestsSource:  capacitySource,
			// R83-fix (2026-10-09): вместимость, которую балансер РЕАЛЬНО
			// применяет (см. Backend.EffectiveMaxConcurrentRequests), и фактические
			// слоты загруженной модели. Вместе они дают WebUI возможность
			// предупредить «потенциал параллельности не раскрыт», не угадывая
			// приоритет резолвера в JS (при LB_CAPACITY_FROM_MODEL_SLOTS=true
			// maxConcurrentRequests — уже статический, а вместимость = слотам).
			EffectiveMaxConcurrentRequests: maxConcurrent,
			RuntimeModelSlots:              backendConfig.RuntimeModelSlots,
			RuntimeModelSlotsByModel:       cloneModelSlotsR1071(backendConfig.RuntimeModelSlotsByModel),
			RequestTimeout:                 backendConfig.RequestTimeout,
			RuntimeRequestTimeout:          runtimeTimeout,
			EffectiveTimeout:               effectiveTimeout,
			// R250 (2026-10-28): «не использовать бэкенд» — копия операторского
			// решения в снапшоте кластера. Панель рисует состояние из него, и без
			// этих полей выключенный узел выглядел бы рабочим.
			Disabled:               backendConfig.Disabled,
			DisabledReason:         backendConfig.DisabledReason,
			DisabledSince:          disabledSinceRFC3339(backendConfig.DisabledAt),
			ShadowExcluded:         shadowExcluded,
			ShadowExclusionReasons: shadowReasons,
			BottleneckKind:         string(bottleneckByIdR571[id].Kind),
			BottleneckAdvice:       bottleneckByIdR571[id].Advice,
			// R598 (R495 S2b): средние скорости — данные, не решение.
			PrefillTpsEma:     throughputByIdR598[id].PrefillTPS,
			DecodeTpsEma:      throughputByIdR598[id].DecodeTPS,
			ThroughputSamples: throughputByIdR598[id].DecodeCount,
		}

		// R-Image (2026-10-02): image-бэкенд обязан быть виден в Monitor/WebUI
		// со своим ПОРТОМ и МОДЕЛЯМИ. У текстовых бэкендов это Ollama/LlamaCpp-
		// метрики, у image-воркера — свой контракт (/api/image/models), который
		// уже опрашивает поллер image_resources для гейта VRAM. Без этих двух
		// полей оператор видел image-бэкенд «пустой строкой» без порта и моделей.
		if backendConfig.Type == types.BackendTypeImage {
			metrics.ImagePort = backendConfig.EffectiveImagePort()
			metrics.Image = p.imageRes.clusterSnapshot(id)
		}

		// R66d (2026-09-22): снапшот под RLock. Раньше указатель брался из карты
		// без блокировки, а ниже идёт range по RunningModels — гонка с писателями
		// (heartbeat/updateRunningModelInMetrics), которую ловил -race.
		if agentMetrics, ok := p.metricsMgr.SnapshotBackendMetrics(id); ok {
			// Сохраняем конфигурационные поля из backendConfig до перезаписи agent-метрик
			savedHost := metrics.Host
			savedNodeAddr := metrics.NodeAddr
			savedOllamaPort := metrics.OllamaPort
			savedMaxConcurrent := metrics.MaxConcurrentRequests
			// R83-fix (2026-10-09): эти два поля посчитаны из backendConfig выше и
			// в agent-метриках отсутствуют — без восстановления их затирала
			// перезапись `metrics = *agentMetrics` (живая проверка: /api/v1/cluster
			// не отдавал ни effectiveMaxConcurrentRequests, ни runtimeModelSlots, и
			// баннер «потенциал параллельности не раскрыт» не мог появиться).
			savedEffectiveMaxConcurrent := metrics.EffectiveMaxConcurrentRequests
			savedRuntimeModelSlots := metrics.RuntimeModelSlots
			savedRuntimeModelSlotsByModel := metrics.RuntimeModelSlotsByModel
			savedRuntimeMaxConcurrent := metrics.RuntimeMaxConcurrentRequests
			savedMaxModels := metrics.MaxModels
			savedRuntimeMaxModels := metrics.RuntimeMaxModels
			savedRuntimeCapacityOperatorSet := metrics.RuntimeCapacityOperatorSet
			savedNodeClaimedCapacity := metrics.NodeClaimedCapacity
			savedCapacitySource := metrics.MaxConcurrentRequestsSource
			savedCppWorkerPort := backendConfig.CppWorkerPort
			savedLlamaCpp := metrics.LlamaCpp
			// R1196: agent metrics do not carry the operator disable/shadow
			// fields; without restoring them the cluster snapshot lost
			// disabled/disabledReason and the P0 shadow classification.
			savedDisabled := metrics.Disabled
			savedDisabledReason := metrics.DisabledReason
			savedDisabledSince := metrics.DisabledSince
			savedShadowExcluded := metrics.ShadowExcluded
			savedShadowReasons := metrics.ShadowExclusionReasons

			metrics = *agentMetrics

			// Восстанавливаем конфигурационные поля — агент не отправляет их
			metrics.Host = savedHost
			metrics.NodeAddr = savedNodeAddr
			metrics.OllamaPort = savedOllamaPort
			metrics.MaxConcurrentRequests = savedMaxConcurrent
			metrics.EffectiveMaxConcurrentRequests = savedEffectiveMaxConcurrent
			metrics.RuntimeModelSlots = savedRuntimeModelSlots
			metrics.RuntimeModelSlotsByModel = savedRuntimeModelSlotsByModel
			metrics.RuntimeMaxConcurrentRequests = savedRuntimeMaxConcurrent
			metrics.MaxModels = savedMaxModels
			metrics.RuntimeMaxModels = savedRuntimeMaxModels
			metrics.RuntimeCapacityOperatorSet = savedRuntimeCapacityOperatorSet
			metrics.NodeClaimedCapacity = savedNodeClaimedCapacity
			metrics.MaxConcurrentRequestsSource = savedCapacitySource
			metrics.CppWorkerPort = savedCppWorkerPort
			metrics.Status = status
			metrics.HasAgent = hasAgent
			metrics.Prediction = prediction
			// Round 15 (2026-07-10): ВАЖНО — восстановить ID. Без этого
			// metrics.ID остаётся от старого agent handler'а (использовал
			// agentID как ID — "cppworker-gpu-bundled-agent"). После Round 12
			// dedup attach бэкенд имеет другой ID ("cppworker-gpu-bundled"),
			// но кеш метрик может содержать старый ID → listBackends не находит
			// соответствия в metricsMap (разные ключи) → пустые GPU/VRAM/CPU.
			metrics.ID = id
			metrics.Disabled = savedDisabled
			metrics.DisabledReason = savedDisabledReason
			metrics.DisabledSince = savedDisabledSince
			metrics.ShadowExcluded = savedShadowExcluded
			metrics.ShadowExclusionReasons = savedShadowReasons

			// Мерджим llama.cpp метрики из отдельного кэша metricsMgr.llamaMetrics[id].
			// agentMetrics приходит от Ollama-agent и не содержит данных о
			// llama.cpp бэкендах (его LoadedModels и т.д.). Без этого merge
			// в WebUI и API /api/v1/gguf/backends список моделей llama.cpp
			// бэкенда был бы пустым.
			// R66d (2026-09-22): и здесь снапшот — LoadedModels дописывается
			// писателями на месте под metricsMgr.mu, а этот код работает уже
			// после разблокировки.
			if lm, ok := p.metricsMgr.SnapshotLlamaCppMetrics(id); ok {
				metrics.LlamaCpp = *lm
			} else {
				metrics.LlamaCpp = savedLlamaCpp
			}
			// Сохраняем BackendType из конфигурации бэкенда (источник истины)
			// Агент может не иметь доступа к GPU в контейнере, но конфиг знает тип
			if backendConfig.Type != "" {
				metrics.BackendType = backendConfig.Type
			} else if metrics.BackendType == "" {
				// Обратная совместимость: определяем тип по эвристике
				// llama.cpp-бэкенды имеют CppWorkerPort > 0
				if backendConfig.CppWorkerPort > 0 {
					metrics.BackendType = types.BackendTypeLlamaCpp
				} else {
					metrics.BackendType = types.BackendTypeOllama
				}
			}
			// R91 (2026-10-09): ОДНА модель — ОДИН источник в cluster state.
			//
			// Загруженную llama.cpp-модель балансер пишет в ДВА места:
			//   * updateRunningModelInMetrics (proxy_request.go) добавляет её в
			//     Ollama-совместимую проекцию metrics.Ollama.RunningModels — она нужна
			//     для /api/ps: клиенты Ollama иначе не увидят модель до следующего
			//     heartbeat агента. У проекции есть только имя: size/vram/expiresAt
			//     нулевые (expiresAt = 0001-01-01, то есть «истёк»);
			//   * updateLlamaCppRunningModelInMetrics + поллер наполняют
			//     LlamaCpp.LoadedModels — это реальные данные (путь, размер, ctx,
			//     квантование, архитектура).
			//
			// В cluster state уезжали ОБА списка, и WebUI рисовал одну модель ДВУМЯ
			// карточками одного и того же бэкенда: из проекции — с прочерками,
			// «(сведения ещё не получены)» и «⌛ Истёк», из loadedModels — с данными.
			// Оператор видел «дублирование и разные данные у одного агента».
			//
			// Поэтому: есть loadedModels — проекцию в ответ НЕ отдаём (единственный
			// источник — llamaCpp). Пустое loadedModels (поллер ещё не успел) оставляем
			// как есть: тогда проекция — единственный источник, дублировать нечего.
			// Сама проекция в metricsMgr остаётся нетронутой, поэтому /api/ps и
			// внутренняя логика (выбор бэкенда, scoring) работают как прежде.
			hasLoadedModels := false
			for _, m := range metrics.LlamaCpp.LoadedModels {
				// R119: «загружена» — только state, нормализованный в loaded.
				// Модель в состоянии loading (загрузка в полёте) ещё не
				// обслуживает запросы, и подавать её в metrics.Models как
				// загруженную — тот же дефект, что и жёсткий status="loaded"
				// в /api/v1/gguf/backends: оператор видит «загружено», пока
				// cppworker сообщает state="loading", context_size=0.
				if m.Name != "" && types.ModelStateUsable(m.State) {
					hasLoadedModels = true
					break
				}
			}
			metrics.Models = make([]string, 0, len(metrics.Ollama.RunningModels)+len(metrics.LlamaCpp.LoadedModels))
			if hasLoadedModels {
				for _, m := range metrics.LlamaCpp.LoadedModels {
					if types.ModelStateUsable(m.State) {
						metrics.Models = append(metrics.Models, m.Name)
					}
				}
				metrics.Ollama.RunningModels = nil
			} else {
				for _, m := range metrics.Ollama.RunningModels {
					metrics.Models = append(metrics.Models, m.Name)
				}
			}
			if metrics.GPU.MemoryTotal > 0 {
				metrics.VRAMUsagePercent = float64(metrics.GPU.MemoryUsed) / float64(metrics.GPU.MemoryTotal) * 100
				metrics.VRAMTotalGB = float64(metrics.GPU.MemoryTotal) / 1024.0
				metrics.VRAMUsedGB = float64(metrics.GPU.MemoryUsed) / 1024.0
			}
			if metrics.System.MemoryTotal > 0 {
				metrics.MemoryUsagePercent = float64(metrics.System.MemoryUsed) / float64(metrics.System.MemoryTotal) * 100
			}
			state.ActiveRequests += agentMetrics.Ollama.ActiveRequests
			backendState.mu.Lock()
			if backendState.CalculatedRPS > 0 {
				state.RPS += backendState.CalculatedRPS
				metrics.Ollama.RequestsPerSecond = backendState.CalculatedRPS
			} else {
				state.RPS += agentMetrics.Ollama.RequestsPerSecond
			}
			metrics.Ollama.TotalRequests = atomic.LoadInt64(&backendState.TotalRequests)
			backendState.mu.Unlock()
			state.TotalGPUUsage += agentMetrics.GPU.UsagePercent
		} else {
			// R501 / аудит C-5: раньше здесь стояло
			// `metrics.MaxConcurrentRequests = backendConfig.MaxConcurrentReqs` —
			// и бэкенд БЕЗ агента отдавал статическую вместимость рядом с
			// эффективной (посчитанной выше той же итерацией). Панель считала
			// загрузку по статике: узел с n_parallel=1 и статикой 4 выглядел
			// загруженным на 25% при полной занятости. Оба поля снапшота — это
			// вместимость, которую балансер РЕАЛЬНО применяет; статика остаётся
			// только в конфиге (GET /api/v1/backends → maxConcurrentRequestsSource).
			backendState.mu.Lock()
			metrics.Ollama.TotalRequests = atomic.LoadInt64(&backendState.TotalRequests)
			backendState.mu.Unlock()
		}

		// --- Мердж llama.cpp метрик из отдельного кэша metricsMgr.llamaMetrics[id] ---
		// agentMetrics приходит от Ollama-agent и не содержит данных о
		// llama.cpp бэкендах (его LoadedModels и т.д.). Без этого merge
		// в WebUI и API /api/v1/gguf/backends список моделей llama.cpp
		// бэкенда был бы пустым.
		//
		// Merge выполняется ВСЕГДА — и для бэкендов с Ollama-агентом, и без него
		// (типичный случай: cppworker без агента, метрики приходят через
		// llamaCppMetricsPoller, который пишет напрямую в metricsMgr.llamaMetrics).
		if lm, ok := p.metricsMgr.SnapshotLlamaCppMetrics(id); ok && lm != nil {
			metrics.LlamaCpp = *lm
		}

		// R883 (2026-12-12): снапшот «последнего известного» вклада узлов и картина
		// «сколько слоёв держит донор» — для Monitor, а не для решений.
		//
		// Живой симптом после R881g: у загруженной модели Monitor показывал
		// remote_free=0, и это читалось как «у донора 0 памяти». Ноль ожидаем —
		// rpc-server донора занят, живой замер невозможен, — но последний
		// измеренный снимок в метриках ЕСТЬ (vramRemoteLastKnown*, R348), и панель
		// обязана показать его с возрастом, не выдавая за живое. Возраст
		// пересчитывается здесь, на чтении: от поллера приходит возраст на момент
		// ЕГО ответа, а с тех пор могло пройти больше.
		//
		// Заполняется для КАЖДОГО бэкенда и БЕЗ агента (cppworker-типовой случай):
		// SnapshotLlamaCppMetrics выше читает кэш поллера, а не push агента.
		// Known=false — «снимка/метрик нет», а не «память донора 0».
		pollAge := time.Duration(0)
		if d, okPoll := p.metricsMgr.LlamaCppPollAge(id, state.Timestamp); okPoll {
			pollAge = d
		}
		metrics.RpcRemoteLastKnown = rpcRemoteLastKnownR883(&metrics.LlamaCpp, pollAge)
		metrics.DonorServes = donorServesFromR877R883(p.DonorServesR877(id))

		// R119 (2026-10-15, пункт 4): происхождение параметров загрузки. Поллер
		// cppworker про provenance не знает (это знание балансера: какой слой
		// поставил значение), поэтому приписываем его здесь — тогда WebUI видит
		// источник рядом со значением и на этой ветке API, а не только на
		// /api/v1/gguf/backends.
		if len(metrics.LlamaCpp.LoadedModels) > 0 {
			for i := range metrics.LlamaCpp.LoadedModels {
				if prov := p.LoadProvenanceJSON(id, metrics.LlamaCpp.LoadedModels[i].Name); len(prov) > 0 {
					metrics.LlamaCpp.LoadedModels[i].Parameters = prov
				}
			}
		}

		// --- Round 32 #4 fix (2026-08-10): append LlamaCpp.LoadedModels в metrics.Models ---
		// До этого фикса `metrics.Models` (используется WebUI Monitor как `b.models`)
		// строился ТОЛЬКО из `Ollama.RunningModels` (line 127-130). Но для cppworker-бэкенда
		// (type=llama_cpp) реальные загруженные модели лежат в `LlamaCpp.LoadedModels`,
		// которые приходят из llamaCppMetricsPoller. Без этого merge — WebUI monitor
		// показывал "0 models" для cppworker, даже когда Qwen3-Instruct-2507 был загружен
		// с ctx=4096. Пользователь не мог ни увидеть модель, ни выгрузить её через UI
		// (action buttons в monitor читали `b.models`).
		//
		// Fix: добавляем имена из LlamaCpp.LoadedModels в metrics.Models (с dedup по имени,
		// на случай если одна и та же модель в обоих списках — например, если cppworker
		// и Ollama-agent оба видят её). Metrics.Models становится объединённым списком
		// загруженных моделей из всех источников, что соответствует UX-ожиданию "что
		// реально загружено на бэкенде".
		if len(metrics.LlamaCpp.LoadedModels) > 0 {
			seen := make(map[string]bool, len(metrics.Models))
			for _, m := range metrics.Models {
				seen[m] = true
			}
			for _, m := range metrics.LlamaCpp.LoadedModels {
				// R119: loading-модель не «реально загружена» — см. выше.
				if m.Name != "" && types.ModelStateUsable(m.State) && !seen[m.Name] {
					metrics.Models = append(metrics.Models, m.Name)
					seen[m.Name] = true
				}
			}
		}

		// --- WarmingUpModels для монитора ---
		backendState.mu.Lock()
		if len(backendState.WarmingUpModels) > 0 {
			metrics.WarmingUpModels = make([]string, 0, len(backendState.WarmingUpModels))
			for model := range backendState.WarmingUpModels {
				metrics.WarmingUpModels = append(metrics.WarmingUpModels, model)
			}
		}
		backendState.mu.Unlock()

		// R908: оценка локального аппаратного потенциала. Считается в конце,
		// когда уже сведены agent-метрики и llama.cpp-срез, но НЕ читает
		// RPC-поля и не влияет на выбор бэкенда. Узлы без данных получают
		// known=false — это «нечего оценивать», а не «ноль».
		potential := backendpotential.Evaluate(metrics)
		metrics.Potential = &potential
		// R1049: политика/рекомендация строгого помощника (железо + tool-нагрузка).
		metrics.Assistant = p.assistantInfoForR1049(&backendConfig, &potential)
		// R1061: unified per-backend runtime policy for the WebUI.
		metrics.RuntimePolicy = runtimePolicyInfoForBackendR1061(&backendConfig)

		// R1211: physical/eligible capacity totals. Physical is an observability
		// snapshot of all reporting backends; eligible follows the shadow
		// classification (disabled/roles/layout) so capacity expectations match
		// routing after global exclusion. Per-backend sums; shared-GPU containers
		// are intentionally not hardware-deduplicated here.
		if metrics.GPU.MemoryTotal > 0 {
			addGPU := func(dst map[string]capacityGPUEntry) {
				key := "backend:" + id
				if len(metrics.GPU.UUIDs) > 0 {
					uuids := append([]string(nil), metrics.GPU.UUIDs...)
					sort.Strings(uuids)
					key = "gpu:" + strings.Join(uuids, ",")
				}
				addCapacityGPU(dst, key, float64(metrics.GPU.MemoryTotal), float64(metrics.GPU.MemoryFree))
			}
			addGPU(physicalGPUs)
			if !metrics.ShadowExcluded {
				addGPU(eligibleGPUs)
			}
		}
		if metrics.System.MemoryTotal > 0 {
			state.PhysicalRAMTotalGB += float64(metrics.System.MemoryTotal) / 1024.0
			state.PhysicalRAMFreeGB += float64(metrics.System.MemoryFree) / 1024.0
		}
		if !metrics.ShadowExcluded && metrics.System.MemoryTotal > 0 {
			state.EligibleRAMTotalGB += float64(metrics.System.MemoryTotal) / 1024.0
			state.EligibleRAMFreeGB += float64(metrics.System.MemoryFree) / 1024.0
		}

		state.Backends = append(state.Backends, metrics)
	}

	// Фильтрация бэкендов по эффективному типу для WebUI/монитора
	for _, entry := range physicalGPUs {
		state.PhysicalVRAMTotalGB += entry.totalMB / 1024.0
		state.PhysicalVRAMFreeGB += entry.freeMB / 1024.0
	}
	for _, entry := range eligibleGPUs {
		state.EligibleVRAMTotalGB += entry.totalMB / 1024.0
		state.EligibleVRAMFreeGB += entry.freeMB / 1024.0
	}
	// При чистом кластере (все бэкенды одного типа) — возвращаем только их
	// При смешанном — возвращаем все
	effectiveType := p.getEffectiveBackendType()
	state.Backends = filterBackendsByEffectiveType(state.Backends, effectiveType)
	state.EffectiveBackendType = effectiveType

	// R909: /api/v1/cluster собирался обходом map p.backends, поэтому порядок
	// строк менялся между опросами. WebUI — это список с ключами по ID; без
	// стабильного порядка DOM-строки перескакивают, а состояние раскрытой
	// строки «переезжает» на другой бэкенд. Сортируем по ID как по контракту.
	sort.SliceStable(state.Backends, func(i, j int) bool {
		return state.Backends[i].ID < state.Backends[j].ID
	})

	// --- RecentClients для монитора ---
	state.RecentClients = p.getRecentClients()
	// R1108: тот же снимок in-flight, что читают сессии/монитор. Позволяет
	// отличить «действительно идёт ответ» от «клиент только что опрашивал /api/tags».
	state.ActiveRequestList = p.GetActiveRequestListR1108()
	// R1123: последние завершённые вызовы и накопленные токены по клиенту/сессии.
	state.RecentCalls = p.GetRecentCallsR1123()
	state.UsageByClient, state.UsageBySession = p.GetUsageTotalsR1123()

	// --- R-Image Phase 8 (2026-10-03): агрегат запросов к image-пулу ---
	// Monitor опрашивает именно /api/v1/cluster, поэтому панель «запросы к
	// image-бэкендам» получает счётчики и ленту из ТОГО ЖЕ ответа, без второго
	// запроса на каждом тике. Передаём уже собранный список бэкендов: внутри
	// p.mu.RLock повторный filterBackendsByType рискует самоблокировкой RWMutex.
	state.Image = p.imagePoolMetricsFrom(state.Backends)

	// --- R-Media (2026-11-27): агрегат медиа-запросов ---
	// Та же причина, что у image выше: Monitor опрашивает /api/v1/cluster.
	// Источник видимости — счётчик типов ДО фильтрации по эффективному типу:
	// на смешанном стенде медиа-строки могут выпасть из state.Backends, а
	// счётчики при этом обязаны остаться видимыми.
	state.Media = mediaPoolMetricsFrom(state.BackendTypeCounts)

	return state
}

// GetMetricsManager — возвращает менеджер метрик балансировщика (Шаг «отображение
// загрузки в мониторе»). Используется:
//   - internal API (handlers_internal.go) для callback'а /api/v1/internal/llama-model-loaded
//   - llamaCppMetricsPoller для записи в llamaMetrics cache
//   - cluster_state.go для мерджа llama.cpp метрик в GetClusterState.
//
// Потокобезопасно: сам MetricsManager имеет свой RWMutex, вызывающий код
// может безопасно читать/писать.
func (p *Proxy) GetMetricsManager() *MetricsManager {
	return p.metricsMgr
}

// GetNCtxReloadCoordinator — геттер для internal/api пакета.
//
// Round 34 (2026-08-12) Phase 3: используется в handleLlamaModelLoaded
// и handleLlamaModelUnloaded для синхронизации lastKnownNCtx с
// cppworker callbacks. Без этого preflight видел stale n_ctx после
// WebUI / manual reload модели на cppworker.
func (p *Proxy) GetNCtxReloadCoordinator() *NCtxReloadCoordinator {
	return p.nctxReload
}

// GetQueueStats - получение статистики очереди
func (p *Proxy) GetQueueStats() QueueStats {
	// R66d (2026-09-22): processed читаем атомарно — так его пишет
	// recordCompleted (atomic.AddInt64). Раньше здесь было обычное чтение поля,
	// которое инкрементировалось под qm.mu, и -race ловил это как гонку
	// (Read at cluster_state.go:247 vs Write in QueueManager.recordCompleted).
	processed := atomic.LoadInt64(&p.queueMgr.processed)
	// NOTE: не держим p.queueMgr.mu — эти поля либо init-only (numWorkers,
	// timeout), либо atomic (processed).
	// Round 34 bug: я случайно добавил p.queueMgr.mu.Unlock() без matching
	// Lock() → Go runtime panic "sync: unlock of unlocked mutex" через
	// 75 минут uptime (crashed, webui 502, ECONNREFUSED для Cline).
	// Удалено.

	// Вычисляем среднее время ожидания из истории завершённых запросов
	var avgWaitMs int64
	p.queueMgr.historyMu.RLock()
	if len(p.queueMgr.completedHistory) > 0 {
		// Берём последние 100 записей для актуального среднего
		history := p.queueMgr.completedHistory
		start := 0
		if len(history) > 100 {
			start = len(history) - 100
		}
		var totalMs int64
		count := 0
		for i := start; i < len(history); i++ {
			totalMs += history[i].WaitTimeMs
			count++
		}
		if count > 0 {
			avgWaitMs = totalMs / int64(count)
		}
	}
	p.queueMgr.historyMu.RUnlock()

	return QueueStats{
		// R117: в отчёт идёт РЕАЛЬНЫЙ бюджет ожидания (max(admission, auto-load)):
		// UI показывает wait_max_sec именно как предел ожидания запроса.
		Admission: p.admission.stats(p.admissionWaitBudget()),
		// D4.1 (2026-11-25): слагаемые бюджета — рядом, чтобы «900» не читалось
		// как лимит очереди. admission_wait_max_sec — только ожидание слота,
		// auto_load_wait_sec — ожидание загрузки модели, request_wait_budget_sec —
		// их максимум (он же admission.wait_max_sec).
		AdmissionWaitMaxSec:  int(p.admissionWaitTimeout().Seconds()),
		AutoLoadWaitSec:      int(AutoLoadWaitTimeout().Seconds()),
		RequestWaitBudgetSec: int(p.admissionWaitBudget().Seconds()),
		// R78: current_size — сколько запросов ЖДЁТ слот в единой
		// (admission-)очереди; legacy-канал QueueManager удалён, поэтому раньше
		// здесь всегда был 0 и панель очереди показывала пустоту.
		CurrentSize:        p.admissionWaiting(),
		MaxSize:            p.queueMgr.maxSize,
		Processed:          processed,
		WaitTimeAvgMs:      avgWaitMs,
		DispatchByAffinity: atomic.LoadInt64(&p.queueMgr.dispatchAffinity),
		DispatchByLoad:     atomic.LoadInt64(&p.queueMgr.dispatchLoad),
		DispatchByConfig:   atomic.LoadInt64(&p.queueMgr.dispatchConfig),
		// R98 (S8): image-нагрузка видна на странице очереди, а не только в
		// /api/v1/metrics (nil — если image-путь на стенде не используется).
		Image: p.imageQueueStatsR98(),
		// R493-12p (этап 4): ожидающие ПОЯВЛЕНИЯ бэкенда (путь обработчиков) тоже
		// видны оператору. До правки /queue отдавал только admission-очередь, и
		// запрос, стоящий на /v1, выглядел как «ничего не происходит».
		BackendWait: backendWaitStatsR403(),
		// R700: причины, по которым очередь не рассасывается (диск/RAM/VRAM/окно/
		// слоты) — с числами и одним уведомлением на узел. Снимок живёт в Proxy
		// (gate_notices.go) и обновляется при каждом заходе в очередь и при
		// ответе 503, поэтому здесь только копия.
		Gates: p.queueGateStatsR700(),
	}
}

// admissionWaiting — сколько запросов сейчас ждут свободный слот (единая
// очередь). nil-safe: Proxy без admission-очереди (юнит-тесты) → 0.
func (p *Proxy) admissionWaiting() int {
	if p == nil || p.admission == nil {
		return 0
	}
	return p.admission.waitingCount()
}

// GetQueueHistory - получение истории выполненных запросов
func (p *Proxy) GetQueueHistory() []map[string]interface{} {
	p.queueMgr.historyMu.RLock()
	defer p.queueMgr.historyMu.RUnlock()

	result := make([]map[string]interface{}, 0, len(p.queueMgr.completedHistory))
	for _, req := range p.queueMgr.completedHistory {
		result = append(result, map[string]interface{}{
			"model":        req.Model,
			"target":       req.Target,
			"enqueued":     req.Enqueued.UTC().Format(time.RFC3339),
			"completed_at": req.CompletedAt.UTC().Format(time.RFC3339),
			"wait_time_ms": req.WaitTimeMs,
		})
	}
	return result
}

// GetQueuePendingRequests — получение списка ожидающих запросов в очереди
func (p *Proxy) GetQueuePendingRequests() []map[string]interface{} {
	return p.queueMgr.getPendingDTOs()
}

// GetQueueProcessingRequests — получение списка обрабатываемых запросов из очереди
func (p *Proxy) GetQueueProcessingRequests() []map[string]interface{} {
	return p.queueMgr.getProcessingDTOs()
}

// GetDirectProcessingRequests — получение списка прямых запросов (не через очередь),
// обрабатываемых напрямую на бэкендах. Это позволяет монитору показывать полную картину.
func (p *Proxy) GetDirectProcessingRequests() []map[string]interface{} {
	p.mu.RLock()
	defer p.mu.RUnlock()

	result := make([]map[string]interface{}, 0)
	now := time.Now()

	for id, state := range p.backends {
		state.mu.Lock()
		active := state.ActiveReqs
		state.mu.Unlock()

		if active > 0 {
			// Получаем модель из метрик если доступна
			model := "-"
			p.metricsMgr.mu.RLock()
			if m, ok := p.metricsMgr.metrics[id]; ok && len(m.Ollama.RunningModels) > 0 {
				model = m.Ollama.RunningModels[0].Name
			}
			p.metricsMgr.mu.RUnlock()

			for i := 0; i < active; i++ {
				result = append(result, map[string]interface{}{
					"model":      model,
					"enqueued":   now.UTC().Format(time.RFC3339),
					"waitTimeMs": 0,
					"target":     id,
					"status":     "processing",
					"source":     "direct",
				})
			}
		}
	}
	return result
}

// GetDispatchStats - получение агрегированных dispatch-метрик
func (p *Proxy) GetDispatchStats() map[string]int64 {
	return map[string]int64{
		"dispatch_by_affinity": atomic.LoadInt64(&p.queueMgr.dispatchAffinity),
		"dispatch_by_load":     atomic.LoadInt64(&p.queueMgr.dispatchLoad),
		"dispatch_by_config":   atomic.LoadInt64(&p.queueMgr.dispatchConfig),
	}
}

// ResetDispatchCounters - сброс dispatch counters (для ротации метрик)
func (p *Proxy) ResetDispatchCounters() {
	atomic.StoreInt64(&p.queueMgr.dispatchAffinity, 0)
	atomic.StoreInt64(&p.queueMgr.dispatchLoad, 0)
	atomic.StoreInt64(&p.queueMgr.dispatchConfig, 0)
}

// GetSessions - получение всех сессий
func (p *Proxy) GetSessions() []*types.Session {
	return p.sessionMgr.GetAll()
}

// GetSessionSnapshotsR910 — копии сессий под блокировкой для API/UI.
// В отличие от GetSessions не отдаёт общий указатель, поэтому новые поля
// (chat, active-stream) безопасно читать во время параллельного Set.
func (p *Proxy) GetSessionSnapshotsR910() []types.Session {
	if p == nil || p.sessionMgr == nil {
		return nil
	}
	sessions := p.sessionMgr.GetAllSnapshots()
	// R910: отдать UI, какой чат владеет копией backend+model этой сессии.
	// Сами снимки берутся под замком SessionManager и уже после этого
	// обогащаются ownership-полями (отдельный modelOwnersMu).
	for i := range sessions {
		s := &sessions[i]
		if s.BackendID == "" || s.Model == "" {
			continue
		}
		mode := p.EffectiveOwnershipModeR1109(s.BackendID, s.Model)
		owner, ok := p.ModelOwnershipR910(s.BackendID, s.Model)
		if ok && ownershipModeOfR910(owner) == modelOwnershipModeSharedR1109 {
			mode = modelOwnershipModeSharedR1109
		}
		s.OwnershipMode = mode
		s.ConfigAuthority = p.EffectiveConfigAuthorityR1109(s.BackendID, s.Model)
		if ok && owner.ConfigAuthority != "" && mode != modelOwnershipModeSharedR1109 &&
			ownershipLeaseActiveR910(owner) {
			s.ConfigAuthority = owner.ConfigAuthority
		}
		if !ok {
			continue
		}
		// R1109: Chat* в записи — это loadInitiator. В shared-режиме он
		// показывается отдельно и никогда не даёт chat-прав на общую копию.
		s.LoadInitiatorChatID = owner.ChatID
		s.LoadInitiatorChatKey = owner.ChatKey
		s.LoadInitiatorChatSource = owner.ChatSource
		if mode == modelOwnershipModeSharedR1109 || !ownershipLeaseActiveR910(owner) {
			continue
		}
		s.ModelOwnerChatID = owner.ChatID
		s.ModelOwnerChatKey = owner.ChatKey
		s.ModelOwnerChatSource = owner.ChatSource
		if !owner.LeaseUntil.IsZero() {
			lease := owner.LeaseUntil
			s.ModelOwnerLeaseUntil = &lease
		}
		s.IsModelOwner = owner.ChatKey != "" && owner.ChatKey == s.ChatKey
	}
	return sessions
}

// DeleteSession - удаление сессии
func (p *Proxy) DeleteSession(id string) bool {
	return p.sessionMgr.Delete(id)
}

// ClearSessions - очистка всех сессий
func (p *Proxy) ClearSessions() {
	p.sessionMgr.Clear()
}

// GetPrediction - получение прогноза для бэкенда
func (p *Proxy) GetPrediction(backendID string) types.Prediction {
	p.mu.RLock()
	defer p.mu.RUnlock()

	if state, ok := p.backends[backendID]; ok {
		return state.Prediction
	}
	return types.Prediction{
		SecondsToCritical: -1,
		CriticalReason:    "none",
	}
}

// SubscribeEvents — подписка на события, возвращает канал и ID подписки
func (p *Proxy) SubscribeEvents() (string, <-chan types.Event) {
	return p.eventBus.Subscribe()
}

// UnsubscribeEvents — отписка от событий
func (p *Proxy) UnsubscribeEvents(id string) {
	p.eventBus.Unsubscribe(id)
}

// PublishEvent — публикация события всем подписчикам (неблокирующая)
func (p *Proxy) PublishEvent(ev types.Event) {
	p.eventBus.Publish(ev)
}

// GetUnloadScheduler — получение планировщика выгрузки.
//
// R502 / аудит X-1: сеттера `SetUnloadScheduler` больше нет. Планировщик —
// единственный объект, созданный прокси; подмена указателя снаружи и была
// причиной второго, «мёртвого» цикла выгрузки (его `lastUsed` не обновлялся,
// потому что RecordModelUse идёт через указатель прокси).
func (p *Proxy) GetUnloadScheduler() *UnloadScheduler {
	return p.unloadScheduler
}

// R499 / аудит S-1 (2026-11-19): тюнер весов УДАЛЁН (файл weight_tuner.go).
//
// Он правил свои TuningWeights по successRate/avgLatency, но скорринг читает
// p.config.Balancing.Scoring — то есть поправленные веса не влияли НИ НА ОДНО
// решение; GetWeights встречался только в тестах. Плюс RecordOutcome
// вызывается лишь в generic-пути /api/* (proxy_request.go), а на llama.cpp-пути
// (handler-путь, которым ходят Cline/OpenWebUI) недостижим. Вместо «подключить»
// выбран вариант владельца «удалить»: иначе это была бы ещё одна настройка без
// потребителя — ровно класс S-1 из аудита.

// CandidateGroupDTO — DTO для группы кандидатов (приоритет + список бэкендов)
type CandidateGroupDTO struct {
	Priority   int      `json:"priority"`
	Label      string   `json:"label"`
	BackendIDs []string `json:"backend_ids"`
}

// ModelCandidatesDTO — DTO для кандидатов по одной модели
type ModelCandidatesDTO struct {
	Model    string              `json:"model"`
	Groups   []CandidateGroupDTO `json:"groups"`
	Total    int                 `json:"total"`     // общее количество бэкендов-кандидатов
	HasReady bool                `json:"has_ready"` // есть ли P1 (LOADED)
}

// GetCandidates — получение кандидатов для всех моделей, известных системе
// Вызывает expandCandidates для каждой модели и возвращает результаты
func (p *Proxy) GetCandidates() []ModelCandidatesDTO {
	// Собираем уникальные модели из всех источников
	modelSet := make(map[string]bool)

	// Модели из running models на бэкендах
	p.mu.RLock()
	for _, state := range p.backends {
		state.mu.Lock()
		for model := range state.WarmingUpModels {
			modelSet[model] = true
		}
		state.mu.Unlock()
	}
	p.mu.RUnlock()

	// Модели из метрик
	p.metricsMgr.mu.RLock()
	for _, m := range p.metricsMgr.metrics {
		for _, rm := range m.Ollama.RunningModels {
			if rm.Name != "" {
				modelSet[rm.Name] = true
			}
		}
	}
	p.metricsMgr.mu.RUnlock()

	if len(modelSet) == 0 {
		return nil
	}

	priorityLabels := map[int]string{
		1: "LOADED",
		2: "WARMING",
		3: "FREE",
		4: "FALLBACK",
	}

	result := make([]ModelCandidatesDTO, 0, len(modelSet))
	for model := range modelSet {
		groups := p.expandCandidates(model, nil)
		dto := ModelCandidatesDTO{
			Model:  model,
			Groups: make([]CandidateGroupDTO, 0, len(groups)),
		}

		for _, g := range groups {
			label, ok := priorityLabels[g.Priority]
			if !ok {
				label = fmt.Sprintf("P%d", g.Priority)
			}
			dto.Groups = append(dto.Groups, CandidateGroupDTO{
				Priority:   g.Priority,
				Label:      label,
				BackendIDs: g.BackendIDs,
			})
			dto.Total += len(g.BackendIDs)
			if g.Priority == 1 && len(g.BackendIDs) > 0 {
				dto.HasReady = true
			}
		}

		// Не показываем модели без кандидатов
		if dto.Total > 0 {
			result = append(result, dto)
		}
	}

	// Сортируем по имени модели для стабильного порядка
	sort.Slice(result, func(i, j int) bool {
		return result[i].Model < result[j].Model
	})

	return result
}
