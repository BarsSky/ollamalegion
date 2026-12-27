package types

import "time"

// ClusterState - состояние кластера
type ClusterState struct {
	// SnapshotRevision — R909 stage 5: монотонный номер снимка, который
	// назначает GET /api/v1/cluster. Клиент сравнивает его, чтобы поздний ответ
	// старого запроса не перезаписал более свежий снимок. В WS/других путях
	// поле отсутствует (0) и не сериализуется.
	SnapshotRevision uint64    `json:"snapshotRevision,omitempty"`
	Timestamp        time.Time `json:"timestamp"`
	TotalBackends    int       `json:"totalBackends"`
	HealthyBackends  int       `json:"healthyBackends"`
	// R1196 (backend global exclusion P0): shadow-агрегаты. HealthyBackends
	// остаётся транспортным; shadow-поля показывают, что было бы исключено при
	// глобальном контракте. Решения пока не меняются.
	ShadowUsableBackends   int   `json:"shadowUsableBackends,omitempty"`
	ShadowExcludedBackends int   `json:"shadowExcludedBackends,omitempty"`
	TotalRequests          int64 `json:"totalRequests"`
	// D4.2 (2026-11-25): totalRequests считает ТОЛЬКО успешно проксированные
	// запросы (инкремент стоит после ответа апстрима). При отказах панель
	// показывала 0 там, где клиенты уже получали 503: живой замер на стенде —
	// `totalRequests=0` при `recentClients.requestCount=6`. TotalAttempts —
	// все попытки инференс-запросов, включая отказы, чтобы число сходилось с
	// recentClients и «активных запросов» в панели.
	TotalAttempts  int64   `json:"totalAttempts"`
	ActiveRequests int     `json:"activeRequests"`
	QueuedRequests int     `json:"queuedRequests"`
	RPS            float64 `json:"rps"`
	TotalGPUUsage  float64 `json:"totalGpuUsage"`
	// R1211: physical/eligible capacity snapshot. Physical includes every
	// reporting backend; eligible excludes shadow-excluded nodes. Values are
	// VRAM totals are deduplicated by GPU UUID set (R1212); RAM totals remain
	// per-backend aggregates because container hosts do not expose a stable
	// physical-memory identity. Use them for comparison/observability, not as a
	// hardware inventory.
	PhysicalVRAMTotalGB  float64        `json:"physicalVramTotalGB,omitempty"`
	PhysicalVRAMFreeGB   float64        `json:"physicalVramFreeGB,omitempty"`
	EligibleVRAMTotalGB  float64        `json:"eligibleVramTotalGB,omitempty"`
	EligibleVRAMFreeGB   float64        `json:"eligibleVramFreeGB,omitempty"`
	PhysicalRAMTotalGB   float64        `json:"physicalRamTotalGB,omitempty"`
	PhysicalRAMFreeGB    float64        `json:"physicalRamFreeGB,omitempty"`
	EligibleRAMTotalGB   float64        `json:"eligibleRamTotalGB,omitempty"`
	EligibleRAMFreeGB    float64        `json:"eligibleRamFreeGB,omitempty"`
	OperatingMode        string         `json:"operatingMode"`           // Текущий вариант работы балансера
	BackendEngine        BackendEngine  `json:"backendEngine"`           // Текущий движок инференса
	EffectiveBackendType BackendType    `json:"effectiveBackendType"`    // Доминирующий тип бэкенда (пусто = смешанный)
	RecentClients        []RecentClient `json:"recentClients,omitempty"` // Последние HTTP-клиенты (включая /api/tags)
	// ActiveRequestList — R1108: единый снимок in-flight inference-запросов
	// (stream и non-stream). Это источник для монитора/сессий и shutdown.
	ActiveRequestList []InflightRequest `json:"activeRequestList,omitempty"`
	// R1123: последние завершённые вызовы (без текста промпта/ответа) и
	// накопленные токены по клиенту/сессии. Нужны для контроля затрат в
	// Monitor и не являются персистентной историей.
	RecentCalls       []InflightRequest   `json:"recentCalls,omitempty"`
	UsageByClient     []UsageTotals       `json:"usageByClient,omitempty"`
	UsageBySession    []UsageTotals       `json:"usageBySession,omitempty"`
	BackendTypeCounts map[BackendType]int `json:"backendTypeCounts"` // Количество бэкендов по типам
	Backends          []BackendMetrics    `json:"backends"`

	// Image — агрегат по image-пулу (R-Image Phase 8, 2026-10-03): счётчики
	// запросов генерации и общая лента последних запросов.
	//
	// ЗАЧЕМ ЗДЕСЬ, А НЕ ТОЛЬКО В /api/v1/metrics: Monitor опрашивает именно
	// /api/v1/cluster и рисует панели из этого ответа. Без агрегата в кластере
	// панель «запросы к image-бэкендам» требовала бы второго запроса на каждом
	// тике (5 с), то есть удвоения трафика ради одной панели.
	//
	// Per-backend счётчики лежат в Backends[i].Image.Requests — их достаточно
	// для колонок таблицы; здесь только то, что относится ко всему пулу.
	Image *ImagePoolMetrics `json:"image,omitempty"`

	// Media — агрегат по медиа-пулу (тип media_gen, R-Media 2026-11-27): те же
	// доводы, что у Image выше. Monitor опрашивает /api/v1/cluster и рисует
	// строку счётчиков из ЭТОГО ответа; страница «Медиа» берёт те же числа из
	// /api/v1/media/backends, поэтому отдельный запрос к /api/v1/metrics панели
	// не нужен. nil означает «в кластере нет media_gen» — панель в этом случае
	// не рисуется вовсе.
	Media *MediaPoolMetrics `json:"media,omitempty"`

	// GPUMaxTemp — порог температуры GPU (в °C) из конфигурации ресурсов
	// (Resources.GPU.MaxTemperature, env LB_GPU_MAX_TEMP).
	//
	// R757 (2026-11-25): зачем в состоянии кластера. Балансер давно оценивает
	// перегрев как soft-условие и пишет в лог строки вида
	// `backend GPU горячее заданного предела (soft, не блокирует) temperature=88
	// threshold=85`, но WebUI этот порог не получал вообще: в Monitor видно
	// только GPU%, а сам порог — лишь в логе контейнера. Оператор видел жалобы
	// на троттлинг и не мог понять, какая температура считается критичной.
	// Теперь панель рисует температуру с подсветкой по этому порогу и явным
	// текстом, так что значение конфигурации становится видимым.
	//
	// 0 = порог не задан (панель показывает температуру без оценки).
	GPUMaxTemp int `json:"gpuMaxTemp,omitempty"`
}

