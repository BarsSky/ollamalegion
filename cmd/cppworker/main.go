// CppBackend Worker — HTTP сервер для llama.cpp GGUF моделей
//
// Предоставляет REST API для загрузки/выгрузки GGUF моделей,
// инференса (синхронного и стриминг), управления multi-GPU,
// совместимый с API форматом Ollama.
//
// Usage:
//
//	cppworker --port 18091 --models-dir ./models
//	cppworker --port 18091 --gpu-layers -1 --flash-attn
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"ollama-loadbalancer/internal/agent"
	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
	"ollama-loadbalancer/pkg/version"

	"go.uber.org/zap"
)

// ============================================================
// Флаги командной строки
// ============================================================

var (
	startupTime = time.Now() // ???????????? ??? /api/diagnostics uptime.
	port        = flag.Int("port", 18092, "HTTP server port (default 18092; 18091 is legacy)")
	modelsDir   = flag.String("models-dir", "./models", "Directory with GGUF model files")
	// DefaultCtxSize = 32768 (а не 8192): 8192 — минимум для OpenWebUI с tools,
	// но для production-использования с длинными сессиями этого недостаточно.
	// 32768 покрывает system + history ~7000 токенов + user message + ответ ~25000.
	// Реальное значение определяется config/cppworker-defaults.json (single source of truth);
	// этот flag default используется только при --ctx-size без env и без JSON.
	ctxSize              = flag.Int("ctx-size", 32768, "Default context size")
	batchSize            = flag.Int("batch-size", 512, "Default batch size")
	gpuLayers            = flag.Int("gpu-layers", -1, "GPU layers (-1=all, 0=CPU)")
	flashAttn            = flag.Int("flash-attn", -1, "Flash Attention type: -1=auto, 0=disabled, 1=enabled")
	numa                 = flag.Bool("numa", false, "Enable NUMA optimization")
	noMmap               = flag.Bool("no-mmap", false, "Disable mmap")
	ramFallbackNCtx      = flag.Bool("ram-fallback-n-ctx", false, "Auto-reload model with requested n_ctx using RAM when VRAM is insufficient")
	ramFallbackGpuLayers = flag.Int("ram-fallback-gpu-layers", -1, "GPU layers to use during RAM fallback (-1=keep current, 0=CPU-only, -2=AUTO via auto-offload)")
	ramFallbackMaxNCtx   = flag.Int("ram-fallback-max-n-ctx", 32768, "Max n_ctx allowed for RAM fallback")
	// ramFallbackAllowTools — с 2026-06-23 разрешаем reload при tools,
	// чтобы balancer (preflight) мог динамически увеличивать n_ctx под длинный
	// prompt от Cline/OpenWebUI. Старое поведение (reload off при tools) можно
	// вернуть через --ram-fallback-allow-tools=false или CPPWORKER_RAM_FALLBACK_ALLOW_TOOLS=false.
	ramFallbackAllowTools = flag.Bool("ram-fallback-allow-tools", true, "Allow RAM-fallback reload for tools-requests (works with balancer preflight to dynamically resize n_ctx). Default true.")
	// Round 37 (2026-08-18): -feasible / -autoLoad flags for auto-adapt n_ctx.
	// Production bug: profile 32768 + GGUF 262144 → balancer 413 без объяснения.
	// -feasible: print feasible n_ctx для модели и exit (no load, no HTTP server).
	// -autoLoad: auto-detect best n_ctx, load model, exit (calls /api/models/load).
	feasibleModel = flag.String("feasible", "", "Print feasible n_ctx for model and exit (Round 37: use BEFORE -load to validate profile vs hardware). Implies -no-server.")
	autoLoadModel = flag.String("auto-load", "", "Auto-detect best n_ctx via ComputeFeasible and load model. Implies -no-server.")
	// autoOffload — авто-расчёт числа GPU-слоёв на основе размера .gguf файла
	// и доступной VRAM. Используется при ram-fallback-gpu-layers=-2 ИЛИ при
	// handleLoadModel/handleCppWorkerUpdateConfig, если модель не влезает.
	autoOffload = flag.Bool("auto-offload", false, "Auto-calculate gpu_layers based on model size and available VRAM (solves OOM for 19GB+ models on 24GB GPU)")
	// autoTuneNCtx — AutoTuneNCtx: автоподбор n_ctx и gpu_layers при reload.
	// При включении cppworker при RAM-fallback reload пытается выбрать
	// максимальный n_ctx, который помещается в VRAM (с учётом partial offload
	// через mmap в RAM). Если requested_n_ctx не влезает даже при cpu-only
	// offload (gpu_layers=0) — уменьшает n_ctx до максимально возможного.
	// Решает: «Cline прислал 53K prompt, требуется n_ctx=53K, VRAM=8GB» →
	// cppworker перезагружает модель с gpu_layers=0 (через mmap в RAM) и
	// n_ctx=максимально возможный (например 32K), чтобы inference прошёл
	// без кода 3 «prompt too long».
	autoTuneNCtx  = flag.Bool("auto-tune-nctx", false, "Auto-tune n_ctx + gpu_layers on RAM-fallback reload based on available VRAM/RAM (solves 'prompt too long' when VRAM is insufficient)")
	allowedOrigin = flag.String("cors-origin", "*", "CORS allowed origin")
	envFile       = flag.String("env", "", "Path to .env configuration file (optional)")
	preloadModels = flag.Bool("preload-models", false, "Preload all .gguf models at startup (disabled by default ? use with care, may exhaust VRAM)")
	writeTimeout  = flag.Duration("write-timeout", 0, "HTTP WriteTimeout для потокового инференса. 0 = без таймаута (по умолчанию, R83/v67): раньше 30 минут обрывали долгую генерацию ровно посередине ответа")
	readTimeout   = flag.Duration("read-timeout", 0, "HTTP ReadTimeout (приём запроса). 0 = без таймаута (по умолчанию, R83/v67): обрыв медленного клиента — не наша задача; IdleTimeout отдельно закрывает простаивающие соединения")
	healthCheck   = flag.Bool("healthcheck", false, "Run a one-shot health probe against /health and exit")
	verbose       = flag.Bool("verbose", false, "Enable verbose (debug) logging")
)

