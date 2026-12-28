package types

import (
	"strings"
	"time"
)

// Состояния модели в том виде, в каком они уходят КЛИЕНТУ (cppworker `state`
// в /api/models, `status` модели в /api/v1/gguf/backends, state в /api/ps).
//
// Не путать с типом ModelState в model_state.go: там внутренние состояния
// балансера (LOADED/LOADING/…, верхний регистр) для warmup-логики. Здесь —
// строчные значения, которые исторически отдаёт llama.cpp-стек, и менять их
// нельзя: их читают WebUI и внешние клиенты.
const (
	// WireStateLoaded — модель в памяти и обслуживает запросы.
	WireStateLoaded = "loaded"
	// WireStateLoading — загрузка в полёте: модель ещё НЕ обслуживает запросы.
	WireStateLoading = "loading"
	// WireStateError — загрузка провалилась.
	WireStateError = "error"
)

// NormalizeModelState — R119: свести `state` модели cppworker к трём понятным
// значениям (WireState*).
//
// ЗАЧЕМ общий helper. Строку состояния отдаёт cppworker (`state` в /api/models),
// и до R119 каждый потребитель толковал её по-своему:
//   - поллер балансера считал пустое значение «loaded» (llamacpp_metrics_poller.go);
//   - хендлер /api/v1/gguf/backends вообще не смотрел на state и жёстко рисовал
//     «loaded» (gguf_backends_handler.go);
//   - /api/ps показывал loading-модель как running (llamacpp_handlers_readonly.go).
//
// Живой дефект (2026-10-15, стенд): cppworker сообщал state="loading",
// context_size=0, а WebUI писал «загружено» — оператор не видел ни загрузки,
// ни провала и слал запросы в пустоту.
//
// Пустое значение трактуется как loaded намеренно: старые сборки cppworker
// state не отдавали, и «потерять» реально загруженную модель хуже, чем показать
// её загруженной.
func NormalizeModelState(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "":
		return WireStateLoaded
	case "ready", "loaded":
		return WireStateLoaded
	case "loading":
		return WireStateLoading
	case "error", "failed":
		return WireStateError
	default:
		return strings.ToLower(strings.TrimSpace(state))
	}
}

// ModelStateUsable — R119: обслуживает ли модель запросы ПРЯМО СЕЙЧАС.
//
// Единственный критерий: state нормализуется в loaded. Модель, которая ещё
// грузится (или уже падает), не «загружена» ни для клиента, ни для выбора
// бэкенда, ни для счётчика загруженных моделей.
func ModelStateUsable(state string) bool {
	return NormalizeModelState(state) == WireStateLoaded
}

// RPCNodeStatus — состояние узла раскладки (rpc-server) на самом бэкенде.
//
// R133 (2026-10-16): приходит из /api/models cppworker (поле rpc_server, тот же
// снимок, что отдаёт супервизор дочернего процесса). Балансер назначает роль
// donor — и обязан видеть, что узел действительно поднялся: «enabled» — это
// желание, «running» — процесс, «listening» — порт. Три разных утверждения,
// которые раньше были неотличимы снаружи.
type RPCNodeStatus struct {
	Enabled   bool   `json:"enabled"`
	Running   bool   `json:"running"`
	Listening bool   `json:"listening"`
	Port      int    `json:"port,omitempty"`
	Addr      string `json:"addr,omitempty"`
	PID       int    `json:"pid,omitempty"`
	Restarts  int    `json:"restarts,omitempty"`
	LastError string `json:"lastError,omitempty"`
}

