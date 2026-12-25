// Package cppbackend — конфигурация для CppBackend
package cppbackend

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Config — расширенная конфигурация CppBackend
type Config struct {
	// HTTP сервер
	Port        int    `json:"port"`
	Host        string `json:"host"`
	MetricsPort int    `json:"metricsPort,omitempty"`

	// Директории
	ModelsDir    string `json:"modelsDir"`
	DownloadsDir string `json:"downloadsDir,omitempty"`
	CacheDir     string `json:"cacheDir,omitempty"`

	// Параметры по умолчанию
	DefaultCtxSize       int  `json:"defaultCtxSize"`
	DefaultBatchSize     int  `json:"defaultBatchSize"`
	DefaultGPULayers     int  `json:"defaultGpuLayers"`
	DefaultFlashAttnType int  `json:"defaultFlashAttnType"`
	DefaultNUMA          bool `json:"defaultNuma"`
	DefaultUseMmap       bool `json:"defaultUseMmap"`
	DefaultUseMlock      bool `json:"defaultUseMlock"`

	// Phase 8 P.4 (2026-07-11): multi-GPU tensor_split + split_mode defaults.
	// DefaultTensorSplit — массив пропорций (e.g. [0.5, 0.5] для 2 GPU).
	// nil/empty = auto (llama.cpp решает по VRAM). Применяется при n_gpu_layers > 0.
	// DefaultSplitMode — -1=default (LAYER), 0=NONE, 1=LAYER, 2=ROW, 3=TENSOR.
	// См. также docs/archive/rounds/phase-8-p3-tensor-parallel-research.md.
	DefaultTensorSplit []float32 `json:"defaultTensorSplit,omitempty"`
	DefaultSplitMode   int       `json:"defaultSplitMode"`

	// Параметры потоков CPU
	DefaultNThreads int `json:"defaultNThreads"` // 0 = auto

	// Round 12 (2026-07-28): n_parallel — число параллельных sequences
	// для batched generation. 0 = дефолт llama.cpp (=1), 1 = явное n_parallel=1,
	// 2..8 = multi-slot batched generation (требует больше VRAM для KV-cache).
	// ВАЖНО: даже при NParallel>1 инференс пока СЕРИАЛИЗУЕТСЯ через Round 8
	// inst.mu lock (backend.go:1319-1379) — для настоящего параллельного
	// инференса требуется ещё C-bridge slot pool (Round 13+, future work).
	DefaultNParallel int `json:"defaultNParallel"` // 0 = bridge default (1)

	// RoPE параметры контекста
	DefaultRopeFreqBase      float64 `json:"defaultRopeFreqBase"`
	DefaultRopeFreqScale     float64 `json:"defaultRopeFreqScale"`
	DefaultRopeScalingType   string  `json:"defaultRopeScalingType"` // none / linear / yarn
	DefaultRopeScalingFactor float64 `json:"defaultRopeScalingFactor"`

	// YaRN параметры
	DefaultYarnExtFactor  float64 `json:"defaultYarnExtFactor"`
	DefaultYarnAttnFactor float64 `json:"defaultYarnAttnFactor"`
	DefaultYarnBetaFast   float64 `json:"defaultYarnBetaFast"`
	DefaultYarnBetaSlow   float64 `json:"defaultYarnBetaSlow"`

	// KV Cache
	DefaultNoKVOffload bool   `json:"defaultNoKvOffload"`
	DefaultKVCacheType string `json:"defaultKvCacheType"` // f16 / f32 / q8_0 / q4_0

	// Параметры нормализации
	DefaultRMSNormEps float64 `json:"defaultRmsNormEps"`

	// Мulti-GPU
	AutoGPUDistribution bool   `json:"autoGpuDistribution"`
	TensorSplitStrategy string `json:"tensorSplitStrategy"` // "auto", "vram-ratio", "manual"
	DefaultMainGPU      int    `json:"defaultMainGpu"`
	DefaultRPCBackend   string `json:"defaultRpcBackend"`  // cuda / vulkan / kompute
	DefaultNoMemoryMap  bool   `json:"defaultNoMemoryMap"` // отключить mmap для конкретных моделей

	// RPC-раскладка (R101, S1 плана 2026-10-07): модель разрезается между
	// узлами, мастер считает на воркерах через rpc-server.
	//
	// ВАЖНО: в текущей сборке транспорт не подключён (C-мост не прокидывает
	// rpc_servers в устройства llama.cpp), поэтому включённый RPC честно
	// логируется как нерабочий — см. cmd/cppworker/main.go.
	RPCServers []string `json:"rpcServers,omitempty"`
	// RPCEnabled — раскладка запрошена (env CPPWORKER_RPC_ENABLE или непустой список).
	RPCEnabled bool `json:"rpcEnabled"`

	// RPC-УЗЕЛ (донор) ВНУТРИ cppworker — R123 (2026-10-16, пункт 2 разбора стенда).
	//
	// РАНЬШЕ донором был ОТДЕЛЬНЫЙ контейнер: deployments/docker-compose.rpc-node.yml
	// поднимал `rpc-server` из того же образа cppworker с переопределённым
	// entrypoint. Оператору приходилось держать второй сервис, отдельный .env и
	// отдельный пробник здоровья ради одного порта — и на машине-доноре всё равно
	// стоял второй контейнер рядом с воркером, который эту карту и так занимал.
	//
	// ТЕПЕРЬ cppworker умеет поднять `rpc-server` ДОЧЕРНИМ процессом (флаг ниже),
	// а состояние процесса видно в его же метриках. Отдельный контейнер остаётся
	// совместимым путём (entrypoint образа по-прежнему rpc-server).
	//
	// ВНИМАНИЕ ПРО СОВМЕСТИМОСТЬ ВЕРСИЙ: протокол RPC чувствителен к коммиту
	// llama.cpp — здесь это гарантировано конструктивно, потому что дочерний
	// процесс запускается БИНАРНИКОМ ИЗ ТОГО ЖЕ ОБРАЗА, что и мост мастера.
	RPCServerEnabled bool `json:"rpcServerEnabled"`
	// RPCServerBind — адрес прослушивания (по умолчанию 0.0.0.0: мастер приходит
	// по сети; 127.0.0.1 оставил бы узел бесполезным для раскладки).
	RPCServerBind string `json:"rpcServerBind,omitempty"`
	// RPCServerPort — порт узла (по умолчанию 50052: то же значение, что в
	// правилах фаервола и в RPC-эндпоинтах групп раскладки).
	RPCServerPort int `json:"rpcServerPort,omitempty"`
	// RPCServerBin — путь к бинарю rpc-server внутри контейнера.
	RPCServerBin string `json:"rpcServerBin,omitempty"`

	// RPCServerExternalAddr — R171 (2026-10-17): режим ВНЕШНЕГО узла.
	//
	// Пусто = как раньше: воркер поднимает rpc-server дочерним процессом. Задано
	// (host:port) = узел живёт ОТДЕЛЬНЫМ контейнером (compose-профиль `rpc-node`),
	// воркер его не порождает, а только проверяет и честно показывает статус.
	//
	// ЗАЧЕМ РЕЖИМ. R170: встроенный узел падает, когда клиент на другой машине
	// (ggml-rpc.cpp:566 "malformed response"), а отдельный контейнер с тем же
	// образом работает. Дать воркеру docker-сокет ради запуска контейнера - не тот
	// обмен; поэтому управление разделено: желанием управляет балансер, контейнером
	// - оператор (docker compose --profile rpc-node up -d rpc-node).
	RPCServerExternalAddr string `json:"rpcServerExternalAddr,omitempty"`

	// RPCServerDebug — R172 (2026-10-18): отладочный режим узла.
	//
	// Включает в ggml-rpc построчный лог протокола (GGML_RPC_DEBUG=1) — каждая
	// операция клиента печатается сервером в stderr. Нужен ровно для одного:
	// увидеть НА СЕРВЕРЕ, чем закончилась операция, после которой клиент
	// сообщает «Remote RPC server crashed or returned malformed response».
	// По умолчанию выключено: лог объёмный и замедляет загрузку модели.
	RPCServerDebug bool `json:"rpcServerDebug,omitempty"`
	// RPCServerIncludeCPU — R901: отдавать донорам не только GPU, но и CPU/RAM.
	// По умолчанию true; отключается CPPWORKER_RPC_SERVER_INCLUDE_CPU=0.
	// Без CPU-устройства RAM донора недоступна мастеру, и учитывать её в
	// планировщике было бы ложной ёмкостью.
	RPCServerIncludeCPU bool `json:"rpcServerIncludeCPU"`
	// RPCServerDevices — явный список устройств для rpc-server (-d). Пусто =
	// локальные GPU (обнаруживаются через bridge) + CPU при IncludeCPU.
	RPCServerDevices []string `json:"rpcServerDevices,omitempty"`
	// RPCPeerHTTPPort — R901: HTTP-порт донорского worker'а, у которого мастер
	// спрашивает манифест устройств rpc-server (какие из удалённых устройств —
	// CPU/RAM). RPC-протокол llama.cpp не передаёт тип устройства, поэтому
	// классификация идёт по control-plane HTTP, а не угадыванием.
	// 0 = метаданные не запрашивать (все удалённые устройства считаются GPU).
	RPCPeerHTTPPort int `json:"rpcPeerHttpPort,omitempty"`
	// RPCServerRestart — R172: поднимать узел заново после нештатной смерти.
	//
	// Отдельный контейнер узла жил с restart: unless-stopped, а дочерний процесс
	// умирал навсегда — мастер видел «узел был, спланировал по нему, узла нет».
	// Перезапуск ограничен (rpcServerRestartMaxPerHour) и никогда не прячет
	// причину: exit-статус и хвост лога остаются в статусе.
	RPCServerRestart bool `json:"rpcServerRestart,omitempty"`

	// BackendRole — R304 (2026-10-30): РОЛЬ этой машины в раскладке, объявленная
	// балансером: "standalone" | "main" | "donor" (пусто = роль неизвестна).
	//
	// ЗАЧЕМ ОТДЕЛЬНОЕ ПОЛЕ. До R304 роль НЕ доезжала до воркера: приказ нёс только
	// раскладку-потребитель (rpcServers/rpcEnabled) и свой узел
	// (rpcServerEnabled), а «я донор — своих копий моделей не поднимаю» выводилось
	// догадкой по факту поднятого узла. Догадка про донора верна не всегда: узел
	// включают и руками (галочка в WebUI, docs/operations/donor-update.md), а роль
	// при этом остаётся standalone — и машина одновременно отдаёт память мастеру и
	// грузит своё. Явный канал роли убирает догадку из решений.
	//
	// ПОЧЕМУ НЕ ENV. Единственный источник роли — балансер. Переменная окружения
	// позволила бы «включить донора» на машине, где им быть не должны, и узнали бы
	// мы об этом не по приказу, а по факту: машина молча перестала бы грузить
	// модели. Поэтому здесь нет env-фолбэка (сравните с RPCServerEnabled выше):
	// значение приезжает только приказом и лежит в файле операторских
	// переопределений (cmd/cppworker/runtime_overrides.go).
	BackendRole string `json:"backendRole"`

	// LlamaBuild — версия/коммит сборки llama.cpp, которую узел сообщает
	// балансеру при регистрации (env CPPWORKER_LLAMA_BUILD). Нужна для проверки
	// совместимости сторон RPC (см. types.Backend.BuildInfo).
	LlamaBuild string `json:"llamaBuild,omitempty"`
	// RPCProto — версия протокола RPC (RPC_PROTO_MAJOR.MINOR.PATCH из
	// ggml-rpc.h), запечённая в образ (R486). Нужна, чтобы отказ «протоколы
	// разные» видел Go, а не только GGML_ABORT внутри llama.cpp.
	RPCProto string `json:"rpcProto,omitempty"`

	// Session 18 (2026-07-28): Включает reasoning-режим для моделей которые
	// поддерживают thinking (gemma-4, deepseek-r1, qwen3-thinking, и т.п.).
	// При включении — к chat template добавляется thinking_mode и парсер
	// извлекает think-блоки в отдельное поле `reasoning_content`.
	DefaultEnableReasoning bool `json:"defaultEnableReasoning"`
	DefaultReasoningBudget int  `json:"defaultReasoningBudget"` // max tokens for thinking (0 = no limit)
	// ChatParseEnabled — R1129: структурный парсер чата (common_chat_session).
	// nil = взять значение CPPWORKER_CHAT_PARSE/default; непустой указатель —
	// значение, сохранённое/изменённое через API/WebUI (имеет приоритет env).
	ChatParseEnabled *bool `json:"chatParseEnabled,omitempty"`
	// R1129: следующие behavior-переключатели, перенесённые из env в API/WebUI.
	// nil = env/default; указатель — значение, сохранённое оператором.
	ToolsThinking      *string `json:"toolsThinking,omitempty"`      // auto (default) | on | off
	ToolsStreamContent *bool   `json:"toolsStreamContent,omitempty"` // default true
	HistoryCompact     *string `json:"historyCompact,omitempty"`     // auto (default) | on | off
	ToolLoopLimit      *int    `json:"toolLoopLimit,omitempty"`      // default 3; 0 = off
	// R1131: reasoning-budget defaults, перенесённые из env.
	DefaultNPredictReasoning         *int  `json:"defaultNPredictReasoning,omitempty"`         // default 8192
	ReasoningMinNPredict             *int  `json:"reasoningMinNPredict,omitempty"`             // default 1024; 0 disables the raise
	ReasoningFallbackWithoutThinking *bool `json:"reasoningFallbackWithoutThinking,omitempty"` // default true
	// R1132: потолок вывода и форсированный token-budget размышлений.
	MaxNPredict          *int `json:"maxNPredict,omitempty"`          // default 16384; env fallback
	ReasoningTokenBudget *int `json:"reasoningTokenBudget,omitempty"` // nil/-1 = env fallback; 0 = close immediately; N = budget
	// R1133: жёсткий потолок окна и подсказка при принудительном закрытии thinking.
	MaxNCtx                *int    `json:"maxNCtx,omitempty"`                // 0 = no cap; nil = env fallback
	ReasoningBudgetMessage *string `json:"reasoningBudgetMessage,omitempty"` // "none"/"off"/"0"/"false" = disable; empty/nil = default/env

	// HuggingFace
	HuggingFaceToken string `json:"huggingFaceToken,omitempty"`
	HFMirror         string `json:"hfMirror,omitempty"` // e.g. https://hf-mirror.com

	// Метрики
	EnableMetrics     bool `json:"enableMetrics"`
	MetricsRetentionS int  `json:"metricsRetentionSeconds"`

	// Session 18 (2026-07-28): Reasoning/Thinking для моделей gemma-4,
	// deepseek-r1, qwen3-thinking и др. При включении — chat template
	// получает thinking_mode и парсер reasoning_content.go извлекает
	// think-блоки в отдельное поле. ReasoningBudget — max токенов на
	// размышления (0 = без лимита).
	EnableReasoning bool `json:"enableReasoning"`
	ReasoningBudget int  `json:"reasoningBudget"`

	// Round 15.1 (2026-07-30): opt-in флаг для batched parallel inference.
	// При false (default) используется Round 13 multi-slot path с serialized
	// llama_decode через inst.mu — backward compat. При true Backend создаёт
	// BatchedScheduler для каждой загруженной модели и маршрутизирует
	// streaming inference через него (ОДИН llama_decode call для N concurrent
	// requests → real GPU matmul sharing).
	//
	// CAVEAT: BatchedScheduler (Round 15.1) использует GREEDY argmax sampling
	// — temperature/top_p/top_k НЕ применяются. Это regression vs Round 13.
	// Round 15.2 добавит полный Sampler chain. Use case: best for short
	// classification/extraction workloads, не для creative generation.
	EnableBatchedParallel bool `json:"enableBatchedParallel"`

	// R1115 A+: operator-only MoE/MTP features. Default off: профиль может
	// сохранить настройки, но воркер явно откажет в load, пока функция не
	// включена оператором. Это не client-facing и не скрытый fallback.
	EnableMoECache bool `json:"enableMoECache"`
	EnableNCPUMoe  bool `json:"enableNCPUMoe"`
	EnableMTP      bool `json:"enableMTP"`
	// OperatorLoadShadow — R1115 A+: считать/валидировать plan, но не применять
	// operator-only поля; диагностика показывает mode=shadow. Default off.
	OperatorLoadShadow bool `json:"operatorLoadShadow"`

	// Round 18 P0.3 (2026-08-04): per-user parallel limit (fair-share).
	// 0 = unlimited (default, backward-compat). >0 = max parallel requests per
	// X-User-Id header (или RemoteAddr fallback, или "anonymous").
	// При превышении — HTTP 429 Too Many Requests.
	MaxParallelPerUser int `json:"maxParallelPerUser,omitempty"`

	// IdleUnloadMinutes — автоматическая выгрузка моделей из VRAM после N минут простоя.
	// 0 (по умолчанию) = автовыгрузка ВЫКЛЮЧЕНА. Модель держится в VRAM, пока:
	//   - пользователь явно не вызовет /api/models/unload или /api/profiles/* unload,
	//   - или не выключит контейнер,
	//   - или не запросит другую модель (LRU-eviction).
	// Раньше IdleUnloadManager использовал MetricsRetentionS (по дефолту 3600 секунд =
	// 60 минут) как idleTimeout, что путало метрики с автовыгрузкой и иногда вызывало
	// выгрузку через час, даже если пользователь этого не хотел.
	IdleUnloadMinutes int `json:"idleUnloadMinutes"`

	// HuggingFace CLI
	HuggingFaceCLIPath string `json:"huggingFaceCliPath,omitempty"` // путь к huggingface-cli
}

