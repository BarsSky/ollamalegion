package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"ollama-loadbalancer/internal/api"
	"ollama-loadbalancer/internal/balancer"
	"ollama-loadbalancer/internal/config"
	"ollama-loadbalancer/internal/contextopt"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/internal/reference"
	"ollama-loadbalancer/internal/rpccoordinator"
	"ollama-loadbalancer/internal/runtimeoverrides"
	"ollama-loadbalancer/internal/settings"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/numutil"
	"ollama-loadbalancer/pkg/version"
)

var (
	configPath = flag.String("config", "config/config.json", "Path to configuration file")
	port       = flag.Int("port", 0, "Override config port")
	apiPort    = flag.Int("api-port", 0, "Override config API port")
	logLevel   = flag.String("log-level", "", "Override config log level")
	logLang    = flag.String("log-lang", "", "Override log/error language (ru|en|auto)")
)

func main() {
	// R486 (2026-11-10): доказательство идентичности — ПЕРВЫМ делом.
	// Проверка не зависит ни от конфига, ни от GPU: если бинарь не совпадает
	// с запечённым /app/identity.json, контейнер не должен принимать запросы
	// вообще (живой случай: образ был собран с коммитом предыдущего релиза).
	version.MustVerifyR486("balancer")

	flag.Parse()

	// Round 40 (2026-08-18): Loud config-fail via config.LoadOrFail().
	// Раньше: при ЛЮБОЙ ошибке Load() silently падали в LoadFromEnv() —
	// это маскировало баги вроде auth.tokens schema mismatch (balancer
	// "стартовал" с 0 профилями, 0 бэкендами → Cline UND_ERR_SOCKET).
	// Теперь:
	//   - file not found → log WARN, fallback на env (если LB_ALLOW_ENV_FALLBACK=true)
	//   - file exists but parse error → FATAL exit (без silent fallback)
	// R234 (2026-10-24): язык логов и ошибок. Приоритет:
	//   flag -log-lang > env (OLLAMALEGION_LOG_LANG / LB_LOG_LANG)
	//   > config.logging.language > LANG/LC_ALL > ru
	//
	// Решаем ДО первой лог-строки: сообщение о фатальной ошибке конфига тоже
	// должно быть на выбранном языке. Конфиг читается ниже, поэтому его
	// значение применяется отдельным шагом (applyConfigLogLanguage).
	langFromFlagOrEnv, langSource := resolveStartupLanguage(*logLang)
	i18n.Set(langFromFlagOrEnv)

	cfg, err := config.LoadOrFail(*configPath)
	if err != nil {
		// CONFIG_INVALID: file exists but unparseable — fail loud.
		// CONFIG_REQUIRED: file not found AND LB_ALLOW_ENV_FALLBACK=false — fail loud.
		// CONFIG_BOTH_FAILED: both file and env failed — fail loud.
		log.Fatalf("%s", i18n.T("balancer.config.fatal", err))
	}

	conf := cfg.Get()

	// Если ни flag, ни env язык не задали — берём logging.language из конфига,
	// а при пустом значении — локаль. Это позволяет менять язык в config.json
	// (и через WebUI, который пишет туда же) без правки env контейнера.
	if langSource == "" {
		langFromFlagOrEnv, langSource = applyConfigLogLanguage(conf.Logging.Language)
		i18n.Set(langFromFlagOrEnv)
	}
	// Строка в лог: без неё оператор не видит, какой язык реально действует и
	// откуда он взят (env/config/locale) — а именно это первым спрашивают,
	// когда «переключил, а логи не поменялись».
	i18n.SetSource(langSource)
	log.Printf("%s", i18n.T("i18n.start.applied", i18n.Get(), langSource))

	// Применение переопределений из командной строки
	if *port > 0 {
		conf.LoadBalancer.Port = *port
	}
	if *apiPort > 0 {
		conf.LoadBalancer.APIPort = *apiPort
	}
	if *logLevel != "" {
		conf.Logging.Level = *logLevel
	}

	// ==== Environment переменные (приоритет: flag > env > config) ====
	// LOG_LEVEL — переопределение уровня логгирования.
	// Позволяет включить debug через docker-compose environment без правки config.json.
	if envLevel := os.Getenv("LOG_LEVEL"); envLevel != "" && *logLevel == "" {
		conf.Logging.Level = envLevel
		log.Print(i18n.T("balancer.env.log_level", envLevel))
	}

	// Round 52 (2026-08-24): LB_API_TOKEN env override.
	//
	// User-reported bug: config.bundled.json has "auth.tokens": ["bundled-default"]
	// hardcoded (no env hint in the file). cppworker, agent и webui читают свои
	// токены из .env.bundled-with-agent (через CPPWORKER_API_TOKEN / API_TOKEN /
	// BALANCER_TOKEN) — поэтому при свежем деплое с одним и тем же .env файлом
	// WebUI/agent шлют правильный X-API-Token, но балансер ОТКЛОНЯЕТ запрос
	// (auth.tokens = ["bundled-default"], а не из env → 401 Unauthorized).
	//
	// Симптом: при одинаковом .env.bundled-with-agent у всех сервисов
	// кроме балансера — "valid token not accepted" на /api/v1/backends.
	//
	// Fix: env var LB_API_TOKEN (или совместимый LB_AUTH_TOKENS через запятую
	// для нескольких) ПОЛНОСТЬЮ ЗАМЕНЯЕТ conf.Auth.Tokens. Если env var
	// пустая, остаётся config.json (обратная совместимость с pre-R52).
	//
	// Также включаем auth.Enabled=true если env задан и config.json был
	// выключен — иначе фикс не сработает.
	applyEnvAuthTokens(&conf.Auth)

	// Инициализация structured logger (после всех переопределений)
	logger.Init(conf.Logging.Level)
	defer logger.Sync()

	// R83 (2026-09-28): громкое предупреждение, если токен из config.json
	// фактически не действует (переопределён LB_API_TOKEN). Без него оператор
	// правит файл, перезапускает балансер и продолжает получать 401.
	// Вызывается ПОСЛЕ logger.Init — до инициализации предупреждение уходит в
	// никуда (это и было первой версией дефекта: предупреждение «не появлялось»).
	warnIfConfigTokensShadowed(&conf.Auth)

	// F.2 (Session F) — инициализация log-broker для live tail через WebSocket /ws/logs.
	// Брокер хранит ring buffer из 100 последних записей; Subscribe() из
	// internal/api/handlers_logs_ws.go получает копию буфера + live channel.
	// logger.Publish(...) в любом месте кода теперь рассылает запись всем WS-клиентам.
	// R390 (2026-11-02): буфер увеличен со 100: экспорт «пришлите логи» с
	// сотней записей бесполезен (100 строк - это несколько секунд работы
	// стенда). Размер настраивается LB_LOG_BUFFER_ENTRIES, дефолт 5000 (R715).
	//
	// R715 (D3, 2026-11-24): брокер СХЛОПЫВАЕТ ПОВТОРЫ. Живой архив: 1565 из
	// 2000 записей — одно и то же WARN дискового гейта, окно 13 минут. Повтор с
	// тем же ключом больше не занимает место в буфере (у записи растёт
	// repeated и last_time), поэтому окно считается РАЗНЫМИ событиями, а не
	// строками. Историческое поведение осталось у NewLogBroker (тесты и
	// «сырой» лив-тейл не меняются).
	logBroker := logger.NewAggregatingLogBroker(logBufferEntriesR390())
	// R1097: keep the last session's log tail on the persistent data volume and
	// seed it into the fresh broker so /ws/logs and /api/v1/logs/export (the
	// WebUI "Скачать логи сервера") still expose the previous session after a
	// container recreate/restart. A broken/unwritable journal must not stop the
	// balancer; history is an observability fallback.
	logHistoryDir := logHistoryDirR1097(conf.LoadBalancer.StatePath)
	logJournal, logJournalErr := logger.OpenLogJournal(logHistoryDir, logger.DefaultLogJournalMaxBytes)
	restoredLogEntries := 0
	if logJournalErr == nil && logJournal != nil {
		logBroker.AttachJournal(logJournal)
		if previous := logJournal.PreviousEntries(logBufferEntriesR390()); len(previous) > 0 {
			logBroker.RestoreHistory(previous)
			restoredLogEntries = len(previous)
		}
	}
	logger.SetBroker(logBroker)
	defer logBroker.Stop()
	if logJournalErr != nil {
		logger.Get().Warnw("R1097: persistent log history disabled", "dir", logHistoryDir, "error", logJournalErr)
	} else if restoredLogEntries > 0 {
		logger.Get().Infow("R1097: previous-session logs restored", "entries", restoredLogEntries, "dir", logHistoryDir)
	}

	// R493 (долг 12n, решение владельца — удалить): LB_ALGORITHM больше ничего
	// не настраивает. Вместо тихого игнорирования говорим об этом один раз: иначе
	// оператор продолжит считать переменную действующей и искать «почему не
	// переключается».
	if algo := os.Getenv("LB_ALGORITHM"); algo != "" {
		logger.Get().Warnw("LB_ALGORITHM is removed and has no effect: the selector is single (unified-multistage)",
			"value", algo,
			"effective_selection", "unified-multistage",
			"hint", "удалите переменную из deployments/.env; поле algorithm убрано из API и WebUI")
	}
	if os.Getenv("LB_MODEL_AFFINITY") != "" {
		conf.Balancing.ModelAffinity = os.Getenv("LB_MODEL_AFFINITY") == "true"
	}
	if os.Getenv("LB_SESSION_STICKINESS") != "" {
		conf.Balancing.SessionStickiness = os.Getenv("LB_SESSION_STICKINESS") == "true"
	}

	// Проверка и настройка TLS
	if conf.TLS.Enabled {
		fmt.Printf("[TLS]    TLS is enabled (AutoCert: %v)\n", conf.TLS.AutoCert)

		// Проверка/генерация сертификатов
		if err := api.EnsureTLSCertificates(&conf.TLS); err != nil {
			log.Fatalf("Failed to setup TLS certificates: %v", err)
		}
	}

	fmt.Printf("╔═════════════════════════════════════════════════════════════╗\n")
	bannerRow("", "Ollama Load Balancer - Starting")
	fmt.Printf("╠═════════════════════════════════════════════════════════════╣\n")
	// R83 (2026-09-28): версия запущенного образа — первой строкой.
	// Без неё невозможно отличить «исправление не сработало» от «в контейнере
	// старый образ»: именно это на живом стенде заняло несколько итераций.
	bannerRow("Version", version.Get().String())
	bannerRow("Proxy Port", strconv.Itoa(conf.LoadBalancer.Port))
	bannerRow("API Port", strconv.Itoa(conf.LoadBalancer.APIPort))
	// R-Image (2026-09-27): OpenAI-поверхность (OpenAI-стиль + A1111 для
	// image-бэкендов). Отрицательное/нулевое значение = слушатель не поднимается.
	if conf.LoadBalancer.OpenAIPort > 0 {
		bannerRow("OpenAI Port", strconv.Itoa(conf.LoadBalancer.OpenAIPort))
	} else {
		bannerRow("OpenAI Port", "disabled")
	}
	if conf.TLS.Enabled {
		bannerRow("TLS Port", strconv.Itoa(conf.LoadBalancer.TLSPort))
	}
	// R493 (12n): «алгоритм» больше не настройка — показываем ФАКТ выбора.
	bannerRow("Selection", "unified-multistage (single pipeline)")
	bannerRow("Backends", strconv.Itoa(len(conf.Backends)))
	// R83 (2026-09-28): откуда взят токен авторизации. Оператор меняет токен в
	// config.json и не понимает, почему он «не работает»: при заданном
	// LB_API_TOKEN список токенов из файла ПОЛНОСТЬЮ заменяется, и правка файла
	// не даёт эффекта. Здесь это видно сразу, без чтения исходников.
	bannerRow("Auth tokens", authTokenSource(&conf.Auth))
	fmt.Printf("╚═════════════════════════════════════════════════════════════╝\n")

	// R84 (2026-10-03): переопределение политики сосуществования image-генерации
	// с текстом (balancing.image) из WebUI.
	//
	// ПОЧЕМУ ФАЙЛ, А НЕ config.json: в едином стенде /app/config смонтирован
	// read-only, и штатный configSaver туда писать не может, а env-переменных для
	// этих полей нет. Значения оператора живут в записываемом томе
	// (LB_IMAGE_RESOURCES_PATH, по умолчанию /app/data/image-resources.json) и
	// применяются здесь ДО создания прокси — гейт читает их на каждый запрос.
	imageResourcesStore := config.NewImageResourcesStore("")
	bundledImageResources := conf.Balancing.Image // эталон из config.json (для «Сбросить»)
	if config.ApplyImageResourcesOverride(conf, imageResourcesStore) {
		fmt.Printf("  image policy: override applied from %s (coexistence=%s)\n",
			imageResourcesStore.Path(), conf.Balancing.Image.EffectiveCoexistencePolicy())
	} else {
		fmt.Printf("  image policy: %s (coexistence=%s)\n",
			imageResourcesStore.Path(), conf.Balancing.Image.EffectiveCoexistencePolicy())
	}

	// R278 (2026-10-29): реестр «горячих» настроек.
	//
	// Инициализируется ДО прокси и хендлеров: геттеры в коде спрашивают реестр на
	// каждом запросе (см. internal/settings), а API `/api/v1/settings` — прямо
	// из обработчиков. Override-файл кладём рядом со state.json: тот же
	// writable-том, поэтому решения оператора переживают рестарт контейнера.
	// Пустой/битый файл не фатален — реестр продолжает работать на env/дефолтах.
	settingsPath := ""
	if conf.LoadBalancer.StatePath != "" {
		settingsPath = filepath.Join(filepath.Dir(conf.LoadBalancer.StatePath), settings.FileName)
	}
	settings.Init(settingsPath)

	// R914 C0: оптимизатор контекста — отдельный конфиг рядом со state.json.
	// Отсутствующий файл = mode=off; битый файл не фатален (стартуем на
	// дефолтах). Пока C0 только хранит/валидирует настройки и показывает
	// статус; изменение тела запроса появится в C1.
	contextoptPath := ""
	if conf.LoadBalancer.StatePath != "" {
		contextoptPath = filepath.Join(filepath.Dir(conf.LoadBalancer.StatePath), contextopt.FileName)
	}
	contextopt.Init(contextoptPath)

	// Создание прокси
	proxy := balancer.NewProxy(conf)

	// Создание контроллеров оптимизации балансировки
	prewarmCtrl := balancer.NewPrewarmController(proxy, conf.Balancing.Prewarm)
	modelInstanceCtrl := balancer.NewModelInstanceController(proxy, conf.Balancing.ModelInstances)

	// R502 / аудит X-1: планировщик выгрузки НЕ создаём здесь.
	//
	// БЫЛО: `NewProxy` создавал и запускал свой планировщик, а здесь создавался
	// ВТОРОЙ и подменял указатель (SetUnloadScheduler), после чего запускался ещё
	// раз. Первый объект продолжал крутить свой цикл, но его `lastUsed` больше
	// никто не обновлял (RecordModelUse идёт через указатель прокси) — то есть
	// жил лишний цикл, который «ничего не выгружает» и только путал диагностику:
	// в логе два «unloadScheduler», выгрузки — только у второго.
	// Теперь объект один: его создаёт прокси, а запускаем мы в фазе запуска
	// (как prewarmCtrl/modelInstanceCtrl), чтобы конструктор не плодил горутины.
	unloadScheduler := proxy.GetUnloadScheduler()

	// Создание health checker
	healthChecker := balancer.NewHealthChecker(
		proxy,
		time.Duration(conf.Balancing.HealthCheckInterval)*time.Second,
		3,
	)
	// Round 8 (2026-07-10): wire HealthChecker в Proxy чтобы markBackendConnectionFailed
	// мог помечать backend unhealthy при persistent connection failures.
	proxy.SetHealthChecker(healthChecker)

	// Создание API сервера
	apiServer := api.NewServer(proxy, conf, healthChecker)

	// Подключаем сохранение конфига на диск для авто-загрузки моделей (AutoPull)
	apiServer.SetConfigSaver(cfg.Save)

	// R84: хранилище политики image-ресурсов + эталон из config.json для сброса.
	apiServer.SetImageResourcesStore(imageResourcesStore, bundledImageResources)

	// Round 31 (2026-08-09): load model profiles из /app/data/profiles.json (writable).
	// config.json может быть read-only (bundled compose), поэтому профили persist'ятся
	// отдельно. На старте мержим с config.json (config wins при коллизиях).
	if loaded, err := proxy.LoadProfilesFromFile(); err != nil {
		log.Printf("Warning: failed to load profiles from disk: %v", err)
	} else if loaded > 0 {
		log.Printf("Loaded %d model profile(s) from /app/data/profiles.json", loaded)
	}
	// R910: владение копиями переживает рестарт. Файл лежит рядом со state.json;
	// существующие в памяти записи (если успели появиться) приоритетнее файла.
	if loaded, err := proxy.LoadModelOwnershipsFromFile(); err != nil {
		log.Printf("Warning: failed to load model owners from disk: %v", err)
	} else if loaded > 0 {
		log.Printf("Loaded %d model owner record(s) from model-owners.json", loaded)
	}

	// Справка-рекомендации и шаблоны параметров загрузки (страница WebUI
	// «Справка/рекомендации + шаблоны»).
	//
	// Отдельный файл model-reference.json в том же записываемом томе, что
	// profiles.json (config.json в bundled-развёртывании read-only). Путь:
	// LB_MODEL_REFERENCE_PATH, иначе рядом со state.json (LB_STATE_PATH).
	// Чтение — до первого HTTP-запроса; если файла нет, выполняется ОДНОКРАТНЫЙ
	// сид записями из docs/operations/model-tuning-reference.ru.md (существующий
	// файл сид не перезаписывает).
	// Контракт: docs/plans/archive/2026-11-17-reference-templates-design.md §2.
	referencePath := reference.ResolvePath(conf.LoadBalancer.StatePath)
	referenceStore := reference.NewStore(referencePath)
	referenceStore.Load()
	// R493f (2026-11-17): существующий файл, созданный ДО появления шаблонов,
	// получает недостающие наборы параметров. Сид при этом не перезапускается и
	// записи оператора не трогаются (правила — reference.EnsureSeedTemplates).
	// Живой факт: на стенде вкладка «Шаблоны» была пустой, применять было нечего.
	if added := referenceStore.EnsureSeedTemplates(); added > 0 {
		logger.Get().Infow("reference: seed-шаблоны добраны при старте",
			"path", referencePath, "added", added)
	}
	apiServer.SetReferenceStore(referenceStore)

	// Session 17 (2026-07-27): persistent runtime overrides для llamaCpp.
	// В bundled compose config.json монтируется :ro, поэтому WebUI-изменения
	// llamaCpp пишутся в sidecar-файл /app/data/runtime-overrides/llama-cpp.json
	// (writable named volume `balancer_data`). При старте Load+Apply восстанавливает
	// состояние; DELETE endpoint стирает override и возвращает in-memory к base.
	//
	// baseSnapshot — копия LlamaCpp ДО применения override, чтобы можно было
	// корректно сделать "Reset to bundled defaults" без перезапуска.
	//
	// dataDir берётся из /app/data (volume mount). На dev-окружениях без
	// volume (LB_DATA_DIR env override) store.IsEnabled() == false → оверрайды
	// отключены, но in-memory PUT продолжает работать (как до этой сессии).
	dataDir := os.Getenv("LB_DATA_DIR")
	if dataDir == "" {
		dataDir = "/app/data"
	}
	overridesStore := runtimeoverrides.New(dataDir)
	baseSnapshot := conf.LlamaCpp // копия значения (struct value, не pointer)
	if err := overridesStore.ApplyLlamaCppToConfig(conf); err != nil {
		log.Printf("Warning: failed to apply runtime overrides on startup: %v", err)
	}
	if overridesStore.IsEnabled() && overridesStore.HasLlamaCppOverride() {
		fmt.Println("[Runtime] llamaCpp override active (see /api/v1/cluster/llama-cpp/overrides)")
	}
	apiServer.SetOverridesStore(overridesStore, &baseSnapshot)

	// F.α (2026-06-28): session F — подключаем EventBus балансировщика к API
	// для SSE notifications endpoint /api/v1/events (F.α).
	if proxy.EventBus() != nil {
		apiServer.SetEventBus(proxy.EventBus())
	}

	// Phase 8 (2026-07-10): P.1 — rpc_coordinator production mode.
	// Если balancer в OperatingMode=rpc_coordinator И RPC coordinator
	// инициализирован (cfg.RpcCoordinator.Enabled=true) — создаём
	// RpcCoordinatorDispatcher и подключаем к proxy. Dispatcher'у нужно
	// знать coordinator + proxy reference (для fallback в ShouldRoute).
	//
	// Phase 8 Session 2: только non-streaming + 6 unit tests.
	// Phase 8 Session 3: streaming + circuit breaker integration + auth.
	//
	// Phase 8.5 scaffold в Proxy.ServeHTTP уже проверяет IsRpcCoordinatorMode
	// + rpcDispatcher != nil + IsRpcPath — при выполнении всех 3 условий
	// request маршрутизируется через dispatcher (вместо обычного прокси).
	if balancer.IsRpcCoordinatorMode(conf.Balancing.OperatingMode) {
		if coord := proxy.GetRpcCoordinator(); coord != nil {
			dispatcher := balancer.NewRpcCoordinatorDispatcher(coord, proxy)
			// Session 3.3: применяем circuit breaker config из RpcCoordinatorConfig
			// (defaults: failure_threshold=5, success_threshold=1, reset_timeout=30s).
			dispatcher.SetCircuitBreakerConfig(rpccoordinator.CircuitBreakerConfig{
				FailureThreshold: defaultIfZero(conf.Balancing.RpcCoordinator.CircuitBreaker.FailureThreshold, 5),
				SuccessThreshold: defaultIfZero(conf.Balancing.RpcCoordinator.CircuitBreaker.SuccessThreshold, 1),
				ResetTimeout:     time.Duration(defaultIfZero(conf.Balancing.RpcCoordinator.CircuitBreaker.ResetTimeoutMs, 30000)) * time.Millisecond,
			})
			// Session 3.4: wire auth если auth.Enabled.
			// AuthChecker interface в balancer реализуется *api.TokenAuthenticator
			// (см. internal/balancer/rpc_coordinator_dispatcher.go).
			if conf.Auth.Enabled {
				authChecker := api.NewTokenAuthenticator(
					conf.Auth.Tokens,
					conf.Auth.HeaderName,
					conf.Auth.Enabled,
				)
				dispatcher.SetAuthenticator(authChecker)
				logger.Get().Infow("rpc_coordinator_dispatcher: auth wired",
					"token_count", len(conf.Auth.Tokens),
					"header", conf.Auth.HeaderName)
			}
			proxy.SetRpcCoordinatorDispatcher(dispatcher)
			logger.Get().Infow("rpc_coordinator_dispatcher wired",
				"mode", conf.Balancing.OperatingMode,
				"coordinator_enabled", conf.Balancing.RpcCoordinator.Enabled,
				"embedded", conf.Balancing.RpcCoordinator.Embedded,
				"cb_failure_threshold", conf.Balancing.RpcCoordinator.CircuitBreaker.FailureThreshold,
				"cb_reset_timeout_ms", conf.Balancing.RpcCoordinator.CircuitBreaker.ResetTimeoutMs)
		} else {
			logger.Get().Warnw("rpc_coordinator mode is active but coordinator is nil — " +
				"check balancing.rpcCoordinator.enabled in config")
		}
	}

	// Phase 8 (2026-07-11): P.2 — virtual_router production mode.
	// Если balancer в OperatingMode=virtual_router → создаём VirtualRouter
	// поверх существующего VirtualModel Registry (создан в initRpcModules).
	// VirtualRouter перехватывает requests с model=virtual:xxx (на самом деле
	// любое имя, зарегистрированное в VirtualModels config) и выбирает
	// backend через Selector (round_robin / least_loaded / random).
	//
	// Phase 8 P.2 Step 4: wiring в Proxy.ServeHTTP через virtualRouter
	// interceptor (mode=virtual_router + IsVirtualPathRequest + MatchesVirtualRequest).
	//
	// Активация:
	//   1. balancing.operatingMode = "virtual_router"
	//   2. balancing.virtualModels.enabled = true
	//   3. В конфиге есть хотя бы одна VirtualModel в alias-on-pool mode
	//      (BackendPool + ModelName заданы).
	//
	// R74 (P1, placement policy): роутер создаётся и при
	// `virtualModels.enabled=true` без глобального virtual_router — иначе
	// политика не может включить pool для конкретной модели
	// (balancing.placement.models[].strategy=pool). Перехват по-прежнему
	// происходит только для моделей-алиасов из registry, а решение о pool
	// принимает placement-политика (см. Proxy.ServeHTTP).
	if balancer.IsVirtualRouterMode(conf.Balancing.OperatingMode) || conf.Balancing.VirtualModels.Enabled {
		vmRegistry := proxy.GetVirtualModelRegistry()
		if vmRegistry != nil {
			vmRegistry.SetEnabled(true)
			router := balancer.NewVirtualRouter(vmRegistry, proxy)
			// Phase 8 P.2 backlog (2026-07-11): wire auth (same pattern as P.1).
			if conf.Auth.Enabled {
				router.SetAuthenticator(api.NewTokenAuthenticator(
					conf.Auth.Tokens,
					conf.Auth.HeaderName,
					conf.Auth.Enabled,
				))
				logger.Get().Infow("virtual_router: auth wired",
					"token_count", len(conf.Auth.Tokens),
					"header", conf.Auth.HeaderName)
			}
			// Phase 8 Item 2 (2026-07-11): wire LoadProvider для least_loaded selector.
			// Без этого SetLoadProvider() selector с least_loaded использует
			// fallback=1 (эквивалент round-robin). Теперь: FreeSlots из
			// proxy.GetBackendFreeSlots() = MaxConcurrentReqs - ActiveReqs.
			router.SetLoadProvider(func(backendID string) (int, bool) {
				return proxy.GetBackendFreeSlots(backendID)
			})
			proxy.SetVirtualRouter(router)
			logger.Get().Infow("virtual_router wired",
				"mode", conf.Balancing.OperatingMode,
				"virtual_models", len(vmRegistry.List()),
				"load_provider", "MaxConcurrentReqs-ActiveReqs")
		} else {
			logger.Get().Warnw("virtual_router mode is active but VirtualModelRegistry is nil — " +
				"check balancing.virtualModels.enabled in config")
		}
	}

	// Запуск health checker
	healthChecker.Start()

	// Запуск контроллеров оптимизации
	prewarmCtrl.Start()
	modelInstanceCtrl.Start()

	// Запуск планировщика выгрузки.
	//
	// R502 / аудит X-1: объект один (создан прокси в NewProxy и получен через
	// GetUnloadScheduler выше); запускаем здесь, рядом с остальными контроллерами,
	// а не в конструкторе. Строка про «adaptive weight tuner» убрана: тюнер
	// удалён в R499, и печать обещала работу, которой нет.
	fmt.Println("[Unload] Starting unload scheduler...")
	unloadScheduler.Start()

	// Создание HTTP сервера для прокси
	mux := http.NewServeMux()
	mux.Handle("/", proxy)

	// Round 31 #6 sub-bug fix (2026-08-09): TCP keepalive на client connections.
	// Без keepalive: Go's net/http не сразу detect'ит client TCP close →
	// r.Context() отменяется только через ReadTimeout (30s) или TCP keepalive
	// (Windows default 2h). С keepalive 5s: cancel latency <6s.
	// Это критично для AbortWatcher — нужен быстрый r.Context().Done() trigger
	// чтобы cppworker AbortWatcher вызвал bridge.RequestAbort ASAP.
	proxyServer := &http.Server{
		Addr:        fmt.Sprintf("%s:%d", conf.LoadBalancer.Host, conf.LoadBalancer.Port),
		Handler:     mux,
		ConnContext: enableTCPKeepAlive,
		// Round 31 #6 sub-bug fix (2026-08-09): ReadTimeout 30s → 5s.
		// При FIN-only client close (без RST) Go's net/http detect'ит через
		// ReadTimeout. Default 30s → cancel latency до 30s.
		// 5s достаточно для chat completions body (< 1MB обычно) и даёт
		// быстрый cancel detection (< 5s). Long uploads (>5s) нужно
		// передавать через chunked transfer с явным keepalive.
		ReadTimeout: 30 * time.Second,
		// R65d (2026-09-16): REMOVED WriteTimeout. Pre-R65d было
		// `time.Duration(conf.Balancing.RequestTimeout+30) * time.Second`
		// что давало 630s (default RequestTimeout=600 + 30). На слабых
		// машинах (Qwen3-22B partial offload, 4-5 tok/s, 4096 tokens = 14 мин)
		// это ОБРЫВАЛО длинные стримы через 10.5 мин — пользователь не
		// получал полный ответ.
		//
		// Streaming response timeout управляется application-level через
		// proxyRequestLlamaCpp (per-model streamTimeout + R65c fallback
		// truncated chunk emission). Go HTTP server не должен иметь
		// свой WriteTimeout — он срабатывает ДО application-level и не
		// пишет done chunk, что приводит к TransferEncodingError в OpenWebUI.
		//
		// Если хочется explicit hard limit (например для защиты от buggy
		// upstream) — поставить conf.Balancing.RequestTimeout=0 (отключить
		// совсем) или очень большое значение (1 час = 3600s).
		// WriteTimeout: time.Duration(conf.Balancing.RequestTimeout+30) * time.Second,
		WriteTimeout: 0, // 0 = no timeout (R65d). Слабые машины должны успевать.
		IdleTimeout:  120 * time.Second,
	}
	logger.Get().Infow("balancer proxy HTTP server timeouts",
		"read_timeout_sec", proxyServer.ReadTimeout.Seconds(),
		"write_timeout_sec", proxyServer.WriteTimeout.Seconds(),
		"idle_timeout_sec", proxyServer.IdleTimeout.Seconds(),
		"balancing_request_timeout", conf.Balancing.RequestTimeout)

	// Создание API сервера
	//
	// R83/v67 (2026-10-02): WriteTimeout снят (был 60s). Через API-порт идут
	// операции с моделью — load / reload / apply-профиль, — которые на слабых
	// машинах длятся минуты (загрузка 15 ГБ GGUF с диска). 60-секундный кап
	// обрывал ОТВЕТ ровно тогда, когда работа ещё шла: оператор видел ошибку
	// «context canceled» и делал вывод «балансер не умеет грузить модель».
	// Ноль означает «ждать терминального состояния», а не «ждать вечно вслепую»:
	// хендлеры возвращают 202 + прогресс (handlers_cppworker_apply_async.go).
	// Чтобы вернуть кап — выставьте его осознанно в коде/конфиге; сейчас
	// поведение явно пишется в лог ниже.
	apiHTTPServer := &http.Server{
		Addr:         fmt.Sprintf("%s:%d", conf.LoadBalancer.Host, conf.LoadBalancer.APIPort),
		Handler:      apiServer,
		ConnContext:  enableTCPKeepAlive, // Тот же fix для API server
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 0,
		IdleTimeout:  120 * time.Second,
	}
	logger.Get().Infow("balancer API HTTP server timeouts",
		"read_timeout_sec", apiHTTPServer.ReadTimeout.Seconds(),
		"write_timeout_sec", apiHTTPServer.WriteTimeout.Seconds(),
		"idle_timeout_sec", apiHTTPServer.IdleTimeout.Seconds())

	// R-Image (2026-09-27): OpenAI-поверхность на отдельном порту (18079).
	//
	// Это НЕ второй балансер: обёртка openAISurface держит указатель на тот же
	// *Proxy, что и прокси-порт 18080, поэтому сессии, очередь, скоринг,
	// метрики и распределение нагрузки общие. Отличия поверхности:
	//   - строгий OpenAI-стиль: стриминг только по явному полю stream в теле;
	//   - A1111-прогон /sdapi/v1/* и /v1/images/* → image-бэкенды;
	//   - Ollama-нативные пути отвечают ошибкой со ссылкой на 18080.
	var openAIHTTPServer *http.Server
	var openAITLSServer *http.Server
	openAIEnabled := conf.LoadBalancer.OpenAIPort > 0
	if openAIEnabled {
		openAIHandler := balancer.NewOpenAISurface(proxy)
		openAIHTTPServer = &http.Server{
			Addr:         fmt.Sprintf("%s:%d", conf.LoadBalancer.Host, conf.LoadBalancer.OpenAIPort),
			Handler:      openAIHandler,
			ConnContext:  enableTCPKeepAlive,
			ReadTimeout:  30 * time.Second,
			WriteTimeout: 0, // генерация изображения/долгий стрим — без капа (см. R83/v67)
			IdleTimeout:  120 * time.Second,
		}
	}

	// HTTPS сервера (если TLS включен)
	var proxyTLSServer *http.Server
	var apiTLSServer *http.Server

	if conf.TLS.Enabled {
		// Загрузка TLS конфигурации
		tlsConfig, err := api.LoadTLSConfig(&conf.TLS)
		if err != nil {
			log.Fatalf("Failed to load TLS configuration: %v", err)
		}

		// HTTPS прокси сервер
		proxyTLSServer = &http.Server{
			Addr:        fmt.Sprintf("%s:%d", conf.LoadBalancer.Host, conf.LoadBalancer.TLSPort),
			Handler:     mux,
			TLSConfig:   tlsConfig,
			ReadTimeout: 30 * time.Second,
			// R83/v67 (2026-10-02): тот же дефект R65d, что уже исправлен для
			// HTTP-прокси выше, но оставшийся в TLS-ветке: WriteTimeout
			// (RequestTimeout+30 = 630s по умолчанию) обрывал долгий стрим,
			// причём ДО application-level логики и без done-чанка — клиент
			// получал TransferEncodingError вместо ответа.
			WriteTimeout: 0,
			IdleTimeout:  120 * time.Second,
		}

		// HTTPS API сервер
		apiTLSServer = &http.Server{
			Addr:         fmt.Sprintf("%s:%d", conf.LoadBalancer.Host, conf.LoadBalancer.TLSPort+1),
			Handler:      apiServer,
			TLSConfig:    tlsConfig,
			ReadTimeout:  30 * time.Second,
			WriteTimeout: 0, // R83/v67: см. комментарий у apiHTTPServer
			IdleTimeout:  120 * time.Second,
		}

		// R-Image (2026-09-27): HTTPS OpenAI-поверхность (порт TLSPort+2, чтобы
		// не конфликтовать с TLSPort и TLSPort+1, занятыми прокси и API).
		if openAIEnabled {
			openAITLSServer = &http.Server{
				Addr:         fmt.Sprintf("%s:%d", conf.LoadBalancer.Host, conf.LoadBalancer.TLSPort+2),
				Handler:      balancer.NewOpenAISurface(proxy),
				TLSConfig:    tlsConfig,
				ReadTimeout:  30 * time.Second,
				WriteTimeout: 0,
				IdleTimeout:  120 * time.Second,
			}
		}

		// Добавление middleware для редиректа HTTP -> HTTPS (опционально)
		// mux = api.HTTPSRedirectMiddleware(mux)
	}

	// Каналы для graceful shutdown
	proxyErr := make(chan error, 1)
	apiErr := make(chan error, 1)
	proxyTLSErr := make(chan error, 1)
	apiTLSErr := make(chan error, 1)
	// R-Image: каналы OpenAI-поверхности (используются, только если включена).
	openAIErr := make(chan error, 1)
	openAITLSErr := make(chan error, 1)

	// Запуск серверов
	go func() {
		fmt.Printf("\n[Proxy]  Listening on %s:%d\n", conf.LoadBalancer.Host, conf.LoadBalancer.Port)
		proxyErr <- proxyServer.ListenAndServe()
	}()

	go func() {
		fmt.Printf("[API]    Listening on %s:%d\n", conf.LoadBalancer.Host, conf.LoadBalancer.APIPort)
		apiErr <- apiHTTPServer.ListenAndServe()
	}()

	if openAIEnabled {
		go func() {
			fmt.Printf("[OpenAI] Listening on %s:%d (OpenAI style + A1111 for image backends)\n",
				conf.LoadBalancer.Host, conf.LoadBalancer.OpenAIPort)
			openAIErr <- openAIHTTPServer.ListenAndServe()
		}()
	}

	// Запуск HTTPS серверов если TLS включен
	if conf.TLS.Enabled {
		go func() {
			certFile := conf.TLS.CertFile
			keyFile := conf.TLS.KeyFile
			fmt.Printf("[Proxy]  HTTPS Listening on %s:%d (cert: %s)\n", conf.LoadBalancer.Host, conf.LoadBalancer.TLSPort, certFile)
			proxyTLSErr <- proxyTLSServer.ListenAndServeTLS(certFile, keyFile)
		}()

		go func() {
			certFile := conf.TLS.CertFile
			keyFile := conf.TLS.KeyFile
			fmt.Printf("[API]    HTTPS Listening on %s:%d\n", conf.LoadBalancer.Host, conf.LoadBalancer.TLSPort+1)
			apiTLSErr <- apiTLSServer.ListenAndServeTLS(certFile, keyFile)
		}()

		if openAITLSServer != nil {
			go func() {
				certFile := conf.TLS.CertFile
				keyFile := conf.TLS.KeyFile
				fmt.Printf("[OpenAI] HTTPS Listening on %s:%d\n", conf.LoadBalancer.Host, conf.LoadBalancer.TLSPort+2)
				openAITLSErr <- openAITLSServer.ListenAndServeTLS(certFile, keyFile)
			}()
		}
	}

	// R774 (2026-11-26): автоматический обдув GPU/сервера. Включается ТОЛЬКО
	// при LB_THERMAL_AUTO=on: это вмешательство в железо, и «включилось само
	// после обновления образа» недопустимо. Профиль, каналы и применение —
	// internal/balancer/thermal_runner.go; здесь только запуск и остановка.
	thermalCtx, stopThermal := context.WithCancel(context.Background())
	defer stopThermal()
	if thermalLoop := proxy.StartThermalLoopR774(thermalCtx); thermalLoop != nil {
		fmt.Printf("[Thermal] automatic fan loop enabled\n")
	}

	// Ожидание сигнала завершения
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	// Ожидание ошибки от любого сервера или сигнала завершения
	select {
	case err := <-proxyErr:
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("Proxy server failed: %v", err)
		}
	case err := <-apiErr:
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("API server failed: %v", err)
		}
	case err := <-proxyTLSErr:
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("Proxy TLS server failed: %v", err)
		}
	case err := <-apiTLSErr:
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("API TLS server failed: %v", err)
		}
	case err := <-openAIErr:
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("OpenAI surface server failed: %v", err)
		}
	case err := <-openAITLSErr:
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("OpenAI surface TLS server failed: %v", err)
		}
	case sig := <-quit:
		fmt.Printf("\nReceived signal %v, shutting down gracefully...\n", sig)
	}

	// Graceful shutdown sequence (R52.5, 2026-08-24: расширен per-component Stop):
	//  1. Proxy.Shutdown — запрет новых запросов, завершение активных SSE,
	//     остановка background controllers (R52.5: replication, nctxReload, EventBus),
	//     сохранение state.
	//  2. HTTP-серверы (Shutdown с таймаутом для активных keep-alive соединений).
	//  3. PrewarmController.Stop (R52.5 NEW — main.go-launched, не в proxy).
	//  4. HealthChecker.Stop (R52.5 NEW — main.go-launched, не в proxy).
	//  5. ModelInstanceController.Stop (R52.5 NEW — main.go-launched, не в proxy).
	//
	// HTTP servers идут ПОСЛЕ proxy.Shutdown чтобы отдать финальные SSE-события
	// (done:true) до закрытия keep-alive соединений. Prewarm/Health/ModelInstance
	// идут последними — они зависят от proxy state который уже заморожен.

	// R217 (2026-10-21): сколько ждать активные стримы при остановке.
	//
	// Было жёстко 30 с. На стенде рестарт балансера рвал активный ответ клиенту:
	// учёт стримов не включал /v1 (см. proxy_request_hijack.go / proxy_request.go),
	// а даже с учётом 30 с мало для генерации на 27B (живой замер: 40-120 с на
	// ответ). Теперь значение настраивается, а Docker stop_grace_period обязан
	// быть больше него — иначе контейнер получит SIGKILL раньше, чем дренаж
	// закончится (см. deployments/docker-compose.stack.yml).
	drainSec := 60
	if raw := strings.TrimSpace(os.Getenv("LB_SHUTDOWN_DRAIN_SEC")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v >= 0 {
			drainSec = v
		}
	}
	if drainSec > 600 {
		drainSec = 600
	}
	fmt.Printf("[Shutdown] drain budget: %ds (LB_SHUTDOWN_DRAIN_SEC)\n", drainSec)
	logger.Get().Infow("shutdown drain budget", "drain_sec", drainSec,
		"env", "LB_SHUTDOWN_DRAIN_SEC")

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Duration(drainSec)*time.Second)
	defer shutdownCancel()

	fmt.Println("[Shutdown] Stopping proxy (waiting for active streams)...")
	if err := proxy.Shutdown(shutdownCtx); err != nil {
		log.Printf("[Shutdown] Proxy shutdown error: %v", err)
	}

	fmt.Println("[Shutdown] Stopping HTTP servers...")
	if err := proxyServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("[Shutdown] Proxy server shutdown error: %v", err)
	}
	if err := apiHTTPServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("[Shutdown] API server shutdown error: %v", err)
	}
	if openAIHTTPServer != nil {
		if err := openAIHTTPServer.Shutdown(shutdownCtx); err != nil {
			log.Printf("[Shutdown] OpenAI surface shutdown error: %v", err)
		}
	}
	if proxyTLSServer != nil {
		if err := proxyTLSServer.Shutdown(shutdownCtx); err != nil {
			log.Printf("[Shutdown] Proxy TLS server shutdown error: %v", err)
		}
	}
	if apiTLSServer != nil {
		if err := apiTLSServer.Shutdown(shutdownCtx); err != nil {
			log.Printf("[Shutdown] API TLS server shutdown error: %v", err)
		}
	}
	if openAITLSServer != nil {
		if err := openAITLSServer.Shutdown(shutdownCtx); err != nil {
			log.Printf("[Shutdown] OpenAI surface TLS shutdown error: %v", err)
		}
	}

	// R52.5 (2026-08-24): main.go-launched controllers, не покрытые proxy.Shutdown.
	// Раньше эти горутины висели после exit → goroutine-leak, 50s watchdog kill в тестах.
	if prewarmCtrl != nil {
		fmt.Println("[Shutdown] Stopping prewarm controller...")
		prewarmCtrl.Stop()
	}
	if healthChecker != nil {
		fmt.Println("[Shutdown] Stopping health checker...")
		healthChecker.Stop()
	}
	if modelInstanceCtrl != nil {
		fmt.Println("[Shutdown] Stopping model instance controller...")
		modelInstanceCtrl.Stop()
	}
	fmt.Println("[Shutdown] Completed. Goodbye!")
}