// LlamaCppMetrics - метрики llama.cpp бэкенда
type LlamaCppMetrics struct {
	// MaxVRAMNCtx — макс. n_ctx, помещающийся в VRAM (из /api/models cppworker).
	// Используется preflight_nctx для оценки возможности reload без round-trip.
	// 0 = неизвестно (poller ещё не опросил бэкенд) ИЛИ веса не влезают —
	// различает VramKnown (R83 §9.2).
	MaxVRAMNCtx int `json:"maxVramNCtx"`
	// R857 (2026-12-04): жёсткий потолок окна воркера (CPPWORKER_MAX_N_CTX) из
	// /api/models. 0 = потолок не задан. Это политика воркера, а не наша оценка:
	// балансер обязан урезать заявку клиента до этого числа, иначе планирует
	// перезагрузку до 65536, воркер применяет 32768, и клиент ждёт полный
	// unload+load ради already_loaded.
	MaxNCtx int `json:"maxNCtx"`
	// R593 (2026-11-19): «тень» резерва VRAM — потолок окна БЕЗ резерва под
	// compute-buffer (так его считает C-мост) и размер резерва, вычтенного из
	// MaxVRAMNCtx. Решения принимаются по MaxVRAMNCtx; эти числа нужны оператору:
	// на 27B/A10 (2026-11-19) окно 201216 при безрезервном потолке 251254 оставило
	// 414 MB свободной VRAM из 22 502, и декод упал с `code 1`.
	MaxVRAMNCtxUnreserved int `json:"maxVramNCtxUnreserved"`
	VRAMReserveMB         int `json:"vramReserveMB"`
	// VramKnown — cppworker сообщил, что VRAM ему известна (top-level
	// `vram_known` в /api/models, R83). Вместе с MaxVRAMNCtx==0 означает «веса
	// модели не помещаются в VRAM ни при каком gpu_layers»: reload бессмыслен, и
	// preflight обязан отказать с причиной, а не гнать клиента в reload.
	VramKnown       bool   `json:"vramKnown"`
	AvailableVRAMMB uint64 `json:"availableVramMb"`
	TotalVRAMMB     uint64 `json:"totalVramMb"`
	// R115: состав ёмкости. AvailableVRAMMB — ИТОГ (локальная карта + узлы
	// раскладки, так его считает memfit в cppworker), и по одному числу балансер
	// не может отличить «8 ГБ на карте» от «8 ГБ карты + 7 ГБ удалённого узла».
	// Разница существенна: во втором случае половина слоёв считается по сети, и
	// узел может отвалиться. Поля приходят из /api/models cppworker (R115).
	RPCEnabled       bool     `json:"rpcEnabled"`
	RPCServersActive []string `json:"rpcServersActive"`
	VramLocalFreeMB  uint64   `json:"vramLocalFreeMb"`
	VramRemoteFreeMB uint64   `json:"vramRemoteFreeMb"`
	VramRemoteNodes  int      `json:"vramRemoteNodes"`
	// R132 (2026-10-16): откуда вклад узлов в бюджет у СПРАВОЧНЫХ путей:
	// none (узлы на этом пути не опрашивались) | cache (последний собранный
	// снимок) | probed (узлы спрошены). Без этого «0 МБ узлов» и «узлы не
	// измерялись» в панели выглядят одинаково.
	VramRemoteSource string `json:"vramRemoteSource,omitempty"`
	// R348 (2026-10-31): ПОСЛЕДНИЙ ИЗМЕРЕННЫЙ вклад узлов раскладки — отдельно от
	// текущего (VramRemoteFreeMB/VramRemoteNodes).
	//
	// ЗАЧЕМ. Снимок узлов живёт 30 с (rpcDeviceTTL), после чего справочный путь
	// честно отдаёт 0 — протухшее нельзя выдавать за текущую ёмкость (R132). Но в
	// панели «0 МБ узлов» и «7 ГБ донора, измеренные 10 минут назад» тогда
	// неотличимы, и вопрос «влезет ли модель в две карты» остаётся без ответа.
	//
	// Эти поля только для показа: в решениях о загрузке не участвуют.
	VramRemoteLastKnownFreeMB  uint64 `json:"vramRemoteLastKnownFreeMb,omitempty"`
	VramRemoteLastKnownTotalMB uint64 `json:"vramRemoteLastKnownTotalMb,omitempty"`
	VramRemoteLastKnownNodes   int    `json:"vramRemoteLastKnownNodes,omitempty"`
	VramRemoteLastKnownAgeSec  int64  `json:"vramRemoteLastKnownAgeSec,omitempty"`
	// RPCNode — состояние СОБСТВЕННОГО узла раскладки ЭТОГО бэкенда (R133).
	// Донор поднимает rpc-server по приказу балансера (роль donor) и обязан
	// отчитываться: поднят ли процесс, слушается ли порт, какая ошибка. Иначе
	// роль в панели — это команда в пустоту, а «поднят» путается с «доступен».
	RPCNode         *RPCNodeStatus `json:"rpcNode,omitempty"`
	ModelMaxContext int            `json:"modelMaxContext"`
	// === Round 37 (2026-08-18): auto-adapt n_ctx 3-tier fields ===
	// Populated from /api/models → feasible_max_context / gguf_max_context.
	// 0 = unknown (cppworker didn't report — pre-Round 37 build).
	// Used by preflight resolveModelMaxContext v2 for auto-relax when
	// profile is conservative.
	MaxFeasibleContext int `json:"maxFeasibleContext"`
	GGUFMaxContext     int `json:"ggufMaxContext"`
	// R872: различение «нет числа» / «не влезает» / «частичная раскладка»
	// на верхнем уровне (fallback, когда per-model записи ещё нет).
	MaxFeasibleExactContext int             `json:"maxFeasibleExactContext,omitempty"`
	FeasiblePartialOnly     bool            `json:"feasiblePartialOnly,omitempty"`
	FeasibleKnown           bool            `json:"feasibleKnown,omitempty"`
	FeasibleDoesNotFit      bool            `json:"feasibleDoesNotFit,omitempty"`
	LoadedModels            []LlamaCppModel `json:"loadedModels"`
	// LoadingModels — модели, которые сейчас в процессе загрузки (State="loading").
	// Заполняется из cppworker /api/models/load/progress (либо из notifyModelLoaded callback).
	// Используется UI (монитор, вкладка бэкендов, GGUF-таб) для отображения
	// спиннера и elapsed-time «Загружается model-name 25s».
	// При переходе State=loaded элемент перемещается в LoadedModels, при
	// State=error — остаётся здесь до следующего poll с error-полем.
	LoadingModels   []LlamaCppModel `json:"loadingModels,omitempty"`
	AvailableModels []LlamaCppModel `json:"availableModels,omitempty"`
	// R342 (2026-10-30): omitempty у ПОКАЗЫВАЕМЫХ полей.
	//
	// Живой дефект (аудит docs/plans/archive/2026-10-30-abort-and-metrics-audit.md):
	// блок llamaCpp отдаётся в /api/v1/cluster для каждого бэкенда, и нули этих
	// полей в JSON всегда присутствовали. WebUI проверяет `!== undefined` — то есть
	// ноль считался НАСТОЯЩИМ значением и перекрывал правильные данные из ollama.*:
	// Monitor во время генерации показывал «0 активных запросов» и RPS=0.
	// С omitempty нулевое значение не сериализуется, и фолбэк WebUI работает.
	ActiveRequests    int     `json:"activeRequests,omitempty"`
	TotalRequests     int64   `json:"totalRequests"`
	AvgResponseTime   float64 `json:"avgResponseTime,omitempty"` // ms
	RequestsPerSecond float64 `json:"requestsPerSecond,omitempty"`
	FreeSlots         int     `json:"freeSlots,omitempty"`
	AvailableSlots    int     `json:"availableSlots,omitempty"`
	MaxModels         int     `json:"maxModels"`
	MaxConcurrentReqs int     `json:"maxConcurrentReqs"`
}

