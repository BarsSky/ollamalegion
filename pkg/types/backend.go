package types

import (
	"os"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/logger"
)

// BackendStatus - статус бэкенда
type BackendStatus string

const (
	StatusHealthy           BackendStatus = "healthy"
	StatusUnhealthy         BackendStatus = "unhealthy"
	StatusOffline           BackendStatus = "offline"
	StatusStarting          BackendStatus = "starting"
	StatusDraining          BackendStatus = "draining"
	StatusOllamaUnavailable BackendStatus = "ollama_unavailable" // Агент жив, но Ollama недоступна
)

// PlatformMode - режим работы платформы
type PlatformMode string

const (
	ModeAuto PlatformMode = "auto"
	ModeGPU  PlatformMode = "gpu"
	ModeCPU  PlatformMode = "cpu"
)

// Роли бэкенда в раскладке слоёв (R118, 2026-10-14).
//
// Задаёт оператор явно (WebUI: PUT /api/v1/backends/{id}/role). Это решение
// человека, а не авто-вывод: «кто главный, кто донор, кто самодостаточный».
const (
	// BackendRoleStandalone — самодостаточный: раскладку не использует, слои не отдаёт.
	BackendRoleStandalone = "standalone"
	// BackendRoleMain — главный (мастер раскладки): держит модель и раскладывает её
	// слои на доноров (cppworker получает rpcServers, собранный из доноров).
	BackendRoleMain = "main"
	// BackendRoleDonor — донор (узел раскладки): отдаёт свою GPU через rpc-server.
	BackendRoleDonor = "donor"
)

