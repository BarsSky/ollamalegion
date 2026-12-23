package balancer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/modelname"
	"ollama-loadbalancer/pkg/types"
)

// backendInfo — информация о бэкенде для внутреннего использования.
type backendInfo struct {
	id   string
	host string
	port int
}

// lastKnownModelsMu + lastKnownModels + lastKnownModelsAt — кэш последнего
// успешного ответа от /api/models per backend. Используется в
// queryCppWorkerModels при EOF/connection reset (cppworker моргнул на reload).
// TTL 30s (см. fallback в queryCppWorkerModels).
//
// ДО 2026-06-24 балансер просто возвращал nil, и ensureModelLoadedOnBackend
// зависал в `concurrent load already in progress, waiting` loop. Теперь мы
// возвращаем последний известный snapshot (модели, которые точно были загружены
// до reload) — polling корректно завершается при их появлении.

// ---------- Backend helpers (llama.cpp specific) ----------

// getLlamaCppBackends возвращает все healthy/degraded llama.cpp бэкенды
func (lr *LlamaCppRouter) getLlamaCppBackends() []backendInfo {
	allBackends := lr.proxy.GetAllBackends()
	result := make([]backendInfo, 0, len(allBackends))
	for _, b := range allBackends {
		if b.Status != types.StatusHealthy && string(b.Status) != "degraded" {
			continue
		}
		bt := normalizeBackendType(b.Type)
		if bt != types.BackendTypeLlamaCpp {
			continue
		}
		port := lr.proxy.getBackendPort(&b)
		result = append(result, backendInfo{
			id:   b.ID,
			host: b.Host,
			port: port,
		})
	}
	logger.Get().Debugw("getLlamaCppBackends",
		"total_backends", len(allBackends),
		"llamacpp_count", len(result),
	)
	return result
}

// findModelOnLlamaCppBackend ищет модель только среди llama.cpp бэкендов.
//
// R65d (2026-09-20) — ИСПРАВЛЕНИЕ ИСТОЧНИКА ДАННЫХ.
//
// Было: чтение из metricsMgr.metrics[id].LlamaCpp.LoadedModels. Но этот кэш
// НИКОГДА не заполняется загруженными моделями: все записи идут в
// metricsMgr.llamaMetrics (llamacpp_metrics_poller.go:324,
// metrics_manager.go:180,228, nctx_reload_handlers.go:884,
// proxy_request.go:1219), а metrics[id].LlamaCpp только ЧИТАЕТСЯ
// (cluster_state.go:110,167). Проверено: `grep -rn "LlamaCpp.LoadedModels ="` —
// ни одного присваивания.
//
// Следствие бага: функция ВСЕГДА возвращала "" (модель «не найдена»), поэтому
// вызывающий код падал в selectAnyLlamaCppHealthy() — то есть в мульти-бэкенд
// кластере запрос уходил на ПРОИЗВОЛЬНЫЙ здоровый узел, а не на тот, где модель
// уже загружена. Это вызывало лишние unload+load циклы (минуты на модель).
// На одном бэкенде баг маскировался: любой узел = нужный узел.
//
// Теперь читаем llamaMetrics — тот же источник, что уже используют handlePS
// (llamacpp_handlers_readonly.go:425) и handleTags (:50).
func (lr *LlamaCppRouter) findModelOnLlamaCppBackend(model string) string {
	if model == "" {
		return ""
	}

	lr.proxy.metricsMgr.mu.RLock()
	defer lr.proxy.metricsMgr.mu.RUnlock()

	for id, lm := range lr.proxy.metricsMgr.llamaMetrics {
		if lm == nil {
			continue
		}
		lr.proxy.mu.RLock()
		state, ok := lr.proxy.backends[id]
		lr.proxy.mu.RUnlock()
		if !ok || (state.Backend.Status != types.StatusHealthy && string(state.Backend.Status) != "degraded") {
			continue
		}
		// R304: донор своей копии держать не может, значит «найденная у него
		// модель» — нарушение, а не кандидат на обслуживание запроса.
		if lr.proxy.cannotHostModelR304(id) {
			continue
		}
		if normalizeBackendType(state.Backend.Type) != types.BackendTypeLlamaCpp {
			continue
		}
		for _, m := range lm.LoadedModels {
			// H8 (2026-10-09): нормализующее сравнение имён — как в
			// IsLlamaCppModelLoaded (num_ctx_resolver.go). Учитывает .gguf,
			// путь, регистр и Ollama-тег.
			//
			// БЫЛО: `m.Name == model || strings.TrimSuffix(m.Name, ".gguf") == model`.
			// Сырое сравнение не находило ТЁПЛЫЙ узел для клиента, зовущего
			// модель тегом/в другом регистре: запрос "gemma-4-e4b-it-q4_k_m:latest"
			// при загруженной "Gemma-4-E4B-it-Q4_K_M.gguf" не совпадал ни по
			// одной из двух веток, функция возвращала "" — и запрос уходил в
			// selectAnyLlamaCppHealthy (произвольный узел) вместо узла с моделью
			// в VRAM, что давало лишний unload+load (минуты на модель).
			if modelNameMatches(m.Name, model) {
				return id
			}
		}
	}
	return ""
}

// backendUnavailable — R82: бэкенд выпал из обслуживания (удалён из пула или
// не healthy). Нужен, чтобы не ждать загрузку модели на мёртвом узле и
// переехать на живую копию.
func (lr *LlamaCppRouter) backendUnavailable(backendID string) bool {
	if lr == nil || lr.proxy == nil || backendID == "" {
		return true
	}
	b := lr.proxy.GetBackend(backendID)
	if b == nil {
		return true
	}
	switch b.Status {
	case types.StatusHealthy:
		return false
	case types.StatusStarting:
		// Стартующий узел — не «мёртвый», но и не обслуживает: считаем
		// недоступным для переезда (переезд выберет здоровую копию).
		return true
	case types.StatusDraining:
		return true
	case types.StatusOffline:
		return true
	case types.StatusUnhealthy:
		return true
	case types.StatusOllamaUnavailable:
		return true
	default:
		// Неизвестный/legacy-статус: если не пул-статус, лучше не рисковать.
		return b.Status != types.BackendStatus("degraded")
	}
}

// selectLlamaCppBackendExcluding — R82: альтернативный бэкенд для переезда.
//
// Порядок: копии из группы репликации → бэкенд с загруженной моделью (кроме
// исключённых) → любой healthy llama.cpp-бэкенд.
func (lr *LlamaCppRouter) selectLlamaCppBackendExcluding(model string, exclude map[string]bool) string {
	if lr == nil || lr.proxy == nil {
		return ""
	}
	if model != "" && lr.proxy.replicationSelector != nil {
		for _, id := range lr.proxy.replicationSelector.GetGroupCandidates(model) {
			if exclude[id] || lr.backendUnavailable(id) {
				continue
			}
			// R304: группа репликации задана оператором и могла включить донора —
			// роль важнее состава группы, иначе запрос уходит в занятую память.
			if lr.proxy.cannotHostModelR304(id) {
				continue
			}
			return id
		}
	}
	if id := lr.proxy.findBackendWithModelExcluding(model, exclude, lr.proxy.getAllowedTypesList(types.BackendTypeLlamaCpp)); id != "" {
		return id
	}
	// R91 (2026-10-09): копии загруженной нет — берём узел, где файл модели есть
	// на диске (иначе переезд/загрузка на узел с пустым каталогом даёт 503
	// model_not_found; см. model_catalog.go).
	if id := lr.proxy.findLeastLoadedBackendWithModelOnDiskExcluding(model, exclude); id != "" {
		return id
	}
	for _, b := range lr.proxy.GetAllBackends() {
		if exclude[b.ID] {
			continue
		}
		if normalizeBackendType(b.Type) != types.BackendTypeLlamaCpp {
			continue
		}
		// R304: последний fallback не должен отдавать донора «просто потому, что
		// он healthy»: память узла занята слоями модели мастера.
		if lr.proxy.cannotHostModelR304(b.ID) {
			continue
		}
		if b.Status == types.StatusHealthy {
			return b.ID
		}
	}
	return ""
}

// autoloadWaitFailureR451 — что вернуть клиенту, когда ожидание загрузки не
// уложилось в бюджет. Второе значение: true — причина терминальная для этого
// запроса, false — загрузка реально идёт и клиенту честно сказать «подожди».
//
// ЗАЧЕМ ОТДЕЛЬНАЯ ФУНКЦИЯ. Живой дефект (R451, порт 18079): загрузку модели
// ОТЛОЖИЛИ, потому что на бэкенде шёл чужой стрим (R271/R292), а клиент получил
// текст «model … load started, waiting for cppworker to finish (~30-180s)» — то
// есть совет ждать работу, которую не начинали. Причина: typed-ошибку R292 не
// узнавали ни по тексту «model load failed», ни через канал loadDone (его уже
// вычитал waitForModelLoad), и она проваливалась в общий fallback.
//
// Здесь классификация собрана в одном месте и проверяется тестом: сначала
// «отложено» (самая частая причина в живом стенде), затем «настоящий провал
// загрузки», затем «провал пришёл по каналу».
func autoloadWaitFailureR451(waitErr error, loadDone <-chan error) (error, bool) {
	if waitErr == nil {
		return nil, false
	}
	// Отложено из-за живых стримов — не «идёт загрузка» и не «провал».
	if IsDestructiveDeferredR292(waitErr) {
		return waitErr, true
	}
	// Реальная ошибка загрузки — текст actionable (файла нет / n_ctx не влезает).
	if strings.Contains(waitErr.Error(), "model load failed") {
		return waitErr, true
	}
	// R82: ожидание истекло, а загрузка могла уже провалиться (например, DNS
	// «no such host» у выпавшего бэкенда) — отдаём причину вместо «подожди».
	if loadErr := drainLoadFailure(loadDone); loadErr != nil {
		return loadErr, true
	}
	return nil, false
}

// maxBackendFailoverAttempts — сколько альтернативных копий пробуем, прежде чем
// вернуть ошибку клиенту.
const maxBackendFailoverAttempts = 3

