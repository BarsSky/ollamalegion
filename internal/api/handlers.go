package api

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/internal/balancer"
	"ollama-loadbalancer/internal/config"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/internal/reference"
	"ollama-loadbalancer/internal/runtimeoverrides"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"

	"github.com/gorilla/websocket"
)

// Server - API сервер
type Server struct {
	// R201: аутентификация WebUI (сессии + пользователи).
	authUsers    *UserStore
	authSessions *SessionStore

	proxy  *balancer.Proxy
	config *types.LoadBalancerConfig

	// R909 stage 5: монотонный revision снимков /api/v1/cluster. Мьютекс
	// сериализует чтение состояния и выдачу номера: два параллельных запроса
	// получают ревизии в порядке фактически прочитанных снимков.
	clusterSnapshotMu  sync.Mutex
	clusterSnapshotRev uint64
	// imageResources — переопределение политики сосуществования
	// (balancing.image) из WebUI: файл в записываемом томе + мутация config.
	// imageResourcesMu защищает запись в config.Balancing.Image от гонки с
	// читающим её гейтом (см. handlers_image_resources.go).
	imageResources         *config.ImageResourcesStore
	imageResourcesDefaults types.ImageResourceSettings
	imageResourcesMu       sync.RWMutex
	mux                    *http.ServeMux
	healthChecker          *balancer.HealthChecker
	metricsBroker          *MetricsBroker
	rateLimiter            *RateLimiter
	wsRateLimiter          *RateLimiter
	authenticator          *TokenAuthenticator
	// eventBus — общая EventBus с балансировщиком (для нотификаций, F.α).
	// Инициализируется через SetEventBus из main.go (после создания Proxy).
	eventBus EventBusLike
	// eventsHub — локальный ring buffer + подписки на eventBus (F.α SSE endpoint).
	eventsHub   *eventsHub
	stopCh      chan struct{} // graceful shutdown for metricsPublishLoop
	configSaver func() error  // функция сохранения конфига на диск (устанавливается из main)
	// overridesStore — persistent runtime overrides для read-only config.json
	// (Session 17, 2026-07-27). Хранит llamaCpp-секцию в /app/data/runtime-overrides/
	// (writable named volume `balancer_data`). Опционально — если nil, PUT
	// llamaCpp пишет в in-memory только, без персистенции.
	overridesStore OverridesStore
	// R118 (2026-10-14): роли бэкендов в раскладке слоёв, снятые с диска
	// (runtime-overrides/backend-roles.json). Запись бэкенда пересобирается при
	// саморегистрации агента, поэтому роль подставляется из этой карты, когда в
	// записи её ещё нет.
	backendRolesMu sync.Mutex
	backendRoles   map[string]string
	// R770 (2026-11-26): пакетное применение ролей с учётом занятости узла.
	// pending — изменения, ждущие конца генерации (см. backend_roles_apply.go);
	// running — фоновая петля уже запущена (защита от второго цикла).
	roleApply        *roleApplyStateR770
	roleApplyRunning bool
	// R250 (2026-10-28): решения оператора «не использовать бэкенд», снятые с
	// диска (runtime-overrides/backend-disabled.json). Запись бэкенда
	// пересобирается саморегистрацией агента и heartbeat'ом, поэтому флаг
	// подставляется из этой карты, а не только живёт в записи (та же причина,
	// что у ролей выше).
	backendDisabledMu sync.Mutex
	backendDisabled   map[string]runtimeoverrides.BackendDisabledRecord
	// R1049: строгий режим помощника на бэкенд (runtime-overrides/assistant-policy.json).
	backendAssistantPolicyMu  sync.Mutex
	backendAssistantPolicyMap map[string]runtimeoverrides.BackendAssistantPolicyRecord
	backendAssistantLoopOnce  sync.Once
	// Persisted operator capacity limits (runtime-overrides/capacity-limits.json).
	// Reapplied periodically because agent registration/heartbeat rebuilds the
	// backend record; an image update must not turn an explicit 2 into 1.
	backendCapacityLimitMu       sync.Mutex
	backendCapacityLimitMap      map[string]runtimeoverrides.BackendCapacityLimitRecord
	backendCapacityLimitLoopOnce sync.Once
	// baseLlamaCpp — snapshot LlamaCppConfig из config.json ПРИ СТАРТЕ (до
	// применения override). Используется для "Reset to bundled defaults":
	// после DELETE override мы восстанавливаем s.config.LlamaCpp из этого
	// snapshot, иначе пользователь увидит reset в UI, но runtime не изменится.
	baseLlamaCpp *types.LlamaCppConfig
	// startedAt — R-MultiHost (2026-10-07): момент старта балансера.
	// Нужен, чтобы сразу после перезапуска не считать восстановленные из
	// state.json записи осиротевшими и не отдавать их чужому узлу с тем же ID
	// (см. registrationOwnerIsLive в registration_guard.go).
	startedAt time.Time
	// modelShare — R89 (2026-10-08): задания «перенести модель между бэкендами».
	// Живут в памяти: перенос — операция уровня сессии оператора, а состояние
	// целей (байты/скорость/ошибка) не имеет смысла после рестарта балансера
	// (сам файл либо доехал, либо нет — это видно по инвентарю воркеров).
	modelShare *modelShareManager
	// R1250: bounded results of measurements launched from WebUI Tests.
	// The browser executes the measurement (same inference surface as real
	// clients) and reports the result here so diagnostics can include it.
	measurementResults     *measurementStoreR1250
	measurementResultsOnce sync.Once
	// referenceStore — хранилище «справки/рекомендаций + шаблонов» параметров
	// загрузки (файл model-reference.json рядом с state.json, см.
	// internal/reference). Инициализируется из main.go через SetReferenceStore:
	// nil означает «хранилище не подключено», и ручки /api/v1/reference/*
	// отвечают 503 store_unavailable вместо паники.
	referenceStore *reference.Store
}