// DefaultConfig возвращает конфигурацию по умолчанию
func DefaultConfig() Config {
	chatParseEnabled := true
	toolsThinking := "auto"
	toolsStreamContent := true
	historyCompact := "auto"
	toolLoopLimit := 3
	defaultNPredictReasoning := 8192
	reasoningMinNPredict := 1024
	reasoningFallbackWithoutThinking := true
	return Config{
		Port:         18091,
		Host:         "0.0.0.0",
		MetricsPort:  18092,
		ModelsDir:    "./models",
		DownloadsDir: "",
		CacheDir:     "./cache",
		// DefaultCtxSize = 32768: достаточно для длинных диалогов
		// (system + history ~7000 токенов + user message) с запасом
		// ~25000 токенов на ответ. Предыдущее значение 8192 было
		// минимумом для OpenWebUI с tools, но для production-использования
		// с длинными сессиями этого недостаточно.
		// Можно override через CPPWORKER_CTX_SIZE, CPPWORKER_DEFAULT_CTX_SIZE
		// или config/cppworker-defaults.json.
		DefaultCtxSize:       32768,
		DefaultBatchSize:     512,
		DefaultGPULayers:     -1, // все слои на GPU
		DefaultFlashAttnType: -1,
		DefaultNUMA:          false,
		DefaultUseMmap:       true,
		DefaultUseMlock:      false,

		DefaultNThreads:          0, // auto
		DefaultNParallel:         0, // 0 = bridge default (1); >0 = multi-slot batched
		DefaultRopeFreqBase:      10000.0,
		DefaultRopeFreqScale:     1.0,
		DefaultRopeScalingType:   "none",
		DefaultRopeScalingFactor: 1.0,

		DefaultYarnExtFactor:  1.0,
		DefaultYarnAttnFactor: 1.0,
		DefaultYarnBetaFast:   32.0,
		DefaultYarnBetaSlow:   1.0,

		DefaultNoKVOffload: false,
		// R116 (2026-10-14): было "f16". Дефолт — ОТПРАВНАЯ ТОЧКА для моделей без
		// своего профиля, и он определяет, сколько памяти съест KV-cache. f16
		// вчетверо тяжелее q4_0 и вдвое тяжелее q8_0: для 27B на n_ctx=32768 это
		// ≈2 ГБ против ≈0.5 ГБ, а на длинных контекстах — разница между «влезает» и
		// «не влезает». Живая жалоба: «при запуске указана f16, что сильно ест
		// память» — оператор видел именно этот дефолт. Последнее слово остаётся за
		// профилем модели и параметром запроса (профиль побеждает дефолт —
		// проверено живьём), но модель БЕЗ профиля больше не берёт самый тяжёлый
		// режим молча.
		DefaultKVCacheType: "q8_0",
		DefaultRMSNormEps:  1e-5,

		AutoGPUDistribution:    true,
		TensorSplitStrategy:    "vram-ratio",
		DefaultMainGPU:         0,
		DefaultEnableReasoning: false, // по умолчанию выключено; пользователь включает per-model
		DefaultReasoningBudget: 0,     // 0 = без лимита; иначе макс. токенов на thinking
		DefaultRPCBackend:      "cuda",
		DefaultNoMemoryMap:     false,

		EnableMetrics:                    true,
		MetricsRetentionS:                3600,
		EnableReasoning:                  false, // Session 18: по умолчанию выключено
		ReasoningBudget:                  0,     // 0 = без лимита на thinking-токены
		ChatParseEnabled:                 &chatParseEnabled,
		ToolsThinking:                    &toolsThinking,
		ToolsStreamContent:               &toolsStreamContent,
		HistoryCompact:                   &historyCompact,
		ToolLoopLimit:                    &toolLoopLimit,
		DefaultNPredictReasoning:         &defaultNPredictReasoning,
		ReasoningMinNPredict:             &reasoningMinNPredict,
		ReasoningFallbackWithoutThinking: &reasoningFallbackWithoutThinking,

		// R172 (2026-10-18): узел раскладки переживает падение так же, как его
		// переживал отдельный контейнер (restart: unless-stopped). Причина смерти
		// при этом не прячется: exit-статус и хвост лога остаются в статусе.
		RPCServerRestart:    true,
		RPCServerIncludeCPU: true,
		RPCPeerHTTPPort:     DefaultRPCPeerHTTPPort,

		// Round 15.1: opt-in. Greedy argmax пока — НЕ для production
		// creative generation, только для тестов / classification workloads.
		EnableBatchedParallel: false,
		// Round 18 P0.3: per-user parallel limit. 0 = unlimited (backward-compat).
		// Включается через env CPPWORKER_MAX_PARALLEL_PER_USER или config.json.
		MaxParallelPerUser: 0,
		// IdleUnloadMinutes: 0 = автовыгрузка моделей ВЫКЛЮЧЕНА по умолчанию.
		// Если нужна автоматическая выгрузка после простоя, задайте явно:
		//   export CPPWORKER_IDLE_UNLOAD_MINUTES=30
		// или через JSON-конфиг: {"idleUnloadMinutes": 30}.
		IdleUnloadMinutes: 0,
	}
}