// MTPStats — R1154: helper-status и acceptance counters из cppworker.
type MTPStats struct {
	Active    bool   `json:"active"`
	Requests  uint64 `json:"requests"`
	Drafted   uint64 `json:"drafted"`
	Accepted  uint64 `json:"accepted"`
	Generated uint64 `json:"generated"`
}

// LlamaCppModel - информация о модели llama.cpp
// BatchedSessionStatus is the balancer-visible copy of cppworker's per-session
// batched-scheduler telemetry (R1218 worker side, R1241 balancer side).
type BatchedSessionStatus struct {
	ID               uint64     `json:"id"`
	SeqID            int32      `json:"seqId"`
	Phase            string     `json:"phase"`
	PromptTokens     int        `json:"promptTokens"`
	GeneratedTokens  int        `json:"generatedTokens"`
	MaxTokens        int        `json:"maxTokens"`
	PrefillDone      bool       `json:"prefillDone"`
	Reasoning        bool       `json:"reasoning,omitempty"`
	MTPReady         bool       `json:"mtpReady,omitempty"`
	StartedAt        *time.Time `json:"startedAt,omitempty"`
	LastTokenAt      *time.Time `json:"lastTokenAt,omitempty"`
	LastActivityUnix int64      `json:"lastActivityUnix,omitempty"`
}