// ensureModelLoadedWithFailover — R82: загрузить модель на выбранном бэкенде, а
// если он выпал (недоступен/ошибка транспортного уровня) — переехать на другую
// копию модели вместо 503.
//
// Возвращает (backendID, err); backendID может отличаться от исходного —
// вызывающий обязан обновить заголовок X-Backend-ID.
func (lr *LlamaCppRouter) ensureModelLoadedWithFailover(
	backendID, modelName string, opts warmupOptions,
) (string, error) {
	_, err := lr.ensureModelLoadedOnBackend(backendID, modelName, opts)
	if err == nil {
		return backendID, nil
	}

	// R292: операция отложена из-за живых стримов — НЕ переезжаем на другой узел
	// и НЕ считаем это провалом загрузки.
	//
	// Почему без failover: причина — не «этот бэкенд плохой», а «сейчас он занят
	// чужим стримом». Переезд на другую копию означал бы загрузку модели на
	// другом узле (минуты) ради запроса, который через пару секунд обслужится
	// здесь же, и заодно занял бы VRAM на втором узле. Клиенту честнее сказать
	// «занято, повтори».
	if IsDestructiveDeferredR292(err) {
		ridLog(lr_recentCtx()).Infow("ensureModelLoadedWithFailover: destructive op deferred, not failing over",
			"backend", backendID, "model", modelName, "error", err)
		return backendID, err
	}

	exclude := map[string]bool{backendID: true}

	// (1) Бэкенд выпал: статус не healthy, узел не отвечает или ошибка
	// транспортного уровня — переезжаем на любую другую подходящую копию/узел
	// (с загрузкой при необходимости).
	if lr.backendUnavailable(backendID) || IsConnectionLevelError(err) || errors.Is(err, errBackendUnreachableR82) {
		if alt := lr.loadOnAlternativeWithFailover(backendID, modelName, opts, exclude); alt != "" {
			return alt, nil
		}
		return backendID, err
	}

	// (2) Загрузка не удалась/не уложилась в окно ожидания, но рядом есть ГОТОВАЯ
	// копия модели — обслуживаем с неё, а не заставляем клиента ждать и ретраить.
	if alt := lr.selectReadyModelCopyExcluding(modelName, exclude); alt != "" {
		logger.Get().Warnw(i18n.T("balancer.llamacpp_backend_helpers.r82_ready_copy_after_load_failure_warn"),
			"model", modelName, "from", backendID, "to", alt, "error", err)
		return alt, nil
	}
	return backendID, err
}

// loadOnAlternativeWithFailover — попытка загрузить модель на альтернативных
// бэкендах (до maxBackendFailoverAttempts). Возвращает ID бэкенда, на котором
// модель готова, либо "".
func (lr *LlamaCppRouter) loadOnAlternativeWithFailover(
	backendID, modelName string, opts warmupOptions, exclude map[string]bool,
) string {
	for attempt := 0; attempt < maxBackendFailoverAttempts; attempt++ {
		alt := lr.selectLlamaCppBackendExcluding(modelName, exclude)
		if alt == "" {
			return ""
		}
		// R82: копия уже готова (узел отвечает, метрики говорят «модель
		// загружена») — обслуживаем без загрузки и ожидания.
		if lr.backendReadyWithModelByMetrics(alt, modelName) {
			logger.Get().Warnw(i18n.T("balancer.llamacpp_backend_helpers.r82_ready_copy_after_backend_failure_warn"),
				"model", modelName, "from", backendID, "to", alt)
			return alt
		}
		if _, altErr := lr.ensureModelLoadedOnBackend(alt, modelName, opts); altErr == nil {
			logger.Get().Warnw(i18n.T("balancer.llamacpp_backend_helpers.r82_live_copy_after_backend_failure_warn"),
				"model", modelName, "from", backendID, "to", alt)
			return alt
		}
		exclude[alt] = true
	}
	return ""
}

// selectReadyModelCopyExcluding — R82: бэкенд, на котором модель УЖЕ загружена
// (переезд без ожидания загрузки).
func (lr *LlamaCppRouter) selectReadyModelCopyExcluding(model string, exclude map[string]bool) string {
	if lr == nil || lr.proxy == nil || model == "" {
		return ""
	}
	if lr.proxy.replicationSelector != nil {
		for _, id := range lr.proxy.replicationSelector.GetGroupCandidates(model) {
			if !exclude[id] && !lr.backendUnavailable(id) {
				return id
			}
		}
	}
	return lr.proxy.findBackendWithModelExcluding(model, exclude, lr.proxy.getAllowedTypesList(types.BackendTypeLlamaCpp))
}

// errBackendUnreachableR82 — cppworker не отвечает (порт закрыт/DNS/таймаут).
// Отдельная ошибка нужна, чтобы failover отличил «узел мёртв» от «модель не
// загрузилась».
var errBackendUnreachableR82 = errors.New("backend unreachable")

// backendReachable — R82: быстрая проверка, отвечает ли cppworker бэкенда.
//
// Нужна потому, что queryCppWorkerModels при недоступном узле отдаёт ПОСЛЕДНИЙ
// ИЗВЕСТНЫЙ снапшот («using last known snapshot»), и isModelReadyOnBackend мог
// решить «модель загружена» для уже мёртвого бэкенда. Тогда запрос уходил на
// мёртвый узел и падал 502 после retry (7 с), вместо переезда на живую копию —
// ровно это поймал CI на TestLlamaCppProxy_ErrorHandling_CppWorkerUnavailable.
func (lr *LlamaCppRouter) backendReachable(backendID string) bool {
	if lr == nil || lr.proxy == nil || backendID == "" {
		return false
	}
	baseURL := lr.proxy.backendHTTPAddrByID(backendID)
	if baseURL == "" {
		return false
	}
	client := &http.Client{Timeout: backendReachabilityTimeout}
	// R83 (2026-09-29): проверяем ЖИВОСТЬ по /api/version, а не по /api/models.
	//
	// ЗАЧЕМ. /api/models во время генерации блокируется: он читает memfit-бюджет,
	// а тот раньше звал cudaMemGetInfo (сериализованный CUDA-вызов) — замерено
	// 8+ секунд ожидания при активном инференсе, при таймауте здесь 2 секунды.
	// Проверка врала «cppworker недоступен».
	//
	// Живой симптом (воспроизведено 2026-09-29): при capacity=3 и трёх
	// параллельных запросах первый обслуживался, а второй и третий получали
	//   503 {"error":"model '...' is not loaded and auto-load failed:
	//        backend unreachable: ... (cppworker did not answer /api/models)"}
	// хотя модель была загружена и работала. Замеры во время генерации:
	//   /api/gpu 4-7 мс, /api/models/active-queries ~4 мс, /api/version ~4 мс,
	//   /api/models и /api/info — не отвечали 8+ секунд.
	//
	// R83-fix (2026-09-30): таймаут поднят 2s → 4s и добавлена ОДНА повторная
	// попытка. Во время загрузки 16-ГБ модели (27B) контейнер занят CPU, и
	// одиночный быстрый запрос мог не успеть — балансер объявлял узел мёртвым
	// и клиент получал «backend unreachable: ... (cppworker did not answer
	// /api/models)». Сообщение теперь называет реально опрошенный endpoint.
	if reachableVia(client, baseURL) {
		return true
	}
	// Вторая попытка: короткая пауза не нужна (клиент уже ждал таймаут), но
	// повторяем — сеть/планировщик под нагрузкой дают разовые промахи.
	if reachableVia(client, baseURL) {
		return true
	}
	return false
}

// backendReachabilityTimeout — сколько ждём ответа cppworker при проверке
// живости. 4 c: /api/version отвечает за ~4 мс, но при загрузке большой модели
// контейнер может не отдавать ответ мгновенно.
const backendReachabilityTimeout = 4 * time.Second

// reachableVia — одна попытка проверки живости: /api/version, при 404/ошибке —
// /api/models (для старых сборок cppworker без /api/version).
func reachableVia(client *http.Client, baseURL string) bool {
	resp, err := client.Get(baseURL + "/api/version")
	if err == nil && resp != nil && resp.StatusCode == http.StatusOK {
		_ = resp.Body.Close()
		return true
	}
	// Fallback для сборок cppworker без /api/version (404) и для сетевых сбоев
	// на этом пути. ВАЖНО: закрываем ответ первой попытки, иначе утечёт
	// соединение — это горячий путь, он вызывается на каждый запрос.
	if resp != nil {
		_ = resp.Body.Close()
	}
	resp2, err2 := client.Get(baseURL + "/api/models")
	if err2 != nil || resp2 == nil {
		return false
	}
	defer resp2.Body.Close()
	return resp2.StatusCode == http.StatusOK
}

// backendReadyWithModelByMetrics — R82: бэкенд доступен и по метрикам модель на
// нём загружена. Используется при переезде: не гоняем загрузку/ожидание, если
// копия уже готова (cppworker может не отдавать /api/models в ожидаемом формате,
// метрики агента/поллера — источник истины).
func (lr *LlamaCppRouter) backendReadyWithModelByMetrics(backendID, modelName string) bool {
	if lr == nil || lr.proxy == nil || !lr.backendReachable(backendID) {
		return false
	}
	return lr.proxy.backendHasModelByID(backendID, modelName)
}