// LoadConfigFromFile загружает конфигурацию из JSON-файла.
// Файл config/cppworker-defaults.json — единый источник истины
// для дефолтных параметров. Если файл не найден — возвращаем DefaultConfig().
func LoadConfigFromFile(path string) (Config, error) {
	cfg := DefaultConfig()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil // файла нет — используем хардкод-дефолты
		}
		return cfg, fmt.Errorf("read config file %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parse config file %s: %w", path, err)
	}
	return cfg, nil
}

// LoadConfigFromEnv загружает конфигурацию из переменных окружения.
// Приоритет: env-переменные > config/cppworker-defaults.json > DefaultConfig().
func LoadConfigFromEnv() Config {
	// 1. Загружаем defaults из JSON-файла (единый источник истины)
	cfg, err := LoadConfigFromFile("config/cppworker-defaults.json")
	if err != nil {
		// Логгируем предупреждение, но продолжаем с DefaultConfig
		fmt.Fprintf(os.Stderr, "[cppbackend] WARNING: failed to load config/cppworker-defaults.json: %v — using hardcoded defaults\n", err)
		cfg = DefaultConfig()
	}

	if v := os.Getenv("CPPWORKER_PORT"); v != "" {
		cfg.Port = parseInt(v, cfg.Port)
	}
	if v := os.Getenv("CPPWORKER_HOST"); v != "" {
		cfg.Host = v
	}
	if v := os.Getenv("CPPWORKER_METRICS_PORT"); v != "" {
		cfg.MetricsPort = parseInt(v, cfg.MetricsPort)
	}
	if v := os.Getenv("CPPWORKER_MODELS_DIR"); v != "" {
		cfg.ModelsDir = v
	}
	if v := os.Getenv("CPPWORKER_DOWNLOADS_DIR"); v != "" {
		cfg.DownloadsDir = v
	}
	if v := os.Getenv("CPPWORKER_CACHE_DIR"); v != "" {
		cfg.CacheDir = v
	}
	if v := os.Getenv("CPPWORKER_CTX_SIZE"); v != "" {
		cfg.DefaultCtxSize = parseInt(v, cfg.DefaultCtxSize)
	}
	// Alias: CPPWORKER_DEFAULT_CTX_SIZE — для совместимости с
	// .env-файлами, где пользователь ожидает именно "default" ctx size.
	if v := os.Getenv("CPPWORKER_DEFAULT_CTX_SIZE"); v != "" {
		cfg.DefaultCtxSize = parseInt(v, cfg.DefaultCtxSize)
	}
	if v := os.Getenv("CPPWORKER_BATCH_SIZE"); v != "" {
		cfg.DefaultBatchSize = parseInt(v, cfg.DefaultBatchSize)
	}
	if v := os.Getenv("CPPWORKER_GPU_LAYERS"); v != "" {
		cfg.DefaultGPULayers = parseInt(v, cfg.DefaultGPULayers)
	}
	if v := os.Getenv("CPPWORKER_FLASH_ATTN_TYPE"); v != "" {
		cfg.DefaultFlashAttnType = parseInt(v, cfg.DefaultFlashAttnType)
	} else if v := os.Getenv("CPPWORKER_FLASH_ATTN"); v != "" {
		// Legacy alias: CPPWORKER_FLASH_ATTN=0 → disabled, 1 → enabled (type 1)
		switch strings.ToLower(v) {
		case "0", "false", "no", "off":
			cfg.DefaultFlashAttnType = 0
		case "1", "true", "yes", "on":
			cfg.DefaultFlashAttnType = 1
		default:
			cfg.DefaultFlashAttnType = parseInt(v, cfg.DefaultFlashAttnType)
		}
	}
	if v := os.Getenv("CPPWORKER_NUMA"); v != "" {
		cfg.DefaultNUMA = v == "1" || strings.ToLower(v) == "true"
	}
	if v := os.Getenv("CPPWORKER_USE_MMAP"); v != "" {
		cfg.DefaultUseMmap = v == "1" || strings.ToLower(v) == "true"
	}
	if v := os.Getenv("CPPWORKER_USE_MLOCK"); v != "" {
		cfg.DefaultUseMlock = v == "1" || strings.ToLower(v) == "true"
	}

	// Потоки CPU
	if v := os.Getenv("CPPWORKER_N_THREADS"); v != "" {
		cfg.DefaultNThreads = parseInt(v, cfg.DefaultNThreads)
	}

	// Round 12: n_parallel для batched generation.
	// 0 = bridge default (=1), 1..8 = multi-slot batched. -1 в env = 0 (legacy).
	if v := os.Getenv("CPPWORKER_N_PARALLEL"); v != "" {
		if n := parseInt(v, cfg.DefaultNParallel); n >= 0 {
			cfg.DefaultNParallel = n
		}
	}

	// RoPE параметры
	if v := os.Getenv("CPPWORKER_ROPE_FREQ_BASE"); v != "" {
		cfg.DefaultRopeFreqBase = parseFloat(v, cfg.DefaultRopeFreqBase)
	}
	if v := os.Getenv("CPPWORKER_ROPE_FREQ_SCALE"); v != "" {
		cfg.DefaultRopeFreqScale = parseFloat(v, cfg.DefaultRopeFreqScale)
	}
	if v := os.Getenv("CPPWORKER_ROPE_SCALING_TYPE"); v != "" {
		cfg.DefaultRopeScalingType = v
	}
	if v := os.Getenv("CPPWORKER_ROPE_SCALING_FACTOR"); v != "" {
		cfg.DefaultRopeScalingFactor = parseFloat(v, cfg.DefaultRopeScalingFactor)
	}

	// YaRN
	if v := os.Getenv("CPPWORKER_YARN_EXT_FACTOR"); v != "" {
		cfg.DefaultYarnExtFactor = parseFloat(v, cfg.DefaultYarnExtFactor)
	}
	if v := os.Getenv("CPPWORKER_YARN_ATTN_FACTOR"); v != "" {
		cfg.DefaultYarnAttnFactor = parseFloat(v, cfg.DefaultYarnAttnFactor)
	}
	if v := os.Getenv("CPPWORKER_YARN_BETA_FAST"); v != "" {
		cfg.DefaultYarnBetaFast = parseFloat(v, cfg.DefaultYarnBetaFast)
	}
	if v := os.Getenv("CPPWORKER_YARN_BETA_SLOW"); v != "" {
		cfg.DefaultYarnBetaSlow = parseFloat(v, cfg.DefaultYarnBetaSlow)
	}

	// KV Cache
	if v := os.Getenv("CPPWORKER_NO_KV_OFFLOAD"); v != "" {
		cfg.DefaultNoKVOffload = v == "1" || strings.ToLower(v) == "true"
	}
	if v := os.Getenv("CPPWORKER_KV_CACHE_TYPE"); v != "" {
		cfg.DefaultKVCacheType = v
	}

	// Нормализация
	if v := os.Getenv("CPPWORKER_RMS_NORM_EPS"); v != "" {
		cfg.DefaultRMSNormEps = parseFloat(v, cfg.DefaultRMSNormEps)
	}

	// Multi-GPU
	if v := os.Getenv("CPPWORKER_MAIN_GPU"); v != "" {
		cfg.DefaultMainGPU = parseInt(v, cfg.DefaultMainGPU)
	}
	if v := os.Getenv("CPPWORKER_RPC_BACKEND"); v != "" {
		cfg.DefaultRPCBackend = v
	}
	if v := os.Getenv("CPPWORKER_NO_MEMORY_MAP"); v != "" {
		cfg.DefaultNoMemoryMap = v == "1" || strings.ToLower(v) == "true"
	}

	// HuggingFace
	if v := os.Getenv("HF_TOKEN"); v != "" {
		cfg.HuggingFaceToken = v
	}
	if v := os.Getenv("HF_MIRROR"); v != "" {
		cfg.HFMirror = v
	}

	// GPU Distribution
	if v := os.Getenv("CPPWORKER_AUTO_GPU_DIST"); v != "" {
		cfg.AutoGPUDistribution = v == "1" || strings.ToLower(v) == "true"
	}
	if v := os.Getenv("CPPWORKER_TENSOR_SPLIT_STRATEGY"); v != "" {
		cfg.TensorSplitStrategy = v
	}

	// Метрики
	if v := os.Getenv("CPPWORKER_ENABLE_METRICS"); v != "" {
		cfg.EnableMetrics = v == "1" || strings.ToLower(v) == "true"
	}

	// Round 16 (2026-07-30): reasoning/thinking env vars.
	// Раньше DefaultEnableReasoning/EnableReasoning были только в JSON
	// конфиге. Теперь можно управлять через env — это критично для
	// docker-compose deployments, где хочется globally задать policy
	// (например, OFF для tool use workloads) без per-model overrides.
	//
	// DefaultEnableReasoning (env CPPWORKER_DEFAULT_ENABLE_REASONING) —
	// default для всех моделей, которые НЕ задают enableReasoning в load
	// request. Default = false (reasoning OFF) — backward compat.
	if v := os.Getenv("CPPWORKER_DEFAULT_ENABLE_REASONING"); v != "" {
		cfg.DefaultEnableReasoning = v == "1" || strings.ToLower(v) == "true"
	}
	// DefaultReasoningBudget (env CPPWORKER_DEFAULT_REASONING_BUDGET) —
	// max tokens for thinking (0 = no limit). Default = 0.
	if v := os.Getenv("CPPWORKER_DEFAULT_REASONING_BUDGET"); v != "" {
		cfg.DefaultReasoningBudget = parseInt(v, cfg.DefaultReasoningBudget)
	}
	// EnableReasoning (env CPPWORKER_ENABLE_REASONING) — runtime override
	// для Config.EnableReasoning (для backward compat — изначально
	// cppworker стартовал без JSON, было только env).
	if v := os.Getenv("CPPWORKER_ENABLE_REASONING"); v != "" {
		cfg.EnableReasoning = v == "1" || strings.ToLower(v) == "true"
	}
	// ReasoningBudget (env CPPWORKER_REASONING_BUDGET) — max tokens.
	if v := os.Getenv("CPPWORKER_REASONING_BUDGET"); v != "" {
		cfg.ReasoningBudget = parseInt(v, cfg.ReasoningBudget)
	}

	// R1129: структурный парсер чата. Переменная остаётся bootstrap/fallback;
	// значение из WebUI/API сохраняется в runtime-overrides и применяется после env.
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_CHAT_PARSE"))); v != "" {
		enabled := true
		switch v {
		case "0", "off", "false", "no", "legacy":
			enabled = false
		}
		cfg.ChatParseEnabled = &enabled
	}
	// R1129: tools/reasoning/history — те же behavior-переменные, постепенно
	// переезжающие в API/WebUI. Env здесь — bootstrap/fallback.
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_TOOLS_THINKING"))); v != "" {
		switch v {
		case "auto", "on", "off":
			cfg.ToolsThinking = &v
		}
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_TOOLS_STREAM_CONTENT"))); v != "" {
		enabled := true
		switch v {
		case "0", "off", "false", "no":
			enabled = false
		}
		cfg.ToolsStreamContent = &enabled
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_HISTORY_COMPACT"))); v != "" {
		switch v {
		case "auto", "on", "off":
			cfg.HistoryCompact = &v
		}
	}
	if v := strings.TrimSpace(os.Getenv("CPPWORKER_TOOL_LOOP_LIMIT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			cfg.ToolLoopLimit = &n
		}
	}
	if v := strings.TrimSpace(os.Getenv("CPPWORKER_DEFAULT_N_PREDICT_REASONING")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.DefaultNPredictReasoning = &n
		}
	}
	if v := strings.TrimSpace(os.Getenv("CPPWORKER_REASONING_MIN_N_PREDICT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			if n < 0 {
				n = 0
			}
			cfg.ReasoningMinNPredict = &n
		}
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING"))); v != "" {
		enabled := true
		switch v {
		case "0", "false", "off", "no":
			enabled = false
		}
		cfg.ReasoningFallbackWithoutThinking = &enabled
	}
	if v := strings.TrimSpace(os.Getenv("CPPWORKER_MAX_N_PREDICT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.MaxNPredict = &n
		}
	}
	if v := strings.TrimSpace(os.Getenv("CPPWORKER_REASONING_TOKEN_BUDGET")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			if n < 0 {
				n = -1
			}
			cfg.ReasoningTokenBudget = &n
		}
	}
	if v := strings.TrimSpace(os.Getenv("CPPWORKER_MAX_N_CTX")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			cfg.MaxNCtx = &n
		}
	}
	if v := os.Getenv("CPPWORKER_REASONING_BUDGET_MESSAGE"); v != "" {
		cfg.ReasoningBudgetMessage = &v
	}

	// Round 15.1: opt-in flag для batched parallel inference.
	// Default = false (Round 13 multi-slot path — backward compat).
	// Включение требует parallel >= 2 при load (см. LoadModelOpts).
	if v := os.Getenv("CPPWORKER_ENABLE_BATCHED_PARALLEL"); v != "" {
		cfg.EnableBatchedParallel = v == "1" || strings.ToLower(v) == "true"
	}
	if v := os.Getenv("CPPWORKER_ENABLE_MOE_CACHE"); v != "" {
		cfg.EnableMoECache = v == "1" || strings.ToLower(v) == "true"
	}
	if v := os.Getenv("CPPWORKER_ENABLE_N_CPU_MOE"); v != "" {
		cfg.EnableNCPUMoe = v == "1" || strings.ToLower(v) == "true"
	}
	if v := os.Getenv("CPPWORKER_ENABLE_MTP"); v != "" {
		cfg.EnableMTP = v == "1" || strings.ToLower(v) == "true"
	}
	if v := os.Getenv("CPPWORKER_OPERATOR_LOAD_SHADOW"); v != "" {
		cfg.OperatorLoadShadow = v == "1" || strings.ToLower(v) == "true"
	}

	// Idle unload (автовыгрузка моделей).
	// Значение по умолчанию 0 = ВЫКЛЮЧЕНО. Если задано N — модели выгружаются
	// после N минут простоя (отсчёт от последнего использования).
	if v := os.Getenv("CPPWORKER_IDLE_UNLOAD_MINUTES"); v != "" {
		cfg.IdleUnloadMinutes = parseInt(v, cfg.IdleUnloadMinutes)
	}

	// Round 15.1: opt-in флаг для batched parallel inference. Default = false
	// (Round 13 multi-slot path — backward compat). Включение — только для
	// workloads где greedy argmax acceptable.
	if v := os.Getenv("CPPWORKER_ENABLE_BATCHED_PARALLEL"); v != "" {
		cfg.EnableBatchedParallel = v == "1" || strings.ToLower(v) == "true"
	}

	// Round 18 P0.3 (2026-08-04): per-user parallel admission.
	// 0 = unlimited (default, backward-compat). >0 = max parallel requests per user.
	// При превышении — HTTP 429 с сообщением "exceeded MaxParallelPerUser=N".
	if v := os.Getenv("CPPWORKER_MAX_PARALLEL_PER_USER"); v != "" {
		if n := parseInt(v, cfg.MaxParallelPerUser); n >= 0 {
			cfg.MaxParallelPerUser = n
		}
	}

	// R123 (2026-10-16, пункт 2): узел раскладки (донор) внутри cppworker.
	//
	// cppworker сам поднимает llama.cpp rpc-server дочерним процессом — вместо
	// отдельного контейнера ol-rpc-server. Порт по умолчанию 50052 (совпадает с
	// docker-compose.rpc-node.yml и правилами фаервола стенда).
	if v := os.Getenv("CPPWORKER_RPC_SERVER_ENABLED"); v != "" {
		cfg.RPCServerEnabled = v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "yes")
	}
	if v := os.Getenv("CPPWORKER_RPC_SERVER_BIND"); strings.TrimSpace(v) != "" {
		cfg.RPCServerBind = strings.TrimSpace(v)
	}
	if v := os.Getenv("CPPWORKER_RPC_SERVER_PORT"); v != "" {
		if n := parseInt(v, cfg.RPCServerPort); n > 0 && n <= 65535 {
			cfg.RPCServerPort = n
		}
	}
	// R171 (2026-10-17): адрес ВНЕШНЕГО узла раскладки (отдельный контейнер).
	if v := os.Getenv("CPPWORKER_RPC_EXTERNAL_ADDR"); strings.TrimSpace(v) != "" {
		cfg.RPCServerExternalAddr = strings.TrimSpace(v)
	}
	if v := os.Getenv("CPPWORKER_RPC_SERVER_BIN"); strings.TrimSpace(v) != "" {
		cfg.RPCServerBin = strings.TrimSpace(v)
	}
	// R172 (2026-10-18): наблюдаемость и живучесть ВСТРОЕННОГО узла.
	//
	// Debug — только по явному требованию: включает GGML_RPC_DEBUG (построчный
	// лог протокола на сервере) и заметно замедляет загрузку модели.
	// Restart — наоборот, по умолчанию включён (DefaultConfig), потому что
	// отдельный контейнер узла жил с restart: unless-stopped, а дочерний процесс
	// умирал навсегда; отключить можно значением 0/false/no.
	if v := os.Getenv("CPPWORKER_RPC_SERVER_DEBUG"); strings.TrimSpace(v) != "" {
		cfg.RPCServerDebug = v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "yes")
	}
	if v := os.Getenv("CPPWORKER_RPC_SERVER_RESTART"); strings.TrimSpace(v) != "" {
		cfg.RPCServerRestart = !(v == "0" || strings.EqualFold(v, "false") || strings.EqualFold(v, "no"))
	}
	if v := os.Getenv("CPPWORKER_RPC_SERVER_INCLUDE_CPU"); strings.TrimSpace(v) != "" {
		cfg.RPCServerIncludeCPU = !(v == "0" || strings.EqualFold(v, "false") || strings.EqualFold(v, "no"))
	}
	if v := os.Getenv("CPPWORKER_RPC_SERVER_DEVICES"); strings.TrimSpace(v) != "" {
		var devices []string
		for _, part := range strings.Split(v, ",") {
			if name := strings.TrimSpace(part); name != "" {
				devices = append(devices, name)
			}
		}
		cfg.RPCServerDevices = devices
	}
	if v := os.Getenv("CPPWORKER_RPC_PEER_HTTP_PORT"); strings.TrimSpace(v) != "" {
		if n := parseInt(v, cfg.RPCPeerHTTPPort); n >= 0 && n <= 65535 {
			cfg.RPCPeerHTTPPort = n
		}
	}
	if cfg.RPCServerBind == "" {
		cfg.RPCServerBind = DefaultRPCServerBind
	}
	if cfg.RPCServerPort == 0 {
		cfg.RPCServerPort = DefaultRPCServerPort
	}
	if cfg.RPCServerBin == "" {
		cfg.RPCServerBin = DefaultRPCServerBin
	}

	return cfg
}

