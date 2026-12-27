package types

import "time"

// BackendMetrics - метрики бэкенда в реальном времени
type BackendMetrics struct {
	// R571 (R495 S4): вердикт «во что упёрлась карта» и подсказка «что делать» в
	// снапшоте кластера — карточка бэкенда показывает причину, а не голые проценты.
	// Строки, а не balancer-структура: pkg/types не может импортировать балансер.
	BottleneckKind   string `json:"bottleneckKind,omitempty"`
	BottleneckAdvice string `json:"bottleneckAdvice,omitempty"`
	// R598 (R495 S2b): EMA скорости префилла/декода по завершённым запросам —
	// второй источник для классификатора. Только данные, решения по ним не
	// принимаются (решение владельца: сначала «тень»). Ноль = не измерено.
	PrefillTpsEma     float64       `json:"prefillTpsEma,omitempty"`
	DecodeTpsEma      float64       `json:"decodeTpsEma,omitempty"`
	ThroughputSamples int64         `json:"throughputSamples,omitempty"`
	ID                string        `json:"id"`
	Timestamp         time.Time     `json:"timestamp"`
	Status            BackendStatus `json:"status"`
	HasAgent          bool          `json:"hasAgent"` // Флаг наличия активного агента

	// Идентификатор текущего запроса, для которого собраны эти метрики
	// (correlation id, прокидывается из middleware и логов).
	RequestID string `json:"request_id,omitempty"`

	// Тип бэкенда и движок
	BackendType BackendType   `json:"backendType"`
	Engine      BackendEngine `json:"engine"`

	// Конфигурация бэкенда (атомарно копируется из Backend)
	Host string `json:"host"`
	// NodeAddr — R-MultiHost (2026-10-07): сетевой адрес узла, с которого пришла
	// регистрация (см. types.Backend.NodeAddr). Нужен де-дупликации: имя хоста
	// НЕ является идентичностью в multi-host — на двух машинах с одинаковым
	// compose контейнеры называются одинаково, и две разные машины дают один и
	// тот же (host, port). Наблюдалось на живой паре: `imageworker` (машина 1) и
	// `IMAGEWORKER-34` (машина 2) получили host="imageworker", ключи совпали, и
	// из списка пропадала одна из машин — в WebUI это выглядело как «мигание».
	NodeAddr      string `json:"nodeAddr,omitempty"`
	OllamaPort    int    `json:"ollamaPort"`
	CppWorkerPort int    `json:"cppWorkerPort,omitempty"` // Порт cppworker для llama.cpp-бэкендов
	// ImagePort — порт image-воркера (тип image_cpp). Заполняется из
	// Backend.EffectiveImagePort(); без него Monitor/WebUI не могли показать
	// отдельный порт image-бэкенда (жалоба оператора, 2026-10-02).
	ImagePort int `json:"imagePort,omitempty"`

	// Image — данные image-бэкенда (модели, состояние, VRAM) из поллера
	// image_resources. nil для текстовых бэкендов.
	// Без этого поля WebUI/Monitor видели image-бэкенд «пустым»: ни моделей,
	// ни состояния (у текстовых они лежат в Ollama/LlamaCpp).
	Image *ImageBackendMetrics `json:"image,omitempty"`

	// R908: производная оценка локального аппаратного потенциала. nil у
	// метрик, которые ещё не проходили через GetClusterState/агрегацию
	// (например, сырой push агента), — WebUI обязан переживать отсутствие.
	Potential *BackendPotential `json:"potential,omitempty"`

	// R1049: strict-assistant policy, recommendation and tool telemetry.
	Assistant *AssistantInfo `json:"assistant,omitempty"`

	// R1061: explicit runtime policy (assistant + R776 loop guard + client guidance).
	RuntimePolicy *RuntimePolicyInfo `json:"runtimePolicy,omitempty"`

	// GPU метрики
	GPU GPUMetrics `json:"gpu"`

	// Системные метрики
	System SystemMetrics `json:"system"`

	// Ollama метрики (только для ollama-бэкендов)
	Ollama OllamaMetrics `json:"ollama"`

	// llama.cpp метрики (только для llama_cpp-бэкендов)
	LlamaCpp LlamaCppMetrics `json:"llamaCpp,omitempty"`

	// LoadFailure — причина последнего провала загрузки модели (R83).
	//
	// Заполняет agent из cppworker /api/models (поле load_failure) и пересылает
	// в этом же push'е. Балансер публикует уведомление только на СМЕНУ причины
	// (см. LoadFailureInfo.Key), поэтому поток событий не зависит от частоты
	// опроса и не забивает SSE-буфер (в нём всего 100 событий).
	LoadFailure *LoadFailureInfo `json:"loadFailure,omitempty"`

	// LoadDegraded — модель загружена, но работает деградированно (R83 §9.4
	// шаг 1б, 2026-09-26): сегодня это cpu_only, когда веса не влезли в VRAM.
	//
	// Почему отдельное поле, а не loadFailure: загрузка УДАЛАСЬ. Балансер
	// публикует уведомление с severity=warning и отдельной дедупликацией
	// (DegradedLoadInfo.Key) — «не хватило памяти» о работающей модели было бы
	// ложью, а последующее «загрузка восстановлена» — второй ложью.
	LoadDegraded *DegradedLoadInfo `json:"loadDegraded,omitempty"`

	// Прогноз критического состояния
	Prediction Prediction `json:"prediction"`

	// --- Monitor-friendly computed fields (filled by GetClusterState) ---
	Score                 float64 `json:"score"`                 // Calculated routing score
	MaxConcurrentRequests int     `json:"maxConcurrentRequests"` // From backend config
	// RuntimeMaxConcurrentRequests — операторский лимит допуска (PUT /limits,
	// WebUI). 0 = не задан / авто по слотам модели. В отличие от
	// MaxConcurrentRequests (эффективная вместимость) это НАМЕРЕНИЕ оператора.
	// R1100: для llama.cpp он не является потолком фактических слотов модели и
	// оставлен только для обратной совместимости/диагностики.
	RuntimeMaxConcurrentRequests int `json:"runtimeMaxConcurrentRequests,omitempty"`
	// MaxModels / RuntimeMaxModels — R1100: операторское намерение по числу
	// загруженных моделей. Больше не участвует в допуске загрузки llama.cpp;
	// поля отдаются для диагностики и обратной совместимости.
	MaxModels        int `json:"maxModels,omitempty"`
	RuntimeMaxModels int `json:"runtimeMaxModels,omitempty"`
	// RuntimeCapacityOperatorSet — значение задано оператором, включая 0=auto.
	RuntimeCapacityOperatorSet bool `json:"runtimeCapacityOperatorSet,omitempty"`
	// NodeClaimedCapacity — диагностическая заявка узла (fallback, не operator cap).
	NodeClaimedCapacity int `json:"nodeClaimedCapacity,omitempty"`
	// MaxConcurrentRequestsSource — откуда взялась эффективная вместимость
	// (model_slots/operator/node/static/model_slots_unknown). Нужен WebUI, чтобы
	// отличить «модель держит 2 слота, но лимит 1» от «модель вообще 1 слот».
	MaxConcurrentRequestsSource string `json:"maxConcurrentRequestsSource,omitempty"`
	// EffectiveMaxConcurrentRequests — R83-fix (2026-10-09): сколько запросов
	// балансер РЕАЛЬНО пропускает на этот бэкенд
	// (Backend.EffectiveMaxConcurrentRequests: слоты модели / runtime-лимит /
	// статический лимит — по приоритету).
	//
	// ЗАЧЕМ В КЛАСТЕРНОМ ОТВЕТЕ. WebUI показывает предупреждение «потенциал
	// параллельности не раскрыт» только когда фактическая вместимость МЕНЬШЕ
	// слотов, с которыми загружена модель. Считать это в JS по одному
	// maxConcurrentRequests нельзя: при LB_CAPACITY_FROM_MODEL_SLOTS=true
	// вместимость берётся из слотов, и предупреждение было бы ложным.
	// Балансер ничего не меняет сам — это только совет оператору.
	EffectiveMaxConcurrentRequests int `json:"effectiveMaxConcurrentRequests,omitempty"`
	// RuntimeModelSlots — фактическое число параллельных сессий, с которым
	// загружена модель (cppworker max_slots, см. Backend.RuntimeModelSlots).
	// 0 = неизвестно (старая сборка cppworker).
	RuntimeModelSlots        int            `json:"runtimeModelSlots,omitempty"`
	RuntimeModelSlotsByModel map[string]int `json:"runtimeModelSlotsByModel,omitempty"`
	Models                   []string       `json:"models"`             // Names of running models
	VRAMUsagePercent         float64        `json:"vramUsagePercent"`   // GPU memory usage %
	VRAMTotalGB              float64        `json:"vramTotalGB"`        // Total VRAM in GB
	VRAMUsedGB               float64        `json:"vramUsedGB"`         // Used VRAM in GB
	MemoryUsagePercent       float64        `json:"memoryUsagePercent"` // RAM usage %
	// Таймауты запросов (заполняются в GetClusterState)
	RequestTimeout        int      `json:"requestTimeout"`        // Per-backend статический таймаут
	RuntimeRequestTimeout int      `json:"runtimeRequestTimeout"` // Runtime-значение (адаптивное)
	EffectiveTimeout      int      `json:"effectiveTimeout"`      // Эффективный таймаут (макс. приоритет)
	WarmingUpModels       []string `json:"warmingUpModels"`       // Модели в превентивной загрузке

	// Disabled — R250 (2026-10-28): бэкенд исключён оператором («не использовать»).
	//
	// ЗАЧЕМ В МЕТРИКАХ КЛАСТЕРА, а не только в записи бэкенда. Панель (Dashboard,
	// карточка бэкенда, Monitor) читает состав кластера, а не /api/v1/backends:
	// без этих полей выключенный узел выглядел бы в ней обычным рабочим, и
	// оператор не понимал бы, почему на него не идут запросы. Флаг здесь — это
	// КОПИЯ поля Backend.Disabled на момент снятия снапшота, а не второе состояние.
	Disabled       bool   `json:"disabled,omitempty"`
	DisabledReason string `json:"disabledReason,omitempty"`
	// DisabledSince — момент выключения (UTC, RFC3339). Пусто = не выключен.
	DisabledSince string `json:"disabledSince,omitempty"`
	// R1196 (backend global exclusion P0): shadow-классификация для аудита.
	// Пока не влияет на решения; disabled/health уже дают причины, роли/доноры —
	// следующие фазы P0/P1.
	ShadowExcluded         bool     `json:"shadowExcluded,omitempty"`
	ShadowExclusionReasons []string `json:"shadowExclusionReasons,omitempty"`

	// RpcRemoteLastKnown — R883 (2026-12-12): ПОСЛЕДНИЙ ИЗМЕРЕННЫЙ вклад узлов
	// раскладки (доноров) — отдельно от живого llamaCpp.vramRemoteFreeMb.
	//
	// ЗАЧЕМ. После R881g Monitor показывал remote_free=0 у загруженной модели, и
	// это читалось как «у донора 0 памяти». Ноль здесь ОЖИДАЕМ: пока rpc-server
	// донора занят генерацией, живой замер его VRAM невозможен, и воркер честно
	// обнуляет vram_remote_* (R881g). Но последний измеренный снимок у него есть
	// (R348: vram_remote_last_known_*), балансер его уже разбирает в
	// LlamaCppMetrics — до R883 он никуда дальше не шёл, и панели было нечего
	// показать, кроме нуля.
	//
	// ТОЛЬКО ПОКАЗ. В отличие от живых vramRemote*, эти числа НЕ участвуют в
	// выборе бэкенда, preflight и планировании загрузки/раскладки: снапшот
	// описывает прошлое и, если принять его за ёмкость, балансер снова начнёт
	// считать занятую память свободной (живой дефект R132). Поле заполняется в
	// balancer.GetClusterState, поэтому присутствует у всех бэкендов в
	// GET /api/v1/cluster, включая cppworker без Ollama-агента; Known=false
	// означает «снимка нет», а не «донор пуст».
	RpcRemoteLastKnown RpcRemoteLastKnown `json:"rpcRemoteLastKnown"`
	// DonorServes — R883: сколько слоёв этот бэкенд (как донор) реально
	// исполняет для мастеров раскладки + разбивка по моделям/мастерам.
	//
	// Источник — DonorServesR877 (считается по device_layers мастеров). Поле
	// нужно карточке/строке Monitor: без него у донора был виден только вклад
	// памяти, и «память раздаётся» было неотличимо от «слои считаются» (R870).
	// Known=false — метрик ещё нет; это НЕ «донор ничего не считает».
	DonorServes DonorServes `json:"donorServes"`
}

