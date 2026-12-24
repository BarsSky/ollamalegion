package main

import (
	"time"

	"ollama-loadbalancer/pkg/types"
)

// ============================================================
// Request/Response types
// ============================================================

// generateOptions — Ollama-style nested options (options.*).
// Полный набор опций, маппится на bridge.GenerationParams.
type generateOptions struct {
	Temperature      float64     `json:"temperature"`
	TopP             float64     `json:"top_p"`
	TopK             int         `json:"top_k"`
	MinP             float64     `json:"min_p"`
	TypicalP         float64     `json:"typical_p"`
	TfsZ             float64     `json:"tfs_z"`
	NumPredict       int         `json:"num_predict"`
	NumKeep          int         `json:"num_keep"`
	RepeatPenalty    float64     `json:"repeat_penalty"`
	FrequencyPenalty float64     `json:"frequency_penalty"`
	PresencePenalty  float64     `json:"presence_penalty"`
	RepeatLastN      int         `json:"repeat_last_n"`
	Mirostat         int         `json:"mirostat"`
	MirostatTau      float64     `json:"mirostat_tau"`
	MirostatEta      float64     `json:"mirostat_eta"`
	Seed             int         `json:"seed"`
	NumCtx           int         `json:"num_ctx"`
	Stop             interface{} `json:"stop"` // string или []string
}

type generateRequest struct {
	Model     string          `json:"model"`
	Prompt    string          `json:"prompt"`
	System    string          `json:"system,omitempty"`
	Template  string          `json:"template,omitempty"`
	Raw       bool            `json:"raw"`
	Format    string          `json:"format,omitempty"`
	KeepAlive string          `json:"keep_alive,omitempty"`
	Context   []int           `json:"context,omitempty"`
	Images    []string        `json:"images,omitempty"` // not supported yet, accepted for compatibility
	Options   generateOptions `json:"options"`
	// Sampling params — *float64 / *int для различения "unset" vs "explicit 0".
	// Round 16 follow-up fix (2026-07-30): раньше `if > 0` ИГНОРИРОВАЛО
	// temperature=0, top_p=0, repeat_penalty<1 от клиента. nil → дефолт
	// cppworker; *0.0 → explicit 0 (greedy/no-top_p/no-repeat-penalty).
	Temperature *float64 `json:"temperature,omitempty"`
	TopP        *float64 `json:"topP,omitempty"`
	TopK        *int     `json:"topK,omitempty"`
	MinP        *float64 `json:"minP,omitempty"`
	TypicalP    *float64 `json:"typicalP,omitempty"`
	TfsZ        *float64 `json:"tfsZ,omitempty"`
	// Grammar — R862 (2026-12-07): GBNF-грамматика структурированного вывода.
	// Пусто = свободный текст (прежнее поведение). Применяется C-мостом как
	// первый фильтр цепочки сэмплеров (см. c/bridge/bridge.c).
	Grammar *string `json:"grammar,omitempty"`
	// LogitBias — R862: смещения логитов по токенам (OpenAI-совместимо,
	// ключи — id токенов словаря). Непустая карта применяется мостом.
	LogitBias map[string]float64 `json:"logit_bias,omitempty"`
	MaxTokens int                `json:"maxTokens,omitempty"`
	// MaxOutputTokens — R69 (2026-09-23): поле, которое шлёт реальный клиент
	// Cline (провайдер "ollama"). Строгий декодер раньше отвечал 400
	// `invalid JSON: json: unknown field "max_output_tokens"`.
	//
	// R83/v67 (2026-10-02): это ВЕРХНЯЯ ГРАНИЦА «сколько ответа клиент вообще
	// примет», а НЕ запрошенная длина генерации (Cline шлёт 32000-64000 «на
	// всякий случай»). Раньше значение подставлялось в MaxTokens, то есть модель
	// получала право генерировать 64000 токенов: на слабой карте это десятки
	// минут, обрыв по клиентскому таймауту и «пустой ответ». Теперь граница
	// только УМЕНЬШАЕТ итоговый num_predict (см. clampNPredictToClientUpperBound).
	MaxOutputTokens *int `json:"max_output_tokens,omitempty"`
	// _upperBoundNumPredict — вычисляется из MaxOutputTokens в
	// normalizeGenerateRequest и применяется как min() к финальному num_predict.
	// Не экспортируется в JSON (служебное поле, не часть контракта очереди).
	_upperBoundNumPredict int      `json:"-"`
	RepeatPenalty         *float64 `json:"repeatPenalty,omitempty"`
	FrequencyPenalty      *float64 `json:"frequencyPenalty,omitempty"`
	PresencePenalty       *float64 `json:"presencePenalty,omitempty"`
	Seed                  int      `json:"seed,omitempty"`
	NumCtx                int      `json:"numCtx,omitempty"`
	Stream                bool     `json:"stream"`
	// _keepAliveDuration — парсится из req.KeepAlive в normalizeGenerateRequest.
	// Используется в handleGenerate/handleOllamaGenerate для продления lastUsedAt
	// модели после успешного ответа. 0 = дефолт (30 минут).
	// Не экспортируется в JSON (unexported field).
	_keepAliveDuration time.Duration `json:"-"`
}