// Backend - конфигурация бэкенда
type Backend struct {
	ID                  string        `json:"id"`
	Name                string        `json:"name"`
	Host                string        `json:"host"`
	OllamaPort          int           `json:"ollamaPort"`
	AgentPort           int           `json:"agentPort"`
	Weight              int           `json:"weight"`
	MaxConcurrentReqs   int           `json:"maxConcurrentRequests"`
	MaxModels           int           `json:"maxModels"`
	Labels              []string      `json:"labels"`
	Status              BackendStatus `json:"status"`
	LastHealthCheck     time.Time     `json:"lastHealthCheck"`
	ConsecutiveFailures int           `json:"consecutiveFailures"`
	ActiveRequests      int           `json:"activeRequests"`
	HasAgent            bool          `json:"hasAgent"`
	AgentID             string        `json:"agentId,omitempty"` // ID прикреплённого агента v2
	LastAgentContact    time.Time     `json:"lastAgentContact"`

	// AgentSilentSince — R91 (2026-10-09): момент, с которого запись наблюдается
	// БЕЗ живого агента (для уборки брошенных записей саморегистрации,
	// см. internal/balancer/ghost_backend_reaper.go).
	//
	// ПОЧЕМУ В САМОЙ ЗАПИСИ, А НЕ В ПАМЯТИ. Запись саморегистрации (метка
	// auto-registered) живёт в state.json, а её агент мог исчезнуть навсегда
	// (стенд разобрали, контейнер удалили, машину вывели). Срок «сколько запись
	// может молчать» нужно измерять от чего-то, что переживает рестарт
	// балансера: `lastAgentContact` для таких записей пуст (агент не приходил ни
	// разу), а время записи state.json при каждом graceful shutdown
	// перезаписывается текущим — то есть якорь в файле не годится. Наблюдалось
	// живьём: призрак `share-probe` пережил рестарт именно потому, что отсчёт
	// начинался заново.
	//
	// nil = «агент жив либо наблюдение ещё не начиналось» (поле выставляется
	// только для записей без единого контакта с агентом и снимается при контакте).
	AgentSilentSince *time.Time `json:"agentSilentSince,omitempty"`

	// NodeAddr — R-MultiHost (2026-10-07): сетевой адрес УЗЛА, с которого
	// пришла регистрация (IP-источник запроса, см. api/registration_guard.go).
	//
	// ЗАЧЕМ. В multi-host развёртывании compose-файл на каждой машине
	// одинаков, поэтому все «идентифицирующие» строки совпадают буквально:
	// host = cppworker-gpu (имя контейнера), backendID = cppworker-gpu-bundled-agent,
	// cppWorkerPort = 18092. Протокол регистрации до этого поля не нёс НИ ОДНОГО
	// признака, отличающего машину A от машины B, поэтому вторая машина
	// «прилипала» к записи первой: FindBackendByHostPort находил её по
	// (host, port), BackendExists — по ID, и агент второй машины молча
	// переписывал чужие AgentID/AgentPort/метрики. Наблюдалось на живой стойке:
	// единственная llama_cpp-запись с URL первой машины показывала CPU/GPU
	// второй (i5-13420H, чужой GPU UUID) — «странное отображение» страницы модели.
	//
	// NodeAddr — единственный признак, который различает узлы, и он же —
	// основание для отказа (409) в registration_guard.go. Пустая строка =
	// «узел неизвестен» (запись, созданная до этой ревизии, или ручное создание
	// из WebUI): такие записи НЕ защищаются, поведение остаётся прежним.
	NodeAddr string `json:"nodeAddr,omitempty"`

	// R1049: операторская политика «строгий режим помощника» (off|strict).
	// Применяется только к запросам с инструментами и не меняет обычный чат.
	AssistantPolicy   string     `json:"assistantPolicy,omitempty"`
	AssistantPolicyAt *time.Time `json:"assistantPolicyAt,omitempty"`
	AssistantPolicyBy string     `json:"assistantPolicyBy,omitempty"`

	// R1061: unified per-backend runtime policy (assistant + R776 tool-loop
	// guard + client prompt guidance). Stored beside the backend and persisted
	// by the API sidecar; AssistantPolicy above remains the compatibility mirror.
	RuntimePolicy   *RuntimePolicy `json:"runtimePolicy,omitempty"`
	RuntimePolicyAt *time.Time     `json:"runtimePolicyAt,omitempty"`
	RuntimePolicyBy string         `json:"runtimePolicyBy,omitempty"`

	// Тип бэкенда (ollama / llama_cpp)
	Type BackendType `json:"type"`

	// Engine — движок инференса (ollama_api / llama_cpp / auto).
	// Если auto — определяется по Type бэкенда.
	Engine BackendEngine `json:"engine"`

	// ApiStyle — явный API-стиль, который бэкенд говорит с балансером
	// (ollama-native / openai-compatible). Round 51.2 (2026-08-20):
	// если пусто — EffectiveAPIStyle() выводит из Type. R51.3+ routing
	// будет использовать EffectiveAPIStyle() вместо isLlamaCppBackend.
	// См. docs/archive/superpowers/specs/2026-08-19-balancer-api-routing-design.md §2.
	ApiStyle APIStyle `json:"apiStyle,omitempty"`

	// GPU Mode (auto / gpu / cpu)
	GPUMode PlatformMode `json:"gpuMode"`

	// Runtime-лимиты (меняются через API без перезапуска)
	RuntimeMaxModels             int `json:"runtimeMaxModels"`
	RuntimeMaxConcurrentRequests int `json:"runtimeMaxConcurrentRequests"`

	// RuntimeCapacityFromNode — R70 (2026-09-24): вместимость пришла от самой
	// ноды (саморегистрация cppworker'а: реальный n_parallel). Пока true,
	// вместимостью считается MaxConcurrentReqs ноды
	// (см. EffectiveMaxConcurrentRequests), а не runtime-значение.
	// R71 (2026-09-24): сериализуется — иначе после перезапуска балансера
	// признак терялся и «эхо» агента снова перекрывало реальный n_parallel.
	// Сбрасывается оператором: PUT /limits или правка бэкенда из WebUI.
	RuntimeCapacityFromNode bool `json:"runtimeCapacityFromNode,omitempty"`

	// RuntimeCapacityOperatorSet — явное операторское решение по лимиту
	// допуска. Отличает «0 = auto по слотам моделей» от «оператор ещё не
	// задавал лимит»: heartbeat узла не должен превращать auto в n_parallel=1.
	RuntimeCapacityOperatorSet bool `json:"runtimeCapacityOperatorSet,omitempty"`

	// RuntimeModelSlots — R83 (2026-09-29): сколько параллельных сессий РЕАЛЬНО
	// заведено у загруженной модели (cppworker отдаёт `max_slots` в /api/models).
	//
	// Зачем отдельное поле, а не MaxConcurrentReqs. MaxConcurrentReqs — статическая
	// вместимость бэкенда, и её каждые 30 секунд переписывает перерегистрация агента
	// (значение из AGENT_MAX_CONCURRENT_REQUESTS). Поэтому авто-значение из слотов
	// модели там не выживало: poller ставил 2, ближайший heartbeat возвращал 1 —
	// воспроизведено на живом стенде. Здесь живёт ФАКТ (слоты), агент его не трогает,
	// а итоговую вместимость считает EffectiveMaxConcurrentRequests().
	//
	// 0 = неизвестно (старая сборка cppworker) → прежнее поведение.
	RuntimeModelSlots int `json:"runtimeModelSlots,omitempty"`

	// RuntimeModelSlotsByModel — R1071: фактические слоты КАЖДОЙ загруженной
	// модели. RuntimeModelSlots остаётся суммой для совместимости UI/API;
	// допуск конкретного запроса проверяется по его модели.
	RuntimeModelSlotsByModel map[string]int `json:"runtimeModelSlotsByModel,omitempty"`

	// NodeClaimedCapacity — R121 (2026-10-15): сколько параллельных запросов
	// заявил САМ УЗЕЛ при регистрации (cppworker через агент: `maxConcurrentRequests`
	// в payload регистрации, см. internal/agent/collector_register.go).
	//
	// ЗАЧЕМ ОТДЕЛЬНОЕ ПОЛЕ. Раньше заявка узла записывалась в СТАТИЧЕСКОЕ
	// MaxConcurrentReqs, а признак «от ноды» не выставлялся. Живой замер: сразу
	// после рестарта cppworker `/api/v1/backends` отдавал `effective=1 source=static`,
	// а после рестарта БАЛАНСЕРА — `effective=2 source=static` (статика конфига
	// победила заявку узла, потому что MaxConcurrentReqs читается из конфига, а
	// агент заново не регистрируется). Из-за этого admission-очередь пускала два
	// запроса на узел, который сериализует llama_decode: второй ждал МОЛЧА внутри
	// cppworker, без позиции в очереди и без X-Queue-Wait-Ms.
	//
	// Здесь живёт именно заявка узла — однозначная (её не путать ни со статикой
	// конфига, ни с «эхом» собственного ответа балансера) и переживающая
	// перезапуск балансера (сериализуется в state.json).
	//
	// 0 = узел вместимость не сообщал → работает прежнее правило.
	NodeClaimedCapacity int `json:"nodeClaimedCapacity,omitempty"`

	// NodeClaimedAt — R501 (2026-11-19, аудит C-1): КОГДА заявка узла была
	// подтверждена в последний раз (регистрация агента, heartbeat, запись
	// state.json).
	//
	// ЗАЧЕМ. Заявка считается один раз при старте агента и «замерзает» до его
	// рестарта: узел, у которого после смены модели стало 4 слота, продолжал
	// получать 2 — и проверить это было нечем. Теперь заявка старше TTL
	// (LB_CAPACITY_NODE_CLAIM_TTL_SEC, дефолт 15 мин) в решении не участвует, а в
	// лог уходит одна строка с возрастом. Время обновляют те же пути, что и саму
	// заявку (AdoptCapacityFromNode/markCapacityFromNode), а LoadState проставляет
	// время записи state.json — возраст отсчитывается от последнего
	// подтверждения, а не от вечности.
	NodeClaimedAt *time.Time `json:"nodeClaimedAt,omitempty"`

	// Role — R118 (2026-10-14): РОЛЬ бэкенда в раскладке слоёв. Задаётся оператором
	// явно (WebUI/API), а не выводится автоматически: «кто главный, кто донор, кто
	// самодостаточный» — решение человека, и оно должно быть видно в панели.
	//
	//	BackendRoleStandalone — самодостаточный: раскладку не использует, слои не отдаёт;
	//	BackendRoleMain       — главный (мастер раскладки): держит модель и раскладывает
	//	                        её слои на доноров (cppworker получает rpcServers доноров);
	//	BackendRoleDonor      — донор (узел раскладки): отдаёт свою GPU через rpc-server.
	//
	// Пустая строка = роль не задана (обычная запись, её может убрать авто-уборка
	// «молчащих» узлов). Узел с ЯВНОЙ ролью авто-уборка не трогает: он может молчать
	// именно потому, что его настраивают (требование оператора «оставлять узел в
	// списке, так как может происходить настройка»).
	Role string `json:"role,omitempty"`

	// RPCEnabledOverride — R229 (2026-10-22): ЯВНЫЙ тумблер раскладки от оператора
	// (WebUI «RPC: вкл/выкл» + «Применить»). nil = авто по ролям (как было),
	// non-nil = решение человека, которое гард раскладки обязан уважать.
	//
	// ЗАЧЕМ. Живой дефект: оператор выключал раскладку через
	// PUT /api/v1/cppworker/config/update (rpcEnabled=false), а балансерский гард
	// EnsureRPCLayout (тик ролей раз в 15 с и вызов перед каждой загрузкой) через
	// несколько секунд возвращал rpcEnabled=true со списком доноров — тумблер
	// «не работал»: следующая загрузка снова уходила на донора. Настройку нельзя
	// перезаписывать молча: пока оператор не вернёт «авто», побеждает его выбор.
	RPCEnabledOverride *bool `json:"rpcEnabledOverride,omitempty"`

	// Disabled — R250 (2026-10-28): оператор ИСКЛЮЧИЛ этот бэкенд из выбора
	// балансером, НЕ останавливая его.
	//
	// ЗАЧЕМ. До этого единственным способом «не использовать узел» было
	// остановить контейнер (`docker stop`) или снять роль. И то и другое — грубо:
	// остановленный узел перестаёт быть виден в панели (а его надо продолжать
	// настраивать), а снятая роль ломает раскладку, к которой узел относится.
	// Живая жалоба оператора (R248/R249): «нужен флажок «не использовать», чтобы
	// узел остался в списке, но запросы на него не шли».
	//
	// СЕМАНТИКА. Выключенный бэкенд НЕ является кандидатом селектора
	// (expandCandidates/selectByResources/selectBackend/...), но остаётся в
	// GET /api/v1/backends, в раскладке и в метриках: его видно, его можно
	// настраивать, и он возвращается одним переключением. Уже идущие на нём
	// запросы не обрываются — флаг влияет только на ВЫБОР.
	//
	// ПЕРЕЖИВАЕТ РЕСТАРТ: сериализуется в state.json и дополнительно в sidecar
	// runtime-overrides/backend-disabled.json (config.json в bundled-развёртывании
	// read-only, а запись бэкенда пересобирается саморегистрацией агента — та же
	// причина, по которой в sidecar живут роли, см. R118/R229).
	Disabled bool `json:"disabled,omitempty"`

	// DisabledReason — почему оператор исключил бэкенд (аудит). Свободный текст
	// из WebUI/API: «плановое обслуживание», «нестабильная сеть», «греется».
	// Показывается в панели рядом с флагом, чтобы через неделю не гадать.
	DisabledReason string `json:"disabledReason,omitempty"`

	// DisabledAt — момент, когда бэкенд исключили (UTC). Нужен, чтобы в панели
	// было видно, как давно узел выключен: «выключен 3 дня» и «выключен минуту
	// назад» — разные ситуации для оператора.
	DisabledAt *time.Time `json:"disabledAt,omitempty"`

	// OllamaConfig — желаемые runtime-флаги Ollama, передаваемые агенту (только для ollama-типа)
	OllamaConfig *OllamaDesiredConfig `json:"ollamaConfig,omitempty"`

	// CppWorkerPort — порт cppworker для llama.cpp-бэкендов (по умолчанию 18091)
	CppWorkerPort int `json:"cppWorkerPort,omitempty"`

	// ImagePort — порт image-воркера (diffusion / stable-diffusion.cpp) для
	// бэкендов типа image_cpp. R-Image (2026-09-27): image-бэкенд полностью
	// отдельный (свой порт, свой каталог моделей, свой API-стиль).
	// Если 0 — используется CppWorkerPort (обратная совместимость и ручная
	// настройка «одним портом»), иначе DefaultImageWorkerPort (18093).
	ImagePort int `json:"imagePort,omitempty"`

	// MediaPort — порт медиа-воркера (музыка/3D) для бэкендов типа media_gen.
	// R-Media (2026-11-25): тот же принцип, что у ImagePort: свой порт, свой
	// каталог моделей, свой async-контракт. Пусто/0 → DefaultMediaWorkerPort
	// (18096). Fallback на CppWorkerPort НЕ делаем намеренно: 18092 — порт
	// llama.cpp, и «одним портом» media-воркер там не живёт.
	MediaPort int `json:"mediaPort,omitempty"`

	// TrainerPort — порт тренажёра для бэкендов типа trainer.
	// R853 (2026-12-04): та же изоляция, что у MediaPort: у тренажёра свой
	// порт и свой контракт (/api/train/*). Пусто/0 → DefaultTrainerPort
	// (18097). Fallback на CppWorkerPort отсутствует: 18092 — llama.cpp.
	TrainerPort int `json:"trainerPort,omitempty"`

	// UnimatePort — порт unimateworker (генерация 3D-анимаций) для бэкендов
	// типа unimate. R903 (2026-12-16): та же изоляция, что у MediaPort/
	// TrainerPort — свой порт (DefaultUnimateWorkerPort 18100) и свой контракт
	// (/api/unimate/*). Fallback на CppWorkerPort отсутствует.
	UnimatePort int `json:"unimatePort,omitempty"`

	// GPUIndex — индекс GPU, на которой реально работает этот бэкенд.
	//
	// УКАЗАТЕЛЬ, а не int: 0 — валидный индекс ПЕРВОЙ карты, и в одном int
	// «явно GPU 0» неотличимо от «не задано». Семантика (R-Image follow-up,
	// 2026-10-02):
	//
	//	nil      — индекс НЕИЗВЕСТЕН: какой картой пользуется бэкенд, мы не
	//	           знаем → лок сосуществования берётся на весь хост
	//	           (консервативно: пустить текст на карту генерации = OOM
	//	           внутри движка);
	//	&0       — ЯВНО GPU 0: индекс известен, лок = host#gpu0, и занятая
	//	           генерацией первая карта больше НЕ блокирует бэкенд на второй
	//	           карте того же хоста;
	//	&N (N>0) — явно GPU N.
	//
	// Отличие nil от &0 — ровно то, из-за чего поле стало указателем: без него
	// объявить первую карту было нельзя (лок оставался хостовым), как и
	// СБРОСИТЬ индекс через PUT (0 трактовался как «не менять»).
	//
	// Зачем поле: лок сосуществования image/text брался по host целиком, и на
	// multi-GPU хосте генерация на одной карте блокировала текстовый бэкенд на
	// другой. Ключ лока = host + индекс, когда индекс известен у ОБЕИХ сторон;
	// иначе — по хосту (см. internal/balancer/image_resources.go: locksConflict).
	GPUIndex *int `json:"gpuIndex,omitempty"`

	// CppWorkerConfig — настройки llama.cpp (только для llama_cpp-типа)
	CppWorkerConfig *LlamaCppConfig `json:"cppWorkerConfig,omitempty"`

	// CppWorkerApiToken — Bearer token для аутентификации на cppworker endpoints
	// (например /api/models/reload требует authMiddleware).
	// Если пусто, balancer НЕ отправляет Authorization header
	// (подходит для bundled-режима без auth или если cppworker тоже без auth).
	// Round 7 (2026-07-09): используется в reloadModelOnCppWorker для apply профилей.
	CppWorkerApiToken string `json:"cppWorkerApiToken,omitempty"`

	// BuildInfo — R101 (S1 плана 2026-10-07): версия/коммит сборки llama.cpp,
	// которую сообщает сам узел при регистрации (env `CPPWORKER_LLAMA_BUILD`).
	//
	// Зачем: обе стороны RPC обязаны быть собраны из ОДНОГО коммита — протокол
	// версионно-чувствителен, и несовпадение даёт таймаут загрузки вместо
	// понятной ошибки (§0.6 плана). Балансер сравнивает BuildInfo узлов группы и
	// показывает расхождение в сухом прогоне `/api/v1/placement/validate` и в
	// состоянии групп. Пусто = узел версию не сообщает: проверка честно
	// помечается неподтверждённой (warning), а не считается пройденной.
	BuildInfo string `json:"buildInfo,omitempty"`

	// R486 (2026-11-10): РЕЛИЗНАЯ идентичность образа воркера — коммит, тег,
	// дата сборки и версия протокола RPC, запечённые в образ (-ldflags +
	// /app/identity.json), а не взятые из env стенда.
	//
	// ЗАЧЕМ. BuildInfo выше описывает только llama.cpp. Балансер не видел,
	// собран ли узел из ТОГО ЖЕ релиза: стенд из master-ноды и узла на разных
	// сборках выглядел рабочим, пока не начинались загадки вида «инструменты
	// не применяются». Теперь расхождение видно в /api/v1/backends
	// (workerReleaseMismatch) и в логе при регистрации.
	WorkerVersion   string `json:"workerVersion,omitempty"`
	WorkerCommit    string `json:"workerCommit,omitempty"`
	WorkerBuildDate string `json:"workerBuildDate,omitempty"`
	WorkerRPCProto  string `json:"workerRpcProto,omitempty"`

	// R493-12i (2026-11-12): ЧЬЯ это идентичность и где её взяли.
	//
	// ЖИВОЙ ДЕФЕКТ. В bundled-стеке бэкенд регистрирует ВСТРОЕННЫЙ АГЕНТ, и поля
	// выше он заполнял СВОИМ `version.Get()` — то есть идентичностью агента, а не
	// воркера. На стенде это дало `workerCommit=9d42a329` при образе
	// `gpu-261110-1925`, чей `/app/identity.json` несёт `24b3a151`: поле читается
	// как «чем собран воркер», и на нём легко сделать ложный вывод «раскатали не
	// то» (стоило лишней проверки при выкладке).
	//
	// Теперь агент спрашивает идентичность у САМОГО воркера (`GET /api/info` →
	// build_*), а свою отдаёт отдельно; source говорит, чем именно заполнены
	// worker*-поля, чтобы «неизвестно» не выглядело как «совпало».
	AgentVersion string `json:"agentVersion,omitempty"`
	AgentCommit  string `json:"agentCommit,omitempty"`
	// WorkerIdentitySource — "worker-http" (источник — /api/info воркера),
	// "agent-fallback" (воркер не ответил, взята идентичность агента — для
	// bundled-образа это обычно то же самое, но это ДОПУЩЕНИЕ, а не факт) или
	// пусто (старое поле, источник неизвестен).
	WorkerIdentitySource string `json:"workerIdentitySource,omitempty"`
	// WorkerIdentityDigest — R1234: sha256 identity-манифеста воркера, если
	// агент/сам воркер его сообщил. Пусто у старых узлов.
	WorkerIdentityDigest string `json:"workerIdentityDigest,omitempty"`

	// RequestTimeout — пер-бэкенд таймаут запроса (сек), 0 = использовать глобальный LB_REQUEST_TIMEOUT
	RequestTimeout int `json:"requestTimeout"`
	// RuntimeRequestTimeout — runtime-значение таймаута от балансера (меняется адаптивно, сохраняется в state.json)
	RuntimeRequestTimeout int `json:"runtimeRequestTimeout"`
}