// RpcRemoteLastKnown — R883: снимок «последнего известного» вклада узлов
// раскладки в budget мастера, как его видел поллер cppworker.
//
// AgeSec — возраст СНИМКА в секундах, пересчитанный при чтении: к возрасту,
// который отдал воркер (сколько прошло до его ответа), добавляется давность
// последнего успешного опроса поллера. Без этого застрявший опрос показывал бы
// «12 min ago» про замер, которому уже полчаса.
type RpcRemoteLastKnown struct {
	FreeMB  uint64 `json:"freeMb"`
	TotalMB uint64 `json:"totalMb"`
	Nodes   int    `json:"nodes"`
	AgeSec  int64  `json:"ageSec"`
	// Known=false — замера не было: freeMb/totalMb/nodes не факт, а нули.
	Known bool `json:"known"`
}

// DonorServedModel — R883: одна модель, слои которой донор реально исполняет,
// и мастер, на котором она загружена (как в GET /api/v1/backends → donorServes).
type DonorServedModel struct {
	Model   string `json:"model"`
	Backend string `json:"backend"`
	Layers  int    `json:"layers"`
}

// DonorServes — R883: суммарная картина «что донор исполняет».
type DonorServes struct {
	TotalLayers int                `json:"totalLayers"`
	Models      []DonorServedModel `json:"models,omitempty"`
	// Known=false — метрик ещё нет: 0 нельзя читать как «ничего не считает».
	Known bool `json:"known"`
}