// ============================================================
// Sentinels
// ============================================================

// errModelIsLoading возвращается ensureModelLoaded, когда модель ещё
// загружается (другая горутина вызвала LoadModelWithOpts). Хендлеры
// перехватывают её и отвечают 503 Service Unavailable с JSON
// {"error":"model is loading", "loading":true, "elapsedMs": N, "retryAfterMs": 3000}.
// Клиент (Ollama/OpenWebUI/наш WebUI) интерпретирует это как «подожди и повтори»
// и не разрывает соединение.
var errModelIsLoading = fmt.Errorf("model is loading")

// ============================================================
// Global state
// ============================================================

// balancerReg — глобальная ссылка на auto-registration, чтобы хендлеры
// (handleLoadModel, ensureModelLoaded) могли уведомлять балансировщик
// о событиях загрузки/выгрузки моделей. nil, если auto-registration
// отключён (CPPWORKER_BALANCER_URL не задан).
var balancerReg *balancerRegistration

// profileSyncer — pull-based per-model profile sync from balancer (Round 26, 2026-08-06).
// Самостоятельный модуль: не зависит от balancerReg (registration может быть отключена
// через CPPWORKER_REGISTER_DISABLE, а sync профилей всё равно нужен).
// nil, если balancer URL не задан или sync отключён.
var profileSyncer *profileSyncerT
var feasibleSync *feasibleSyncT

var backend *cppbackend.Backend
var uptimeStart = time.Now()

// rpcServerChild — R123 (2026-10-16, пункт 2): узел раскладки (llama.cpp
// rpc-server) ДОЧЕРНИМ процессом cppworker. nil, если супервизор не создан.
//
// Пакетная переменная — по той же причине, что backend/balancerReg: до неё
// дотягивается runtime-конфиг (/api/v1/cppworker/config), которым оператор
// включает и выключает узел из WebUI без пересоздания контейнера.
var rpcServerChild *cppbackend.RPCServerChild

// packageLogger — единая точка доступа к zap-логгеру для goroutine'ов,
// которые не получают *zap.SugaredLogger параметром. Используется в
// balancerRegistration.notifyModelLoaded (fire-and-forget callback).
// Возвращает SugaredLogger (sugar), API совместим с logger.Get().
func packageLogger() *zap.SugaredLogger {
	return logger.Get()
}

// ============================================================
// Main
// ============================================================

// R525 (2026-11-19, R3 читаемости): main() разобран по этапам.
// ПОВЕДЕНИЕ НЕ МЕНЯЛОСЬ: блоки перенесены дословно, только в функции;
// порядок вызовов в main() — прежний порядок строк.
func main() {
	version.MustVerifyR486("cppworker")
	flag.Parse()
	i18n.BootstrapFromEnv("CPPWORKER")
	signal.Ignore(syscall.SIGPIPE)
	if *healthCheck {
		runHealthCheck()
		return
	}
	log := initWorkerLogging()
	cfg := loadWorkerConfig(log)
	rpcDecision, appliedOverrides := applyStartupLayoutConfigR370(&cfg, os.Getenv)
	logStartupLayoutDecision(log, cfg, rpcDecision, appliedOverrides)
	applyEnvOverrides(&cfg, log)
	initWorkerBackend(cfg, log)

	// Round 37 (2026-08-18): CLI mode — exit BEFORE starting HTTP server.
	// -feasible <model>: print feasible n_ctx and exit.
	// -auto-load <model>: auto-detect n_ctx, load model, exit.
	// Оба используют GetBackend() → SetGlobalBackend выше обязателен.
	if *feasibleModel != "" {
		os.Exit(runFeasible(*feasibleModel, os.Stdout))
	}
	if *autoLoadModel != "" {
		os.Exit(runAutoLoad(*autoLoadModel, os.Stdout))
	}

	stopCrashEvidence := startCrashEvidenceRecorder()
	defer stopCrashEvidence()
	prepareWorkerRuntime(log)

	router := setupRouter()
	serveAndWait(router, cfg, log)
}

// initWorkerLogging — уровень логирования и кольцевой буфер (R525).
func initWorkerLogging() *zap.SugaredLogger {
	logLevel := "info"
	if *verbose {
		logLevel = "debug"
	}
	// R476 (2026-11-07): уровень логирования можно задать переменной окружения —
	// до этого единственным способом был флаг -verbose, недоступный в compose
	// без правки command. Неизвестное значение не меняет уровень.
	if envLevel := strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_LOG_LEVEL"))); envLevel != "" {
		switch envLevel {
		case "debug", "info", "warn", "error":
			logLevel = envLevel
		default:
			fmt.Fprintf(os.Stderr, "cppworker: unknown CPPWORKER_LOG_LEVEL=%q, using %s\n", envLevel, logLevel)
		}
	}
	logger.Init(logLevel)
	// R476: кольцевой буфер логов — источник диагностического архива
	// (/api/v1/cppworker/debug/bundle). CPPWORKER_LOG_BUFFER_ENTRIES=0 выключает.
	initLogBufferR476()
	log := logger.Get()
	return log
}