type LlamaCppModel struct {
	Name          string `json:"name"`
	Path          string `json:"path,omitempty"`
	Size          uint64 `json:"size"`      // bytes
	VRAMUsage     uint64 `json:"vramUsage"` // MB
	RAMUsage      uint64 `json:"ramUsage"`  // MB
	ContextLength int    `json:"contextLength"`
	BatchSize     int    `json:"batchSize"`
	NumGPULayers  int    `json:"numGpuLayers"`
	Quantization  string `json:"quantization"`
	State         string `json:"state"` // "loaded", "loading", "error"
	// Parallel — R83 (2026-09-29): число параллельных слотов модели (n_parallel).
	//
	// Зачем. Балансер не знал реальную вместимость модели и держал
	// MaxConcurrentReqs=1, то есть СЕРИАЛИЗОВАЛ запросы, даже когда модель
	// загружена с parallel=2/3 и готова обслуживать их одновременно (проверено
	// напрямую: два одновременных запроса при parallel=2 — оба 200). Теперь
	// значение приходит из /api/models и синхронизирует вместимость бэкенда.
	Parallel int `json:"parallel,omitempty"`
	// MaxSlots — сколько слотов cppworker РЕАЛЬНО завёл (`max_slots` в /api/models).
	// Для однослотовой модели это 1 (а не 0), поэтому именно это поле годится как
	// источник вместимости бэкенда.
	MaxSlots int `json:"maxSlots,omitempty"`
	// ContextPerSeq — R83-fix (2026-09-30): окно ОДНОГО слота
	// (`context_per_seq` в /api/models = n_ctx_seq у llama.cpp).
	//
	// ЗАЧЕМ. ContextLength — СУММАРНОЕ окно, которое слоты делят между собой
	// (llama.cpp при kv_unified=false: n_ctx_seq = PAD(n_ctx / n_seq_max, 256)).
	// При parallel=2 модель с суммарным окном 32768 обслуживает каждый запрос
	// только 16384 токенами. Балансер, ограничивая запрос суммарным окном,
	// пропускал num_ctx=32768 — cppworker принимал (32768 ≤ 32768), а фактически
	// слот столько не вмещает.
	ContextPerSeq int `json:"context_per_seq,omitempty"`
	// R1101: ручной план слотов разных окон и живая занятость классов из /api/models.
	SlotPlan    *SlotPlan         `json:"slotPlan,omitempty"`
	SlotClasses []SlotClassStatus `json:"slotClasses,omitempty"`
	// R1241: per-session batched telemetry from /api/models (no prompt text).
	BatchedSessions []BatchedSessionStatus `json:"batchedSessions,omitempty"`
	// Demand — R1114: измеренные prompt/output/need последних запросов к модели.
	Demand *SlotDemandSummary `json:"demand,omitempty"`
	// R1115 A+: operator-only запрос и capability MoE/MTP.
	OperatorLoad        *OperatorLoadOptions `json:"operatorLoad,omitempty"`
	OperatorLoadPlanned *OperatorLoadOptions `json:"operatorLoadPlanned,omitempty"`
	OperatorLoadApplied *OperatorLoadOptions `json:"operatorLoadApplied,omitempty"`
	LoadCapabilities    *LoadCapabilities    `json:"loadCapabilities,omitempty"`
	MTPStats            *MTPStats            `json:"mtpStats,omitempty"`
	KVUnified           bool                 `json:"kvUnified,omitempty"`
	// DeviceLayersExact — R162 (2026-10-17): ТОЧНАЯ раскладка слоёв по устройствам
	// (cppworker перехватывает `load_tensors: layer N assigned to device X`).
	//
	// ЗАЧЕМ ЭТО ЗДЕСЬ. cppworker НЕ отдаёт `gpu_layers` в /api/models (поле пустое),
	// а отдаёт именно раскладку. Балансер раскладку декодировал, но в модель не
	// переносил — и WebUI, читая `numGpuLayers=0`, показывал «gpu_layers=0/42 —
	// модель целиком на CPU» при фактических 42/42 на GPU. Ложное предупреждение
	// отправляло оператора искать несуществующую проблему.
	DeviceLayersExact []DeviceLayerRange `json:"device_layers_exact,omitempty"`
	// === Architecture metadata (Round 18+ — для оценки VRAM/RAM split по слоям) ===
	// cppworker reports per-model architecture details, используем для расчёта
	// estimatedVram/estimatedRam (cppworker не сообщает actual usage per-model).
	Architecture string `json:"architecture,omitempty"` // "gemma4", "qwen35moe", ...
	NLayers      int    `json:"nLayers,omitempty"`      // total layers in model
	NKvHeads     int    `json:"nKvHeads,omitempty"`     // n_kv_heads (для KV cache расчёта)
	NEmbd        int    `json:"nEmbd,omitempty"`        // n_embd (для KV cache)
	HeadDimK     int    `json:"headDimK,omitempty"`     // head_dim_k
	HeadDimV     int    `json:"headDimV,omitempty"`     // head_dim_v
	// R705 (2026-11-24): откуда взята ширина головы K/V.
	//
	// cppworker отдаёт head_dim_source вместе с head_dim_k/head_dim_v:
	//   "gguf"     — <arch>.attention.key_length из модели (факт);
	//   "computed" — прежняя формула n_embd/n_heads (оценка).
	// До R705 ширина всегда считалась формулой (Qwen3-4B: 80 вместо 128), но в
	// API это никак не отличалось от измерения, и R659/AutoTune молча строились
	// на заниженном KV. Поле едет в WebUI/админку тем же путём, что head_dim_k.
	HeadDimSource string `json:"headDimSource,omitempty"`
	// R707 (2026-11-25): РАСКЛАДКА KV по слоям.
	//
	// До неё балансер считал KV как NLayers × NKvHeads × HeadDimK × n_ctx, то есть
	// по всем слоям модели. Для архитектур, где кэш живёт не во всех слоях, это
	// завышение: gemma-4-E4B — 42 блока, но KV держат 24 слоя (4 глобальных
	// шириной 512 + 20 оконных шириной 256 с окном 512); Qwen3.8-9B — 33 блока,
	// но attention-слоёв 8. R659 по такому KV отказывал в загрузке на свободный
	// узел («окно не влезает»), AutoTune советовал q4_0 вместо q8_0.
	//
	// KVPlanSource: "plan" — числа ниже описывают классы слоёв; "flat" — данных
	// по слоям нет (старый cppworker), считать надо прежней формулой.
	// Поля приходят из /api/models: kv_plan_source, kv_global_layers, kv_swa_layers,
	// kv_swa_window, head_dim_swa, head_dim_swa_v, n_kv_heads_swa.
	KVPlanSource   string `json:"kvPlanSource,omitempty"`
	KVGlobalLayers int    `json:"kvGlobalLayers,omitempty"`
	KVSWALayers    int    `json:"kvSwaLayers,omitempty"`
	KVSWAWindow    int    `json:"kvSwaWindow,omitempty"`
	HeadDimSWA     int    `json:"headDimSwa,omitempty"`  // ширина головы K оконных слоёв
	HeadDimSWAV    int    `json:"headDimSwaV,omitempty"` // ширина головы V оконных слоёв
	NKvHeadsSWA    int    `json:"nKvHeadsSwa,omitempty"` // KV-головы оконных слоёв
	MaxContext     int    `json:"maxContext,omitempty"`  // ggufContextLength (макс n_ctx для этой модели)
	LoadedAt       string `json:"loadedAt,omitempty"`    // RFC3339Nano
	// === Capabilities (Round 18 P0.1, 2026-08-03) ===
	// Single source of truth для auto-detect (vision, tools, reasoning).
	// Прокидывается клиенту через X-Model-Capabilities, X-Model-Max-Context,
	// X-Model-Architecture headers.
	Capabilities *ModelCapabilities `json:"capabilities,omitempty"`
	// === Runtime params (Round 34, 2026-08-12) — для profile mismatch detection ===
	// cppworker сообщает в /api/models актуальные параметры загруженной модели
	// (Round 26 profile sync). Balancer использует для сравнения с client request
	// в preflight: если client просит kvCacheType=q8_0, а модель загружена с
	// f16, → reload на нужный params (как в n_ctx случае).
	// Пустая строка / 0 = неизвестно.
	KvCacheType   string `json:"kvCacheType,omitempty"`
	FlashAttnType int    `json:"flashAttnType,omitempty"` // -1=auto, 0=off, 1=on
	UseMmap       bool   `json:"useMmap,omitempty"`
	// R933: фактические раскладка/блокировка. Указатели — чтобы «старый
	// воркер не прислал» отличалось от настоящего 0/false.
	SplitMode *int  `json:"splitMode,omitempty"`
	MainGPU   *int  `json:"mainGpu,omitempty"`
	UseMlock  *bool `json:"useMlock,omitempty"`
	// R910: фактически запрошенные advanced-параметры загруженной копии
	// (из advanced в /api/models). Без них владелец не мог сравнить текущее
	// состояние с явным запросом и неясно было, нужна ли перезагрузка.
	Advanced *LlamaAdvanced `json:"advanced,omitempty"`
	// === Round 37 (2026-08-18): per-model feasible/GGUF max context ===
	// Заполняется из enriched /api/models per-model `feasible_max_context` /
	// `gguf_max_context` (см. cmd/cppworker/handlers_model.go Round 37 changes).
	// Используется balancer'ом для 3-tier resolution: profile vs feasible vs GGUF.
	FeasibleMaxContext int `json:"feasibleMaxContext,omitempty"`
	GGUFMaxContext     int `json:"ggufMaxContext,omitempty"`
	// R872 (2026-12-11): единый предикат окна (internal/memfit/window.go).
	//
	// FeasibleMaxContext выше — обещаемое окно. Ноль в нём раньше означал
	// одновременно «неизвестно» и «не влезает», и минимумы пропускали его,
	// подставляя GGUF (архив diag-a1af3c1e: max_vram_n_ctx=0 и
	// feasible_max_context=262144, после чего в /load уходили 200944/237771).
	// Теперь смысл нуля различает FeasibleKnown:
	//   FeasibleKnown=false → данных нет, прежнее поведение;
	//   FeasibleKnown=true, FeasibleDoesNotFit=true → модель не помещается ни
	//   при каком окне: это отказ с числами, а не «влезает до GGUF».
	FeasibleExactMaxContext int  `json:"feasibleExactMaxContext,omitempty"`
	FeasiblePartialOnly     bool `json:"feasiblePartialOnly,omitempty"`
	FeasibleKnown           bool `json:"feasibleKnown,omitempty"`
	FeasibleDoesNotFit      bool `json:"feasibleDoesNotFit,omitempty"`
	// R83 §9.2 (2026-09-26): per-model `vram_known` из /api/models cppworker.
	// Если модель не загружена, cppworker отдаёт vram_known=false — тогда preflight
	// не делает выводов о «веса не влезают» (см. NCtxBackendState.VRAMKnown).
	VramKnown bool `json:"vramKnown,omitempty"`
	// ReasoningEnabled — R83-политика (2026-10-01): режим reasoning ЗАГРУЖЕННОЙ
	// модели (`reasoning_enabled` в /api/models cppworker).
	//
	// nil = cppworker не сообщил (модель не загружена или старая версия) —
	// сравнивать требование клиента (think=true/false) не с чем, и балансер
	// молчит. false — это ЗНАЧЕНИЕ: модель загружена с выключенным reasoning,
	// и запрос с think=true обязан получить внятную ошибку, а не тихую подмену
	// поведения.
	ReasoningEnabled *bool `json:"reasoningEnabled,omitempty"`
	// DeviceLayers — R118.16 (2026-10-14): ТОЧНАЯ раскладка слоёв по устройствам
	// (`device_layers` в /api/models cppworker) — строки `load_tensors: layer N
	// assigned to device X` из лога llama.cpp, перехваченные мостом.
	//
	// Пусто = неизвестно (старая сборка cppworker или stub) — и это НЕ то же
	// самое, что «все слои на CPU»: пустой список нельзя показывать как раскладку.
	DeviceLayers []DeviceLayerRange `json:"deviceLayers,omitempty"`
	// LayoutDegraded — R383 (2026-11-01): воркер передал узлы раскладки в мост,
	// но ни один не стал устройством модели (все слои ушли на локальные
	// устройства). Это НЕ ошибка загрузки: модель работает, просто медленнее.
	//
	// ЗАЧЕМ НА ЭТОЙ СТРУКТУРЕ. До R383 балансер эти поля вообще не читал —
	// в /api/models они были (`layout_degraded`, `layout_degraded_reason`), а в
	// types.LlamaCppModel их не было. Балансер видел «загружена» и не мог ни
	// показать оператору причину, ни лечить автоматически (R383).
	LayoutDegraded bool `json:"layoutDegraded,omitempty"`
	// LayoutDegradedReason — словами воркера: что именно не применилось.
	LayoutDegradedReason string `json:"layoutDegradedReason,omitempty"`
	// Parameters — R119 (2026-10-15, пункт 4): происхождение КАЖДОГО параметра
	// загрузки — {"contextLength":{"value":8192,"source":"profile"},…}, где source
	// это request | profile | default_profile | backend.
	//
	// ЗАЧЕМ на этой структуре. WebUI рисует карточку загруженной модели из
	// /api/v1/backends (loadedModels), и до R119 оператор видел только значения:
	// какой слой их поставил — клиентский запрос, per-model профиль, «настройки по
	// умолчанию» или env cppworker — не было видно нигде, и вопрос «настройки
	// применяются?» оставался догадкой. Заполняется балансером из своего реестра
	// provenance при сборке cluster state (cluster_state.go).
	Parameters map[string]interface{} `json:"parameters,omitempty"`
	// === Loading state (Шаг «отображение загрузки в мониторе и вкладке бэкендов») ===
	// Заполняются только пока State == "loading" / "error". После успешной
	// загрузки поля обнуляются (omitempty).
	LoadingStartedAt *string `json:"loadingStartedAt,omitempty"` // RFC3339Nano
	LoadingSizeBytes int64   `json:"loadingSizeBytes,omitempty"` // ожидаемый размер модели
	LoadingError     string  `json:"error,omitempty"`            // причина сбоя (если State="error")
}