// GPUMetrics - метрики GPU
type GPUMetrics struct {
	UsagePercent float64 `json:"usagePercent"` // Загрузка GPU %
	MemoryTotal  uint64  `json:"memoryTotal"`  // Всего VRAM (MB)
	MemoryUsed   uint64  `json:"memoryUsed"`   // Использовано VRAM (MB)
	MemoryFree   uint64  `json:"memoryFree"`   // Свободно VRAM (MB)
	Temperature  int     `json:"temperature"`  // Температура (°C)
	PowerUsage   int     `json:"powerUsage"`   // Потребление (W)
	PowerLimit   int     `json:"powerLimit"`   // Лимит мощности (W)
	GPUClock     int     `json:"gpuClock"`     // Частота GPU (MHz)
	MemClock     int     `json:"memClock"`     // Частота памяти (MHz)

	// R908.1b: максимальные (capability) частоты GPU и памяти. Текущие
	// GPUClock/MemClock на холостом ходу падают до P8 (например 210/405 МГц),
	// поэтому для оценки потенциала использовать их нельзя — уровень узла
	// зависел бы от того, была ли на карте нагрузка в момент опроса.
	// 0 = старый агент/драйвер не сообщил; оценка откатывается к текущим.
	GPUClockMax int `json:"gpuClockMax,omitempty"`
	MemClockMax int `json:"memClockMax,omitempty"`

	// R908 v2: архитектурные признаки GPU. Cores — число CUDA-ядер первого
	// GPU (NVML DeviceGetNumGpuCores); ComputeCapability — «major.minor» (NVML
	// GetCudaComputeCapability или nvidia-smi compute_cap). Нужны, потому что
	// одна частота не различает карты: RTX 3070 (2100 МГц, 5888 ядер) и
	// RTX 5060 Laptop (3090 МГц, 3328 ядер) обе упирались в потолок 12 баллов.
	// 0 / "" = старый агент; потенциал откатывается к частоте.
	Cores             int    `json:"cores,omitempty"`
	ComputeCapability string `json:"computeCapability,omitempty"`

	// R908: ключевые аппаратные признаки для оценки потенциала бэкенда.
	//
	// Model — имя модели GPU (nvidia-smi name / NVML GetName), например
	// "NVIDIA A10". Показывается оператору; в v2 расчёт потенциала опирается
	// на числовые поля cores/clock/память.
	Model string `json:"model,omitempty"`

	// Count — число физических GPU, от которых собраны эти метрики.
	// 0 = неизвестно. Два бэкенда на одной карте присылают одинаковый UUID,
	// поэтому Count здесь не заменяет UUID-дедупликацию: это именно число
	// устройств на узле.
	Count int `json:"count,omitempty"`

	// MemoryBusWidthBits — ширина шины памяти одного GPU в битах (NVML
	// DeviceGetMemoryBusWidth). Вместе с MemClock даёт теоретическую полосу
	// памяти: MemClock(MHz) × 2 × ширина(бит) / 8 / 1000 (ГБ/с).
	//
	// ЗАЧЕМ ОТДЕЛЬНОЕ ПОЛЕ. Частота памяти сама по себе не сравнима между
	// GDDR и HBM: у HBM она ниже при кратно большей полосе. nvidia-smi поле
	// memory.bus_width не отдаёт, поэтому в nvidia-smi-ветке агент добирает
	// его из NVML. 0 = неизвестно; тогда компонент скорости памяти в
	// потенциале не оценивается, а confidence снижается (см. R908).
	MemoryBusWidthBits int `json:"memoryBusWidthBits,omitempty"`

	// UUIDs — ФИЗИЧЕСКИЕ идентификаторы карт этой машины
	// (nvidia-smi --query-gpu=uuid, например "GPU-6f8d5f3b-…").
	//
	// ЗАЧЕМ (R-Image follow-up, 2026-10-07). Один хост может держать НЕСКОЛЬКО
	// бэкендов — типовой случай: на одной рабочей машине подняты и cppworker
	// (текст), и imageworker (картинки). Оба процесса читают nvidia-smi ОДНОЙ
	// карты и присылают балансеру ОДНИ И ТЕ ЖЕ memoryTotal/memoryUsed. Балансер
	// складывал их как разные ресурсы и показывал удвоенную память (16 GB на
	// карте в 8 GB), а в UI «Всего VRAM» выглядело как две карты.
	//
	// UUID — единственный признак, который различает «две машины» и «одна
	// машина, два контейнера»: у контейнеров на одном хосте он совпадает
	// побайтово, у разных физических карт — различается. Имя хоста для этого
	// НЕ подходит: балансер видит имена контейнеров (cppworker-gpu, imageworker),
	// то есть разные «хосты» у одной машины.
	//
	// Пустой срез = «неизвестно» (не-nvidia платформа или nvidia-smi без прав):
	// такие бэкенды считаются разными машинами, как раньше.
	UUIDs []string `json:"uuids,omitempty"`

	// --- R495 (2026-11-18): «почему карта медленная», а не только «насколько занята»

	// MemBusyPercent — занятость интерфейса памяти (NVML
	// `GetUtilizationRates().Memory`, на Windows `utilization.memory`).
	//
	// ЗАЧЕМ. На декоде каждый токен читает все веса модели + KV-cache: скорость
	// упирается в полосу памяти, а занятость SM при этом падает до 40–70 %
	// (тензорные ядра ждут данные). Балансер же судил о занятости ТОЛЬКО по SM
	// (`UsagePercent`), поэтому memory-bound карта выглядела свободной и получала
	// ещё запросов. 0 = «неизвестно» (старый агент, N/A у драйвера) — это НЕ
	// «свободно».
	MemBusyPercent float64 `json:"memBusyPercent,omitempty"`

	// ThrottleReasons — битовая маска `clocks_throttle_reasons.active`
	// (NVML `GetCurrentClocksThrottleReasons()`, Windows `clocks_throttle_reasons.active`).
	// 0 = троттлинга нет ИЛИ данных нет (различает ThrottleKnown).
	ThrottleReasons uint64 `json:"throttleReasons,omitempty"`

	// ThrottleReasonsList — те же причины словами для панели
	// (`sw_power_cap`, `hw_slowdown`, `hw_thermal_slowdown`, `hw_power_brake_slowdown`).
	ThrottleReasonsList []string `json:"throttleReasonsList,omitempty"`

	// ThrottleKnown — измерялись ли причины троттлинга. false = «нет данных»,
	// а не «троттлинга нет»: иначе отсутствие сигнала читалось бы как здоровье.
	ThrottleKnown bool `json:"throttleKnown,omitempty"`

	// PState — NVML performance state: 0 = P0 (максимальная производительность),
	// 8 = P8 (простой). -1 = «неизвестно» (поле НЕ omitempty: 0 — законное
	// значение P0, и потерять его нельзя).
	PState int `json:"pstate"`

	// PCIELinkGen / PCIELinkWidth — текущее поколение и ширина PCIe.
	// ЗАЧЕМ: при раскладке слоёв по RPC-узлу (или при частичном offload) узкое
	// место — шина, а не карта; без этих чисел «медленно» нечем объяснить.
	// 0 = неизвестно.
	PCIELinkGen   int `json:"pcieLinkGen,omitempty"`
	PCIELinkWidth int `json:"pcieLinkWidth,omitempty"`
}