// EffectiveImagePort — R-Image (2026-09-27): порт image-воркера для бэкенда
// типа image_cpp. Приоритет: явный ImagePort → CppWorkerPort (ручная настройка
// «одним портом») → DefaultImageWorkerPort (18093).
func (b *Backend) EffectiveImagePort() int {
	if b == nil {
		return DefaultImageWorkerPort
	}
	if b.ImagePort > 0 {
		return b.ImagePort
	}
	if b.CppWorkerPort > 0 {
		return b.CppWorkerPort
	}
	return DefaultImageWorkerPort
}

// EffectiveMediaPort — R-Media (2026-11-25): порт медиа-воркера для бэкенда
// типа media_gen. Приоритет: явный MediaPort → DefaultMediaWorkerPort (18096).
// Fallback на CppWorkerPort сознательно отсутствует: 18092 — порт llama.cpp.
func (b *Backend) EffectiveMediaPort() int {
	if b == nil {
		return DefaultMediaWorkerPort
	}
	if b.MediaPort > 0 {
		return b.MediaPort
	}
	return DefaultMediaWorkerPort
}

// EffectiveTrainerPort — R853 (2026-12-04): порт тренажёра для бэкенда типа
// trainer. Приоритет: явный TrainerPort → DefaultTrainerPort (18097).
// Fallback на CppWorkerPort сознательно отсутствует: 18092 — порт llama.cpp.
func (b *Backend) EffectiveTrainerPort() int {
	if b == nil {
		return DefaultTrainerPort
	}
	if b.TrainerPort > 0 {
		return b.TrainerPort
	}
	return DefaultTrainerPort
}