// buildWorkerConfig — .env, конфиг, решение по раскладке R370, env-переопределения,
// флаги, валидация и каталог моделей (R525).
func loadWorkerConfig(log *zap.SugaredLogger) cppbackend.Config {

	dotEnvPath := *envFile
	if dotEnvPath == "" {
		candidates := []string{".env", "config/cppworker.env", "/app/.env"}
		for _, p := range candidates {
			if _, err := os.Stat(p); err == nil {
				dotEnvPath = p
				break
			}
		}
	}
	if dotEnvPath != "" {
		if err := cppbackend.LoadDotEnvFile(dotEnvPath); err != nil {
			log.Warnw("failed to load .env file, continuing with defaults", "path", dotEnvPath, "error", err)
		} else {
			log.Infow("loaded configuration from .env", "path", dotEnvPath)
		}
	}

	cfg := cppbackend.LoadConfigFromEnv()
	// R370 (2026-11-01): ПОРЯДОК НАСТРОЙКИ РАСКЛАДКИ.
	//
	// Сначала решение по окружению (CPPWORKER_RPC_ENABLE / CPPWORKER_RPC_SERVERS)
	// — это НАМЕРЕНИЕ. Затем операторские переопределения (файл, который пишет
	// балансер и WebUI) — это ФАКТ, и он побеждает env (R119/R133).
	//
	// ЖИВОЙ ДЕФЕКТ: раньше переопределения применялись здесь, а решение по env
	// считалось ПОЗЖЕ и перезаписывало их. В compose RPC-переменные пустые,
	// поэтому после каждого пересоздания контейнера раскладка, назначенная
	// балансером, молча отключалась (rpc_enabled=false, ни одной RPC-строки в
	// логе загрузки) — двухузловой стенд деградировал в однопузловой без единого
	// сообщения. См. startup_config.go.
	return cfg
}

// logStartupLayoutDecision — журнал решения по раскладке (R525, порядок R370).
func logStartupLayoutDecision(log *zap.SugaredLogger, cfg cppbackend.Config, rpcDecision rpcMode, appliedOverrides []string) {
	for _, note := range rpcDecision.Notes {
		log.Infow(i18n.T("cppworker.main.rpc_mode", note),
			"rpc_enabled", rpcDecision.Enabled,
			"servers", rpcDecision.Servers)
	}
	for _, warn := range rpcDecision.Warnings {
		log.Warnw(i18n.T("cppworker.main.rpc_mode", warn),
			"rpc_enabled", rpcDecision.Enabled,
			"servers", rpcDecision.Servers)
	}
	if len(appliedOverrides) > 0 {
		log.Infow("applied runtime overrides (operator values win over env)",
			"keys", appliedOverrides, "idleUnloadMinutes", cfg.IdleUnloadMinutes,
			"rpc_enabled", cfg.RPCEnabled, "rpc_servers", cfg.RPCServers)
	}
}

// applyEnvOverrides — env-переопределения при старте (R525).