// bannerRow — R83 (2026-09-28): строка стартовой шапки с гарантированной
// шириной.
//
// Раньше строки печатались литералами с %-46s, и любое новое поле (или
// многобайтовый символ в значении, например «ЗАМЕНЯЕТ») сдвигало правую рамку.
// Здесь внутренняя часть ВСЕГДА ровно 61 руна, поэтому рамка сходится
// независимо от длины значения; слишком длинное значение обрезается.
func bannerRow(label, value string) {
	const inner = 61
	// Заголовок шапки — строка без поля: печатается по центру, но рамка та же.
	if label == "" {
		text := value
		if runes := []rune(text); len(runes) > inner-8 {
			text = string(runes[:inner-9]) + "…"
		}
		left := (inner - len([]rune(text))) / 2
		right := inner - len([]rune(text)) - left
		fmt.Printf("║%s%s%s║\n", strings.Repeat(" ", left), text, strings.Repeat(" ", right))
		return
	}
	text := label + ":"
	for len([]rune(text)) < 14 {
		text += " "
	}
	text += " " + value
	if runes := []rune(text); len(runes) > inner {
		text = string(runes[:inner-1]) + "…"
	}
	pad := inner - len([]rune(text))
	fmt.Printf("║%s%s║\n", text, strings.Repeat(" ", pad))
}