// Validate проверяет конфигурацию на корректность
func (c Config) Validate() error {
	if c.Port <= 0 || c.Port > 65535 {
		return fmt.Errorf("invalid port: %d", c.Port)
	}
	if c.ModelsDir == "" {
		return fmt.Errorf("modelsDir is required")
	}
	if c.DefaultCtxSize < 256 {
		return fmt.Errorf("defaultCtxSize must be >= 256, got %d", c.DefaultCtxSize)
	}
	if c.DefaultBatchSize < 1 {
		return fmt.Errorf("defaultBatchSize must be >= 1, got %d", c.DefaultBatchSize)
	}
	return nil
}

// LoadDotEnvFile загружает переменные из .env файла в окружение.
// Поддерживает:
//   - Комментарии (строки, начинающиеся с #)
//   - Пустые строки
//   - Значения с = и без кавычек
//   - Маппинг LLAMA_* → CPPWORKER_* для совместимости с LoadConfigFromEnv
func LoadDotEnvFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Удаляем инлайн-комментарии (если # после пробела)
		if idx := strings.Index(line, " #"); idx > 0 {
			line = line[:idx]
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(parts[1])

		// Уже установленные переменные не перезаписываем
		if os.Getenv(key) != "" {
			continue
		}
		os.Setenv(key, value)

		// Маппинг LLAMA_* → CPPWORKER_* для LoadConfigFromEnv
		mappedKey := mapLlamaToCppWorkerEnv(key)
		if mappedKey != "" && os.Getenv(mappedKey) == "" {
			os.Setenv(mappedKey, value)
		}
	}
	return scanner.Err()
}