// EffectiveUnimatePort — R903: порт unimateworker для бэкенда типа unimate.
// Приоритет: явный UnimatePort → DefaultUnimateWorkerPort (18100). Fallback на
// CppWorkerPort сознательно отсутствует: 18092 — порт llama.cpp.
func (b *Backend) EffectiveUnimatePort() int {
	if b == nil {
		return DefaultUnimateWorkerPort
	}
	if b.UnimatePort > 0 {
		return b.UnimatePort
	}
	return DefaultUnimateWorkerPort
}

// GPUIndexPtr — указатель на индекс GPU для Backend.GPUIndex.
//
// Единственная причина существования: не размножать по API/тестам взятие
// адреса локальной переменной и не терять разницу между &0 («явно первая
// карта») и nil («индекс неизвестен»).
func GPUIndexPtr(i int) *int { return &i }

// EffectiveGPUIndex — индекс GPU бэкенда: (индекс, известен ли он).
//
// Приоритет: явный GPUIndex → CppWorkerConfig.MainGPU (только > 0) → «неизвестно».
//
// Семантика возврата (от неё напрямую зависит ключ лока сосуществования):
//
//	(i, true)  — индекс ИЗВЕСТЕН; i == 0 означает ЯВНО первую карту, а не
//	             «не задано»;
//	(0, false) — индекс НЕИЗВЕСТЕН: лок обязан остаться хостовым, сузить его
//	             «на глазок» нельзя (текст на карту генерации = OOM).
//
// Фолбэк на MainGPU осознанный: у llama.cpp-бэкенда MainGPU — это ровно тот
// device, на который cppworker кладёт веса (internal/cppbackend:
// cfg.MainGPU = ts.MainGPU из авто-распределения), то есть конфигурация уже
// называет карту, и игнорировать её значило бы оставлять хостовый лок там, где
// сторона сама сказала, какая у неё GPU. MainGPU == 0 индексом НЕ считается:
// ноль там — «авто/не задано», и трактовать его как «явно карта 0» значило бы
// сузить лок по догадке.
//
// Отрицательный явный индекс смысла не имеет (валидация — на HTTP-границе,
// см. internal/api/handlers_backends.go) и здесь трактуется как «неизвестно»:
// так состояние, попавшее в state.json правкой руками, не создаёт лок с ключом
// вида host#gpu-1.
func (b *Backend) EffectiveGPUIndex() (int, bool) {
	if b == nil {
		return 0, false
	}
	if b.GPUIndex != nil {
		if *b.GPUIndex >= 0 {
			return *b.GPUIndex, true
		}
		return 0, false
	}
	if b.CppWorkerConfig != nil && b.CppWorkerConfig.MainGPU > 0 {
		return b.CppWorkerConfig.MainGPU, true
	}
	return 0, false
}