// applyLayoutEnvOverrides — tensor_split/split_mode/main-gpu/llama-build и журнал раскладки (R525).
func applyLayoutEnvOverrides(cfgPtr *cppbackend.Config, log *zap.SugaredLogger) {
	cfg := *cfgPtr
	// Phase 8 P.4 (2026-07-11): multi-GPU tensor_split + split_mode.
	// CPPWORKER_TENSOR_SPLIT — comma-separated proportions, e.g. "0.5,0.5"
	// for 2-GPU box, "0.7,0.3" for uneven split. Empty = auto.
	if envVal := strings.TrimSpace(os.Getenv("CPPWORKER_TENSOR_SPLIT")); envVal != "" {
		parts := strings.Split(envVal, ",")
		ts := make([]float32, 0, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			v, perr := strconv.ParseFloat(p, 32)
			if perr != nil || v < 0 || v > 1 {
				log.Warnw("CPPWORKER_TENSOR_SPLIT: invalid proportion, ignoring",
					"value", p, "error", perr)
				ts = nil
				break
			}
			ts = append(ts, float32(v))
		}
		if len(ts) > 0 {
			// Scale to sum=1.0 (llama.cpp requirement).
			var sum float32
			for _, v := range ts {
				sum += v
			}
			if sum > 0 {
				for i := range ts {
					ts[i] /= sum
				}
			}
			cfg.DefaultTensorSplit = ts
			log.Infow("applied CPPWORKER_TENSOR_SPLIT from env",
				"proportions", ts, "gpus", len(ts))
		}
	}
	// CPPWORKER_SPLIT_MODE — -1=default (layer), 0=none, 1=layer,
	// 2=row (deprecated), 3=tensor (experimental, requires NCCL).
	if envVal := strings.TrimSpace(os.Getenv("CPPWORKER_SPLIT_MODE")); envVal != "" {
		if v, err := strconv.Atoi(envVal); err == nil && v >= -1 && v <= 3 {
			cfg.DefaultSplitMode = v
			log.Infow("applied CPPWORKER_SPLIT_MODE from env", "mode", v)
		} else {
			log.Warnw("CPPWORKER_SPLIT_MODE: invalid value, ignoring (use -1..3)", "value", envVal)
		}
	}

	// R101 (S1 плана 2026-10-07): раскладка модели между узлами через llama.cpp RPC.
	//
	// R115 (2026-10-13): РАЗБОР ВЫНЕСЕН В resolveRPCMode (rpc_mode.go).
	//
	// ЧТО БЫЛО НЕ ТАК. Список узлов безусловно ставил `RPCEnabled = true`, поэтому
	// `CPPWORKER_RPC_ENABLE=false` не выключал раскладку: мастер продолжал
	// дозваниваться до узлов и планировать по их памяти. Выключить режим можно
	// было только стерев список узлов, то есть потеряв настройку.
	//
	// ТЕПЕРЬ. Явный флаг — решающий: `false` выключает раскладку и очищает список
	// узлов (чтобы он не всплыл при следующем включении). Если флаг не задан,
	// поведение прежнее: непустой список узлов включает раскладку.
	//
	// R370 (2026-11-01): ЗДЕСЬ БОЛЬШЕ НЕ СЧИТАЕТСЯ. Решение по env принимается в
	// самом начале (applyStartupLayoutConfigR370), ДО операторских переопределений.
	// Раньше именно этот блок, стоящий ПОСЛЕ них, затирал раскладку, назначенную
	// балансером: в compose RPC-переменные пустые → «выключено, узлов нет» → после
	// каждого пересоздания контейнера двухузловой стенд молча становился
	// однопузловым (см. startup_config.go).
	if envVal := strings.TrimSpace(os.Getenv("CPPWORKER_MAIN_GPU")); envVal != "" {
		if v, err := strconv.Atoi(envVal); err == nil && v >= 0 {
			cfg.DefaultMainGPU = v
			log.Infow("applied CPPWORKER_MAIN_GPU from env", "main_gpu", v)
		} else {
			log.Warnw("CPPWORKER_MAIN_GPU: invalid GPU index, ignoring (use >=0)", "value", envVal)
		}
	}
	// R486 (2026-11-10): КОММИТ llama.cpp теперь запечён в бинарник
	// (-X pkg/version.LlamaCommit), а не приходит из env. Раньше здесь
	// cfg.LlamaBuild брался из CPPWORKER_LLAMA_BUILD, то есть гейт совместимости
	// узлов раскладки (R115) сравнивал НАМЕРЕНИЕ оператора с намерением другого
	// оператора: ошибка в .env отключала защиту молча.
	//
	// R862 (2026-12-07): env-переменные CPPWORKER_LLAMA_BUILD/_DATE больше НЕ
	// влияют ни на cfg.LlamaBuild, ни на /api/info, ни на сравнение узлов.
	// Оператор просил не держать версию llama.cpp в .env: при сборке она уже
	// запечена в образ (build-arg LLAMA_BUILD + -X pkg/version.*), а рантайм-
	// переопределение только путало («в .env одно, в образе другое»). Если
	// переменные всё-таки заданы, честно пишем, что они игнорируются.
	envVal := strings.TrimSpace(os.Getenv("CPPWORKER_LLAMA_BUILD"))
	envDateVal := strings.TrimSpace(os.Getenv("CPPWORKER_LLAMA_BUILD_DATE"))
	bakedLlama := strings.TrimSpace(version.LlamaCommit)
	if bakedLlama != "" {
		cfg.LlamaBuild = bakedLlama
	} else if envVal != "" {
		// Старый образ без запечённого значения: остаётся прежний путь, но об
		// этом честно пишем — иначе «совместимость» будет мнимой.
		cfg.LlamaBuild = envVal
		log.Warnw("cppworker: образ без запечённой идентичности llama.cpp — используется CPPWORKER_LLAMA_BUILD",
			"legacy_env_llama_build", envVal,
			"hint", "пересоберите образ scripts/build-containers.ps1: коммит/дата/RPC-протокол должны печься в образ")
	}
	// R167 (2026-10-17): env раньше был НАМЕРЕНИЕМ, а не фактом; R862 оставляет
	// его только диагностикой. Переменная хранится для /api/info
	// (llama_build_env) и для предупреждения, что она ничего не меняет.
	envLlamaBuildValue = envVal
	// R486: версия протокола RPC — тоже факт образа, а не настройка стенда.
	cfg.RPCProto = strings.TrimSpace(version.RPCProto)
	facts := currentLlamaBuildFacts()
	if facts.EnvIgnored {
		log.Warnw("CPPWORKER_LLAMA_BUILD/_DATE заданы, но ИГНОРИРУЮТСЯ: идентичность llama.cpp запечена в образ при сборке",
			"env_llama_build", envVal, "env_llama_build_date", envDateVal,
			"image_llama_build", bakedLlama,
			"image_llama_build_date", strings.TrimSpace(version.LlamaDate),
			"hint", "удалите CPPWORKER_LLAMA_BUILD/_DATE из deployments/.env и compose: версия задаётся только сборкой образа")
	}
	log.Infow("llama.cpp build info",
		"image_llama_build", bakedLlama,
		"image_llama_build_date", strings.TrimSpace(version.LlamaDate),
		"rpc_proto", strings.TrimSpace(version.RPCProto),
		"source", factsLlamaBuildSourceR486(),
		"env_llama_build_ignored", facts.EnvIgnored)
	if cfg.RPCEnabled {
		// R108 (2026-10-12): предупреждение «транспорт не подключён» убрано.
		//
		// Оно было честным ДО S1. После того как мост начал регистрировать узлы
		// (bridge_collect_rpc_devices), оно стало врать: в логе рядом появлялись
		// строки «узел подключён, его устройств: N» и «устройств в раскладке 2».
		// Истину говорит сам мост — только он отличает «узел недоступен» от
		// «RPC не собран в этой сборке llama.cpp».
		log.Infow(i18n.T("cppworker.main.rpc_layout_requested"),
			"servers", cfg.RPCServers)
	}

	*cfgPtr = cfg
}