// defaultIfZero — возвращает def если v == 0, иначе v. Helper для
// optional config значений с defaults.
// R507 (шаг R7): единственная реализация — pkg/numutil (int-вариант: только ноль).
var defaultIfZero = numutil.DefaultIfZeroInt

// enableTCPKeepAlive — ConnContext hook для http.Server (Round 31 #6 sub-bug fix).
//
// Включает TCP keepalive на client connection с интервалом 5s.
// Без keepalive: Go's net/http не сразу detect'ит client TCP close
// (Windows default TCP_KEEPALIVE = 2h, Linux 7200s), r.Context() отменяется
// только через ReadTimeout (30s) или TCP keepalive. Cancel latency = 15-30s.
//
// С keepalive 5s: TCP keepalive probe отправляется каждые 5s, client TCP close
// detect'нется за 1 probe → cancel latency <6s.
//
// KNOWN ISSUE: на Windows Go's net/http **не** detect'ит FIN-only client close
// (без RST) после request body read. ReadTimeout=30s контролирует только read
// на body, не periodic read на conn. Текущий fix (TCP keepalive 5s) даёт
// cancel latency 27-30s на Windows (kernel `KeepAliveTime` registry override
// 7200s не даёт Go override это). Real fix требует hijack connection + select
// (см. https://github.com/golang/go/issues/29482).
//
// Cancel latency (на Windows default kernel settings):
//   - без keepalive: до 30s (ReadTimeout)
//   - с keepalive 5s: ~27-30s (Go's net/http не polls connection после body read)
//   - ideal (hijack + select): <100ms
//
// Это критично для AbortWatcher в cppworker — нужен быстрый r.Context().Done()
// trigger, чтобы балансер закрыл upstream connection и AbortWatcher вызвал
// bridge.RequestAbort ASAP.
func enableTCPKeepAlive(ctx context.Context, c net.Conn) context.Context {
	if tcp, ok := c.(*net.TCPConn); ok {
		// Игнорируем ошибки — SetKeepAlive может fail на некоторых платформах
		// (например на Unix сокетах), это не critical.
		_ = tcp.SetKeepAlive(true)
		_ = tcp.SetKeepAlivePeriod(5 * time.Second)
	}
	return ctx
}