type generateResponse struct {
	Model    string `json:"model"`
	Response string `json:"response"`
	// Thinking — R108 (2026-10-13): размышления отдельным полем, как в Ollama
	// (`thinking`), а не внутри `response`. Раньше клиентский /api/generate
	// (handleGenerate) отдавал сырой вывод модели: и think-блок, и служебные
	// токены шаблона уезжали в response.
	Thinking           string  `json:"thinking,omitempty"`
	Done               bool    `json:"done"`
	Tokens             int     `json:"tokens"`
	DurationMs         int64   `json:"durationMs"`
	TokensPerSec       float64 `json:"tokensPerSec,omitempty"`
	TotalDuration      int64   `json:"total_duration,omitempty"`
	LoadDuration       int64   `json:"load_duration,omitempty"`
	PromptEvalCount    int     `json:"prompt_eval_count,omitempty"`
	PromptEvalDuration int64   `json:"prompt_eval_duration,omitempty"`
	EvalCount          int     `json:"eval_count,omitempty"`
	EvalDuration       int64   `json:"eval_duration,omitempty"`
	// Context — R119 (H1): Ollama-клиенты (и Ollama API-контракт) ожидают ключ
	// `context` в ответе /api/generate даже тогда, когда cppworker не умеет
	// отдавать реальный KV-контекст. Без ключа клиент считает ответ
	// неполным/несовместимым. Конвенция — `[]int{}` (так же, как в
	// /api/ollama/generate non-stream, handlers_generate.go).
	// Без omitempty: ключ обязан присутствовать всегда.
	Context []int `json:"context"`
}

type streamChunk struct {
	Model    string `json:"model"`
	Token    string `json:"token"`
	Response string `json:"response,omitempty"`
	Done     bool   `json:"done"`
}