// mapLlamaToCppWorkerEnv — маппинг переменных LLAMA_* → CPPWORKER_*
func mapLlamaToCppWorkerEnv(key string) string {
	mapping := map[string]string{
		"LLAMA_HTTP_PORT":           "CPPWORKER_PORT",
		"LLAMA_WRITE_TIMEOUT":       "CPPWORKER_WRITE_TIMEOUT",
		"LLAMA_GRPC_PORT":           "", // grpc порт отдельно
		"LLAMA_MODELS_DIR":          "CPPWORKER_MODELS_DIR",
		"LLAMA_CTX_SIZE":            "CPPWORKER_CTX_SIZE",
		"LLAMA_BATCH_SIZE":          "CPPWORKER_BATCH_SIZE",
		"LLAMA_N_GPU_LAYERS":        "CPPWORKER_GPU_LAYERS",
		"LLAMA_FLASH_ATTN":          "CPPWORKER_FLASH_ATTN",
		"LLAMA_NUMA":                "CPPWORKER_NUMA",
		"LLAMA_MMAP":                "CPPWORKER_USE_MMAP",
		"LLAMA_MLOCK":               "CPPWORKER_USE_MLOCK",
		"LLAMA_MAIN_GPU":            "CPPWORKER_MAIN_GPU",
		"LLAMA_THREADS":             "CPPWORKER_N_THREADS",
		"LLAMA_ROPE_FREQ_BASE":      "CPPWORKER_ROPE_FREQ_BASE",
		"LLAMA_ROPE_FREQ_SCALE":     "CPPWORKER_ROPE_FREQ_SCALE",
		"LLAMA_CACHE_TYPE_K":        "CPPWORKER_KV_CACHE_TYPE",
		"LLAMA_CACHE_TYPE_V":        "",
		"LLAMA_RMS_NORM_EPS":        "CPPWORKER_RMS_NORM_EPS",
		"LLAMA_TENSOR_SPLIT":        "",
		"LLAMA_IDLE_UNLOAD":         "",
		"LLAMA_ENFORCE_REPLICATION": "",
		"NODE_NAME":                 "",
		"BALANCER_URL":              "",
		"AGENT_ENABLED":             "",
		"AGENT_PORT":                "",
		"AGENT_COLLECT_INTERVAL":    "",
		"AGENT_HEARTBEAT_INTERVAL":  "",
		"AGENT_TIMEOUT":             "",
		"API_TOKEN":                 "",
		"RPC_COORDINATOR_URL":       "",
		"RPC_WORKER_PORT":           "",
		"NODE_LABELS":               "",
	}
	if mapped, ok := mapping[key]; ok {
		return mapped
	}
	return ""
}