// DeviceLayerRange — R118.16 (2026-10-14): непрерывный диапазон слоёв на одном
// устройстве. Это ФАКТ из лога llama.cpp (`load_tensors: layer N assigned to
// device X`), который перехватывает мост cppworker'а (c/bridge/layers_plan.go).
//
// Нумерация слоёв — как в логе: 0…n_layer, где последний номер это выходной
// слой. Node заполняется для устройств RPC0/RPC1 (адрес узла раскладки).
type DeviceLayerRange struct {
	Device string `json:"device"`
	From   int    `json:"from"`
	To     int    `json:"to"`
	Count  int    `json:"count"`
	Node   string `json:"node,omitempty"`
	// MemoryType — R909: VRAM или RAM по фактической классификации устройства.
	MemoryType string `json:"memory_type,omitempty"`
}

// R346 (2026-10-30): типы LlamaCppGPUInfo/LlamaCppGPUDevice удалены вместе с
// полем LlamaCppMetrics.GPUInfo. Поле не заполнял НИ ОДИН путь балансера (поллер
// пишет AvailableVRAMMB/TotalVRAMMB, агент — metrics.GPU), поэтому `gpuInfo` в
// JSON не появлялся никогда, а единственный читатель — фолбэк «нет NVML у агента
// → берём VRAM из поллера» в internal/api/handlers_backends.go — был мёртвым кодом
// и потому не спасал bundled-режим от нулевого VRAM в мониторе. Фолбэк переведён
// на AvailableVRAMMB/TotalVRAMMB (см. R346-комментарий там).