// EventBusLike — интерфейс EventBus из balancer.EventBus для тестирования.
// (Реальная реализация передаётся из main через SetEventBus.)
type EventBusLike interface {
	Subscribe() (string, <-chan types.Event)
	Unsubscribe(id string)
}

// SetConfigSaver — устанавливает функцию для сохранения конфигурации на диск
func (s *Server) SetConfigSaver(saver func() error) {
	s.configSaver = saver
}

// SetReferenceStore — подключает хранилище «справки/рекомендаций + шаблонов».
//
// Вызывается из cmd/balancer/main.go после NewServer. nil допустим: ручки
// /api/v1/reference/* в этом случае отвечают 503 store_unavailable (так
// хранилище ведёт себя как «не подключено», а не как «пусто» — иначе оператор
// принял бы отсутствие файла за отсутствие данных).
func (s *Server) SetReferenceStore(store *reference.Store) {
	s.referenceStore = store
}

// ReferenceStore — хранилище справки/шаблонов (для тестов и диагностики).
func (s *Server) ReferenceStore() *reference.Store {
	return s.referenceStore
}

// OverridesStore — интерфейс для persistent runtime-оверрайдов.
// Реализация по умолчанию — *runtimeoverrides.Store (Session 17).
// Абстракция нужна, чтобы handlers.go не зависел от runtimeoverrides напрямую
// (избегаем циклических импортов и упрощаем тестирование с mock-реализацией).
//
// Контракт: LoadLlamaCpp возвращает:
//   - (config, true, nil)  — override есть и загружен
//   - (nil, false, nil)    — override отсутствует (нормальная ситуация)
//   - (nil, false, err)    — ошибка ввода-вывода / парсинга
type OverridesStore interface {
	IsEnabled() bool
	LoadLlamaCpp() (*types.LlamaCppConfig, bool, error)
	SaveLlamaCpp(*types.LlamaCppConfig) error
	ClearLlamaCpp() error
	HasLlamaCppOverride() bool
	ApplyLlamaCppToConfig(target *types.LoadBalancerConfig) error
}

// BackendRolesStore — R118 (2026-10-14): НЕОБЯЗАТЕЛЬНАЯ часть хранилища —
// персист ролей бэкендов в раскладке слоёв («главный / донор / самодостаточный»,
// решение оператора).
//
// Отдельный интерфейс, а не расширение OverridesStore: существующие реализации и
// тестовые дубли не обязаны про роли знать, а проверяем мы type-assert'ом.
// Нужен потому, что config.json в bundled-развёртывании read-only: без sidecar
// роли терялись после перезапуска балансера (живая проверка).
type BackendRolesStore interface {
	LoadBackendRoles() (map[string]string, bool, error)
	SaveBackendRoles(map[string]string) error
}

// BackendAssistantPolicyStore — R1049: операторская политика строгого
// помощника на бэкенд. Необязательная часть хранилища, как и роли.
type BackendAssistantPolicyStore interface {
	LoadBackendAssistantPoliciesR1049() (map[string]runtimeoverrides.BackendAssistantPolicyRecord, bool, error)
	SaveBackendAssistantPoliciesR1049(map[string]runtimeoverrides.BackendAssistantPolicyRecord) error
}

// BackendCapacityLimitStore — persisted operator capacity limit per backend.
// Optional, like roles/disabled/assistant policy: test stores that predate it
// remain valid, and the handler falls back to in-memory state with a warning.
type BackendCapacityLimitStore interface {
	LoadBackendCapacityLimits() (map[string]runtimeoverrides.BackendCapacityLimitRecord, bool, error)
	SaveBackendCapacityLimits(map[string]runtimeoverrides.BackendCapacityLimitRecord) error
}