// SaveConfigToDotEnv сохраняет конфигурацию в .env файл
func (c Config) SaveConfigToDotEnv(path string) error {
	var sb strings.Builder
	sb.WriteString("# CppWorker (llama.cpp) configuration\n")
	sb.WriteString(fmt.Sprintf("LLAMA_HTTP_PORT=%d\n", c.Port))
	sb.WriteString(fmt.Sprintf("LLAMA_MODELS_DIR=%s\n", c.ModelsDir))
	sb.WriteString(fmt.Sprintf("LLAMA_CTX_SIZE=%d\n", c.DefaultCtxSize))
	sb.WriteString(fmt.Sprintf("LLAMA_BATCH_SIZE=%d\n", c.DefaultBatchSize))
	sb.WriteString(fmt.Sprintf("LLAMA_N_GPU_LAYERS=%d\n", c.DefaultGPULayers))
	sb.WriteString(fmt.Sprintf("LLAMA_FLASH_ATTN_TYPE=%d\n", c.DefaultFlashAttnType))
	sb.WriteString(fmt.Sprintf("LLAMA_NUMA=%v\n", c.DefaultNUMA))
	sb.WriteString(fmt.Sprintf("LLAMA_MMAP=%v\n", c.DefaultUseMmap))
	sb.WriteString(fmt.Sprintf("LLAMA_MLOCK=%v\n", c.DefaultUseMlock))
	sb.WriteString(fmt.Sprintf("LLAMA_MAIN_GPU=%d\n", c.DefaultMainGPU))
	sb.WriteString(fmt.Sprintf("LLAMA_THREADS=%d\n", c.DefaultNThreads))
	sb.WriteString(fmt.Sprintf("LLAMA_RMS_NORM_EPS=%f\n", c.DefaultRMSNormEps))
	return os.WriteFile(path, []byte(sb.String()), 0644)
}