type loadModelRequest struct {
	Name string `json:"name"`
	Path string `json:"path,omitempty"`
	// R902: одноразовый lease свежего planning-снимка (capacity/plan).
	// Пусто — загрузка без плана, воркер сам обновит MemfitBudget.
	PlanID      string    `json:"plan_id,omitempty"`
	GPULayers   *int      `json:"gpuLayers,omitempty"`
	ContextSize *int      `json:"contextSize,omitempty"`
	BatchSize   *int      `json:"batchSize,omitempty"`
	TensorSplit []float32 `json:"tensorSplit,omitempty"`
	// Phase 8 P.4 (2026-07-11): split_mode per-request override.
	// -1 = use default (currentConfig.DefaultSplitMode / env / LAYER).
	// 0-3 = explicit (NONE / LAYER / ROW / TENSOR).
	SplitMode     *int  `json:"splitMode,omitempty"`
	FlashAttnType *int  `json:"flashAttn,omitempty"`
	NUMA          *bool `json:"numa,omitempty"`
	UseMmap       *bool `json:"useMmap,omitempty"`

	// Round 44 (2026-08-19) R43 regression fix:
	//
	// Balancer's nctx_reload_handlers.go:866 issues POST /api/models/load
	// (not /load-with-params) with a payload that includes kvCacheType and
	// other runtime params. Before R44, the strict JSON decoder rejected
	// these fields with "unknown field kvCacheType" → 400 → reload failed →
	// preflight returned 503 to the client (R44 stuck-state symptom).
	//
	// Fix: accept the same extended runtime fields on the legacy endpoint
	// that loadWithParamsRequest already accepts. Mirrors Session 16
	// (2026-06-27) Per-Model Profile semantics.
	Parallel      *int    `json:"parallel,omitempty"`      // 0 = inherit (1)
	ContextPerSeq *int    `json:"contextPerSeq,omitempty"` // R83: окно НА КЛИЕНТА (см. ниже)
	KVCacheType   *string `json:"kvCacheType,omitempty"`   // "f16"/"q8_0"/"q4_0"
	// R906.1: auto/require_full_vram/allow_partial_offload. Пусто — auto/профиль.
	PlacementPolicy     *string  `json:"placementPolicy,omitempty"`
	OverrideTensor      *string  `json:"overrideTensor,omitempty"` // legacy: "blk\\..*=CPU"
	OverrideTensors     []string `json:"overrideTensors,omitempty"`
	OverrideTensorBufts []string `json:"overrideTensorBufts,omitempty"`
	// Round 44.1 (2026-08-19) R43 regression fix #2: balancer's reload
	// payload (nctx_reload_handlers.go:868) sends a "reason" string for
	// observability ("balancer preflight async auto-load-or-reload ...").
	// Before this, the strict decoder rejected it with
	// "unknown field reason" → 400 → reload loop. The field is recorded
	// for log correlation but not used to alter behavior.
	Reason *string `json:"reason,omitempty"`
	// R83/v67 (2026-10-02): per-model переключатель размышлений.
	//
	// Balancer отправляет enableReasoning ВСЕГДА, когда загрузка идёт по
	// профилю модели (model_management.go), а не только на /load-with-params.
	// Строгий декодер (types.DecodeJSONRequest, DisallowUnknownFields) из-за
	// отсутствия поля отвечал «invalid JSON: json: unknown field
	// "enableReasoning"» → 400, и авто-загрузка падала ЦЕЛИКОМ (модель не
	// поднималась вовсе). Ровно тот же класс дефекта, что kvCacheType в R44.
	//
	// nil = inherit (cppbackend.LoadModelOpts.EnableReasoning → cfg.DefaultEnableReasoning).
	EnableReasoning *bool `json:"enableReasoning,omitempty"`
	// R901: per-load batched parallel. nil = авто (при parallel>1), false = legacy.
	// Принимается legacy /api/models/load наравне с load-with-params.
	EnableBatchedParallel *bool `json:"enableBatchedParallel,omitempty"`
	// R248/B3 (2026-10-27): путь к mmproj-проектору (vision). Явный путь,
	// никогда не угадывается рядом с моделью — иначе «нашёлся похожий файл»
	// даёт ложный capabilities.vision и молчаливые неверные ответы по картинкам.
	MmprojPath *string `json:"mmprojPath,omitempty"`
	// R861: расширенные model/context параметры (n_ubatch, load_mode,
	// offload_kqv, kv_unified, n_rs_seq, RoPE/YaRN, pooling).
	Advanced *types.LlamaAdvanced `json:"advanced,omitempty"`
	// R1101: ручной план слотов разных размеров (только оператор/профиль).
	SlotPlan *types.SlotPlan `json:"slotPlan,omitempty"`
	// R1115 A+: operator-only MoE/MTP.
	OperatorLoad *types.OperatorLoadOptions `json:"operatorLoad,omitempty"`
}

type embeddingsRequest struct {
	Model string `json:"model"`
	Input string `json:"input"`
}