// ImagePoolMetrics — агрегат image-запросов по всему пулу (все типы image_cpp).
type ImagePoolMetrics struct {
	// Backends — сколько image-бэкендов в кластере (включая нездоровые).
	Backends int `json:"backends"`
	// Requests — агрегаты запросов по пулу; Recent — общая лента (свежие в начале).
	Requests *ImageRequestMetrics `json:"requests,omitempty"`
	Recent   []ImageRequestBrief  `json:"recent,omitempty"`
}

// RecentClient — клиент, обратившийся к балансеру за последние N секунд
type RecentClient struct {
	ClientName    string    `json:"clientName"`
	ClientIP      string    `json:"clientIP"`
	UserAgent     string    `json:"userAgent"`
	LastRequestAt time.Time `json:"lastRequestAt"`
	RequestCount  int       `json:"requestCount"`
	// R1108: активность больше не сводится к SSE-флагу. ActiveRequests
	// включает и non-stream запросы; ActiveStreams — только streaming.
	IsStreamActive bool   `json:"isStreamActive"` // Активен ли streaming-запрос сейчас
	ActiveRequests int    `json:"activeRequests,omitempty"`
	ActiveStreams  int    `json:"activeStreams,omitempty"`
	Model          string `json:"model,omitempty"` // Текущая модель (если известна)
}

// InflightRequest — R1108: один живой inference-запрос. Поля заполняются по
// мере прохождения запроса (session/chat/phase), снимаются в defer на выходе.
type InflightRequest struct {
	RequestID       string    `json:"requestId"`
	SessionID       string    `json:"sessionId,omitempty"`
	ParentSessionID string    `json:"parentSessionId,omitempty"`
	ChatID          string    `json:"chatId,omitempty"`
	ChatKey         string    `json:"chatKey,omitempty"`
	ChatSource      string    `json:"chatSource,omitempty"`
	ClientKey       string    `json:"clientKey,omitempty"`
	ClientSource    string    `json:"clientSource,omitempty"`
	ClientName      string    `json:"clientName,omitempty"`
	ClientIP        string    `json:"clientIP,omitempty"`
	UserAgent       string    `json:"userAgent,omitempty"`
	Model           string    `json:"model,omitempty"`
	BackendID       string    `json:"backendId,omitempty"`
	Path            string    `json:"path,omitempty"`
	Stream          bool      `json:"stream"`
	Phase           string    `json:"phase,omitempty"`
	StartedAt       time.Time `json:"startedAt"`
	LastActivity    time.Time `json:"lastActivityAt"`
	// R1123: фактическое/оценочное потребление контекста этим вызовом.
	// PromptTokens — вход (токены промпта), CompletionTokens — выход; источник
	// (estimate/tokenizer/worker) вынесен в PromptTokensSource. Ноль означает
	// «ещё неизвестно», а не «ноль токенов».
	PromptTokens       int64  `json:"promptTokens,omitempty"`
	CompletionTokens   int64  `json:"completionTokens,omitempty"`
	TotalTokens        int64  `json:"totalTokens,omitempty"`
	PromptTokensSource string `json:"promptTokensSource,omitempty"`
	RequestedNCtx      int    `json:"requestedNCtx,omitempty"`
	OutputBudget       int    `json:"outputBudget,omitempty"`
	// R1113: конкретный слот плана, который занимает этот запрос (если воркер
	// уже сообщил назначение). Пусто, пока запрос ждёт слот/загрузку.
	Slot *SlotAssignment `json:"slot,omitempty"`
	// R1123: итог завершённого вызова в ограниченной ленте recentCalls.
	Status     int        `json:"status,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	DurationMs int64      `json:"durationMs,omitempty"`
}

// SessionActivity — R1108: сводка in-flight запросов по sessionID для
// /api/v1/sessions и монитора.
type SessionActivity struct {
	ActiveRequests int       `json:"activeRequests"`
	ActiveStreams  int       `json:"activeStreams"`
	Phase          string    `json:"phase,omitempty"`
	LastActivity   time.Time `json:"lastActivityAt,omitempty"`
	// R1113: слоты плана, занятые активными запросами этой сессии.
	Slots []SlotAssignment `json:"slots,omitempty"`
}