func parseInt(s string, defaultVal int) int {
	v, err := strconv.Atoi(s)
	if err != nil {
		return defaultVal
	}
	return v
}

func parseFloat(s string, defaultVal float64) float64 {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return defaultVal
	}
	return v
}

// ResolveDownloadsDir — куда качать файлы (R863).
//
// ПРОБЛЕМА. downloadsDir по умолчанию был "./downloads" — то есть каталог
// ВНУТРИ контейнера (на записываемом слое). На Windows/Docker Desktop это
// раздувает vhdx: файл модели на 16 ГБ остаётся в слое даже после удаления, и
// освободить место можно только сжатием виртуального диска
// (Optimize-VHD/diskpart compact). Модели при этом лежат на bind-томе
// (../models), а временные загрузки — в vhdx: ровно та асимметрия, из-за
// которой «удалил модель — место не вернулось».
//
// РЕШЕНИЕ (в коде, а не настройкой стенда): если путь не задан ЯВНО, качаем в
// <modelsDir>/.downloads — на ТОМ ЖЕ томе, что и модели. Тогда удаление файла
// освобождает место владельцу тома (на Windows — каталогу на диске C:, а не
// vhdx), и поведение одинаково на любом стенде. Явный downloadsDir/env
// CPPWORKER_DOWNLOADS_DIR остаётся: оператор может вынести загрузки на отдельный
// быстрый диск.
//
// ПОЧЕМУ ".downloads" С ТОЧКОЙ: каталог не должен попадать в инвентарь моделей
// (сканер пропускает скрытые каталоги) и не должен выглядеть как модель.
//
// Возвращаемое значение не пустое: при пустом modelsDir остаётся прежнее
// "./downloads" — совместимость со старым конфигом.
func (c Config) ResolveDownloadsDir() string {
	dir := strings.TrimSpace(c.DownloadsDir)
	// "./downloads" — исторический дефолт (раньше писался в config.json/дефолт);
	// считаем его «не задан», иначе фикс не доедет до уже настроенных стендов.
	if dir == "" || filepath.Clean(dir) == "downloads" {
		models := strings.TrimSpace(c.ModelsDir)
		if models == "" {
			return "./downloads"
		}
		return filepath.Join(models, ".downloads")
	}
	return dir
}