type reloadModelRequest struct {
	Name        string `json:"name"`
	ContextSize *int   `json:"contextSize,omitempty"`
	BatchSize   *int   `json:"batchSize,omitempty"`
	GPULayers   *int   `json:"gpuLayers,omitempty"`
	FlashAttn   *int   `json:"flashAttn,omitempty"`
	NUMA        *bool  `json:"numa,omitempty"`
	UseMmap     *bool  `json:"useMmap,omitempty"`
	Force       *bool  `json:"force,omitempty"`
	// SplitMode — R179 (2026-10-19): режим раскладки слоёв (-1 дефолт llama.cpp,
	// 0 NONE, 1 LAYER, 2 ROW, 3 TENSOR). Без этого поля reload не мог передать
	// режим в мост: мост получал 0=NONE, и RPC-узел отбрасывался (живая причина
	// потери раскладки при «Применить профиль»).
	SplitMode *int `json:"splitMode,omitempty"`
	// Session 16 (2026-06-27): расширенные поля для Per-Model Profiles.
	// Применяются при reload через /api/models/reload, если профиль содержит
	// parallel/kvCacheType. nil/0 = использовать cppworker defaults.
	Parallel *int `json:"parallel,omitempty"` // 0 = inherit (1)
	// ContextPerSeq — R83 (2026-09-30): окно контекста НА КЛИЕНТА (слот).
	//
	// > 0 → cppworker сам считает суммарный n_ctx = PAD256(ContextPerSeq) × слотов,
	// поэтому «16384 на клиента + parallel=2» даёт по 16384 каждому (суммарно
	// 32768, и memfit проверяет именно 32768).
	// 0 → contextSize трактуется как СУММАРНОЕ окно (прежнее поведение: слоты
	// его делят, llama.cpp: n_ctx_seq = n_ctx / n_seq_max).
	ContextPerSeq *int `json:"contextPerSeq,omitempty"`
	// KVCacheType принимает строковое значение "f16"/"q8_0"/"q4_0"
	// (а не int). Внутри маппится в bridge-числа через kvCacheTypeToString helper.
	KVCacheType *string `json:"kvCacheType,omitempty"`
	// R906.1: auto/require_full_vram/allow_partial_offload.
	PlacementPolicy *string `json:"placementPolicy,omitempty"`
	// Round 7: parallel arrays for MoE override-tensors.
	OverrideTensors     []string `json:"overrideTensors,omitempty"`
	OverrideTensorBufts []string `json:"overrideTensorBufts,omitempty"`
	// R83/v67 (2026-10-02): per-model reasoning и на reload — иначе перезагрузка
	// (preflight n_ctx, смена окна) молча выключала уже включённые размышления:
	// opts.EnableReasoning оставался nil → cppbackend падал на
	// cfg.DefaultEnableReasoning (false), и флаг «включить размышления» терялся.
	EnableReasoning *bool `json:"enableReasoning,omitempty"`
	// R901: per-load true-parallel переключатель, чтобы WebUI мог применить
	// parallel без перезапуска контейнера.
	EnableBatchedParallel *bool `json:"enableBatchedParallel,omitempty"`
	// R248/B3: mmproj при reload сохраняется (перезагрузка окна контекста не
	// должна выключать vision). Пустое значение = проектор не задан.
	MmprojPath *string `json:"mmprojPath,omitempty"`
	// R861: расширенные model/context параметры при reload.
	Advanced *types.LlamaAdvanced `json:"advanced,omitempty"`
	// R1101: план слотов; nil = наследовать текущий (reload) или обычный режим.
	SlotPlan *types.SlotPlan `json:"slotPlan,omitempty"`
	// R1115 A+: operator-only MoE/MTP.
	OperatorLoad *types.OperatorLoadOptions `json:"operatorLoad,omitempty"`
}