func applyEnvOverrides(cfgPtr *cppbackend.Config, log *zap.SugaredLogger) {
	// R862 (2026-12-07): тензорная раскладка/режим сплита (CPPWORKER_SPLIT_MODE,
	// CPPWORKER_TENSOR_SPLIT, CPPWORKER_MAIN_GPU) применяются ДО снятия копии.
	//
	// ЖИВОЙ ДЕФЕКТ (найден локальным RPC-прогоном): applyLayoutEnvOverrides пишет
	// прямо в *cfgPtr, а в конце этой функции стояло `*cfgPtr = cfg`, где cfg —
	// копия, снятая РАНЬШЕ. Итог: в логе «applied CPPWORKER_SPLIT_MODE from env
	// mode=1», а в /api/v1/cppworker/config — defaultSplitMode=0 (значение из
	// cppworker-defaults.json). При сплите NONE llama.cpp оставляет из списка
	// устройств только main_gpu, поэтому RPC-узел отбрасывался: в логе
	// «RPC: устройств в раскладке 2», «список устройств передан (устройств 2)»,
	// а все слои — на CUDA0 и предупреждение «раскладка НЕ применилась».
	applyLayoutEnvOverrides(cfgPtr, log)
	cfg := *cfgPtr
	// Если --port не передан явно (равен default 18092), а CPPWORKER_PORT
	// задан в env с отличным значением — применяем env.
	if !isFlagSet("port") {
		if envPort := os.Getenv("CPPWORKER_PORT"); envPort != "" {
			if p, err := strconv.Atoi(envPort); err == nil && p > 0 && p <= 65535 {
				*port = p
				log.Infow("applied CPPWORKER_PORT from env (flag default not overridden)", "port", p)
			}
		}
	}
	// RAM fallback feature flags из env (если флаги не переданы явно).
	// R60.18 F4: единый helper — вызывается и на startup, и на /config/reload
	// (handlers_config.go) с одинаковым приоритетом CLI flag > env > default.
	applyRAMFallbackFromEnvWithSkip(ramFallbackNCtx, ramFallbackGpuLayers, ramFallbackMaxNCtx,
		isFlagSet("ram-fallback-n-ctx"), isFlagSet("ram-fallback-gpu-layers"), isFlagSet("ram-fallback-max-n-ctx"))
	// ram-fallback-allow-tools из env (если флаг не передан явно).
	if !isFlagSet("ram-fallback-allow-tools") {
		if envVal := os.Getenv("CPPWORKER_RAM_FALLBACK_ALLOW_TOOLS"); envVal != "" {
			*ramFallbackAllowTools = parseBoolEnv(envVal)
			log.Infow("applied CPPWORKER_RAM_FALLBACK_ALLOW_TOOLS from env",
				"ram_fallback_allow_tools", *ramFallbackAllowTools)
		}
	}
	// Применяем флаг к глобальной переменной (используется в inference.go).
	tryRamFallbackReloadAllowTools = *ramFallbackAllowTools
	// auto-offload из env (если флаг не передан явно).
	if !isFlagSet("auto-offload") {
		if envVal := os.Getenv("CPPWORKER_AUTO_OFFLOAD"); envVal != "" {
			*autoOffload = parseBoolEnv(envVal)
			log.Infow("applied CPPWORKER_AUTO_OFFLOAD from env", "auto_offload", *autoOffload)
		}
	}
	// auto-tune-nctx из env (если флаг не передан явно).
	if !isFlagSet("auto-tune-nctx") {
		if envVal := os.Getenv("CPPWORKER_AUTO_TUNE_NCTX"); envVal != "" {
			*autoTuneNCtx = parseBoolEnv(envVal)
			log.Infow("applied CPPWORKER_AUTO_TUNE_NCTX from env", "auto_tune_nctx", *autoTuneNCtx)
		}
	}
	// CPPWORKER_AUTO_KV_CACHE: auto-select optimal kvCacheType in fallback_no_meta.
	// When true (default), tries q4_0→q8_0→f16 based on available VRAM.
	// Set to false to always use f16. No CLI flag — env-only.
	if envVal := os.Getenv("CPPWORKER_AUTO_KV_CACHE"); envVal != "" {
		autoKVCacheEnabled = parseBoolEnv(envVal)
		log.Infow("applied CPPWORKER_AUTO_KV_CACHE from env", "auto_kv_cache", autoKVCacheEnabled)
	}

	// WriteTimeout/ReadTimeout — через env (флаги имеют приоритет).
	//
	// R83/v67 (2026-10-02): оба по умолчанию 0 (без таймаута). Duration-кап на
	// ответ сервера — это ровно тот класс таймаутов, который «мешает корректной
	// работе»: WriteTimeout=30m обрывал генерацию (и догрузку модели, которую
	// клиент ждёт в том же соединении) ровно посередине. Ненулевое значение
	// теперь возможно только осознанно — через флаг или env, и это пишется в лог
	// как WARNING, чтобы «почему оборвалось» больше не искали вслепую.
	if !isFlagSet("write-timeout") {
		if envVal := os.Getenv("CPPWORKER_WRITE_TIMEOUT"); envVal != "" {
			if d, err := time.ParseDuration(envVal); err == nil && d >= 0 {
				*writeTimeout = d
				log.Infow("applied CPPWORKER_WRITE_TIMEOUT from env", "write_timeout", d.String())
			}
		}
	}
	if !isFlagSet("read-timeout") {
		if envVal := os.Getenv("CPPWORKER_READ_TIMEOUT"); envVal != "" {
			if d, err := time.ParseDuration(envVal); err == nil && d >= 0 {
				*readTimeout = d
				log.Infow("applied CPPWORKER_READ_TIMEOUT from env", "read_timeout", d.String())
			}
		}
	}
	if *writeTimeout > 0 {
		log.Warnw(i18n.T("cppworker.main.write_timeout_enabled"),
			"write_timeout", writeTimeout.String())
	}
	if *readTimeout > 0 {
		log.Warnw(i18n.T("cppworker.main.read_timeout_enabled"),
			"read_timeout", readTimeout.String())
	}

	// R862: applyLayoutEnvOverrides вызван в начале функции — здесь второй раз
	// не нужен: он писал бы env-раскладку поверх правок этой функции и наоборот.
	// R123 (2026-10-16, пункт 2 разбора стенда): УЗЕЛ РАСКЛАДКИ ВНУТРИ cppworker.
	//
	// Раньше донором был отдельный контейнер (deployments/docker-compose.rpc-node.yml:
	// тот же образ с entrypoint ["/app/rpc-server"]). Теперь узел поднимает сам
	// воркер — флагом CPPWORKER_RPC_SERVER_ENABLED, без второго сервиса; состояние
	// процесса уезжает в /api/v1/cppworker/config и в метрики.
	//
	// ВАЖНО: это НЕ то же самое, что CPPWORKER_RPC_ENABLE (тот флаг — про то, что
	// ЭТОТ воркер сам является МАСТЕРОМ и подключает чужие GPU). Один воркер может
	// быть и тем, и другим: отдавать свою карту соседу и забирать чужую.
	rpcServerChild = cppbackend.NewRPCServerChild(cfg)
	if rpcServerChild.Enabled() {
		if err := rpcServerChild.Start(); err != nil {
			log.Errorw(i18n.T("cppworker.main.rpc_server_start_failed"),
				"bin", cfg.RPCServerBin, "bind", cfg.RPCServerBind, "port", cfg.RPCServerPort,
				"error", err,
				"hint", i18n.T("cppworker.main.rpc_server_start_failed_hint"))
		} else {
			log.Infow(i18n.T("cppworker.main.rpc_server_started"),
				"addr", rpcServerChild.Addr(),
				"note", i18n.T("cppworker.main.rpc_server_started_note"))
		}
	} else {
		log.Infow(i18n.T("cppworker.main.rpc_server_disabled"),
			"env", "CPPWORKER_RPC_SERVER_ENABLED",
			"hint", i18n.T("cppworker.main.rpc_server_disabled_hint"))
	}

	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "port":
			cfg.Port = *port
		case "models-dir":
			cfg.ModelsDir = *modelsDir
		case "ctx-size":
			cfg.DefaultCtxSize = *ctxSize
		case "batch-size":
			cfg.DefaultBatchSize = *batchSize
		case "gpu-layers":
			cfg.DefaultGPULayers = *gpuLayers
		case "flash-attn":
			cfg.DefaultFlashAttnType = *flashAttn
		case "numa":
			cfg.DefaultNUMA = *numa
		case "no-mmap":
			cfg.DefaultUseMmap = !*noMmap
		}
	})

	if err := cfg.Validate(); err != nil {
		log.Fatalw("invalid configuration", "error", err)
	}

	// R83 (2026-09-28): версия запущенного образа и источник API-токена —
	// в первой же записи лога.
	//
	// Зачем токен: оператор меняет его в .env и не понимает, почему cppworker
	// продолжает отвечать 401 «invalid or missing API token». Обычно причина в
	// том, что контейнер поднят со старым окружением (или токен задан в
	// переменной, которую cppworker не читает). Здесь видно и КАКАЯ переменная
	// победила, и длина значения (сам секрет в лог не попадает).
	log.Infow("CppBackend Worker starting",
		"version", version.Get().String(),
		"apiTokenSource", apiTokenSource(),
		"port", cfg.Port, "host", cfg.Host, "modelsDir", cfg.ModelsDir,
		"gpuLayers", cfg.DefaultGPULayers, "flashAttn", cfg.DefaultFlashAttnType,
		"numa", cfg.DefaultNUMA,
		"ramFallbackNCtx", *ramFallbackNCtx,
		"ramFallbackGpuLayers", *ramFallbackGpuLayers,
		"ramFallbackMaxNCtx", *ramFallbackMaxNCtx,
		"ramFallbackAllowTools", *ramFallbackAllowTools,
		"autoOffload", *autoOffload,
		"autoTuneNCtx", *autoTuneNCtx,
		"writeTimeout", writeTimeout.String())

	// Предупреждаем о пустом токене: тогда защищённые эндпоинты открыты, и
	// балансер не сможет выполнить ни reload, ни правку параметров модели.
	if resolveAPIToken() == "" {
		log.Warnw(i18n.T("cppworker.main.api_token_empty"))
	}

	if err := os.MkdirAll(cfg.ModelsDir, 0755); err != nil {
		log.Fatalw("failed to create models directory", "dir", cfg.ModelsDir, "error", err)
	}
	*cfgPtr = cfg
}