// selectLlamaCppBackendForModel — R81: выбор бэкенда для llama.cpp-путей.
//
// Порядок:
//  1. группа репликации (если модель описана политикой как replicated/auto с
//     репликами) — строгий обход копий (наименее загруженная, затем меньший
//     UseCount);
//  2. любой бэкенд с уже загруженной моделью (прежнее поведение);
//  3. любой healthy llama.cpp-бэкенд (ленивая загрузка на первом запросе).
//
// Почему это важно: inference-путь llama.cpp раньше звал только
// findModelOnLlamaCppBackend, который возвращает ПЕРВЫЙ бэкенд с моделью из
// обхода map — распределение реплик зависело от порядка обхода (в замере P4
// 7:1 и 8:4 при двух равных копиях), а группа репликации в выборе не
// участвовала вовсе.
func (lr *LlamaCppRouter) selectLlamaCppBackendForModel(model string) string {
	if lr != nil && lr.proxy != nil && model != "" && lr.proxy.replicationSelector != nil {
		if id := lr.proxy.replicationSelector.Select(model); id != "" {
			logger.Get().Debugw(i18n.T("balancer.llamacpp_backend_helpers.replica_selected_by_group_debug"),
				"model", model, "backend", id)
			return id
		}
	}
	// R91 (2026-10-08): среди узлов, где модель УЖЕ загружена, выбираем НАИМЕНЕЕ
	// загруженный, а не первый попавшийся.
	//
	// ЧТО БЫЛО НЕ ТАК. Ниже стоял findModelOnLlamaCppBackend, который идёт по
	// КАРТЕ metricsMgr.llamaMetrics и возвращает ПЕРВЫЙ бэкенд с этой моделью.
	// Порядок обхода карты в Go случаен, а загрузка узла не учитывалась вообще.
	// Живой прогон 2026-10-08 (две машины, обе с загруженной gemma-4, ёмкость по
	// 1 слоту): 14 запросов и 16 сессий ушли на первый узел и лишь 2 — на второй;
	// на первом копилась admission-очередь (14 ожиданий, среднее 21.6 с, до 32 с),
	// пока второй простаивал. Хелперы findLessLoadedBackend* существовали, но
	// вызывались только на Ollama-путях (proxy.go, session_handler.go), а OpenAI
	// /v1/chat/completions выбирал бэкенд здесь и дальше только ждал слот.
	//
	// Теперь при нескольких загруженных копиях нагрузка раскладывается по ним.
	// Если модель загружена на одном узле — поведение прежнее (ждать его слот),
	// потому что загрузка копии на второй узел стоит десятки секунд и запускать
	// её молча, «на всякий случай», нельзя.
	if lr != nil && lr.proxy != nil && model != "" {
		if id := lr.proxy.findLeastLoadedBackendWithModel(model, []types.BackendType{types.BackendTypeLlamaCpp}); id != "" {
			return id
		}
	}
	if id := lr.findModelOnLlamaCppBackend(model); id != "" {
		return id
	}
	// R91 (2026-10-09): модель не загружена нигде — выбираем узел, у которого
	// ФАЙЛ модели есть на диске (каталог, model_catalog.go).
	//
	// ЧТО БЫЛО НЕ ТАК. Здесь стоял selectAnyLlamaCppHealthy — «первый healthy из
	// обхода карты». На двухмашинном стенде у CPPWORKER-34 каталог моделей пуст, а
	// у cppworker-gpu-bundled-agent лежит gemma-4; запрос, ушедший на первый узел,
	// получал 503 model_not_found. Это же мешало cross-node warmup: поднимать
	// модель было негде, потому что «где файл» балансер не знал.
	//
	// Если каталог не опрошен (known=false), шаг ничего не меняет и работает
	// прежний fallback: отсутствие телеметрии не ломает стенд.
	if lr != nil && lr.proxy != nil && model != "" {
		if id := lr.proxy.findLeastLoadedBackendWithModelOnDiskForColdStart(model, []types.BackendType{types.BackendTypeLlamaCpp}); id != "" {
			logger.Get().Debugw(i18n.T("balancer.llamacpp_backend_helpers.model_not_loaded_node_with_file_debug"),
				"model", model, "backend", id)
			return id
		}
	}
	return lr.selectAnyLlamaCppHealthy()
}

// selectAnyLlamaCppHealthy выбирает любой healthy llama.cpp бэкенд
func (lr *LlamaCppRouter) selectAnyLlamaCppHealthy() string {
	backends := lr.proxy.GetAllBackends()
	for _, b := range backends {
		// R304: «любой healthy» — самый слабый фильтр в проекте, и донор проходил
		// его насквозь: узел здоров, порт отвечает, а память отдана мастеру.
		if lr.proxy.cannotHostModelR304(b.ID) {
			continue
		}
		if b.Status == types.StatusHealthy && normalizeBackendType(b.Type) == types.BackendTypeLlamaCpp {
			return b.ID
		}
	}
	return ""
}

// selectLlamaCppBackend выбирает llama.cpp бэкенд по ресурсам
func (lr *LlamaCppRouter) selectLlamaCppBackendByResources(r *http.Request) string {
	model := lr.proxy.parseRequestBody(r).Model
	return lr.proxy.selectBackend(model, types.BackendTypeLlamaCpp)
}