// resolveStartupLanguage — R234: язык из flag или env до чтения конфига.
// Возвращает язык и источник ("flag", имя env-переменной) либо пустой источник,
// если ни flag, ни env ничего не задали (тогда решает конфиг/локаль).
func resolveStartupLanguage(flagValue string) (i18n.Lang, string) {
	if v := strings.TrimSpace(flagValue); v != "" {
		if lang, auto, ok := i18n.Parse(v); ok {
			if auto {
				return i18n.FromLocale(), "flag"
			}
			return lang, "flag"
		}
		log.Printf("%s", i18n.T("config.log_language.invalid", v, i18n.Get()))
	}
	if lang, _, src := i18n.FromEnv("OLLAMALEGION_LOG_LANG", "LB_LOG_LANG"); src != "" {
		return lang, src
	}
	return "", ""
}

// applyConfigLogLanguage — R234: язык из config.logging.language, иначе локаль.
// Пустое значение в конфиге означает "ru" (поведение до R234), но если локаль
// явно английская — уважаем её: оператор уже сказал, какой язык ему нужен.
func applyConfigLogLanguage(configValue string) (i18n.Lang, string) {
	v := strings.TrimSpace(configValue)
	if v == "" {
		return i18n.FromLocale(), "locale"
	}
	lang, auto, ok := i18n.Parse(v)
	if !ok {
		log.Printf("%s", i18n.T("config.log_language.invalid", v, i18n.Get()))
		return i18n.FromLocale(), "locale"
	}
	if auto {
		return i18n.FromLocale(), "locale"
	}
	return lang, "config"
}