// initWorkerBackend — создание backend, currentConfig и регистрация для CLI (R525).
func initWorkerBackend(cfg cppbackend.Config, log *zap.SugaredLogger) {
	cc := cfg
	currentConfig = &cc

	backend = cppbackend.NewBackend(cfg)
	if err := backend.Init(); err != nil {
		log.Fatalw("failed to initialize backend", "error", err)
	}
	// Round 37 (2026-08-18): register backend for CLI tools (-feasible, -auto-load).
	cppbackend.SetGlobalBackend(backend)
	log.Infow("Backend initialized", "version", backend.Version(), "gpuCount", backend.GetGPUCount())
}

// prepareWorkerRuntime — self-test reasoning и адаптивный загрузчик (R525).
func prepareWorkerRuntime(log *zap.SugaredLogger) {
	// Round 17 (2026-07-31): startup self-test для reasoning routing.
	// Логируем какие модели БУДУТ иметь reasoning routing при LoadModel —
	// это помогает оператору сразу увидеть конфигурационные баги (типа
	// "gemma-4-it" матчит "gemma-4" prefix и reasoning попадает в IT-model
	// которая его не поддерживает).
	reasoningList := ReasoningArchPrefixes
	log.Infow("reasoning self-test: family defaults + legacy prefix fallback",
		"prefixes_count", len(reasoningList),
		"prefixes", reasoningList,
		"hint", "per-model override: profile enableReasoning or load-with-params enableReasoning; env CPPWORKER_REASONING_ARCHS removed in R1124")

	// Initialize adaptive loader (EnvironmentProfile, NaN-healer, strategy selector)
	log.Infow("adaptive: initializing EnvironmentProfile...")
	initAdaptiveLoader(func(modelName string, reductionPct float64) error {
		log.Infow("adaptive NaN-heal: auto-reload triggered", "model", modelName, "reduction", reductionPct)
		if err := backend.UnloadModel(modelName); err != nil {
			return err
		}
		return nil
	})
}