// loadWithParamsRequest — расширенный набор параметров для
// endpoint POST /api/models/load-with-params (cppworker).
//
// Включает все поля loadModelRequest + дополнительные llama.cpp параметры:
//   - NThreads        — CPU-потоки (0 = auto).
//   - Parallel        — параллельные sequences для batched generation.
//   - KVCacheType     — тип KV-cache quantization (0=F16, 1=Q8_0, 2=Q4_0).
//     Q8_0 экономит ~50% VRAM, perplexity delta < 0.1.
//   - SplitMode       — режим multi-GPU split (0=layer, 1=row).
//   - OverrideTensor  — переопределение dtype тензоров (regex-pattern).
//
// Все поля опциональные (omitempty) — handler использует defaults из
// cppworker flags (*ctxSize, *gpuLayers, *nThreads и т.д.) если поле == nil/0.
//
// Совместимость: loadWithParamsRequest обратно совместим с loadModelRequest —
// все поля имеют одинаковые имена в JSON.
type loadWithParamsRequest struct {
	Name string `json:"name"`
	Path string `json:"path,omitempty"`
	// R902: одноразовый lease свежего planning-снимка (capacity/plan).
	PlanID        string    `json:"plan_id,omitempty"`
	GPULayers     *int      `json:"gpuLayers,omitempty"`
	ContextSize   *int      `json:"contextSize,omitempty"`
	BatchSize     *int      `json:"batchSize,omitempty"`
	TensorSplit   []float32 `json:"tensorSplit,omitempty"`
	FlashAttnType *int      `json:"flashAttn,omitempty"`
	NUMA          *bool     `json:"numa,omitempty"`
	UseMmap       *bool     `json:"useMmap,omitempty"`

	// Extended (load-with-params specific)
	NThreads *int `json:"nThreads,omitempty"` // 0 = auto
	Parallel *int `json:"parallel,omitempty"` // 0 = 1
	// ContextPerSeq — R83 (2026-09-30): окно контекста НА КЛИЕНТА.
	// > 0 → суммарный n_ctx = PAD256(ContextPerSeq) × слотов (см. reloadModelRequest).
	ContextPerSeq *int `json:"contextPerSeq,omitempty"`
	// KVCacheType принимает строковое значение "f16"/"q8_0"/"q4_0".
	// Внутри LoadModelOpts это тоже string (см. cppbackend.LoadModelOpts).
	KVCacheType *string `json:"kvCacheType,omitempty"`
	// R906.1: auto/require_full_vram/allow_partial_offload.
	PlacementPolicy *string `json:"placementPolicy,omitempty"`
	SplitMode       *int    `json:"splitMode,omitempty"`      // 0=layer, 1=row
	OverrideTensor  *string `json:"overrideTensor,omitempty"` // legacy: "blk\\..*=CPU"
	// Round 7: parallel arrays for per-tensor override-tensors.
	// Each pair is (regex-pattern, buft-name). Prefer these over OverrideTensor.
	OverrideTensors     []string `json:"overrideTensors,omitempty"`
	OverrideTensorBufts []string `json:"overrideTensorBufts,omitempty"`

	// Round 15.1 (2026-07-30): opt-in флаг для batched parallel inference.
	// nil = inherit global cfg.EnableBatchedParallel.
	// non-nil = explicit per-model choice (overrides global).
	// CAVEAT: BatchedScheduler пока greedy argmax (no temp/top_p).
	EnableBatchedParallel *bool `json:"enableBatchedParallel,omitempty"`

	// Round 17 (2026-07-31): per-model override для reasoning parser routing.
	// Решает баг docs/plans/archive/bug-2026-07-31-reasoning-not-routed.md: для моделей ВНЕ
	// IsReasoningModel() whitelist (например, qwen3-instruct) при включённом
	// SOFT prompt reasoning text не попадал в reasoning_content.
	//   nil = inherit global cfg.DefaultEnableReasoning
	//   *true / *false = explicit per-model choice
	// Хранится в modelInstance.reasoningEnabled после LoadModel, читается
	// парсерами (SplitReasoningContent, ReasoningStreamState) для routing.
	EnableReasoning *bool `json:"enableReasoning,omitempty"`
	// R248/B3: явный путь к mmproj-проектору (vision). См. loadModelRequest.
	MmprojPath *string `json:"mmprojPath,omitempty"`
	// R861: расширенные model/context параметры.
	Advanced *types.LlamaAdvanced `json:"advanced,omitempty"`
	// R1101: ручной план слотов разных размеров.
	SlotPlan *types.SlotPlan `json:"slotPlan,omitempty"`
	// R1115 A+: operator-only MoE/MTP.
	OperatorLoad *types.OperatorLoadOptions `json:"operatorLoad,omitempty"`
}
