package types

import "time"

// Session - активная сессия
type Session struct {
	ID                string    `json:"id"`
	BackendID         string    `json:"backendId"`
	Model             string    `json:"model"`
	ClientName        string    `json:"clientName"`        // Имя клиента (Cline, OpenWebUI, etc.)
	ClientIP          string    `json:"clientIp"`          // IP клиента (без порта)
	UserAgent         string    `json:"userAgent"`         // Полный User-Agent для отладки
	ClientFingerprint string    `json:"clientFingerprint"` // Хеш для различения клиентов за одним IP
	CreatedAt         time.Time `json:"createdAt"`
	LastRequestAt     time.Time `json:"lastRequestAt"`
	RequestCount      int       `json:"requestCount"`
	TotalTokens       int64     `json:"totalTokens"`     // Оценочное количество токенов
	NumCtx            int       `json:"numCtx"`          // Размер контекста запроса (токенов)
	SessionWeight     float64   `json:"sessionWeight"`   // Вес сессии для адаптивного переключения
	HasActiveStream   bool      `json:"hasActiveStream"` // Активен ли streaming-запрос (не удалять)

	// Protocol — R229 (2026-10-22): каким API-стилем клиент говорил в последний раз.
	// Клиенты ходят двумя путями: /v1/... (OpenAI-совместимый: Cline, Continue) и
	// /api/... (родной Ollama: Open WebUI, ollama CLI). Оператору это нужно видеть в
	// сессиях/очереди/мониторе: жалоба «не работают инструменты» — про OpenAI-путь,
	// «n_ctx превышен» — чаще про Ollama. Пусто = протокол не определён.
	Protocol string `json:"protocol,omitempty"`

	// R910: чат, которому принадлежит эта сессия. ChatID — человекочитаемый
	// идентификатор (OpenWebUI chat_id, для Cline — разговор/сессия), ChatKey —
	// устойчивый ключ владения, не зависящий от внутреннего номера сессии.
	ChatID     string `json:"chatId,omitempty"`
	ChatKey    string `json:"chatKey,omitempty"`
	ChatSource string `json:"chatSource,omitempty"`

	// R910: владелец загруженной копии backend+model, к которой относится
	// сессия. Нужен WebUI Monitor, чтобы отличать чат-владельца от остальных
	// чатов на той же копии. LeaseUntil — указатель, иначе omitempty не скрыл
	// бы нулевое время.
	ModelOwnerChatID     string     `json:"modelOwnerChatId,omitempty"`
	ModelOwnerChatKey    string     `json:"modelOwnerChatKey,omitempty"`
	ModelOwnerChatSource string     `json:"modelOwnerChatSource,omitempty"`
	ModelOwnerLeaseUntil *time.Time `json:"modelOwnerLeaseUntil,omitempty"`
	IsModelOwner         bool       `json:"isModelOwner,omitempty"`

	// R1109: явная политика владения. ownershipMode = exclusive|shared;
	// configAuthority = operator|chat. В shared-режиме чат является только
	// loadInitiator и не получает исключительных прав на общую копию.
	OwnershipMode           string `json:"ownershipMode,omitempty"`
	ConfigAuthority         string `json:"configAuthority,omitempty"`
	LoadInitiatorChatID     string `json:"loadInitiatorChatId,omitempty"`
	LoadInitiatorChatKey    string `json:"loadInitiatorChatKey,omitempty"`
	LoadInitiatorChatSource string `json:"loadInitiatorChatSource,omitempty"`
}

// QueuedRequest - запрос в очереди
type QueuedRequest struct {
	ID            string    `json:"id"`
	Model         string    `json:"model"`
	EnqueuedAt    time.Time `json:"enqueuedAt"`
	TargetBackend string    `json:"targetBackend"`
	Priority      int       `json:"priority"`
}