// Источники эффективной вместимости бэкенда (R117, 2026-10-14). Отдаются в
// /api/v1/backends как maxConcurrentRequestsSource: без этого оператор видит
// только число и не может отличить «столько слотов у модели» от «столько
// заявила нода» и «слотов нет, работаем консервативно».
const (
	// CapacitySourceModelSlots — фактическое число слотов загруженной модели.
	CapacitySourceModelSlots = "model_slots" // CapacitySourceModelSlotsUnknown — загруженной модели со слотами нет:
	// вместимость консервативно 1 (см. CapUnknownModelSlots).
	CapacitySourceModelSlotsUnknown = "model_slots_unknown"
	// CapacitySourceOperator — операторский runtime-лимит (PUT /limits, WebUI).
	CapacitySourceOperator = "operator"
	// CapacitySourceNode — значение саморегистрации узла (n_parallel).
	CapacitySourceNode = "node"
	// CapacitySourceStatic — статический лимит из конфига.
	CapacitySourceStatic = "static"
)

// OperatorCapacityLimit returns the operator's admission intent for display
// and editing. A node-owned runtime value is an echo of n_parallel, not an
// operator limit: show 0 (auto) so a two-model/two-slot backend is not edited
// down to one by a stale UI value. Legacy explicit operator limits (runtime>0
// without node ownership) remain visible.
func (b *Backend) OperatorCapacityLimit() int {
	if b == nil {
		return 0
	}
	if b.RuntimeCapacityOperatorSet {
		return b.RuntimeMaxConcurrentRequests
	}
	if b.RuntimeCapacityFromNode {
		return 0
	}
	if b.RuntimeMaxConcurrentRequests > 0 {
		return b.RuntimeMaxConcurrentRequests
	}
	return 0
}