// serveAndWait — HTTP-сервер, авто-регистрация, синхронизаторы и штатное завершение (R525).
func serveAndWait(router http.Handler, cfg cppbackend.Config, log *zap.SugaredLogger) {
	// R93 (2026-10-09): фоновая проверка каталога моделей.
	//
	// ЗАЧЕМ. Каталог моделей может меняться без перезапуска контейнера (оператор
	// удалил/скачал файл, docker cp, монтирование отвалилось). Раньше список
	// обновлялся только на старте и после import/share, поэтому WebUI показывал
	// модели-призраки, а новая модель не появлялась до рестарта. Теперь воркер сам
	// раз в CPPWORKER_MODELS_RESCAN_SEC (default 30) сверяет каталог с диском и
	// ПИШЕТ В ЛОГ, что изменилось (added/removed/resized); тот же скан выполняет
	// /api/models/files по TTL. 0 = выключить фоновую проверку.
	if mm := backend.ModelManager(); mm != nil {
		if ttl := mm.RescanTTL(); ttl > 0 {
			go func() {
				ticker := time.NewTicker(ttl)
				defer ticker.Stop()
				for range ticker.C {
					mm.ScanModelsIfStale()
				}
			}()
			log.Infow("model inventory watcher started",
				"interval_sec", int(ttl.Seconds()), "dir", mm.GetModelsDir(),
				"env", cppbackend.EnvModelRescanSec, "hint", i18n.T("cppworker.main.model_watcher_hint"))
		} else {
			log.Infow("model inventory watcher disabled (rescan TTL = 0)",
				"env", cppbackend.EnvModelRescanSec, "dir", mm.GetModelsDir())
		}
	}

	server := &http.Server{
		Addr:    fmt.Sprintf("%s:%d", cfg.Host, cfg.Port),
		Handler: router,
		// R83/v67 (2026-10-02): duration-капы на приём/отдачу запроса сняты.
		// ReadTimeout=30s обрывал медленную загрузку тела (большие vision-запросы),
		// WriteTimeout=30m обрывал долгую генерацию и ожидание загрузки модели.
		// Оставляем IdleTimeout: это защита ПРОСТАИВАЮЩЕГО соединения между
		// запросами (то есть таймаут опроса состояния, а не лимит на работу).
		ReadTimeout:  *readTimeout,
		WriteTimeout: *writeTimeout,
		IdleTimeout:  120 * time.Second,
	}
	log.Infow(i18n.T("cppworker.main.http_timeouts"),
		"read_timeout_sec", server.ReadTimeout.Seconds(),
		"write_timeout_sec", server.WriteTimeout.Seconds(),
		"idle_timeout_sec", server.IdleTimeout.Seconds())

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		log.Infow("HTTP server listening", "addr", server.Addr)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalw("HTTP server error", "error", err)
		}
	}()

	// Авто-загрузка моделей при старте (только если --preload-models)
	if *preloadModels {
		go autoLoadModels(cfg)
	} else {
		log.Infow("preload-models disabled (models will be loaded lazily by the balancer on first request)")
	}

	// Auto-registration в балансировщике (если CPPWORKER_BALANCER_URL задан).
	balancerRegCtx, balancerRegCancel := context.WithCancel(context.Background())
	defer balancerRegCancel()
	balancerReg = newBalancerRegistration(&cfg)

	// R234 (2026-10-24): язык логов и ошибок с балансера. Синхронизация не
	// зависит от Go-регистрации (в bundled-стеке она выключена): нужен только
	// адрес management-порта, токен и интервал (OLLAMALEGION_LOG_LANG_SYNC_SEC).
	if cancelLang, langErr := i18n.StartFromBalancer(context.Background(),
		strings.TrimRight(os.Getenv("CPPWORKER_BALANCER_URL"), "/"),
		resolveAPIToken()); langErr == nil {
		defer cancelLang()
	} else {
		// В main() локальная переменная log — это *zap.SugaredLogger, поэтому
		// ошибку синхронизации печатаем через стандартный вывод ошибок.
		fmt.Fprintf(os.Stderr, "[i18n] language sync: %v\n", langErr)
	}
	if balancerReg != nil {
		balancerReg.start(balancerRegCtx, log)
	} else {
		switch {
		case isRegisterDisabled():
			log.Infow("balancer Go-side auto-registration disabled via CPPWORKER_REGISTER_DISABLE; "+
				"registration is expected to be done by external script (e.g. bundled register-with-balancer.sh)",
				"balancerURL", os.Getenv("CPPWORKER_BALANCER_URL"))
		default:
			log.Infow("balancer auto-registration disabled (CPPWORKER_BALANCER_URL not set); cppworker will work in standalone mode")
		}
	}

	// ВСТРОЕННЫЙ АГЕНТ (R-Image, 2026-10-07). Включается AGENT_EMBEDDED=on.
	//
	// Зачем: внешний контейнер `agent` регистрируется отдельной записью и
	// переживает пересоздание воркера — отсюда «перерегистрация» в мониторинге,
	// которую оператор видит как мигание записи. Встроенный агент живёт ровно
	// столько, сколько живёт воркер, и регистрируется ПОД ЕГО ЖЕ ID, поэтому
	// запись одна и её не нужно склеивать по host:port.
	//
	// Выключено по умолчанию: на стендах, где внешний агент уже поднят, второй
	// сборщик метрик не нужен.
	embeddedAgent := agent.RunEmbedded(agent.ResolveEmbeddedOptionsForWorker(
		types.BackendTypeLlamaCpp, "CPPWORKER_REGISTER_NAME", "CPPWORKER_ADVERTISE_HOST", cfg.Port))
	if embeddedAgent != nil {
		defer embeddedAgent.Stop()
	}

	// Round 26 (2026-08-06): pull-based per-model profile sync. Self-healing после recreate:
	// cppworker сам подтянет актуальный профиль из балансера (contextLength, numGpuLayers,
	// kvCacheType, ...) ДО того, как начнёт обслуживать первый запрос.
	// Работает независимо от balancerReg (даже если registration отключена).
	balancerURL := resolveBalancerURL()
	balancerToken := resolveBalancerToken()
	if balancerURL != "" {
		// backendID: используем то же значение, что и для register, чтобы логи можно было сопоставить.
		// Если register отключён (CPPWORKER_REGISTER_DISABLE=true), profileSyncer всё равно работает —
		// ему нужен только URL балансера + токен.
		backendID := os.Getenv("CPPWORKER_REGISTER_NAME")
		if backendID == "" {
			backendID = "cppworker-unknown"
		}
		profileSyncer = newProfileSyncer(balancerURL, balancerToken, backendID, log)
		profileSyncer.start(balancerRegCtx)
		log.Infow("profileSyncer started (pull-based profile sync from balancer)",
			"balancerURL", balancerURL, "backendID", backendID)

		// Round 37 (2026-08-18): feasibleSync — background warning when
		// profile.contextLength is conservative vs hardware. Detects the
		// 2026-08-18 production bug class (profile 32768 vs feasible 65536).
		// Works only if profileSyncer is active (need profile.contextLength to compare).
		feasibleSync = newFeasibleSync(5*time.Minute, 1*time.Hour, balancerURL)
		feasibleSync.logger = log
		feasibleSync.start(balancerRegCtx)
		log.Infow("feasibleSync started (background conservative-profile detector)",
			"interval", 5*time.Minute, "warnThrottle", 1*time.Hour)
	} else {
		log.Infow("profileSyncer disabled (no balancer URL env) — feasibleSync also disabled (needs profile to compare)")
	}

	<-quit
	log.Infow("Shutting down...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	balancerRegCancel()
	if balancerReg != nil {
		balancerReg.stop(ctx, log)
	}
	// Round 26 (2026-08-06): graceful stop profile syncer.
	if profileSyncer != nil {
		profileSyncer.stop()
	}
	// R91 (2026-10-09): фоновая загрузка/перезагрузка модели держит backend
	// (дренаж, unload, load, rollback) — закрывать его под работающей горутиной
	// нельзя: `-race` ловил это как DATA RACE (Backend.Close против GetModel из
	// runAsyncReload), а в проде это обращение к освобождённым ресурсам.
	// Ждём ограниченное время (LB_ASYNC_WORK_SHUTDOWN_WAIT_SEC, default 30 с):
	// остановка процесса не должна зависеть от загрузки большой модели.
	// R123 (2026-10-16): узел раскладки — дочерний процесс, гасим его вместе с
	// воркером. Без этого при остановке контейнера процесс остался бы сиротой и
	// держал порт 50052 (следующий старт не смог бы его занять).
	if rpcServerChild != nil {
		if err := rpcServerChild.Stop(); err != nil {
			log.Warnw(i18n.T("cppworker.main.rpc_server_stopping"), "error", err)
		}
	}
	waitAsyncWorkBeforeClose()
	backend.Close()
	if err := server.Shutdown(ctx); err != nil {
		log.Fatalw("Server forced to shutdown", "error", err)
	}
	log.Infow("CppBackend Worker stopped")
}
