package balancer

import (
	"net"
	"net/http"
	"net/http/httputil"
	"sync"
	"sync/atomic"
	"time"

	"ollama-loadbalancer/internal/backendgroup"
	"ollama-loadbalancer/internal/modelreplication"
	"ollama-loadbalancer/internal/rpccoordinator"
	"ollama-loadbalancer/internal/virtualmodel"
	"ollama-loadbalancer/pkg/types"
)

// Proxy - HTTP прокси для балансировки запросов.
//
//nolint:govet // R1111: fieldalignment Proxy (16 B padding) подавлен осознанно: порядок полей сохраняет исторические комментарии.
type Proxy struct {
	// R487 (2026-11-11): индекс «request_id → где заявка» (очередь или бэкенд).
	// Без него POST /api/cancel выбирал адресатов по МОДЕЛИ и рассылал приказ во
	// все бэкенды с загруженной моделью — убивая чужую работающую генерацию и не
	// снимая запись из очереди (живой архив второго стенда, 2026-11-11).
	reqIdxR487   *requestIndexR487
	reqIdxMuR487 sync.Mutex

	// R495 S2 (2026-11-18): классификатор «во что уперлась карта» (shadow).
	bottleneckMuR495  sync.Mutex
	bottleneckTracker *bottleneckTrackerR495

	// R598 (R495 S2b, 2026-11-19): EMA скорости префилла/декода — второй источник
	// для классификатора. Только данные: решения по нему не принимаются.
	throughputMuR598 sync.Mutex
	throughputEMA    *throughputEMAR598

	config   *types.LoadBalancerConfig
	backends map[string]*BackendState

	// profilesMu — R423 (2026-11-06): замок карты per-model профилей
	// (config.LlamaCppModelProfiles).
	//
	// ЗАЧЕМ. Профили пишет админка (PUT/DELETE профиля, импорт config.json,
	// загрузка profiles.json с диска), а читают горячие пути запроса: резолв
	// окна, preflight n_ctx, выбор модели для загрузки, AutoTune, таймауты.
	// Это разные горутины, а обычная map в Go не переживает одновременное
	// чтение и запись: получается либо DATA RACE (его и нашёл CI), либо
	// фатальный "concurrent map read and map write" — падение балансера.
	//
	// ПОРЯДОК ЗАМКОВ: profilesMu — ЛИСТОВОЙ, после него нельзя брать p.mu или
	// любой другой замок. Все читатели берут СНИМОК карты (profilesSnapshotR423)
	// и работают с ним уже без замка — см. model_profiles_guard.go.
	profilesMu sync.RWMutex

	// mu — КОРНЕВОЙ лок реестра бэкендов.
	//
	// LOCK ORDER (R284, 2026-10-29). Порядок захвата СТРОГО:
	//
	//	p.mu  ->  state.mu  ->  (чужие локи: metricsMgr.mu, sessionMgr, ...)
	//
	// Обратный порядок запрещён: если кто-то держит state.mu и берёт p.mu,
	// получается инверсия и вечный дедлок (R91 описал это для metricsMgr.mu).
	//
	// ПОД p.mu НЕЛЬЗЯ: сеть, диск, HTTP-вызовы, ожидание каналов, time.Sleep и
	// вызовы методов, которые сами берут p.mu. sync.RWMutex НЕ рекурсивен: если
	// горутина, держащая RLock, возьмёт RLock ещё раз, а между ними встанет
	// писатель (Lock), второй RLock не выдадут НИКОГДА — писатель ждёт первого
	// читателя, читатель ждёт писателя. Ровно это положило балансер под
	// нагрузкой агентских метрик (R284): selectByResourcesExcluding держал RLock
	// и вызывал checkResourceLimits, который брал RLock повторно, а писатель
	// (UpdateBackendAgentStatus на каждый POST метрик) уже ждал.
	//
	// Правила для новых мест:
	//  1. под p.mu — только работа с памятью;
	//  2. методы с суффиксом ...Locked НЕ берут p.mu и требуют, чтобы вызывающий
	//     уже держал его (checkResourceLimitsLocked, findBackendWithModelExcludingLocked);
	//  3. публичный метод, который может быть вызван из-под лока, обязан иметь
	//     ...Locked-вариант, а не «предполагать, что лок свободен»;
	//  4. сторож — lockorder_r284_test.go: он статически ищет в пакете пары
	//     «держит p.mu -> вызывает метод, берущий p.mu» и падает на них.
	mu         sync.RWMutex
	sessionMgr *SessionManager
	metricsMgr *MetricsManager
	queueMgr   *QueueManager
	predictor  *Predictor
	// healthChecker — опциональная зависимость. Выставляется через SetHealthChecker
	// после конструктора (избегаем circular dep). Используется для MarkUnhealthy
	// при persistent connection failures (Round 8 fix).
	healthChecker          *HealthChecker
	client                 *http.Client    // Клиент для обычных запросов
	streamingClient        *http.Client    // Клиент для streaming/SSE запросов (без таймаута)
	streamingTransportBase *http.Transport // Базовый Transport для per-request клонов с ResponseHeaderTimeout
	statePath              string          // Путь к state файлу
	saveTimer              *time.Timer     // Таймер для debounced autosave
	saveMu                 sync.Mutex      // Мьютекс для защиты saveTimer
	totalRequests          int64           // Atomic: всего запросов через прокси
	// D4.2 (2026-11-25): попытки инференс-запросов, включая отказы. Растут в
	// ServeHTTP до диспетчеризации; totalRequests (успехи) остаётся как было.
	totalAttempts  int64           // Atomic: попытки запросов (успех + отказ)
	ollamaRouter   *OllamaRouter   // Маршрутизатор Ollama API endpoint'ов
	llamaCppRouter *LlamaCppRouter // Маршрутизатор llama.cpp API endpoint'ов
	// R-Image (2026-09-27): маршрутизатор image-бэкендов (тип image_cpp):
	// /v1/images/*, /sdapi/v1/*, /api/image/*.
	imageRouter *ImageRouter

	// R-Media (2026-11-25): маршрутизатор медиа-бэкендов (тип media_gen):
	// /v1/media/*, /api/media/*. Async job-контракт, тот же принцип изоляции,
	// что у imageRouter.
	mediaRouter *MediaRouter

	// R853 (2026-12-04): маршрутизатор тренажёров (тип trainer):
	// /v1/train/*, /api/train/*. Контроль-плоскость обучения — тот же принцип
	// изоляции, что у mediaRouter, но БЕЗ VRAM-гейта балансера: гейт принадлежит
	// самому тренажёру (internal/traingate).
	trainRouter *TrainRouter

	// R903 (2026-12-16): маршрутизатор unimateworker'ов (тип unimate):
	// /v1/unimate/* и /api/unimate/*. Гейт VRAM — unimate_gate.go.
	unimateRouter *UnimateRouter

	// R-Image Phase 6 (2026-10-02): VRAM-гейт и ресурсный лок GPU для
	// сосуществования image-генерации с текстовым инференсом. Вся логика —
	// image_resources.go; инициализируется сразу после imageRouter.
	imageRes *imageResources

	// Round 31 #7 (2026-08-09): token usage tracking.
	// Atomic counters для агрегации prompt/completion tokens по моделям.
	// Используется для мониторинга через /api/v1/stats/tokens endpoint.
	// Ключ = model name, value = ModelTokenUsage.
	tokensByModelMu sync.RWMutex
	tokensByModel   map[string]*ModelTokenUsage

	// R302 (2026-10-29): калибровка оценки промпта по фактическим токенам
	// воркера (см. prompt_calibration.go). nil — калибровка выключена
	// (Proxy собран литералом в тесте); все потребители обязаны это переносить
	// и работать по сырому heuristic.
	promptCalib *promptCalibration

	// llamaCppMetricsPoller синхронизирует metricsMgr.llamaMetrics[].LoadedModels
	// с фактическим состоянием cppworker через периодический poll /api/models.
	// Нужен для отображения загруженных моделей в WebUI (страница GGUF) и
	// API /api/v1/gguf/backends, когда модели загружены в обход балансера.
	llamaCppMetricsPoller *llamaCppMetricsPoller

	// R118.15: канал закрытия петли замеров пропускной способности до узлов
	// раскладки (rpc_link_measure.go). nil — замеры не запускались.
	linkMeasureStop chan struct{}

	// R72 (P0): placement policy — решение о размещении модели.
	// Состояния в Proxy нет: политика читается из конфига
	// (p.config.Balancing.Placement), см. placement.go.

	// nctxReload — координатор adaptive n_ctx auto-reload (Stage 3, 5).
	// Решает, можно ли перезагрузить модель с большим n_ctx (если VRAM
	// позволяет), или вернуть клиенту 413. Вызывается из llamacpp_transport.go
	// когда upstream (cppworker) возвращает ErrNCtxNeedsReload.
	nctxReload *NCtxReloadCoordinator

	// R118.2 (2026-10-14): состояние раскладки слоёв (rpc_layout_guard.go).
	// rpcLayoutApplied — последний применённый состав узлов на бэкенд (чтобы не
	// переписывать конфиг cppworker'а на каждом тике), rpcLayoutReason — причина
	// деградации для API/WebUI, rpcProbe — проверка узла (подменяется в тестах).
	// Все три читаются и пишутся под p.mu; нулевое значение пригодно к работе.
	rpcLayoutApplied map[string]string
	rpcLayoutReason  map[string]string
	rpcProbe         func(string, time.Duration) bool

	// R870 (2026-12-11): заморозка смены раскладки на время загрузки модели.
	//
	// ЖИВОЙ АРХИВ стенда 2 (diag-a1af3c1e, A10-126/ASTRA-I9): загрузка
	// Ternary-Bonsai стартовала С раскладкой (08:24:31, tensor split 0.52/0.48),
	// а через 15 с гард отправил rpcEnabled=false — адрес донора на миг выпал из
	// wanted (узел не подтвердил listening), — и llama.cpp не смог создать
	// контекст: «failed to create context» (08:25:02). Затем гард включил
	// раскладку обратно, и цикл повторился (09:03, 09:04). Модель не легла ни
	// локально, ни на донора.
	//
	// rpcLayoutFrozenSince — с какого момента смена отложена (под p.mu);
	// rpcLoadProbe — проверка «на бэкенде грузится модель» (подменяется в тестах).
	rpcLayoutFrozenSince map[string]time.Time
	rpcLoadProbe         func(*types.Backend) (loading bool, known bool)
	// R901: occupancy probe distinguishes loading/loaded; a loaded model's
	// RPC layout must never be changed underneath it (RPC1/RPC2 busy donors
	// look dead to TCP probes). Legacy rpcLoadProbe remains for tests.
	rpcOccupancyProbe func(*types.Backend) (loading, loaded, known bool)

	// R862 (2026-12-07): ЯВНАЯ связка «мастер → доноры» из WebUI.
	// Карта masterID → отсортированный список donorID. Пустая карта = прежнее
	// поведение «все доноры всем мастерам» (обратная совместимость). Ключ с
	// пустым списком = оператор явно сказал «у этого мастера доноров нет».
	// Читается и пишется под p.mu (rpc_bindings.go).
	rpcBindings map[string][]string

	// R349 (2026-10-31): короткий кэш проб узлов раскладки. Один проход guard'а
	// дёргал узел несколько раз (список для мастера + решение о приказе +
	// разрешение адреса R350), и донор видел 10-11 TCP-подключений в минуту при
	// простаивающем стенде. Под своим мьютексом, а не под p.mu: проба включает
	// сетевой dial, держать p.mu на это время нельзя.
	rpcProbeMu       sync.Mutex
	rpcProbeCachedBy map[string]rpcProbeCacheEntry

	// R133 (2026-10-16): управление СОБСТВЕННЫМ узлом раскладки бэкенда-донора
	// (rpc_layout_node.go). rpcNodeServed — помним, что узел подняли МЫ
	// (роль donor), чтобы при смене роли погасить именно своё решение, а не
	// ручной тумблер оператора; rpcNodeReason — почему узел не в том состоянии,
	// которого требует роль (для API/WebUI); rpcNodeReachable — последняя
	// проверка доступности узла с балансера. Под p.mu.
	rpcNodeServed    map[string]bool
	rpcNodeReason    map[string]string
	rpcNodeReachable map[string]bool
	// rpcNodeOrder/rpcNodeOrderAt — последний отправленный приказ узлу и его
	// время: повторяем не каждый тик, а только когда он снова нужен.
	// rpcNodeOrderState (R159) — грубое состояние воркера на момент приказа
	// (unknown|up|starting|down): пока состояние не изменилось, повтор глушим,
	// а как только изменилось (узел упал/начал слушать) — действуем сразу.
	rpcNodeOrder      map[string]string
	rpcNodeOrderAt    map[string]time.Time
	rpcNodeOrderState map[string]string
	// R814 (2026-11-30): сколько приказов подряд ушло при НЕИЗМЕННОМ состоянии
	// узла, и когда началась эта серия.
	//
	// ЗАЧЕМ. Прод-архив 12:47: донор WIN-I9 получал приказ каждые 2 минуты —
	// ×163 за 5 часов, состояние «starting» не менялось ни разу (узел не может
	// подняться: у донора другой коммит llama.cpp). Повтор без конца — не
	// самовосстановление, а молчание о том, что узел не поднимается. Теперь
	// интервал повтора растёт (2→4→8→16→30 мин), а на третьем приказе печатается
	// ОДНО предупреждение с тем, что проверить на доноре.
	rpcNodeOrderStreak map[string]int
	rpcNodeOrderSince  map[string]time.Time

	// R118.15 (2026-10-14): замеры канала до узлов раскладки, сделанные САМИМ
	// балансером (rpc_link_measure.go): backendID → последний замер.
	// Раньше значение приходило только из .env оператора (LB_RPC_LINK_MBPS) и
	// молча устаревало. Под p.mu; нулевое значение пригодно к работе.
	rpcLinkMeasured map[string]rpcLinkMeasurement

	// R118.7 (2026-10-14): запомненные отказы «окно физически недостижимо»
	// (nctx_infeasible.go): cppworker ответил 422 на перезагрузку окна.
	// Пока запись жива, preflight не планирует перезагрузку выше потолка, а
	// отвечает клиенту 413 с причиной. Ключ — backendID|model. Под p.mu.
	nctxInfeasible map[string]nctxInfeasible

	// R856 (2026-12-04): применённый воркером ПОТОЛОК окна (nctx_capped.go).
	// Воркер ограничил n_ctx (CPPWORKER_MAX_N_CTX или гейт памяти) — балансер
	// запоминает фактическое окно и не планирует рост выше него. Ключ —
	// backendID|model. Под p.mu.
	nctxCapped map[string]nctxCapped

	// R119 (2026-10-15): запомненные отказы «такой модели на бэкенде НЕТ»
	// (model_missing.go): cppworker ответил 404 на попытку загрузки, то есть
	// модель отсутствует на диске. Пока запись жива (TTL 60 c), preflight НЕ
	// планирует перезагрузку, а клиент сразу получает 404 с причиной и списком
	// доступных моделей — иначе клиент уходил в retry-цикл 503 «is being
	// reloaded … retry in 30s» и падал по своему таймауту («Internal Server
	// Error»). Ключ — backendID|model. Под p.mu.
	modelMissing map[string]modelMissing
	// R185 (2026-10-20): запомненные ТЕРМИНАЛЬНЫЕ отказы «эта карта не
	// поддерживается образом» (cuda_arch_refusal.go). Живой разбор: образ
	// собран под CUDA_ARCH=86;120, карта sm_75 — первое GPU-ядро убивало воркер
	// SIGABRT, а клиент получал 503 «повтори» и крутил перезагрузки вечно.
	// Теперь отказ запоминается и клиент получает 400 с причиной и советом.
	// Ключ — backendID|model. Под p.mu.
	modelArchUnsupported map[string]modelArchUnsupported
	// R119 (2026-10-15, пункт 4): происхождение параметров загрузки модели —
	// какой слой дал каждое значение (request / profile / default_profile /
	// backend). Считается при загрузке (load_provenance.go) и отдаётся API,
	// чтобы оператор видел источник рядом со значением. Ключ — backendID|model.
	loadProvenance map[string]loadProvenanceRecord

	// R910: владение загруженной моделью — чат, который инициировал загрузку.
	// Ключ backendID|model. Свой mutex (modelOwnersMu), а не p.mu: владение
	// читается/пишется на каждом запросе, а p.mu уже вложенно читается в
	// backendRejectionsR460, и лишний writer там давал RLock-дедлок.
	modelOwners   map[string]modelOwnershipR910
	modelOwnersMu sync.RWMutex
	// R910: частота записи lease-обновлений в model-owners.json. Под своим
	// mutex, чтобы не держать modelOwnersMu на файловом I/O.
	modelOwnersPersistMu   sync.Mutex
	modelOwnersLastPersist time.Time

	// lbAutoLoadAsync — R60.33 (2026-09-10): если true, auto-load
	// запускается в goroutine и balancer сразу возвращает 503+Retry-After
	// (вместо sync wait 3 мин). default=true. env LB_AUTO_LOAD_ASYNC=0
	// → legacy sync.
	lbAutoLoadAsync bool

	// lbAutoLoadWait — R67a (2026-09-23): сколько ждать завершения авто-загрузки
	// модели в async-режиме, прежде чем вернуть клиенту 503+Retry-After.
	// env LB_AUTO_LOAD_WAIT_SEC (0 = прежнее поведение «сразу 503»).
	// default 180s. См. autoload_wait.go.
	lbAutoLoadWait time.Duration

	// admission — R67b (2026-09-23): очередь ожидания свободного слота для
	// inference-запросов llama.cpp (см. admission_queue.go). Устраняет «резкий
	// 503» при занятых слотах и даёт per-session справедливость. Предел ожидания
	// (LB_ADMISSION_WAIT_SEC) хранится внутри очереди — так Proxy не растёт и
	// остаётся в своей allocator size class (govet fieldalignment).
	admission *admissionQueue

	// R229 (2026-10-22): протокол ключа admission-очереди (openai/ollama) — бейджи
	// в waiting_detail. Указатель: структура Proxy не растёт (fieldalignment).
	admissionProto *admissionProtocols

	// lbNCtxReloadAsync — R60.47 (2026-09-11): если true, n_ctx auto-reload
	// (triggered by cppworker 400 prompt_too_long) запускается в goroutine и
	// balancer СРАЗУ возвращает 503+Retry-After. default=true. env
	// LB_NCTX_RELOAD_ASYNC=0 → legacy sync reload+retry (single round-trip).
	//
	// Pre-R60.47: handleNCtxReloadActual блокировал HTTP handler до 5 мин
	// (cppworker waitTimeoutSec=300), клиенты (OpenWebUI 30-60s timeout)
	// cancel-или → "empty response". Retry приводил к cascade.
	lbNCtxReloadAsync bool

	// R54.4 (2026-08-24): AutoTune tracker — circuit breakers per (backend, model).
	// Защищает от reload storm когда AutoTune fix не удаётся.
	// Инициализируется lazily в triggerAutoTuneReload (нулевый указатель = default cfg).
	autoTuneTracker *AutoTuneTracker

	// R55.2 (2026-08-24): AutoTune history log - ring buffer последних N=500 events.
	// Используется для operator visibility: "что AutoTune делал за последние 24h?"
	// Инициализируется lazily в AutoTuneHistory() getter.
	autoTuneHistory *AutoTuneHistory

	// R54.9 (2026-08-24): Workload tracker — per-(backend, model) sliding window
	// num_ctx samples. Используется AutoTune для workload-aware KV cache
	// selection (light workload → f16, heavy → q4_0).
	// Инициализируется lazily в WorkloadTracker() getter.
	workloadTracker *WorkloadTracker

	// R245 (2026-08-27): защита ленивой инициализации workloadTracker/autoTuneHistory.
	//
	// WorkloadTracker() вызывается из proxyRequestLlamaCpp на каждый запрос, то есть
	// конкурентно из нескольких goroutine. Без мьютекса два запроса одновременно
	// видели nil, оба писали указатель (data race, ловится -race в CI), а второй
	// экземпляр терял накопленные samples. Отдельный мьютекс (не p.mu) — чтобы не
	// втягивать реестр бэкендов в этот путь и не ломать порядок блокировок.
	autoTuneLazyMu sync.Mutex

	// R54.6 (2026-08-24): ModelManager reference для AutoTune apply (load+unload).
	// Использует existing p.modelManager (set в NewProxy). SetModelManager() — alias
	// для совместимости с R54.6 handler'ами.

	// EventBus (вынесен в eventbus.go)
	eventBus *EventBus

	// R83 (2026-09-25): дедупликация уведомлений о провале загрузки модели.
	//
	// Agent присылает метрики каждые ~10 с, и причина провала живёт в cppworker
	// 10 минут — без дедупликации это ~60 одинаковых уведомлений на один провал,
	// а SSE ring buffer вмещает всего 100 событий, то есть полезное было бы
	// вытеснено (см. internal/api/handlers_events.go). Публикуем только СМЕНУ
	// причины (backendID → key) и одно info-событие при восстановлении.
	// Ключ — LoadFailureInfo.Key() (модель + код причины).
	loadFailureMu   sync.Mutex
	loadFailureSeen map[string]string

	// R700 (2026-11-24): дедупликация уведомлений о СРАБОТАВШИХ ГЕЙТАХ (диск,
	// RAM, VRAM, окно, слоты) — см. gate_notices.go.
	//
	// Ключ — «гейт|узел». Без дедупа один заблокированный по диску узел давал
	// бы событие на каждый заход в очередь (опрос ~6 раз в секунду), а SSE ring
	// хранит 100 событий: полезная история вытеснялась бы потоком одинаковых
	// строк. Публикуется одно уведомление на эпизод + повтор при смене чисел.
	gatesMu   sync.Mutex
	gatesSeen map[string]*gateNoticeStateR700

	// Round 40 #3 (2026-08-18): apiReverseProxy пересылает /api/v1/*
	// запросы с proxy-порта (18080) на локальный API-сервер (18081).
	// Без этого balancer не знает про /api/v1/* пути и они падают
	// в основной flow proxyRequest → queueRequest → зависают на 30s
	// timeout (Round 22 BUG #7). Теперь balancer сразу forward'ит
	// на API сервер, который знает про эти endpoint'ы.
	apiReverseProxy *httputil.ReverseProxy

	// Background controllers
	AutoPull        *AutoPullManager     // Менеджер автоматической загрузки моделей (Pull-on-Demand)
	unloadScheduler *UnloadScheduler     // Планировщик выгрузки моделей
	agentChecker    *agentTimeoutChecker // Проверка таймаута агентов

	// R91 (2026-10-09): каталог моделей НА ДИСКЕ по бэкендам
	// (см. model_catalog.go). Нужен, чтобы не отправлять запрос на узел, где
	// файла модели нет вовсе, и чтобы можно было безопасно поднять модель на
	// узле, где она лежит.
	modelCatalog *modelCatalog

	// R269: отслеживание актуальной стабильной версии llama.cpp (кэш на диске
	// + фоновая петля по TTL). nil = не запущено (тесты/урезанный прокси) —
	// все геттеры обязаны это переживать.
	llamaUpstream *llamaUpstreamTracker

	// RPC model distribution modules
	modelReplication    *modelreplication.ModelGroupManager
	replicationSelector *modelreplication.GroupAwareSelector
	replicationCtrl     *modelreplication.GroupController
	virtualModels       *virtualmodel.Registry
	virtualModelRouter  *virtualmodel.Router
	rpcCoordinator      *rpccoordinator.ModelCoordinator

	// R92 (S2, план 2026-10-07): логические бэкенды — группы узлов, между
	// которыми разрезана ОДНА модель (мастер + воркеры RPC). Реестр неизменяем
	// после построения; состояние узлов подтягивается замыканием
	// groupMemberInfoR92. См. backend_group.go.
	//
	// R420 (2026-11-03): atomic.Pointer, а НЕ голый *Registry.
	//
	// ЖИВОЙ ДЕФЕКТ (CI, -race, tests). NewProxy запускает GroupController
	// (initRpcModules → setupReplicationManager) ДО initBackendGroupsR92, и его
	// горутина читает реестр из freeBackendsForReplicationR379. Без
	// синхронизации запись указателя и чтение в другой горутине не имеют
	// happens-before: race detector показывал гонку на самой map внутри Registry
	// (IsWorker против NewWithModelInfo) — читатель мог увидеть недостроенный
	// объект. atomic.Pointer даёт и happens-before, и безопасную подмену при
	// reload конфига.
	backendGroups atomic.Pointer[backendgroup.Registry]

	// R304 (2026-10-30): снимок ролей раскладки для горячего пути — кто донор и
	// чей он. Неизменяемый объект под atomic.Pointer: читается без p.mu, поэтому
	// предикат «донор не держит своих копий» безопасен и там, где блокировка уже
	// взята (вложенный RLock при ожидающем писателе — дедлок R284).
	// Пересобирается при смене роли, на старте и на каждом тике гарда раскладки.
	// См. donor_exclusive.go.
	donorIdxR304 atomic.Pointer[donorIndexR304]

	// Phase 8 (2026-07-10): P.1 — rpc_coordinator production mode.
	// RpcCoordinatorDispatcher routes inference через coordinator при
	// OperatingMode=rpc_coordinator. Phase 8.5: добавлено поле + scaffold в
	// ServeHTTP. Phase 9: полная интеграция (streaming + circuit breakers).
	rpcDispatcher *RpcCoordinatorDispatcher

	// VirtualRouter routes virtual models (alias-on-pool) при
	// OperatingMode=virtual_router. Phase 8 P.2: перехватывает requests
	// с model=virtual:xxx и выбирает backend через Selector.
	virtualRouter *VirtualRouter

	// Прокси-логгер для отслеживания запросов
	proxyLogger *ProxyLogger

	// Model management
	modelManager *ModelManager

	// Recent clients tracking (for monitor discovery particles)
	recentClients   map[string]*types.RecentClient
	recentClientsMu sync.RWMutex

	// R1108: единый реестр in-flight inference-запросов (stream + non-stream).
	// Источник для активных сессий, recentClients, монитора и shutdown.
	inflight *inflightRegistry

	// R1123: накопленные токены и число вызовов по клиенту/сессии. Тексты не
	// хранятся; карты живут только в памяти процесса и обновляются при
	// завершении вызова (после usage воркера или по preflight-оценке).
	usageMu        sync.RWMutex
	usageByClient  map[string]*types.UsageTotals
	usageBySession map[string]*types.UsageTotals

	// R1049: rolling tool-workload counters for strict-assistant recommendation.
	assistantTelemetryMu sync.Mutex
	assistantTelemetry   map[string]*assistantTelemetryRecR1049

	// Кеширование доверенных прокси-сетей (парсятся один раз при инициализации)
	trustedNets []*net.IPNet

	// Graceful shutdown
	shuttingDown  atomic.Bool
	activeStreams sync.WaitGroup // счётчик активных SSE-сессий

	// R271 (2026-10-29): учёт активных стримов ПО БЭКЕНДУ и ПО МОДЕЛИ.
	//
	// activeStreams выше — только для graceful shutdown (он глобальный), и по
	// нему нельзя понять, идёт ли стрим на конкретном бэкенде. Из-за этого
	// перезагрузка модели по запросу ВТОРОГО клиента выгружала модель под
	// активным стримом первого, и тот обрывался с «stream ended by upstream
	// before completion». См. active_streams.go.
	streamsR271 activeStreamsR271

	// R664 (шаг A, исправление живого прогона r261120-r679): очередь отложенного
	// роста окна и учёт идущих ходов клиента. Рост по заявке клиента исполняется
	// между ходами, а не в preflight: unload+load под обслуживаемым запросом —
	// это 46.9 с до первого байта (живой факт стенда). Поле-значение (не
	// указатель): нулевое состояние рабочее, поэтому тестовые литералы
	// &Proxy{...} не ломаются. См. growth_deferral.go.
	growthDeferralR664 growthDeferralR664

	// Семафор для ограничения одновременных warmup (загрузка моделей в VRAM).
	// Каждая загрузка делает POST /api/generate, который блокирует слот Ollama.
	// Ограничение предотвращает исчерпание всех свободных слотов загрузками.
	warmupSem chan struct{}

	// coldLoadStateR659 — память о запущенных «загрузках вместо ожидания»
	// (cold_load_placement_r659.go). Нужна, чтобы заявки, одновременно ждущие в
	// очереди, не отправляли по POST /load каждая: загрузка одна, ожидать её
	// можно всем. Поле-значение (не указатель): нулевое состояние рабочее,
	// поэтому тестовые литералы &Proxy{...} и старые инициализаторы не ломаются.
	coldLoadStateR659 coldLoadStateR659

	// modelLatencyTracker собирает per-model метрики генерации (tokens/sec,
	// inter-token gap, first-byte latency) для адаптивного расчёта таймаутов.
	// Используется в proxyRequestLlamaCpp, handleStreamingResponse и proxyRequest
	// для замены глобальных таймаутов на per-model.
	modelLatencyTracker *ModelLatencyTracker

	// metricsHTTPDoer — HTTP-клиент для heartbeat /api/info polling
	// в preflightNCtxReloadIfNeededSync (см. queryBackendReloadPending).
	// По умолчанию nil → используется реальный *http.Client{Timeout: 2s}.
	// Тесты могут подменить на in-memory stub, чтобы не зависеть от сети
	// (см. internal/balancer/nctx_reload_sync_test.go).
	metricsHTTPDoer interface {
		Do(*http.Request) (*http.Response, error)
	}
}