// unknownModelSlotsCapacity — R117 (2026-10-14): сколько параллельных запросов
// балансер пропускает, когда фактическое число слотов НЕИЗВЕСТНО (модель не
// загружена, ещё грузится или только что выгружена).
//
// ЖИВОЙ ДЕФЕКТ (стенд, LB_CAPACITY_FROM_MODEL_SLOTS=true). Балансер сообщал
// вместимость 2, хотя загруженной модели не было вообще:
//
//	[pwsh] unload → count=0 | balancer cap=2 runtimeMax=0
//	[pwsh] load parallel=1 → max_slots=1 | balancer cap=1   ← факт принят поллером
//
// То есть источником «2» была статическая заявка узла (n_parallel=2), а не факт.
// Пока модель не загружена, число слотов БУДУЩЕЙ загрузки неизвестно: профиль
// модели и память дают 1 даже при defaultNParallel=2 (проверено: ctx 8192 +
// parallel=1 → max_slots=1). Раздавать два слота в этом окне нельзя: оба запроса
// проходят admission балансера, и второй молча блокируется внутри llama.cpp
// (SlotManager.Acquire) — ни позиции в очереди, ни keepalive, ни строки в
// WebUI. Именно так выглядит жалоба «два запроса с одной машины не разделяются».
//
// Поэтому при неизвестных слотах балансер пропускает РОВНО ОДИН запрос, а
// остальные встают в admission-очередь — с позицией, keepalive и видимостью в
// UI. Как только поллер увидит max_slots загруженной модели, вместимость станет
// фактической (1, 2, 3…).
const unknownModelSlotsCapacity = 1

// ResolveCapacity — R117: вместимость бэкенда И источник, из которого она взята.
// EffectiveMaxConcurrentRequests() = первое значение этой функции; источник нужен
// отчёту /api/v1/backends.
func (b *Backend) ResolveCapacity() (int, string) {
	if b == nil {
		return 0, ""
	}
	// R501 / аудит S3 (2026-11-19): режим единого источника вместимости.
	//
	// off    — исторический резолвер ниже (поведение не меняется);
	// shadow — новый резолвер СЧИТАЕТСЯ, расхождения пишутся в лог, решение
	//          остаётся историческим (дефолт: включение осознанным шагом);
	// on     — решение принимает единый резолвер, где ОПЕРАТОР выше заявки узла.
	//
	// Почему это вообще нужно (§1.1 C-1/C-6): заявка узла посчитана ОДИН раз при
	// старте агента и стояла выше операторского лимита; `reconcileNodeCapacity`
	// вдобавок объявлял операторское значение «от ноды», после чего заявка узла
	// его перетирала.
	if mode := CapacitySingleSourceModeR501(); mode != CapacityModeOffR501 {
		// R501 / аудит C-1: заявка узла участвует, только если (а) она свежая —
		// «пометка возраста» ниже, и (б) учёт фактических слотов модели включён
		// флагом LB_CAPACITY_FROM_MODEL_SLOTS. Без (б) включение
		// LB_CAPACITY_SINGLE_SOURCE=on молча включало бы ещё одну настройку.
		slots := 0
		if CapacityFromModelSlotsEnabled() {
			slots = b.RuntimeModelSlots
		}
		nodeClaim := b.effectiveNodeClaimR501()
		// R910: если saved runtime помечен как значение узла, он НЕ является
		// операторским лимитом. Единый резолвер получает 0, а решение принимает
		// по заявке узла/статике. Это важно для старых state.json, где runtime
		// содержал именно claim ноды.
		operatorMax := b.RuntimeMaxConcurrentRequests
		if b.RuntimeCapacityFromNode && !b.RuntimeCapacityOperatorSet {
			operatorMax = 0
		}
		v2, v2Source := ResolveEffectiveCapacityV2WithSourceR501(slots, operatorMax,
			nodeClaim, b.MaxConcurrentReqs)
		legacy, legacySource := b.resolveCapacityLegacy()
		if mode == CapacityModeOnR501 {
			// R117-совместимость: для llama.cpp без загруженной модели и без
			// операторского лимита нельзя выдавать за статику/заявку узла число
			// слотов, которого ещё нет (если статика вообще задаёт >1 слота;
			// 0/-1 означают «не задано»/«без лимита» и сохраняются как есть).
			if slots == 0 && CapacityFromModelSlotsEnabled() &&
				b.Type == BackendTypeLlamaCpp &&
				operatorMax == 0 && nodeClaim <= 0 &&
				b.MaxConcurrentReqs > unknownModelSlotsCapacity {
				return unknownModelSlotsCapacity, CapacitySourceModelSlotsUnknown
			}
			return v2, v2Source
		}
		if v2 != legacy {
			logCapacityDivergenceR501(b.ID, v2, legacy, legacySource)
		}
		return legacy, legacySource
	}
	return b.resolveCapacityLegacy()
}

// effectiveNodeClaimR501 — заявка узла, которой можно верить СЕЙЧАС.
//
// Аудит C-1: `NodeClaimedCapacity` посчитана один раз при старте агента и
// «замерзает» до его рестарта. Поэтому у заявки есть отметка времени
// `NodeClaimedAt` (обновляется при регистрации/heartbeat и при загрузке
// state.json), и заявка старше LB_CAPACITY_NODE_CLAIM_TTL_SEC не участвует: без
// этого оператор видел «вместимость 2» на узле, который после смены модели
// держит 4 слота, и решение нельзя было проверить ничем, кроме рестарта агента.
func (b *Backend) effectiveNodeClaimR501() int {
	if b == nil || b.NodeClaimedCapacity <= 0 {
		return 0
	}
	if NodeClaimFreshR501(b.NodeClaimedAt, time.Now()) {
		return b.NodeClaimedCapacity
	}
	logStaleNodeClaimR501(b.ID, b.NodeClaimedAt, b.NodeClaimedCapacity)
	return 0
}