// BackendBindingsStore — R862 (2026-12-07): НЕОБЯЗАТЕЛЬНАЯ часть хранилища —
// персист ЯВНОЙ связки «мастер → доноры» (оператор выбрал, какой донор какому
// мастеру принадлежит, вместо вывода из ролей).
//
// Отдельный интерфейс по той же причине, что и BackendRolesStore: реализация и
// тестовые дубли не обязаны знать про связки, проверка — type-assert'ом.
type BackendBindingsStore interface {
	LoadBackendBindings() (map[string][]string, bool, error)
	SaveBackendBindings(map[string][]string) error
}

// SetOverridesStore — устанавливает persistent runtime overrides store.
// nil = оверрайды отключены (по умолчанию для dev-режима).
// baseSnapshot — snapshot LlamaCppConfig из config.json ДО применения override.
// Используется для restore при DELETE override.
func (s *Server) SetOverridesStore(store OverridesStore, baseSnapshot *types.LlamaCppConfig) {
	s.overridesStore = store
	s.baseLlamaCpp = baseSnapshot
	// R862: связки «мастер → доноры» — операторское решение того же рода.
	// Поднимаем ДО ролей: restoreBackendRoles сразу прогоняет гард раскладки, и
	// без связок он успел бы раздать мастеру всех доноров «по старым правилам».
	s.restoreBackendBindings()
	// R118: сразу поднимаем сохранённые роли бэкендов — иначе после перезапуска
	// балансера они терялись (config.json readonly, запись пересобирается агентом).
	s.restoreBackendRoles()
	// R250: то же для решения «не использовать бэкенд» — флаг принадлежит
	// оператору и обязан пережить и рестарт, и перерегистрацию агента.
	s.restoreBackendDisabled()
	// R1049: строгий режим помощника — тоже операторское решение.
	s.restoreBackendAssistantPoliciesR1049()
	// Operator capacity limits: survive image updates and agent re-registration.
	s.restoreBackendCapacityLimits()
}

// GetConfig — возвращает текущую конфигурацию (для тестов и отладки)
func (s *Server) GetConfig() *types.LoadBalancerConfig {
	return s.config
}

// GetResetHandler возвращает обработчик сброса конфигурации (для тестов)
func (s *Server) GetResetHandler() http.HandlerFunc {
	return s.configResetHandler
}

// GetExportHandler возвращает обработчик экспорта конфигурации (для тестов)
func (s *Server) GetExportHandler() http.HandlerFunc {
	return s.configExportHandler
}

// GetImportHandler возвращает обработчик импорта конфигурации (для тестов)
func (s *Server) GetImportHandler() http.HandlerFunc {
	return s.configImportHandler
}

// SetEventBus — подключает общую EventBus от балансировщика для SSE-нотификаций.
// Должна быть вызвана из main.go после NewServer (после создания Proxy).
func (s *Server) SetEventBus(bus EventBusLike) {
	s.eventBus = bus
	s.eventsHub = newEventsHub()
	// R83 §9.5 (2026-09-26): наполняем ring buffer подпиской, живущей независимо
	// от SSE-клиентов. Без этого буфер пуст, пока никто не подключён, и
	// recent-errors в /api/v1/health всегда пуст.
	s.eventsHub.startPump(bus)
	logger.Get().Infow("Server.SetEventBus: SSE notifications endpoint enabled")
}

// upgrader - апгрейдер HTTP до WebSocket с CORS whitelist
var upgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
	CheckOrigin: func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		if origin == "" {
			return true // same-origin запросы (no Origin header)
		}
		// Разрешаем localhost и 127.0.0.1 на любых портах (Docker, dev-серверы, nginx)
		if strings.HasPrefix(origin, "http://localhost") ||
			strings.HasPrefix(origin, "https://localhost") ||
			strings.HasPrefix(origin, "http://127.0.0.1") ||
			strings.HasPrefix(origin, "https://127.0.0.1") {
			return true
		}
		// Разрешаем запросы с любых приватных IP (Docker networks, LAN)
		// Шаблон: http(s)://192.168.x.x, 10.x.x.x, 172.16-31.x.x
		for _, prefix := range []string{"http://192.168.", "https://192.168.", "http://10.", "https://10.", "http://172.", "https://172."} {
			if strings.HasPrefix(origin, prefix) {
				return true
			}
		}
		logger.Get().Warnw("websocket origin rejected", "origin", origin)
		return false
	},
}