// CPUMetrics - расширенные метрики CPU
type CPUMetrics struct {
	UsagePercent  float64   `json:"usagePercent"`  // Общая загрузка CPU %
	UsagePerCore  []float64 `json:"usagePerCore"`  // Загрузка по ядрам
	CoreCount     int       `json:"coreCount"`     // Количество ядер
	ThreadCount   int       `json:"threadCount"`   // Количество потоков
	Model         string    `json:"model"`         // Модель процессора
	LoadAverage1  float64   `json:"loadAverage1"`  // Load average 1 мин
	LoadAverage5  float64   `json:"loadAverage5"`  // Load average 5 мин
	LoadAverage15 float64   `json:"loadAverage15"` // Load average 15 мин
	Temperature   int       `json:"temperature"`   // Температура CPU (°C)
	Throttled     bool      `json:"throttled"`     // CPU троттлинг
}

// SystemMetrics - системные метрики
type SystemMetrics struct {
	CPUUsagePercent float64 `json:"cpuUsagePercent"` // Загрузка CPU %

	// Расширенные CPU метрики
	CPU CPUMetrics `json:"cpu"`

	MemoryTotal uint64 `json:"memoryTotal"` // Всего RAM (MB)
	MemoryUsed  uint64 `json:"memoryUsed"`  // Использовано RAM (MB)
	MemoryFree  uint64 `json:"memoryFree"`  // Свободно RAM (MB)

	DiskTotal uint64 `json:"diskTotal"` // Всего диска (MB)
	DiskUsed  uint64 `json:"diskUsed"`  // Использовано диска (MB)
	DiskFree  uint64 `json:"diskFree"`  // Свободно диска (MB)

	NetworkRX uint64 `json:"networkRX"` // Получено байт
	NetworkTX uint64 `json:"networkTX"` // Отправлено байт

	NetworkRXRate float64 `json:"networkRXRate"` // Скорость получения (байт/с)
	NetworkTXRate float64 `json:"networkTXRate"` // Скорость отправки (байт/с)
}