// logStaleNodeClaimR501 — заявка узла просрочена (аудит C-1): пишем один раз на
// бэкенд, а не на каждый вызов резолвера (он горячий).
func logStaleNodeClaimR501(backendID string, claimedAt *time.Time, claim int) {
	var age string
	if claimedAt != nil {
		age = time.Since(*claimedAt).Truncate(time.Second).String()
	} else {
		age = "неизвестен"
	}
	logCapacityEventOnceR501("stale:"+backendID,
		"вместимость: заявка узла просрочена и не участвует в решении",
		"backend", backendID,
		"node_claimed_capacity", claim,
		"node_claimed_age", age,
		"ttl", CapacityNodeClaimTTLR501().String(),
		"hint", "заявку обновляет регистрация/heartbeat агента; TTL: LB_CAPACITY_NODE_CLAIM_TTL_SEC (0 — не проверять)")
}

// logCapacityDivergenceR501 — расхождение «тень vs историческое» одной строкой
// на бэкенд (не на каждый вызов: резолвер горячий, спам в логе недопустим).
var capacityDivergenceSeenR501 sync.Map

// logCapacityEventOnceR501 — журнал по ключу ОДИН раз. Резолвер вызывается на
// каждый кандидат каждого запроса: без этого диагностика превратилась бы в спам
// (и в лишнюю нагрузку на лог под нагрузкой).
func logCapacityEventOnceR501(key, msg string, kv ...interface{}) {
	if _, seen := capacityDivergenceSeenR501.Load(key); seen {
		return
	}
	capacityDivergenceSeenR501.Store(key, struct{}{})
	logger.Get().Infow(msg, kv...)
}

func logCapacityDivergenceR501(backendID string, v2, legacy int, legacySource string) {
	logCapacityEventOnceR501("divergence:"+backendID,
		"R501 capacity: единый резолвер расходится с историческим (shadow — решения не меняются)",
		"backend", backendID,
		"single_source", v2,
		"legacy", legacy,
		"legacy_source", legacySource,
		"hint", "включить: LB_CAPACITY_SINGLE_SOURCE=on; режимы: off|shadow|on")
}

// resolveCapacityLegacy — прежний резолвер (до R501), без изменений семантики.
func (b *Backend) resolveCapacityLegacy() (int, string) {
	if b == nil {
		return 0, ""
	}
	// R83 (2026-09-29): учёт ФАКТИЧЕСКИХ слотов модели — opt-in. При выключенном
	// флаге правило R117 не применяется: стенды без флага работают ровно как
	// раньше (там нода — единственный источник правды).
	slots := 0
	if CapacityFromModelSlotsEnabled() {
		slots = b.RuntimeModelSlots
	}
	// R121 (2026-10-15): заявка УЗЛА идёт перед статикой конфига.
	//
	// Почему не через MaxConcurrentReqs, как раньше: MaxConcurrentReqs — поле
	// КОНФИГА, и после перезапуска балансера оно снова читается из config.json
	// (на стенде 2), потому что агент регистрируется только при СВОЁМ старте.
	// Заявка узла в отдельном поле переживает рестарт балансера и не путается с
	// «эхом» (значением, которое балансер сам же и навязал агенту).
	//
	// Правила: троттлинг оператора (RuntimeMaxConcurrentRequests>0 при отсутствии
	// владельца-ноды) может только ПОНИЗИТЬ заявку — узел физически обслуживает
	// не больше, чем заявил.
	operatorCap := b.RuntimeMaxConcurrentRequests
	if b.RuntimeCapacityFromNode && !b.RuntimeCapacityOperatorSet {
		operatorCap = 0
	}
	if claim := b.NodeClaimedCapacity; claim > 0 && slots <= 0 {
		if operatorCap > 0 {
			if operatorCap < claim {
				return operatorCap, CapacitySourceOperator
			}
			// R501 / аудит C-7: значение здесь — ЗАЯВКА УЗЛА, а не решение
			// оператора. Раньше оно подписывалось CapacitySourceOperator, и
			// /api/v1/backends врал об источнике ещё до этой правки: оператор
			// видел «лимит оператора», которого не ставил. Операторский лимит
			// выше заявки её не поднимает (физика), поэтому он и не источник.
			return claim, CapacitySourceNode
		}
		return claim, CapacitySourceNode
	}
	// A runtime value that came from the node is an echo of its n_parallel,
	// not an operator cap. When model slots are known, it must not cap the
	// sum of per-model slots; otherwise two 1-slot models collapse to one
	// admission slot even though the worker has two independent instances.
	eff := ResolveEffectiveCapacity(slots, operatorCap,
		b.RuntimeCapacityFromNode, b.MaxConcurrentReqs)

	switch {
	case slots > 0:
		// R1100: actual model slots win. The worker reported them; an artificial
		// operator ceiling must not collapse the serving capacity.
		return eff, CapacitySourceModelSlots
	case b.Type == BackendTypeLlamaCpp && CapacityFromModelSlotsEnabled() &&
		operatorCap <= 0 && eff > unknownModelSlotsCapacity:
		// Слотов нет, а разрешённый параллелизм больше одного: урезаем до одного
		// (см. unknownModelSlotsCapacity). Операторский лимит (runtimeMax > 0) —
		// исключение: это осознанное решение человека (PUT /limits, WebUI), и оно
		// уже разбирается ветками ниже. Урезаем только ЗАЯВКУ УЗЛА (статический
		// n_parallel) — она фактом не является.
		return unknownModelSlotsCapacity, CapacitySourceModelSlotsUnknown
	case b.RuntimeCapacityFromNode && b.MaxConcurrentReqs > 0:
		return eff, CapacitySourceNode
	case operatorCap > 0:
		return eff, CapacitySourceOperator
	default:
		return eff, CapacitySourceStatic
	}
}