// queryCppWorkerModels возвращает список моделей на cppworker-бэкенде.
// Использует endpoint /api/models. Каждая модель имеет поле state
// ("unloaded" | "loading" | "loaded" | "error").
//
// 2026-06-24: retry на EOF / connection reset / broken pipe + lastKnownModels
// fallback. cppworker может моргнуть на reload (UnloadModel → RST активных
// соединений), и балансер polling'ом ловит EOF. Без retry —
// ensureModelLoadedOnBackend зависает в `concurrent load already in progress,
// waiting` loop.
//
// Стратегия: до 3 попыток с exponential backoff (100ms, 200ms, 400ms).
// При успехе — обновляем кэш lastKnownModels. При неудаче — возвращаем
// последний успешный snapshot из кэша (если ему < 30 секунд).
func (lr *LlamaCppRouter) queryCppWorkerModels(backendID string) []cppWorkerModelState {
	rid := RequestIDFromContext(lr_recentCtx())
	backend := lr.proxy.GetBackend(backendID)
	if backend == nil {
		ridLog(lr_recentCtx()).Debugw("queryCppWorkerModels: backend not found",
			"backend", backendID)
		return nil
	}
	port := lr.proxy.getBackendPort(backend)
	if port <= 0 {
		ridLog(lr_recentCtx()).Debugw("queryCppWorkerModels: invalid port",
			"backend", backendID, "port", port)
		return nil
	}
	url := fmt.Sprintf("http://%s:%d/api/models", backend.Host, port)
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        5,
			MaxIdleConnsPerHost: 2,
			IdleConnTimeout:     30 * time.Second,
		},
	}
	req, _ := http.NewRequest("GET", url, nil)
	if rid != "" {
		req.Header.Set(requestIDHeader, rid)
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(100*(1<<uint(attempt-1))) * time.Millisecond)
		}
		start := time.Now()
		resp, err := client.Do(req)
		durationMs := time.Since(start).Milliseconds()
		if err != nil {
			lastErr = err
			ridLog(lr_recentCtx()).Debugw("queryCppWorkerModels: EOF/error, retrying",
				"backend", backendID, "attempt", attempt+1, "url", url,
				"duration_ms", durationMs, "error", err)
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			lastErr = fmt.Errorf("bad status %d", resp.StatusCode)
			resp.Body.Close()
			ridLog(lr_recentCtx()).Debugw("queryCppWorkerModels: bad status, retrying",
				"backend", backendID, "attempt", attempt+1, "status_code", resp.StatusCode)
			continue
		}
		var data struct {
			Count  int `json:"count"`
			Models []struct {
				Name  string `json:"name"`
				Path  string `json:"path,omitempty"`
				State string `json:"state,omitempty"`
			} `json:"models"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
			lastErr = err
			resp.Body.Close()
			ridLog(lr_recentCtx()).Debugw("queryCppWorkerModels: decode error, retrying",
				"backend", backendID, "attempt", attempt+1, "error", err)
			continue
		}
		resp.Body.Close()
		out := make([]cppWorkerModelState, 0, len(data.Models))
		for _, m := range data.Models {
			out = append(out, cppWorkerModelState{Name: m.Name, Path: m.Path, State: m.State})
		}
		// Успех — обновляем кэш.
		lr.lastKnownModelsMu.Lock()
		if lr.lastKnownModels == nil {
			lr.lastKnownModels = make(map[string][]cppWorkerModelState)
		}
		lr.lastKnownModels[backendID] = out
		lr.lastKnownModelsAt[backendID] = time.Now()
		lr.lastKnownModelsMu.Unlock()
		ridLog(lr_recentCtx()).Debugw("queryCppWorkerModels: response",
			"backend", backendID, "url", url, "count", len(out),
			"status_code", resp.StatusCode, "duration_ms", durationMs)
		return out
	}
	// Все попытки упали — fallback на lastKnownModels.
	ridLog(lr_recentCtx()).Warnw("queryCppWorkerModels: all retries failed, using last known snapshot",
		"backend", backendID, "last_error", lastErr)
	lr.lastKnownModelsMu.RLock()
	cached, hasCached := lr.lastKnownModels[backendID]
	cachedAt, hasCachedAt := lr.lastKnownModelsAt[backendID]
	lr.lastKnownModelsMu.RUnlock()
	if hasCached && hasCachedAt && time.Since(cachedAt) < 30*time.Second {
		return cached
	}
	return nil
}

// matchCppWorkerModel проверяет совпадение имени модели на cppworker.
// Поддерживает: точное имя, basename пути, basename с/без .gguf и — R83 —
// нормализованное сравнение с учётом Ollama-тега и регистра.
//
// ЗАЧЕМ R83. Живой кейс: клиент (Cline, Ollama-провайдер) просит "qwen3.8:latest",
// на бэкенде загружена "Qwen3.8-27B-UD-Q4_K_M". Строгое сравнение не находило
// совпадения, балансер считал модель НЕЗАГРУЖЕННОЙ и инициировал загрузку
// несуществующего имени — cppworker шёл открывать "models/qwen3.8:latest.gguf"
// и падал в llama.cpp ("failed to open GGUF file ...", HTTP 500), хотя нужная
// модель уже была в VRAM. Семантика вынесена в pkg/modelname и совпадает с
// резолвом cppworker, чтобы стороны не расходились.
func matchCppWorkerModel(modelName string, m cppWorkerModelState) bool {
	if m.Name == modelName {
		return true
	}
	if modelname.Equal(m.Name, modelName) {
		return true
	}
	if m.Path == "" {
		return false
	}
	base := basenameOfPath(m.Path)
	if strings.EqualFold(base, modelName) {
		return true
	}
	if strings.EqualFold(strings.TrimSuffix(base, ".gguf"), strings.TrimSuffix(modelName, ".gguf")) {
		return true
	}
	// «Прощающее» сравнение: "qwen3.8:latest" ↔ "Qwen3.8-27B-UD-Q4_K_M.gguf".
	if modelname.Matches(modelName, base) {
		return true
	}
	return modelname.Matches(modelName, m.Name)
}

// isModelLoadedOnBackend проверяет, загружена ли модель в VRAM на cppworker-бэкенде.
// Возвращает true если модель уже готова к inference (state == "loaded") ИЛИ
// уже в процессе загрузки (state == "loading").
func (lr *LlamaCppRouter) isModelLoadedOnBackend(backendID, modelName string) bool {
	models := lr.queryCppWorkerModels(backendID)
	if models == nil {
		ridLog(lr_recentCtx()).Debugw("isModelLoadedOnBackend: query returned nil",
			"backend", backendID, "model", modelName)
		return false
	}
	for _, m := range models {
		if m.State != "loaded" && m.State != "loading" {
			continue
		}
		if matchCppWorkerModel(modelName, m) {
			ridLog(lr_recentCtx()).Debugw("isModelLoadedOnBackend: found",
				"backend", backendID, "model", modelName,
				"matched_name", m.Name, "matched_state", m.State)
			return true
		}
	}
	ridLog(lr_recentCtx()).Debugw("isModelLoadedOnBackend: not found",
		"backend", backendID, "model", modelName, "cppworker_models_count", len(models))
	return false
}

// isModelReadyOnBackend проверяет, завершилась ли загрузка модели (state == "loaded").
func (lr *LlamaCppRouter) isModelReadyOnBackend(backendID, modelName string) bool {
	models := lr.queryCppWorkerModels(backendID)
	if models == nil {
		return false
	}
	for _, m := range models {
		if m.State != "loaded" {
			continue
		}
		if matchCppWorkerModel(modelName, m) {
			return true
		}
	}
	return false
}

// basenameOfPath — выделяет имя файла из пути (поддержка '/' и '\').
func basenameOfPath(p string) string {
	if p == "" {
		return ""
	}
	if i := strings.LastIndex(p, "/"); i >= 0 {
		p = p[i+1:]
	}
	if i := strings.LastIndex(p, `\`); i >= 0 {
		p = p[i+1:]
	}
	return p
}

// ensureModelLoadedOnBackend автоматически загружает модель в VRAM на cppworker-бэкенде,
// если она ещё не загружена. Нужно для обработки inference-запросов (chat/generate) на
// холодную. С auto-load балансер сам СИНХРОННО грузит модель (до 5 минут), дожидается
// готовности, и только потом проксирует inference.
//
// extraOpts — опциональные параметры num_ctx и gpu_layers для загрузки.
//
// Возвращает:
//   - loaded=true если модель уже загружена или успешно загружена
//   - loaded=false + err != nil если не удалось загрузить
func (lr *LlamaCppRouter) ensureModelLoadedOnBackend(backendID, modelName string, extraOpts ...warmupOptions) (bool, error) {
	// R67a: контекст запроса клиента (для ожидания авто-загрузки) и ключ
	// сессии/пользователя (для логов и будущей очереди).
	reqCtx := context.Background()
	var sessionKey string
	if len(extraOpts) > 0 {
		if o := extraOpts[0]; o.Ctx != nil {
			reqCtx = o.Ctx
		}
		if len(extraOpts) > 0 {
			sessionKey = extraOpts[0].SessionKey
		}
	}
	// R910: identity чата из request-scoped holder. Если эта загрузка
	// инициирована чатом, он становится владельцем новой копии; уже готовая
	// копия владельца не меняет, но аренда существующего владельца обновляется.
	chatIdent, _ := chatIdentityFromContextR910(reqCtx)
	// R910-fix: владелец фиксируется только после УСПЕШНОЙ загрузки. Раньше
	// claim стоял до ExecuteOperation: проигравший дедупликацию чат или
	// запрос с отвергнутым R900-планом перезаписывал владельца чужой копии,
	// а после провала загрузки оставалась призрачная запись.
	claimLoadOwner := func(plan *types.SlotPlan) {
		if chatIdent.Key != "" {
			lr.proxy.claimModelOwnershipForLoadR1109(backendID, modelName, chatIdent, plan)
		}
	}

	ridLog(lr_recentCtx()).Debugw("ensureModelLoadedOnBackend: enter",
		"backend", backendID, "model", modelName, "step", "enter")
	if modelName == "" {
		ridLog(lr_recentCtx()).Warnw("ensureModelLoadedOnBackend: empty model name",
			"backend", backendID)
		return false, fmt.Errorf("empty model name")
	}
	// Round 27 follow-up (v0.5.15): disabled-profile check ПЕРЕД isModelReadyOnBackend
	// и circuit breaker. Если профиль явно помечен disabled (gemma-4 с upstream
	// GGML_ASSERT) — сразу отказываем в inference. Без этого:
	//   1. Если модель уже загружена (cppworker started with it) — isModelReady
	//      вернёт true, и balancer пойдёт в inference, где cppworker упадёт с
	//      SIGABRT при n_ctx >= 8192.
	//   2. Если breaker открыт от прошлых failures — пользователь увидит
	//      'circuit breaker open' вместо понятного 'disabled'.
	// И то, и другое — не та диагностика. Disabled-модель должна ВСЕГДА
	// возвращать одну и ту же чистую ошибку.
	if prof, ok := lr.proxy.GetModelProfile(modelName); ok && prof.Disabled {
		msg := fmt.Sprintf("model %q is marked as disabled in profile (broken: see profile.notes). "+
			"Auto-load refused. Use a different model or remove the disabled flag from the profile.",
			modelName)
		ridLog(lr_recentCtx()).Warnw("ensureModelLoadedOnBackend: model disabled in profile, refusing request (no breaker touch)",
			"backend", backendID, "model", modelName, "profileNotes", prof.Notes)
		return false, fmt.Errorf("%s", msg)
	}
	// R82: cppworker недоступен — не доверяем устаревшему снапшоту метрик
	// (он может говорить «модель загружена», хотя узел уже мёртв) и отдаём
	// управление failover'у.
	//
	// R83-fix (2026-09-30): НО если для этой модели уже идёт загрузка/reload,
	// «не ответил на пробу» ≠ «узел мёртв»: во время загрузки 16-ГБ модели
	// контейнер занят, и клиент получал
	//   "model is not loaded and auto-load failed: backend unreachable:
	//    ... (cppworker did not answer /api/models)"
	// хотя загрузка шла нормально. В этом случае ждём её завершения (ниже есть
	// ветка ожидания state=loading), а не объявляем узел недоступным.
	if !lr.backendReachable(backendID) {
		loadPending := lr.proxy.nctxReload != nil &&
			lr.proxy.nctxReload.IsReloadPending(backendID, modelName)
		if !loadPending {
			for _, m := range lr.queryCppWorkerModels(backendID) {
				if matchCppWorkerModel(modelName, m) && m.State == "loading" {
					loadPending = true
					break
				}
			}
		}
		if loadPending {
			ridLog(lr_recentCtx()).Infow(i18n.T("balancer.llamacpp_backend_helpers.probe_failed_but_loading_wait_info"),
				"backend", backendID, "model", modelName)
		} else {
			ridLog(lr_recentCtx()).Warnw("ensureModelLoadedOnBackend: backend unreachable, refusing to trust stale snapshot",
				"backend", backendID, "model", modelName)
			return false, fmt.Errorf("%w: %s (cppworker did not answer /api/version within %s)",
				errBackendUnreachableR82, backendID, backendReachabilityTimeout)
		}
	}
	// Быстрая проверка — может модель уже загружена
	if lr.isModelReadyOnBackend(backendID, modelName) {
		ridLog(lr_recentCtx()).Debugw("ensureModelLoadedOnBackend: model already loaded",
			"backend", backendID, "model", modelName, "step", "is_loaded=true")
		// Round 26 v0.5.14: сбрасываем circuit breaker (модель загружена)
		lr.loadBackoff.recordSuccess(backendID, modelName)
		if chatIdent.Key != "" {
			lr.proxy.touchModelOwnershipIfOwnedR910(backendID, modelName, chatIdent.Key)
		}
		return true, nil
	}
	// 2026-06-24: если preflight async reload уже идёт для этой модели —
	// ждём его завершения (через reloadDedup registry), затем проверяем
	// готовность. Не запускаем параллельный LoadModel.
	if lr.proxy.nctxReload != nil && lr.proxy.nctxReload.IsReloadPending(backendID, modelName) {
		ridLog(lr_recentCtx()).Infow("ensureModelLoadedOnBackend: reload in progress, waiting via dedup",
			"backend", backendID, "model", modelName, "step", "wait_reload_dedup")
		// R83/v62 (2026-10-02): 0 = ждать терминального состояния чужой перезагрузки,
		// без капа 5 минут. Перезагрузка большой модели (A10, qwen3.8 15.7 ГБ)
		// укладывалась не всегда, и запрос падал нашим таймером. Кап — явный opt-in.
		if err := lr.proxy.nctxReload.WaitReloadDone(backendID, modelName, 0); err != nil {
			ridLog(lr_recentCtx()).Warnw("ensureModelLoadedOnBackend: WaitReloadDone error",
				"backend", backendID, "model", modelName, "error", err)
			// Не fatal — продолжаем обычный flow (fallback на state=loading polling).
		} else if lr.isModelReadyOnBackend(backendID, modelName) {
			ridLog(lr_recentCtx()).Infow("ensureModelLoadedOnBackend: reload done, model ready",
				"backend", backendID, "model", modelName, "step", "ready_after_reload")
			if chatIdent.Key != "" {
				lr.proxy.touchModelOwnershipIfOwnedR910(backendID, modelName, chatIdent.Key)
			}
			return true, nil
		}
	}
	// Проверка: возможно другой запрос уже инициировал загрузку (state="loading").
	models := lr.queryCppWorkerModels(backendID)
	isAlreadyLoading := false
	for _, m := range models {
		if matchCppWorkerModel(modelName, m) && m.State == "loading" {
			isAlreadyLoading = true
			break
		}
	}
	if isAlreadyLoading {
		ridLog(lr_recentCtx()).Infow("ensureModelLoadedOnBackend: concurrent load already in progress, waiting",
			"backend", backendID, "model", modelName, "step", "wait_concurrent_load")
		pollDeadline := loadWaitDeadline()
		for {
			if lr.isModelReadyOnBackend(backendID, modelName) {
				ridLog(lr_recentCtx()).Infow("ensureModelLoadedOnBackend: concurrent load completed",
					"backend", backendID, "model", modelName, "step", "concurrent_load_done")
				return true, nil
			}
			models := lr.queryCppWorkerModels(backendID)
			foundError := false
			for _, m := range models {
				if matchCppWorkerModel(modelName, m) {
					if m.State == "error" {
						foundError = true
					}
					break
				}
			}
			if foundError {
				return false, fmt.Errorf("cppworker reported error state for model %q while waiting for concurrent load", modelName)
			}
			if loadWaitExpired(pollDeadline) {
				return false, fmt.Errorf("timed out waiting for concurrent model load to complete on backend %q", backendID)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	// Модель не загружена и не в процессе загрузки — выполняем auto-load через ModelManager
	mm := lr.proxy.GetModelManager()
	if mm == nil {
		ridLog(lr_recentCtx()).Errorw("ensureModelLoadedOnBackend: model manager not available",
			"backend", backendID, "model", modelName)
		return false, fmt.Errorf("model manager not available")
	}
	// R910-fix: здесь мы только запускаем загрузку; claimLoadOwner будет
	// вызван после подтверждённого успеха (см. ниже), чтобы неуспешная
	// операция не оставляла владельца и не отбирала копию у её инициатора.
	var ctxSize *int
	var ctxPerSeq *int
	var gpuLayers *int
	// R909: request-origin спецификация auto-load. Если она задана, явные
	// load-поля запроса (batch/parallel/kv/flash/mmap/advanced) и источник окна
	// доезжают до загрузки и до R900-плана. Legacy-поля NumCtx/GPULayers ниже
	// остаются для старых вызывающих.
	var spec *ResolvedLoadSpec
	if len(extraOpts) > 0 {
		spec = extraOpts[0].Spec
	}
	// R902: lease свежего planning-снимка. Передаётся в load как plan_id;
	// без него воркер сам обновит MemfitBudget и не примет чужой план.
	planIDR902 := ""
	if len(extraOpts) > 0 {
		opts := extraOpts[0]
		if opts.NumCtx > 0 {
			// R83-фикс (2026-10-01): opts.NumCtx — это окно НА КЛИЕНТА
			// (`num_ctx` запроса после ResolveNumCtx), а не суммарное n_ctx
			// модели. Передаём его как contextPerSeq: cppworker сам посчитает
			// суммарное (PAD256(окно) × слоты) — он единственный, кто знает и
			// CPPWORKER_N_PARALLEL, и профиль.
			//
			// ЧТО БЫЛО. Значение уходило в contextSize, который cppworker
			// трактует как СУММАРНОЕ окно. При parallel=2 клиент получал ровно
			// половину: запросил 32768 → получил слот на 16384 → его же запрос
			// отвергался («effective n_ctx=16384… required 32768»), а клиент с
			// окном 32768 вообще не мог работать. Живое воспроизведение
			// 2026-10-01: после auto-load от балансера /api/models показывал
			// context_size=32768, context_per_seq=16384.
			perSeq := opts.NumCtx
			ctxPerSeq = &perSeq
		}
		if opts.GPULayers > 0 {
			gpuLayers = &opts.GPULayers
		}
	}
	if spec != nil {
		if spec.Request.ContextSize != nil {
			v := *spec.Request.ContextSize
			ctxSize = &v
		}
		if spec.Request.ContextPerSeq != nil {
			v := *spec.Request.ContextPerSeq
			ctxPerSeq = &v
		}
		if spec.Request.GPULayers != nil {
			v := *spec.Request.GPULayers
			gpuLayers = &v
		}
	}

	// R901: освободить незакреплённые idle-модели, если под новую не хватает
	// VRAM. Делаем ДО R900-плана, чтобы план видел реально доступную память, а
	// не отправлял тяжёлую модель в RAM при свободных reclaimable-слотах.
	if b := lr.proxy.GetBackend(backendID); b != nil {
		lr.proxy.reclaimIdleModelsForLoadR901(backendID, modelName, b)
	}

	// R909: RPC-раскладка обязана быть актуальной ДО построения R900/R902
	// plan_id. Раньше EnsureRPCLayout вызывался уже внутри executeLlamaCppLoad,
	// после того как plan_id был получен и вшит в запрос; при деградации состава
	// узлов воркер отвечал 409 "capacity plan is no longer active". Теперь план
	// строится после применения актуальной раскладки (в execute повторный вызов
	// идемпотентен).
	if lr.proxy != nil {
		if degraded, reason := lr.proxy.EnsureRPCLayout(backendID); degraded {
			ridLog(lr_recentCtx()).Warnw("R909: RPC layout degraded before load plan — capacity plan will be built for the live layout",
				"backend", backendID, "model", modelName, "reason", reason)
		}
	}

	// R900: явный RAM/VRAM-план для первой загрузки. Раньше auto-load уходил
	// с gpuLayers=AUTO; воркер сам решал и падал на CUDA-аллокации, хотя RAM
	// была достаточной для partial_cpu. Считаем план по сумме shards (каталог),
	// числу слоёв и свободной RAM/VRAM воркера. Полный GPU-план не меняем —
	// только partial/reject, чтобы не ломать существующий авто-подбор.
	if gpuLayers == nil {
		if b := lr.proxy.GetBackend(backendID); b != nil {
			snap, capOK := lr.proxy.capacitySnapshotR900(backendID, modelName)
			if !capOK {
				ridLog(lr_recentCtx()).Infow("R900: load plan skipped",
					"backend", backendID, "model", modelName,
					"reason", "capacity snapshot unavailable; worker will use its own planner")
			}
			if capOK {
				cap := snap.workerCapacity
				layers, layersOK := 0, false
				if lr.proxy.modelCatalog != nil {
					layers, layersOK = lr.proxy.modelCatalog.layersForModel(modelName)
				}
				if !layersOK {
					ridLog(lr_recentCtx()).Infow("R900: load plan skipped",
						"backend", backendID, "model", modelName,
						"reason", "model catalog has no nLayers geometry; worker will use its own AUTO planner")
				}
				size := lr.proxy.getModelSizeBytes(modelName)
				// R1101: при плане слотов разных окон KV-пул — total_ctx, а не
				// «окно × parallel». Иначе R900 завышал KV для смешанных классов.
				planForLoad := (*types.SlotPlan)(nil)
				if spec != nil {
					planForLoad = spec.Request.SlotPlan
				}
				if planForLoad == nil && lr.proxy != nil {
					planForLoad = lr.proxy.effectiveSlotPlanForAutoLoadR1101(modelName, backendID)
				}
				ctxForPlan := 0
				if ctxPerSeq != nil {
					ctxForPlan = *ctxPerSeq
				}
				if planForLoad != nil {
					ctxForPlan = planForLoad.TotalCtx
				}
				// R900: если каталог отдал KVPlan, считаем KV точно (умножаем на
				// слоты). Иначе остаётся процентный fallback.
				var kvMB int64
				parallel := 1
				kvType := "q8_0"
				if lr.proxy != nil {
					// R909: план и загрузка должны видеть один и тот же effective
					// parallel/KV. Явные поля request-origin важнее pinned-профиля;
					// для legacy-вызовов (spec == nil) сохраняется прежний R900-путь.
					parallel, kvType = lr.proxy.resolveAutoLoadPlanParamsR909(modelName, backendID, spec)
				}
				if planForLoad != nil {
					parallel = planForLoad.SlotCount()
				}
				if lr.proxy.modelCatalog != nil {
					if kp, ok := lr.proxy.modelCatalog.kvPlanForModelR900(modelName); ok {
						if ctxForPlan <= 0 {
							ctxForPlan = 8192
						}
						if planForLoad != nil {
							// KVBytesAtCtx(total_ctx) — сумма логических окон в одном
							// unified-пуле; parallel не умножаем.
							kvMB = kp.KVBytesAtCtx(kvType, ctxForPlan) / (1024 * 1024)
						} else {
							// R900 FIX: kp.Slots — число блоков/визитов модели для
							// llama.cpp n_gpu_layers, а НЕ число параллельных слотов.
							// Умножение на kp.Slots давало KV×33 (Qwen3.8-9B:
							// 17.9 GB вместо 2.1 GB) и R900 reject. KVBytesAtCtx уже
							// учитывает все KV-слои; умножаем только на parallel.
							kvMB = kvMBForPlanR900(kp, kvType, ctxForPlan, parallel)
						}
					}
				}
				// R981: каталог ещё не отдал KVPlan, но модель уже загружена
				// где-то — берём геометрию загруженной копии (R659), а не
				// оставляем только процентный запас 15%+512MB.
				if kvMB == 0 {
					if geo, _, geoOK := lr.proxy.coldLoadGeometryR659(modelName); geoOK {
						if kp, ok := kvPlanFromLoadedProfileR900(geo); ok {
							if ctxForPlan <= 0 {
								ctxForPlan = 8192
							}
							if planForLoad != nil {
								kvMB = kp.KVBytesAtCtx(kvType, ctxForPlan) / (1024 * 1024)
							} else {
								kvMB = kvMBForPlanR900(kp, kvType, ctxForPlan, parallel)
							}
						}
					}
				}
				rpcReady := cap.RPCEnabled && cap.VRAMLayoutFreeMB > 0 && len(cap.RPCServersActive) > 0
				if snap.PlanBacked {
					// R902: свежий снимок уже знает, есть ли реальные RPC-
					// устройства. Не выводим готовность снова из локально
					// непустого layout.
					rpcReady = snap.RPCReady
				} else if rpcReady {
					ready, notReady := lr.proxy.filterReadyDonorsR900(cap.RPCServersActive, nil)
					rpcReady = len(notReady) == 0 && len(ready) > 0
				}
				// R900 reload race: /api/models отдаёт свободную VRAM уже БЕЗ
				// текущей копии модели, а rebalance/auto-load во время reload
				// может планировать ту же модель. Без reclaim план видел
				// «остаток карты» и выбирал 0 слоёв (живой лог: A10-126
				// free_vram=1687 → gpu_layers=0, RAM 96 GB). Возвращаем в бюджет
				// только VRAM совпадающей loaded/loading-копии — после unload она
				// освободится; чужая модель остаётся занятой.
				reclaimMB := cap.reclaimableVRAMMBFor(modelName)
				if reclaimMB == 0 && lr.proxy.metricsMgr != nil {
					// /api/models на время reload может уже не перечислять
					// модель, хотя её VRAM ещё не освобождена. Последний снимок
					// метрик знает размер той же копии — берём его, чтобы не
					// планировать 0 GPU-слоёв по «занятой» карте.
					if lm, ok := lr.proxy.metricsMgr.SnapshotLlamaCppMetrics(backendID); ok && lm != nil {
						for _, m := range lm.LoadedModels {
							if m.State != "loaded" && m.State != "loading" {
								continue
							}
							if modelNameMatches(m.Name, modelName) && m.VRAMUsage > 0 {
								reclaimMB = int64(m.VRAMUsage)
								break
							}
						}
					}
				}
				localVRAMMB := cap.AvailableVRAMMB
				layoutVRAMMB := cap.VRAMLayoutFreeMB
				if reclaimMB > 0 {
					localVRAMMB += reclaimMB
					if cap.TotalVRAMMB > 0 && localVRAMMB > cap.TotalVRAMMB {
						localVRAMMB = cap.TotalVRAMMB
					}
					if layoutVRAMMB > 0 {
						layoutVRAMMB += reclaimMB
						if cap.VRAMLayoutTotalMB > 0 && layoutVRAMMB > cap.VRAMLayoutTotalMB {
							layoutVRAMMB = cap.VRAMLayoutTotalMB
						}
					}
				}
				if layersOK {
					var plan loadPlanR900
					var planned bool
					// R906: R900 — грубый планировщик. Для решения «влезает/не
					// влезает» он видит всю RAM (локальную + дозволенную
					// донорскую), но GPU-слои считает по общей VRAM. Точную
					// раскладку VRAM → локальная RAM → донорская RAM делает
					// worker'ский tiered-memfit.
					planRAMMB := cap.totalRAMForPlanR906()
					if kvMB > 0 {
						plan, planned = planLoadR900WithLayoutKV(
							size, layers, localVRAMMB, layoutVRAMMB,
							planRAMMB, ctxForPlan, kvMB, rpcReady)
					} else {
						plan, planned = planLoadR900WithLayout(
							size, layers, localVRAMMB, layoutVRAMMB,
							planRAMMB, ctxForPlan, rpcReady)
					}
					if !planned {
						ridLog(lr_recentCtx()).Infow("R900: load plan skipped",
							"backend", backendID, "model", modelName,
							"reason", "planner could not build a plan from available inputs",
							"size_bytes", size, "n_layers", layers,
							"free_vram_mb", localVRAMMB, "layout_vram_mb", layoutVRAMMB,
							"free_ram_mb", cap.totalRAMForPlanR906(), "local_ram_mb", cap.localRAMForPlanR906(),
							"remote_ram_mb", cap.RAMRemoteFreeMB, "rpc_ready", rpcReady)
					}
					splitParts, splitPresent, splitComplete := 0, 0, true
					if lr.proxy.modelCatalog != nil {
						splitParts, splitPresent, splitComplete = lr.proxy.modelCatalog.splitInfoForModel(modelName)
					}
					if planned {
						// Lease нужен для атомарной проверки при загрузке. Для
						// плана из метрик/локального fallback lease нет.
						planIDR902 = snap.PlanID
						recordLoadPlanR982(LoadPlanDiagnosticsR982{
							Backend: backendID, Model: modelName, Mode: plan.Mode,
							PlanID: snap.PlanID, GPULayers: plan.GPULayers, NLayers: plan.NLayers,
							WeightsMB: plan.WeightsMB, SizeBytes: size,
							SplitParts: splitParts, SplitPartsPresent: splitPresent, SplitComplete: splitComplete,
							Context: ctxForPlan, Parallel: parallel, KVExactMB: kvMB, KVMarginMB: plan.KVMarginMB,
							RAMReserveMB: plan.RAMReserveMB,
							GPUWeightsMB: plan.GPUWeightsMB, CPUWeightsMB: plan.CPUWeightsMB,
							ReclaimVRAMMB: reclaimMB, FreeVRAMMB: plan.FreeVRAMMB, FreeRAMMB: plan.FreeRAMMB,
							LocalRAMMB: cap.localRAMForPlanR906(), RemoteRAMMB: cap.RAMRemoteFreeMB,
							RPCReady: rpcReady, Donors: len(cap.RPCServersActive),
							CapacitySource: snap.Source, CapacityFresh: snap.Fresh, Reason: plan.Reason,
						})
						ridLog(lr_recentCtx()).Infow("R900: load plan",
							"backend", backendID, "model", modelName,
							"mode", plan.Mode, "gpu_layers", plan.GPULayers,
							"n_layers", plan.NLayers, "weights_mb", plan.WeightsMB,
							"size_bytes", size,
							"split_parts", splitParts, "split_parts_present", splitPresent,
							"split_complete", splitComplete,
							"ctx", ctxForPlan, "parallel", parallel,
							"kv_exact_mb", kvMB, "kv_margin_mb", plan.KVMarginMB,
							"ram_reserve_mb", plan.RAMReserveMB,
							"gpu_weights_mb", plan.GPUWeightsMB, "cpu_weights_mb", plan.CPUWeightsMB,
							"reclaim_vram_mb", reclaimMB,
							"free_vram_mb", plan.FreeVRAMMB, "free_ram_mb", plan.FreeRAMMB,
							"local_ram_mb", cap.localRAMForPlanR906(), "remote_ram_mb", cap.RAMRemoteFreeMB,
							"rpc_ready", rpcReady, "donors", len(cap.RPCServersActive),
							"capacity_source", snap.Source,
							"capacity_fresh", snap.Fresh,
							"plan_id", snap.PlanID,
							"reason", plan.Reason)
						if plan.Mode == loadPlanReject {
							return false, fmt.Errorf("R900 load plan: %s: mode=%s gpu_layers=%d weights=%dMB gpu=%dMB cpu=%dMB vram_free=%dMB ram_free=%dMB kv_margin=%dMB rpc_ready=%v donors=%d",
								plan.Reason, plan.Mode, plan.GPULayers,
								plan.WeightsMB, plan.GPUWeightsMB, plan.CPUWeightsMB,
								plan.FreeVRAMMB, plan.FreeRAMMB, plan.KVMarginMB,
								rpcReady, len(cap.RPCServersActive))
						}
						// R900: окно начальной загрузки должно быть передано и для
						// full_gpu. Иначе воркер возьмёт свой defaultCtxSize (на
						// втором стенде 128000), а план был посчитан для 8192:
						// «начальное окно 8192» существовало только на бумаге.
						ctxPerSeq = contextPerSeqForPlanR900(ctxPerSeq, plan)
						// R1100: если запрос/профиль явно задал положительное
						// число слоёв, не позволяем R900-плану/дефолту подменить
						// его. Иначе R900 писал full_gpu=33, а default-профиль
						// затем молча ставил 30 и воркер давал ложный warn
						// «does not fit VRAM».
						configuredLayers, configured := 0, false
						if lr.proxy != nil {
							configuredLayers, configured = lr.proxy.configuredGPULayersForPlanR1100(modelName, backendID, spec, rpcReady)
						}
						if plan.Mode == loadPlanPartialCPU || plan.Mode == loadPlanMultiNode {
							advisoryAllowed := !rpcReady &&
								len(cap.RPCServersActive) == 0 &&
								cap.RAMRemoteFreeMB <= 0 &&
								cap.VRAMRemoteFreeMB <= 0
							if gl, use, advisory := partialGPULayersForLoadR1109(
								plan, configured, configuredLayers, advisoryAllowed); use {
								gpuLayers = &gl
							} else if advisory {
								// R1109: R900 — грубый план по снимку capacity. Если
								// он выбрал partial/multi-node слои, но запрос/профиль
								// их не зафиксировали, передаём выбор воркеру (AUTO).
								// Живой дефект: план зафиксировал 14 слоёв, а воркер
								// видел 1.31 GiB свободной VRAM вместо 3.39 GiB из
								// снимка → отказ requested_gpu_layers_do_not_fit,
								// хотя тот же запрос успешно грузился на 7 слоях.
								// План остаётся для reject/логов, но не фиксирует
								// GPU-слои как операторское решение.
								ridLog(lr_recentCtx()).Infow("R1109: R900 GPU plan is advisory for local request-origin load; worker AUTO will choose the fit",
									"backend", backendID, "model", modelName,
									"plan_mode", plan.Mode, "plan_gpu_layers", plan.GPULayers,
									"plan_n_layers", plan.NLayers,
									"reason", "plan-generated GPU layers are not operator-locked")
							}
						} else if plan.Mode == loadPlanFullGPU && configured && configuredLayers > 0 {
							gl := configuredLayers
							if plan.NLayers > 0 && gl > plan.NLayers {
								gl = plan.NLayers
							}
							gpuLayers = &gl
							ridLog(lr_recentCtx()).Infow("R1100: configured GPU layers take precedence over full_gpu plan",
								"backend", backendID, "model", modelName,
								"configured_gpu_layers", configuredLayers,
								"plan_gpu_layers", plan.GPULayers, "n_layers", plan.NLayers)
						}
					}
				}
			}
		}
	}

	// Round 26 v0.5.14: circuit breaker check. Если breaker открыт (3+ подряд
	// failures в течение failureWindow), НЕ пытаемся load'ить сразу. Это
	// предотвращает infinite retry loop при upstream bug (gemma-4 GGML_ASSERT
	// при n_ctx>32768 → cppworker crash → restart → re-load → crash → loop).
	//
	// Round 27 follow-up (v0.5.15): disabled-check ПЕРЕНЕСЁН выше (перед
	// isModelReadyOnBackend) — иначе breaker мог открыться для заведомо
	// disabled-моделей от прошлых failures, и пользователь видел
	// 'circuit breaker open' вместо 'marked as disabled'.
	if skip, reason, until := lr.loadBackoff.shouldSkip(backendID, modelName); skip {
		ridLog(lr_recentCtx()).Warnw("ensureModelLoadedOnBackend: skipped due to circuit breaker",
			"backend", backendID, "model", modelName,
			"reason", reason, "breakerOpenUntil", until.Format(time.RFC3339))
		return false, fmt.Errorf("circuit breaker open for backend=%s model=%s (until %s) — recent load failures, retry later",
			backendID, modelName, until.Format(time.RFC3339))
	}

	// R128 (2026-10-16, пункт 7): в логе показываем ФАКТИЧЕСКОЕ окно, а не только
	// ctxSize.
	//
	// ЖИВОЙ ДЕФЕКТ НАБЛЮДАЕМОСТИ. Строка печатала ctxSize под ключом «numCtx», а
	// ctxSize на пути автозагрузки ВСЕГДА nil: клиентское окно уезжает в
	// contextPerSeq (cppworker сам умножает его на слоты). В итоге любой холодный
	// запрос выглядел как «numCtx=null» — то есть «окно не передано», хотя оно
	// передавалось. На этом выводе я сам построил неверную гипотезу о дефекте
	// пункта 7; оператор попал бы в ту же ловушку.
	//
	// Теперь видно раздельно: requestedNumCtx (что пришло от резолвера),
	// contextPerSeq (что реально уехало воркеру) и contextSize (суммарное —
	// здесь всегда nil, его считает воркер).
	requestedNumCtx := 0
	if len(extraOpts) > 0 {
		requestedNumCtx = extraOpts[0].NumCtx
	}
	loadOrigin := ""
	requestedBatchSize := 0
	requestedParallel := 0
	requestedKV := ""
	if spec != nil {
		loadOrigin = spec.Origin
		if spec.Request.BatchSize != nil {
			requestedBatchSize = *spec.Request.BatchSize
		}
		if spec.Request.Parallel != nil {
			requestedParallel = *spec.Request.Parallel
		}
		if spec.Request.KVCacheType != nil {
			requestedKV = *spec.Request.KVCacheType
		}
	}
	ridLog(lr_recentCtx()).Infow("ensureModelLoadedOnBackend: auto-loading model",
		"backend", backendID, "model", modelName, "step", "execute_op=load",
		"requestedNumCtx", requestedNumCtx, "loadOrigin", loadOrigin,
		"requestedBatchSize", requestedBatchSize, "requestedParallel", requestedParallel,
		"requestedKVCacheType", requestedKV,
		"contextPerSeq", ctxPerSeq, "contextSize", ctxSize, "gpuLayers", gpuLayers)

	// R60.33 (2026-09-10): async auto-load. По умолчанию auto-load
	// запускается в goroutine и balancer сразу возвращает 503+Retry-After
	// (вместо sync wait 3 мин). OpenWebUI/Cline timeout 60-120s → JSON parse
	// error на sync пути. Клиент retry-ит → следующий запрос видит
	// загруженную модель → 200.
	//
	// Sync mode (LB_AUTO_LOAD_ASYNC=0) для debug / long-running клиентов.
	var opReq ModelOpRequest
	if spec != nil {
		// R909: копируем все явные load-поля запроса (batch/parallel/kv/flash/
		// mmap/advanced) и источники. R900-план мог скорректировать окно/слои —
		// они подставляются ниже, остальные поля запроса сохраняются.
		opReq = spec.Request
		opReq.Operation = "load"
		opReq.ModelName = modelName
		opReq.ContextSize = ctxSize
		opReq.ContextPerSeq = ctxPerSeq
		if gpuLayers != nil {
			opReq.GPULayers = gpuLayers
		}
		if opReq.LoadOrigin == "" {
			opReq.LoadOrigin = LoadOriginRequest
		}
	} else {
		opReq = buildAutoLoadRequest(modelName, ctxSize, ctxPerSeq, gpuLayers)
	}
	opReq.PlanID = planIDR902
	if lr.proxy.lbAutoLoadAsync {
		// Async mode: kick off load in goroutine, return immediately.
		// mm.ExecuteOperation handles dedup (mm.activeOps), state update (R60.32),
		// and the load_unload / circuit-breaker logic. The caller gets a
		// sentinel error that the HTTP handler maps to 503+Retry-After.
		ridLog(lr_recentCtx()).Infow("ensureModelLoadedOnBackend: async auto-load (R60.33)",
			"backend", backendID, "model", modelName, "mode", "async")
		// R82: сигнал ожидающему запросу о том, чем закончилась загрузка.
		// Раньше провал (например, DNS «no such host» у выпавшего бэкенда) видел
		// только лог, а запрос ждал полный LB_AUTO_LOAD_WAIT_SEC.
		loadDone := make(chan error, 1)
		go func() {
			result := mm.ExecuteOperation(backendID, opReq)
			// R292: отложено из-за живых стримов — ждущий запрос должен получить
			// «занято, повтори», а не «load failed» (и не открывать breaker).
			if result.Deferred {
				ridLog(lr_recentCtx()).Infow("ensureModelLoadedOnBackend: async load deferred — active client streams",
					"backend", backendID, "model", modelName,
					"retry_after_sec", result.RetryAfterSec)
				loadDone <- &destructiveDeferredErrorR292{
					BackendID: backendID,
					Model:     modelName,
					Streams:   lr.proxy.activeStreamsOnBackend(backendID),
					RetrySec:  result.RetryAfterSec,
				}
				return
			}
			if !result.Success {
				// R66d (2026-09-22): провал async-загрузки теперь попадает в тот
				// же circuit breaker, что и sync-путь (см. ниже recordFailure).
				// Раньше здесь было только логирование, поэтому breaker на
				// async-пути не открывался НИКОГДА: клиент бесконечно получал
				// 503 «load started, wait ~30-180s» + Retry-After 90, хотя
				// cppworker падал за миллисекунды. Живой кейс (проверено на
				// стенде): Cline настроен на gemma-4-E4B-it-Q4_K_M, файла нет →
				// cppworker: "failed to open GGUF file ... No such file", а
				// /api/v1/models/operations показывал операцию load в статусе
				// running 1m18s+ и запросы продолжали получать «подожди 90с».
				errStr := strings.ToLower(result.Error)
				// «already in progress» — не провал загрузки, а дедупликация:
				// предыдущая async-загрузка ещё идёт (она может завершиться
				// успешно). Считать это failure нельзя, иначе breaker
				// откроется на нормально загружающейся модели.
				loadDeduped := strings.Contains(errStr, "already in progress")
				isLazyLoadFallback := strings.Contains(errStr, "404") ||
					strings.Contains(errStr, "not found") ||
					strings.Contains(errStr, "not implemented") ||
					strings.Contains(errStr, "501") ||
					loadDeduped
				if loadDeduped {
					// R83-fix (2026-10-09): дедупликация — это НЕ провал, и
					// ожидающему запросу нельзя сигналить об ошибке.
					//
					// Живой дефект (стенд, 2026-10-09): 6 пользователей пришли
					// на холодную модель одновременно. Первый запрос реально
					// стартовал загрузку (его ExecuteOperation блокируется на всё
					// время загрузки), остальные 5 получили от ModelManager
					// «operation 'load' ... is already in progress» → этот текст
					// уходил в loadDone → waitForModelLoad/drainLoadFailure
					// классифицировал его как "model load failed" → клиент
					// получал 503 через ~0.5 с, хотя загрузка шла нормально и
					// завершилась успехом. Итог: 5 из 6 пользователей получали
					// отказ, обслуживался только «победитель» дедупликации.
					//
					// Теперь ожидающий продолжает поллить состояние загрузки
					// (fetchModelLoadState вернёт "loaded", "error" или упрётся в
					// бюджет ожидания) — как и задумано в R67a.
					ridLog(lr_recentCtx()).Infow("ensureModelLoadedOnBackend: async load already in progress on this backend, waiting for it",
						"backend", backendID, "model", modelName, "error", result.Error)
					loadDone <- nil
					return
				}
				if !isLazyLoadFallback {
					breakerOpened, retryAfter := lr.loadBackoff.recordFailure(backendID, modelName, result.Error)
					if breakerOpened {
						ridLog(lr_recentCtx()).Errorw("ensureModelLoadedOnBackend: circuit breaker opened after async load failures",
							"backend", backendID, "model", modelName,
							"error", result.Error, "retryAfterSec", int(retryAfter.Seconds()))
					}
				}
				ridLog(lr_recentCtx()).Warnw("ensureModelLoadedOnBackend: async load failed",
					"backend", backendID, "model", modelName, "error", result.Error)
				// R83 §9.3 (2026-09-26): оператор должен узнать о провале из WebUI,
				// а не только из лога. Событие публикуется в EventBus → SSE ring
				// buffer (см. eventsHub.startPump) → bell-меню и recent-errors в
				// /api/v1/health/detailed. Дедупликация по (backend, модель+текст):
				// повторные провалы с той же причиной не спамят.
				lr.proxy.publishLoadFailureEventDeduped(backendID,
					"auto_load_failed|"+modelName+"|"+result.Error,
					types.SeverityWarning,
					i18n.T("balancer.llamacpp_backend_helpers.load_failed_event_message", modelName, result.Error),
					map[string]interface{}{
						"event_kind": "auto_load_failed",
						"model":      modelName,
						"raw_error":  result.Error,
						"path":       "async_auto_load",
					})
				loadDone <- fmt.Errorf("%s", result.Error)
			} else {
				lr.loadBackoff.recordSuccess(backendID, modelName)
				claimLoadOwner(opReq.SlotPlan)
				ridLog(lr_recentCtx()).Infow("ensureModelLoadedOnBackend: async load complete",
					"backend", backendID, "model", modelName)
				loadDone <- nil
			}
		}()
		// R67a (2026-09-23): вместо немедленного 503 «загрузится через 30-180с»
		// ждём завершения загрузки ограниченное время. На нормальном железе
		// загрузка укладывается в это окно, и ПЕРВЫЙ же запрос клиента
		// обслуживается — раньше клиент получал ошибку и проходил только
		// повторный запрос. Если не успели — отдаём прежний 503+Retry-After
		// (модель продолжает грузиться, retry пройдёт).
		//
		// R83 §9.1 (2026-09-26): бюджет зависит от размера модели. Раньше здесь
		// был глобальный lbAutoLoadWait (180 с), из-за чего 16.4 GB модель на
		// bind-mount не укладывалась в ожидание: клиент получал «auto-load
		// failed» и запускал ВТОРУЮ загрузку. Явный LB_AUTO_LOAD_WAIT_SEC
		// по-прежнему уважается (см. autoLoadWaitTimeoutForModel).
		if wait := lr.proxy.autoLoadWaitTimeoutForModel(modelName); wait > 0 {
			if waitErr := lr.waitForModelLoad(reqCtx, backendID, modelName, wait, loadDone); waitErr == nil {
				ridLog(lr_recentCtx()).Infow("ensureModelLoadedOnBackend: async auto-load finished, serving request",
					"backend", backendID, "model", modelName, "waited_max", wait, "session", sessionKey)
				lr.loadBackoff.recordSuccess(backendID, modelName)
				return true, nil
			} else {
				ridLog(lr_recentCtx()).Warnw("ensureModelLoadedOnBackend: async auto-load not finished in time, returning 503",
					"backend", backendID, "model", modelName, "wait", wait,
					"error", waitErr, "session", sessionKey)
				// R451: классификация причины — одной функцией (см.
				// autoloadWaitFailureR451). Раньше отложенная из-за живых стримов
				// загрузка теряла typed-ошибку R292 и клиент читал «load started»,
				// хотя загрузку не начинали.
				if cause, terminal := autoloadWaitFailureR451(waitErr, loadDone); terminal {
					return false, cause
				}
			}
		}
		// R60.41 (2026-09-11): не говорим "failed" — мы только что kickнули
		// load, не дождавшись результата. Сообщение "auto-load in progress,
		// retry in 30s" вводит пользователя в заблуждение: он видит "failed"
		// и смотрит на GPU (которая пуста потому что load ещё не успел
		// дойти до cppworker) и думает "что-то сломалось".
		//
		// Реальный сценарий: наш goroutine только что отправил POST /api/models/load
		// в cppworker. cppworker принял его (или нет — если lock, то нет).
		// Модель будет готова через ~30-180s (зависит от n_ctx).
		//
		// Используем другую формулировку: "Model load has been started, please
		// wait N seconds" — это не "failed", это progress.
		//
		// Retry-After 30s — conservative default. Реально load может занять
		// 30-180s для 2.5B Q4_K_M модели. Клиент увидит retry и подождёт
		// ещё. Если load провалится — следующий запрос покажет actionable
		// error (R60.40 suggestion включает feasible_max_context).
		return false, fmt.Errorf("model %q load started, waiting for cppworker to finish (~30-180s depending on n_ctx)", modelName)
	}
	result := mm.ExecuteOperation(backendID, opReq)

	// R292: операция отложена (на бэкенде живые стримы) — это НЕ провал загрузки.
	// Возвращаем типизированную ошибку, чтобы верхний слой ответил 503+Retry-After
	// («занято, повтори»), а не «model load failed», и чтобы она не попала ни в
	// circuit breaker, ни в failover на другой узел.
	if result.Deferred {
		ridLog(lr_recentCtx()).Infow("ensureModelLoadedOnBackend: load deferred — active client streams",
			"backend", backendID, "model", modelName,
			"active_streams", lr.proxy.activeStreamsOnBackend(backendID),
			"retry_after_sec", result.RetryAfterSec)
		return false, &destructiveDeferredErrorR292{
			BackendID: backendID,
			Model:     modelName,
			Streams:   lr.proxy.activeStreamsOnBackend(backendID),
			RetrySec:  result.RetryAfterSec,
		}
	}

	if !result.Success {
		errStr := strings.ToLower(result.Error)
		// Round 26 v0.5.14: записываем failure в backoff. После 3 подряд failures
		// breaker откроется и предотвратит infinite retry. НЕ применяется к
		// 404/501 (lazy-load fallback) — это нормальные случаи, не баг upstream.
		if !strings.Contains(errStr, "404") && !strings.Contains(errStr, "not found") &&
			!strings.Contains(errStr, "not implemented") && !strings.Contains(errStr, "501") {
			breakerOpened, retryAfter := lr.loadBackoff.recordFailure(backendID, modelName, result.Error)
			if breakerOpened {
				ridLog(lr_recentCtx()).Errorw("ensureModelLoadedOnBackend: circuit breaker opened after failures",
					"backend", backendID, "model", modelName,
					"error", result.Error, "retryAfterSec", int(retryAfter.Seconds()))
			}
		}
		if strings.Contains(errStr, "404") || strings.Contains(errStr, "not found") ||
			strings.Contains(errStr, "not implemented") || strings.Contains(errStr, "501") {
			ridLog(lr_recentCtx()).Warnw("ensureModelLoadedOnBackend: explicit load not supported by upstream, falling back to lazy-load",
				"backend", backendID, "model", modelName, "error", result.Error)
			claimLoadOwner(opReq.SlotPlan)
			return true, nil
		}

		// Страховка: если ExecuteOperation вернул ошибку вида "model is loading"
		// (cppworker уже загружает эту модель другой горутиной, наши ретраи
		// в executeLlamaCppLoad исчерпаны), попробуем дождаться завершения
		// загрузки через polling /api/models.
		if strings.Contains(errStr, "model is loading") || strings.Contains(errStr, "loading") {
			ridLog(lr_recentCtx()).Infow("ensureModelLoadedOnBackend: load returned 'model is loading', polling for ready state",
				"backend", backendID, "model", modelName,
				"step", "wait_after_load_error",
				"op_error", result.Error)
			pollDeadline := loadWaitDeadline()
			for {
				if lr.isModelReadyOnBackend(backendID, modelName) {
					ridLog(lr_recentCtx()).Infow("ensureModelLoadedOnBackend: model became ready while polling after load error",
						"backend", backendID, "model", modelName,
						"step", "ready_after_load_error")
					// Мы получили ошибку "loading/already in progress", а не
					// подтверждённый старт своей загрузки: модель могла поднять
					// другая заявка. Владельца здесь не назначаем.
					return true, nil
				}
				if loadWaitExpired(pollDeadline) {
					ridLog(lr_recentCtx()).Errorw("ensureModelLoadedOnBackend: timeout polling for ready after load error",
						"backend", backendID, "model", modelName,
						"step", "poll_timeout_after_load_error")
					return false, fmt.Errorf("auto-load failed: %s", result.Error)
				}
				time.Sleep(500 * time.Millisecond)
			}
		}

		ridLog(lr_recentCtx()).Errorw("ensureModelLoadedOnBackend: ExecuteOperation failed",
			"backend", backendID, "model", modelName,
			"step", "execute_op_result",
			"op_success", result.Success,
			"op_error", result.Error,
			"op_message", result.Message)
		return false, fmt.Errorf("auto-load failed: %s", result.Error)
	}
	pollDeadline := loadWaitDeadline()
	// Round 24 (2026-08-04): async load поддержка — cppworker может вернуть
	// 202 Accepted с status=loading. В этом случае executeLlamaCppLoad
	// уже сделал polling до maxWait (estimated * 1.5 + 10s), и в норме
	// result.Success=true означает что state=loaded. Но metrics poller
	// cppworker'а кэширует с 1-2s задержкой, поэтому даём 5 минут на
	// финальную синхронизацию (вместо жёстких 5s — gemma-4 5GB грузится
	// 60-90s, 5s deadline давал false positive "still loading").
	for {
		if lr.isModelReadyOnBackend(backendID, modelName) {
			logger.Get().Infow("ensureModelLoadedOnBackend: auto-load successful",
				"backend", backendID, "model", modelName)
			// Round 26 v0.5.14: успешный load сбрасывает circuit breaker
			lr.loadBackoff.recordSuccess(backendID, modelName)
			claimLoadOwner(opReq.SlotPlan)
			return true, nil
		}
		models := lr.queryCppWorkerModels(backendID)
		foundLoading := false
		foundError := false
		for _, m := range models {
			if !matchCppWorkerModel(modelName, m) {
				continue
			}
			if m.State == "loading" {
				foundLoading = true
			}
			if m.State == "error" {
				foundError = true
			}
		}
		if foundError {
			return false, fmt.Errorf("cppworker reported error state for model %q", modelName)
		}
		if !foundLoading && loadWaitExpired(pollDeadline) {
			return false, fmt.Errorf("load reported success but model never reached state=loaded (deadline 5s)")
		}
		if loadWaitExpired(pollDeadline) {
			return false, fmt.Errorf("load reported success but model still in state=loading after 5s")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// proxyHTTP — R59.15c: thin wrapper over Proxy.proxyRequestToBackend.
//
// R83/v67 (2026-10-02): таймаут снят (был 120s). Через этот путь идут
// /api/show, /api/pull, /api/create, причём /api/pull — это СКАЧИВАНИЕ модели:
// 15-гигабайтный GGUF не укладывается ни в 30s, ни в 120s. http.Client.Timeout
// обрывал запрос, не отменяя работу на бэкенде (cppworker продолжал качать),
// и клиент видел 502, а модель — «не загрузилась».
//
// Теперь ждём терминального состояния: ответ/ошибку бэкенда или отмену
// клиентского контекста (r.Context()). Явный кап — LB_ALLOW_MODEL_OP_TIMEOUT_SEC.
func (lr *LlamaCppRouter) proxyHTTP(r *http.Request, backendID string) (*http.Response, error) {
	return lr.proxy.proxyRequestToBackend(r, backendID, modelOpHTTPTimeout())
}