// NewServer - создание API сервера
func NewServer(proxy *balancer.Proxy, config *types.LoadBalancerConfig, healthChecker *balancer.HealthChecker) *Server {
	// Инициализация rate limiter с параметрами из конфига
	rateLimiter := NewRateLimiter(config.API.RateBurst, config.API.RateLimit)

	// Отдельный rate limiter для WebSocket с более высоким лимитом
	wsRateLimiter := NewRateLimiter(config.API.RateBurst*2, config.API.RateLimit*2)

	// Инициализация аутентификатора
	authenticator := NewTokenAuthenticator(
		config.Auth.Tokens,
		config.Auth.HeaderName,
		config.Auth.Enabled,
	)

	s := &Server{
		proxy:         proxy,
		config:        config,
		mux:           http.NewServeMux(),
		healthChecker: healthChecker,
		metricsBroker: NewMetricsBroker(),
		rateLimiter:   rateLimiter,
		wsRateLimiter: wsRateLimiter,
		authenticator: authenticator,
		stopCh:        make(chan struct{}),
		startedAt:     time.Now(),
		modelShare:    newModelShareManager(),
	}

	// R201 (2026-10-21): пользователи и серверные сессии для WebUI-аутентификации.
	//
	// R481: дефолт — /app/data/users.json, если в контейнере есть том /app/data.
	// Живая жалоба: «не даёт создавать пользователей — нет прав на config/users.json»,
	// потому что в Docker-образе ../config смонтирован read-only. Legacy-путь
	// config/users.json остаётся только для локального запуска без тома.
	usersPath := strings.TrimSpace(os.Getenv("LB_USERS_FILE"))
	if usersPath == "" {
		usersPath = defaultUsersFileR481(dirExists)
	}
	s.authUsers = NewUserStore(usersPath)
	// R223: сессии переживают рестарт. Путь задаётся LB_SESSIONS_FILE, иначе берём
	// sessions.json рядом с users.json (тот же том) — так compose ничего не требует,
	// а ручной `docker run` без файла работает как раньше (память).
	s.authSessions = NewSessionStoreFromFile(resolveSessionsPath(usersPath))
	authenticator.SetSessions(s.authSessions)
	// R408: раннее предупреждение о неразрешимом входе. Если файл пользователей
	// не пишется, env-учётка (LB_ADMIN_USER/PASSWORD) живёт ТОЛЬКО в памяти:
	// сегодня вход работает, после пересоздания контейнера — нет, а оператор
	// ищет причину в пароле. Типовая причина на стенде: /app/data (или
	// /app/config, если LB_USERS_FILE не задан) смонтирован read-only или
	// принадлежит другому uid — балансер работает под appuser (uid 1000).
	if info := s.authUsers.BootstrapInfo(); info.Writable == false {
		logger.Get().Warnw("auth: users file is NOT writable — env credentials live in memory only and will disappear after container restart",
			"path", info.Path,
			"source", info.Source,
			"reason", info.Reason,
			"hint", "проверьте владельца/права каталога (uid 1000) и LB_USERS_FILE; compose по умолчанию: /app/data/users.json на томе balancer_data")
	}
	if s.authUsers.Enabled() {
		logger.Get().Infow(i18n.T("api.handlers.auth_webui_enabled"), "users_file", s.authUsers.Path(), "users", len(s.authUsers.List()),
			"sessions_file", s.authSessions.Path(), "sessions", s.authSessions.Count())
	} else {
		logger.Get().Warnw(i18n.T("api.handlers.auth_no_users"), "users_file", s.authUsers.Path())
	}

	s.setupRoutes()

	// R-MultiHost (2026-10-07): состояние уже загружено (balancer.NewProxy
	// вызывает LoadState), поэтому проверяем, не объявили ли две разные машины
	// один и тот же host. Это тихая и опасная ошибка: URL бэкенда строится из
	// имени хоста, и запросы к удалённому воркеру уходят на локальный.
	s.warnAmbiguousHostsAtStartup()

	// Запуск goroutine для периодической отправки метрик
	go s.metricsPublishLoop()

	return s
}

// metricsPublishLoop - периодическая публикация метрик в брокер
func (s *Server) metricsPublishLoop() {
	ticker := time.NewTicker(2000 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			state := s.proxy.GetClusterState()
			if state == nil {
				continue
			}

			// Публикуем полное состояние кластера для WebSocket клиентов
			stateCopy := *state
			s.metricsBroker.PublishClusterState(&stateCopy)
		case <-s.stopCh:
			return
		}
	}
}

// StopMetricsLoop - остановка metrics publish loop
func (s *Server) StopMetricsLoop() {
	close(s.stopCh)
}

// ServeHTTP - обработка HTTP запросов
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// CORS headers
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Agent-ID, X-API-Token")
	// R909 stage 5: ETag нужен WebUI для условного GET /api/v1/cluster и при
	// прямом обращении к API (не через nginx same-origin).
	w.Header().Set("Access-Control-Expose-Headers", "ETag")

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}

	s.mux.ServeHTTP(w, r)
}

// writeJSON - запись JSON ответа
func (s *Server) writeJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	_ = encoder.Encode(data)
}