// EffectiveMaxConcurrentRequests — R71 (2026-09-24): единое правило вместимости
// бэкенда для admission-очереди, слотов и отчётов.
//
// Приоритет:
//  1. RuntimeCapacityFromNode && MaxConcurrentReqs > 0 — вместимость сообщила
//     сама нода (cppworker: реальный n_parallel). Runtime-значение в этом случае
//     историческое: агент получал его в ответе на heartbeat и возвращал обратно
//     («эхо»), из-за чего узел с n_parallel=1 жил с порогом очереди 4.
//  2. RuntimeMaxConcurrentRequests > 0 — операторский лимит
//     (PUT /api/v1/backends/{id}/limits или правка из WebUI; эти пути снимают
//     RuntimeCapacityFromNode).
//  3. MaxConcurrentReqs — статический лимит из конфига.
//
// 0 или -1 означают «лимит не задан» — как и в прежней логике
// «runtime > 0 ? runtime : max».
//
// R1100: для llama.cpp известные RuntimeModelSlots (сумма max_slots) — факт и
// высший приоритет. Операторские maxConcurrentRequests/maxModels больше не
// являются потолком и не резервируют слоты; источники ниже — fallback для
// неизвестных слотов и не-llama типов.
//
// R83 (2026-09-29): RuntimeModelSlots — фактическое число слотов, с которым
// модель загружена (cppworker отдаёт max_slots в /api/models). MaxConcurrentReqs —
// лишь статический дефолт, который вдобавок переписывается перерегистрацией
// агента каждые 30 секунд (поэтому авто-значение там не выживало).
//
// R117 (2026-10-14): если слотов нет (модель не загружена/грузится/выгружена),
// llama.cpp-бэкенд получает 1, а не статическую заявку узла — подробности в
// ResolveCapacity и unknownModelSlotsCapacity.
func (b *Backend) EffectiveMaxConcurrentRequests() int {
	eff, _ := b.ResolveCapacity()
	return eff
}

// ModelSlotCapacity — R1071: фактическая capacity конкретной загруженной
// модели. Второе значение false означает «для этой модели факт неизвестен»;
// вызывающий тогда опирается только на общий предел бэкенда. Операторский
// RuntimeMaxConcurrentRequests сюда не подмешивается: по D-PM-1 это отдельный
// backend-wide верхний троттлинг, а не capacity модели.
func (b *Backend) ModelSlotCapacity(model string) (int, bool) {
	if b == nil || model == "" || !CapacityFromModelSlotsEnabled() {
		return 0, false
	}
	n := b.RuntimeModelSlotsByModel[model]
	if n <= 0 {
		return 0, false
	}
	return n, true
}

// CapacityFromModelSlotsEnabled — включён ли учёт фактических слотов модели.
//
// R902-fix: включено по умолчанию. Модель, загруженная с n_parallel=2, должна
// пропускать два одновременных запроса независимо от типа бэкенда; смешение
// узлов с parallel=1 и parallel=N — нормальная ситуация. Явное
// false/0 сохраняет прежнее правило runtime/static capacity. Читается из
// окружения на каждом вызове: резолвер горячий, а в тестах окружение меняется
// через t.Setenv.
func CapacityFromModelSlotsEnabled() bool {
	for _, name := range []string{"LB_CAPACITY_FROM_MODEL_SLOTS", "CPPWORKER_CAPACITY_FROM_SLOTS"} {
		raw := strings.ToLower(strings.TrimSpace(os.Getenv(name)))
		if raw == "" {
			continue
		}
		switch raw {
		case "0", "false", "no", "off":
			return false
		case "1", "true", "yes", "on":
			return true
		}
	}
	return true
}

// ResolveEffectiveCapacity — чистая функция резолвера вместимости: вынесена
// отдельно, чтобы её можно было проверить тестом без конструирования Backend и
// чтобы правило было в одном месте.
//
// R83 (2026-09-29): первым идёт RuntimeModelSlots — ФАКТИЧЕСКОЕ число слотов
// загруженной модели (cppworker отдаёт max_slots в /api/models). Это реальная
// способность бэкенда держать параллельные сессии; MaxConcurrentReqs — лишь
// статический дефолт, который вдобавок переписывается перерегистрацией агента
// каждые 30 секунд (поэтому авто-значение там не выживало: poller ставил 2,
// ближайший heartbeat возвращал 1 — воспроизведено на живом стенде).
//
// R1100: если modelSlots известны, они возвращаются как есть; runtimeMax не
// режет факт (он остаётся fallback для неизвестных слотов и не-llama типов).
// Так балансер не открывает ложные слоты и не сериализует реальные.
func ResolveEffectiveCapacity(modelSlots, runtimeMax int, capacityFromNode bool, staticMax int) int {
	if modelSlots > 0 {
		// R1100: modelSlots is the worker's fact (sum of parallel/max_slots).
		// Operator/static numbers are fallbacks for the unknown-slots case only.
		return modelSlots
	}
	if capacityFromNode && staticMax > 0 {
		return staticMax
	}
	if runtimeMax > 0 {
		return runtimeMax
	}
	return staticMax
}

// OllamaDesiredConfig — желаемая конфигурация Ollama, передаваемая агенту через heartbeat
type OllamaDesiredConfig struct {
	NumGPULayers    int    `json:"numGpuLayers"`    // Количество слоёв на GPU (-1 = не менять)
	ContextLength   int    `json:"contextLength"`   // Размер контекста (-1 = не менять)
	NumParallel     int    `json:"numParallel"`     // Параллельных запросов (-1 = не менять)
	NumThreads      int    `json:"numThreads"`      // Потоков CPU (-1 = не менять)
	BatchSize       int    `json:"batchSize"`       // Размер батча (-1 = не менять)
	MaxLoadedModels int    `json:"maxLoadedModels"` // Макс. загруженных моделей (-1 = не менять)
	FlashAttention  *bool  `json:"flashAttention"`  // Flash Attention (nil = не менять)
	KVCacheQuant    string `json:"kvCacheQuant"`    // Квантование KV cache ("" = не менять)
	Source          string `json:"source"`          // Источник: balancer
}

// HealthCheckResult - результат проверки здоровья
type HealthCheckResult struct {
	BackendID string        `json:"backendId"`
	Healthy   bool          `json:"healthy"`
	Latency   time.Duration `json:"latency"`
	Error     string        `json:"error,omitempty"`
	Timestamp time.Time     `json:"timestamp"`
}