// AgentConfig - конфигурация агента
type AgentConfig struct {
	AgentID           string       `json:"agentId"`
	BalancerURL       string       `json:"balancerUrl"`
	OllamaURL         string       `json:"ollamaURL"`
	CppWorkerURL      string       `json:"cppWorkerUrl"` // URL llama.cpp CppWorker (для BackendType=llama_cpp)
	MetricsPort       int          `json:"metricsPort"`
	CollectInterval   int          `json:"collectInterval"`   // секунды
	HeartbeatInterval int          `json:"heartbeatInterval"` // секунды
	GPUMode           PlatformMode `json:"gpuMode"`           // auto/gpu/cpu
	NVMLEnabled       bool         `json:"nvmlEnabled"`       // включить NVML
	PublicHost        string       `json:"publicHost"`        // публичный IP/hostname agent'а, доступный балансеру
	// 2026-06-30: явный host/port физического cppworker-бэкенда, который agent обёртывает.
	// Используется в register() как host/cppWorkerPort, чтобы de-dup по (host, port)
	// в /api/v1/gguf/backends корректно склеивал cppworker-gpu и cppworker-gpu-bundled-agent.
	CppWorkerHost string `json:"cppWorkerHost"` // host физического cppworker (например, "cppworker-gpu")
	CppWorkerPort int    `json:"cppWorkerPort"` // port физического cppworker (например, 18092)
	// R-Image (2026-10-07): ImagePort — порт image-воркера (sdworker/sd-server),
	// который агент обёртывает при BackendType=image_cpp.
	//
	// ЗАЧЕМ ПОЛЕ. image-бэкенд регистрирует себя сам (POST /api/v1/backends с
	// imagePort и backendType=image_cpp), а агент при регистрации под тем же ID
	// обязан сообщить тот же порт: без этого балансер при обновлении записи
	// терял бы imagePort (EffectiveImagePort → CppWorkerPort(0) → 18093), и
	// адрес воркера в WebUI разъезжался бы с реальным.
	//
	// Значение по умолчанию — types.DefaultImageWorkerPort (18093).
	ImagePort             int         `json:"imagePort"`
	MaxModels             int         `json:"maxModels"`             // максимум моделей (-1 = авто/не задано)
	MaxConcurrentRequests int         `json:"maxConcurrentRequests"` // максимум одновременных запросов (-1 = авто/не задано)
	Weight                int         `json:"weight"`                // приоритетный вес бэкенда (1-100, по умолчанию 1)
	BackendType           BackendType `json:"backendType"`           // тип бэкенда: ollama или llama_cpp (по умолчанию ollama)
	NodeLabels            string      `json:"nodeLabels"`            // метки узла (key=value через запятую)

	// Round 13 (2026-07-10): BackendID — ID бэкенда, к которому agent прикреплён.
	// Получается из ответа /api/v1/agents/register (поле backendId при action=attached).
	// Используется в heartbeat: agent отправляет heartbeat на
	// POST /api/v1/backends/{BackendID}/agent/heartbeat — это правильный ID,
	// а не agentID (который при attached режиме отличается от backendID).
	BackendID string `json:"backendId,omitempty"`

	// Round 41 (2026-08-19): BalancerToken — общий static-токен для аутентификации
	// на балансировщике. Передаётся через env BALANCER_TOKEN (compose), agent
	// шлёт его как X-API-Token во всех защищённых запросах: /api/v1/agents/register,
	// /api/v1/backends/{id}/agent/metrics, /api/v1/backends/{id}/agent/heartbeat.
	// Пустая строка = agent не шлёт заголовок (для dev-режима с выключенным
	// auth на балансере; в проде пустой токен при включённом auth → 401, как и раньше).
	BalancerToken string `json:"balancerToken"`

	// R83 (2026-09-28): CppWorkerApiToken — токен, который ждёт САМ cppworker.
	//
	// Зачем это поле у агента. В bundled-стеке Go-side регистрация cppworker
	// выключена (CPPWORKER_REGISTER_DISABLE=true), и бэкенд создаёт агент. Но
	// именно cppworker-регистрация умела отдавать балансеру свой API-токен
	// (registerPayload.CppWorkerApiToken) — агент этого не делал. Следствие:
	// Backend.CppWorkerApiToken оставался пустым, и балансер, проксируя запрос
	// через /api/v1/gguf/backends/{id}/proxy/... на защищённые эндпоинты
	// cppworker, УДАЛЯЛ заголовок авторизации (R65d: «не отправлять чужой
	// секрет») → cppworker отвечал 401 «invalid or missing API token».
	//
	// Живой симптом: правка параметров модели в WebUI через агента падала с
	// ошибкой токена, хотя токен задан во всех .env и одинаков везде.
	CppWorkerApiToken string `json:"cppWorkerApiToken,omitempty"`
}
