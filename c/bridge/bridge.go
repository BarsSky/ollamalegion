// Package bridge — CGo-обёртка для вызова C-функций llama.cpp
//
// Этот файл содержит Go-интерфейс к C bridge (bridge.h/bridge.c).
// CGo используется для прямого вызова C-кода без промежуточных процессов.
//
// #cgo CFLAGS: -I../llama.cpp -I.
// #cgo LDFLAGS: -L../llama.cpp -llama -lm -lpthread
//
// Для Windows (MinGW):
// #cgo windows LDFLAGS: -L../llama.cpp -llama -lm -lws2_32
//
// Для сборки без реального llama.cpp (stub режим):
// go build -tags llama_stub
//
// #cgo !llama_stub LDFLAGS: -L../llama.cpp -llama -lm -lpthread
// #cgo linux LDFLAGS: -lrt

//go:build !llama_stub

package bridge

/*
#include <stdlib.h>
#include "bridge.h"

// extern-прототип для Go-функции, экспортируемой в C через //export
extern int streamCallbackGo(char* token, int token_len, void* user_data);

// R118.16 (2026-10-14): лог-строка llama.cpp (без завершающего \n) — из неё
// собирается точная раскладка слоёв по устройствам (см. layers_plan.go).
extern void goBridgeLogLine(char* line, int len);

// Round 31 #6 (2026-08-09): Abort API — см. c/bridge/ABORT_API_C_PATCH.md
extern int  bridge_request_abort(ModelHandle model);
extern void bridge_request_abort_all(void);
extern bool bridge_is_aborted(ModelHandle model);

// R60.57 (2026-09-13): Load-cancel API — mirror Round 31 #6 для фазы model load
extern int  bridge_request_load_abort(ModelHandle model);
extern void bridge_request_load_abort_all(void);
extern bool bridge_is_load_aborted(ModelHandle model);
*/
import "C"
import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"runtime/cgo"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"ollama-loadbalancer/pkg/tokencount"
)

// ModelHandle — Go-представление C ModelHandle
type ModelHandle struct {
	ptr  C.ModelHandle
	path string
}

// GPUDevice — информация о GPU
type GPUDevice struct {
	Index           int
	VRAMTotalMB     uint64
	VRAMFreeMB      uint64
	Name            string
	ComputeCapMajor int
	ComputeCapMinor int
	// VRAMFreeSource — R83 (2026-09-29): чем измерена свободная VRAM.
	//   0 = cudaMemGetInfo (runtime, точно)
	//   1 = cuMemGetInfo   (driver API, контекст уже был)
	//   2 = не измерена: VRAMFreeMB=0, значение НЕИЗВЕСТНО
	// Нужно вызывающему, чтобы не принять «не смогли спросить» за «свободно 0»
	// и не выдать total за free (инцидент с OOM на 8 ГБ карте).
	VRAMFreeSource int
}

// GenerationParams — параметры генерации
type GenerationParams struct {
	NPredict         int // max tokens (-1 = auto)
	NKeep            int // keep tokens from prompt
	NBatch           int // batch size
	Temperature      float32
	TopP             float32
	TopK             float32
	MinP             float32
	TypicalP         float32
	TfsZ             float32
	RepeatPenalty    float32
	FrequencyPenalty float32
	PresencePenalty  float32
	RepeatLastN      int
	Mirostat         int
	MirostatTau      float32
	MirostatEta      float32
	Seed             int // -1 = random
	// Antiprompts — стоп-последовательности, при появлении которых в декодированной
	// выдаче стрим завершается, и сами токены не отправляются клиенту.
	// Для gemma-формата рекомендуется: ["<end_of_turn>", "<start_of_turn>user"].
	Antiprompts []string
	// StopSequences — альтернативное Ollama-название для стоп-последовательностей.
	// В cppworker маппится на Antiprompts.
	StopSequences []string
	// NCtxOverride — per-request переопределение n_ctx (0 = use effective
	// n_ctx модели, загруженной с диска). Используется для pre-flight
	// проверки ёмкости: если NCtxOverride > эффективного n_ctx модели,
	// C-bridge возвращает informative ошибку с предложением перезагрузить
	// модель с большим n_ctx.
	NCtxOverride int
	// ClampedNPredict — true, если clampNPredictToFitContext уменьшил NPredict
	// для предотвращения code 3 (prompt too long). Используется для добавления
	// warning в ответ клиенту.
	ClampedNPredict bool `json:"-"`
	// ClampedNPredictOriginal — исходное значение NPredict до клампинга.
	// Используется для информативного warning в ответе.
	ClampedNPredictOriginal int `json:"-"`
	// R1101: логический предел слота плана (0 = обычный режим). В unified KV
	// n_ctx_seq равен всему пулу; C-мост проверяет prompt+n_predict против этого
	// cap, не меняя semantics n_ctx_override для обычных запросов.
	SlotCap int `json:"-"`

	// Round 13 (2026-07-28): sequence id for multi-slot batched inference.
	// 0 = single-slot legacy (clear all KV-cache on every call).
	// > 0 = use slot seq_id (clear only this slot's region; isolated from
	//       other concurrent calls). Caller (Go slot manager) assigns unique
	//       seq_ids per concurrent slot (slot = 0..n_parallel-1).
	SeqId int

	// SlotClass — R1101: явный выбор класса слота (из операторского заголовка).
	// Это не часть C-моста: Go-воркер использует его при выдаче seq_id, а мост
	// получает уже выбранный SeqId/NCtxOverride. Пусто = best-fit по окну.
	SlotClass string `json:"-"`

	// R784 (2026-11-27): БЮДЖЕТ РАЗМЫШЛЕНИЙ (см. c/bridge/reasoning_budget.h).
	//
	// ReasoningBudget — сколько токенов модель имеет права думать: -1 выключено,
	// 0 закрыть блок немедленно, N > 0 — токенов на размышления. По исчерпании
	// бюджетa цикл генерации ПРИНУДИТЕЛЬНО выдаёт маркер закрытия, и остаток
	// num_predict достаётся видимому ответу. Один проход, без повторной генерации.
	ReasoningBudget int
	// ReasoningStartsInside — 1, если промпт уже открыл блок размышлений
	// (шаблон дописал `<think>`/`<|channel>thought` в конец промпта).
	ReasoningStartsInside bool
	// ReasoningStartText / ReasoningEndText / ReasoningForceText — текстовые
	// маркеры блока. Токенизируются в C словарём ЗАГРУЖЕННОЙ модели: только так
	// маркер совпадёт с тем, что модель реально эмитит (в разных шаблонах это
	// 1-4 токена). Пустой ReasoningForceText = бюджет не применяется (нечем
	// закрыть блок — лучше не трогать).
	ReasoningStartText string
	ReasoningEndText   string
	ReasoningForceText string

	// Grammar — R862 (2026-12-07): GBNF-грамматика структурированного вывода.
	//
	// ЗАЧЕМ. Агенты просят JSON/tool-call и раньше получали свободный текст:
	// поле grammar принималось HTTP-слоем, но в C-мост не доходило. С b12969 в
	// llama.cpp есть llama_sampler_init_grammar, поэтому грамматика применяется
	// как первый фильтр цепочки сэмплеров (после penalties, до top_k).
	//
	// Пустая строка = без грамматики (прежнее поведение). Корневой символ
	// фиксирован — "root", как в llama-server.
	Grammar string

	// LogitBias — R862 (2026-12-07): смещения логитов для конкретных токенов
	// (OpenAI `logit_bias`: {"<token_id>": bias}). Пусто = без смещений.
	//
	// ЗАЧЕМ. Клиенты (Cline, OpenAI SDK) присылают logit_bias, но мост его не
	// знал: значение терялось на cgo-границе, и запретить/усилить токен было
	// нельзя. В b12969 есть llama_sampler_init_logit_bias — смещения реально
	// применяются первым фильтром цепочки.
	LogitBias []LogitBias
}

// LogitBias — одна пара «токен → смещение логита» (R862).
// Token — id токена словаря модели; Bias — добавка к логиту (OpenAI: [-100,100],
// -100 фактически запрещает токен).
type LogitBias struct {
	Token int32
	Bias  float32
}

// DefaultGenerationParams возвращает параметры по умолчанию
func DefaultGenerationParams() GenerationParams {
	return GenerationParams{
		// R64 (2026-09-15): bumped 2048 → 4096. OpenWebUI long HTML/CSS/JS ответы
		// (типа "расчёт движения полёта" — 4000+ токенов на полный сайт) обрезались
		// на полпути с eval_count=2048 и клиент видел truncated ответ с дублированием
		// (markdown prose + синтаксис-highlighted блок рендерились отдельно).
		//
		// Безопасность: cppworker по умолчанию грузит модель с n_ctx=32768 (compose env
		// CPPWORKER_CTX_SIZE=${CPPWORKER_CTX_SIZE:-32768}), так что 4096 << 32768.
		// Даже при n_ctx=8192: 35 (prompt) + 4096 + 1 (EOS) = 4132 < 8192 ✓.
		//
		// Если клиент хочет длиннее — задаёт max_tokens/num_predict в body явно.
		NPredict: 4096,
		NKeep:    0,
		// Round 32 (2026-08-09): n_batch default 512 → 64 для frequent abort checks
		// в prefill phase. С n_batch=512 abort может быть detected только ПОСЛЕ
		// завершения текущего llama_decode (~1-2s на RTX 3070). С n_batch=64
		// abort latency падает до ~100-200ms (8x improvement). Prefill total time
		// практически не меняется (CUDA kernel launch overhead амортизируется).
		// Gen phase использует batch=1 (не зависит от n_batch).
		NBatch:           64,
		Temperature:      0.7,
		TopP:             0.9,
		TopK:             40.0,
		MinP:             0.0,
		TypicalP:         1.0,
		TfsZ:             1.0,
		RepeatPenalty:    1.1,
		FrequencyPenalty: 0.0,
		PresencePenalty:  0.0,
		RepeatLastN:      64,
		Mirostat:         0,
		MirostatTau:      5.0,
		MirostatEta:      0.1,
		Seed:             -1,
	}
}

// ModelConfig — конфигурация загрузки модели
type ModelConfig struct {
	ModelPath     string    // путь к GGUF файлу
	NContext      int       // размер контекста (4096)
	NBatch        int       // размер батча (512)
	NUbatch       int       // микро-батч (0 = llama.cpp default)
	NThreads      int       // потоков CPU (0 = auto)
	NThreadsBatch int       // потоков для батча (0 = auto)
	NGPULayers    int       // слоёв на GPU (-1 = все, 0 = CPU)
	MainGPU       int       // индекс главного GPU
	FlashAttnType int       // llama_flash_attn_type: -1=auto, 0=disabled, 1=enabled
	NUMA          bool      // NUMA оптимизация
	TensorSplit   []float32 // пропорции multi-GPU
	// SplitMode (Phase 8 P.4, 2026-07-11):
	//   -1 = use llama.cpp default (LLAMA_SPLIT_MODE_LAYER)
	//    0 = LLAMA_SPLIT_MODE_NONE (single GPU)
	//    1 = LLAMA_SPLIT_MODE_LAYER (pipeline parallel, stable)
	//    2 = LLAMA_SPLIT_MODE_ROW (deprecated)
	//    3 = LLAMA_SPLIT_MODE_TENSOR (experimental, requires NCCL)
	SplitMode int
	UseMmap   bool // mmap (true)
	UseMlock  bool // mlock
	// RoPE параметры контекста
	RopeFreqBase      float32
	RopeFreqScale     float32
	RopeScalingType   string
	RopeScalingFactor float32
	// YaRN параметры
	YarnExtFactor  float32
	YarnAttnFactor float32
	YarnBetaFast   float32
	YarnBetaSlow   float32
	// KV Cache
	NoKVOffload bool
	KVCacheType string
	// Session 16 (2026-06-27): число параллельных sequences (n_parallel в llama.cpp).
	// 0 = дефолт cppworker (=1). >0 = multi-slot batched generation.
	// Требует больше VRAM (KV-cache × parallel слотов).
	NParallel int
	// R861: advanced llama.cpp model/context knobs. Int values use -1 for
	// "unset" where 0 is meaningful; 0 means llama.cpp default for sizes.
	LoadMode         int
	OffloadKQV       int
	OpOffload        int
	KVUnified        int
	SWAFull          int
	NoPerf           int
	NRsSeq           int
	CtxType          int
	PoolingType      int
	RopeScalingType2 int
	YarnOrigCtx      int
	// Нормализация
	RMSNormEps float32
	// Прочее
	NoMemoryMap bool
	RPCBackend  string
	// RPCServers — R105 (S1 плана 2026-10-07): адреса rpc-server'ов (`host:port`),
	// между которыми разрезана модель. Мастер считает свою часть и отдаёт
	// активации воркерам по сети.
	//
	// ЧТО ОСТАЛОСЬ СДЕЛАТЬ В C. Поле доезжает сюда из cppworker
	// (CPPWORKER_RPC_SERVERS → cppbackend.Config.RPCServers), но мост его ПОКА НЕ
	// ЧИТАЕТ: в bridge.c нет ни одного упоминания rpc. Чтобы транспорт заработал,
	// C-сторона обязана:
	//   1. до создания контекста вызвать rpc-регистрацию ggml один раз на endpoint
	//      (ggml_backend_reg_get_proc_address(reg, "ggml_backend_rpc_add_server"));
	//   2. включить RPC-устройства в список `devices` для llama_model_load_from_file
	//      и в llama_context (иначе слои не распределятся);
	//   3. сообщать понятную ошибку, если endpoint недоступен, ДО загрузки модели
	//      (сейчас недоступный воркер выглядел бы таймаутом).
	// Пока этого нет, включённый RPC честно логируется как нерабочий — см.
	// cmd/cppworker/main.go.
	RPCServers []string

	// Round 7: override-tensors. Parallel arrays (length = OverrideTensorCount).
	// Patterns are POSIX regex (e.g. `blk\\..*\\.ffn_.*_exps\\.weight`),
	// buft names resolve to ggml_backend_buffer_type_t internally in C.
	// Supported buft names: "CPU", "CUDA0", "CUDA1", ...
	OverrideTensors     []string // nil = no override
	OverrideTensorBufts []string // parallel slice, len == len(OverrideTensors)

	// R83 §3.2/§3.4 (2026-09-26): параметры KV-кэша, посчитанные планировщиком
	// (internal/memfit, kv_layers.go). C-bridge использует их в оценке «сколько
	// n_ctx влезает в свободную VRAM» и в проверке «помещается ли KV для
	// запрошенного n_ctx» — чтобы оценка считала те же слои и тот же head_dim,
	// что и план загрузки. 0 = неизвестно (C берёт консервативный верх).
	//
	// Правка нужна потому, что наивная формула (все слои, head_dim =
	// n_embd/n_heads) завышала KV почти в 10 раз: на живом замере §3.2
	// «влезало» 17 673 токена при реальном потолке ~175 000.
	KVLayers  int // число слоёв, хранящих KV (рекуррентные/MTP не хранят)
	KVHeadDim int // head_dim KV = attention.key_length

	// R1115 A+: MoE cache (bytes/VRAM) and share of cache misses computed on CPU.
	// 0 = disabled; feature gate and validation are in cppbackend/operator_load.go.
	MoECacheSize     uint64
	MoECacheCPUShare float32

	// R1142: загрузить MTP-слои и создать draft/MTP-контекст. Пока helper
	// создаёт только контексты; operatorLoad.mtp всё ещё отклоняется до
	// завершения inference-интеграции.
	LoadMTP     bool
	MTPMaxDraft int
	// R1177: allow helper n_seq=n_parallel for BatchedScheduler MTP.
	MTPParallel bool
}

// DefaultModelConfig возвращает конфигурацию по умолчанию
func DefaultModelConfig(path string) ModelConfig {
	return ModelConfig{
		ModelPath:     path,
		NContext:      4096,
		NBatch:        512,
		NThreads:      0,
		NGPULayers:    -1, // все слои на GPU
		MainGPU:       0,
		FlashAttnType: -1, // auto
		UseMmap:       true,
		// R861: -1 = llama.cpp default for the advanced knobs.
		LoadMode:         -1,
		OffloadKQV:       -1,
		OpOffload:        -1,
		KVUnified:        -1,
		SWAFull:          -1,
		NoPerf:           -1,
		CtxType:          -1,
		PoolingType:      -1,
		RopeScalingType2: -1,
	}
}

// InferenceResult — результат инференса
type InferenceResult struct {
	Output   string
	Status   int // 0 = success; 2=BRIDGE_ERR_N_CTX_NEEDS_RELOAD, 3=BRIDGE_ERR_PROMPT_TOO_LONG, и т.д.
	ErrorMsg string
	// R784 (2026-11-27): факты о бюджете размышлений (см. c/bridge/reasoning_budget.h).
	// ReasoningTokens — сколько токенов модель потратила ВНУТРИ блока размышлений;
	// ReasoningForced — true, если бюджет сработал и маркер закрытия был выдан
	// принудительно. Нужны, чтобы «модель не думала» и «бюджет кончился»
	// различались фактом, а не догадкой.
	ReasoningTokens int
	ReasoningForced bool
}

// BridgeMode — Round 39 (2026-08-18): embeddings mode for cparams.embeddings toggle.
//
// Passed to ModelHandle.SetEmbeddingsMode() to flip cparams.embeddings on the
// loaded context. Cheap (single bool write in llama.cpp's cparams), safe to
// call per-request under the model mutex.
//
//	ModeChat      (0) — cparams.embeddings=false. Use for /v1/chat/completions
//	                    and /v1/completions. Prevents the "embeddings required
//	                    but some input tokens were not marked as outputs ->
//	                    overriding" warning that fires per llama_decode call
//	                    when cparams.embeddings=true and chat batch has
//	                    logits=1 only on last token.
//	ModeEmbedding (1) — cparams.embeddings=true. Use for /v1/embeddings and
//	                    /api/embed. Required for llama_get_embeddings() to
//	                    return non-NULL.
type BridgeMode int

const (
	ModeChat      BridgeMode = 0
	ModeEmbedding BridgeMode = 1
)

// ErrCode — коды структурированных ошибок из C-моста. Эти значения
// мапятся на одноимённые BRIDGE_ERR_* #define в c/bridge/bridge.h.
// Используются для type switch в Go-стороне (см. internal/balancer/nctx_reload.go).
const (
	ErrCodeOK              = 0
	ErrCodeGeneric         = 1
	ErrCodeNCtxNeedsReload = 2 // n_ctx_override > загруженного n_ctx; возможен auto-reload
	ErrCodePromptTooLong   = 3 // prompt+n_predict > n_ctx и override не помогает
	ErrCodeGPUOOM          = 4 // нехватка VRAM при попытке аллокации
	ErrCodeBadRequest      = 5 // некорректные параметры
	// ErrCodeInsufficientResources (6) — недостаточно VRAM+RAM для загрузки
	// модели с запрошенным n_ctx, даже после каскадного auto-fallback
	// (RAM mmap → partial offload → cpu-only + auto_tune n_ctx).
	// 2026-06-25: генерируется cppworker (cmd/cppworker/utils.go:writeInsufficientResourcesResponse)
	// и балансером не считается reloadable — проброс клиенту как HTTP 413
	// с actionable details (см. docs/operations/runbook-tools.ru.md сценарий G).
	ErrCodeInsufficientResources = 6
	// ErrCodeAborted (-100) — Round 31 #6 (2026-08-09): soft cancel от Go-стороны
	// через bridge.RequestAbort (ctx.Done, user Stop, balancer shutdown). Отрицательное
	// значение специально — чтобы легко отличить от positive int (token count) и
	// от других BRIDGE_ERR_* (1..6). Используется для type switch и metrics:
	// cancelled_count telemetry в cppworker / balancer.
	ErrCodeAborted = -100
)

// ErrAborted — sentinel для errors.Is(). Возвращается из bridge.Infer /
// bridge.InferStream когда C-bridge прервал инференс по bridge_request_abort
// (Round 31 #6). Также используется в R60.59 для load abort — bridge.LoadModel /
// bridge.LoadModelWithEarlyHandle оборачивают C-bridge abort error в этот
// sentinel через wrapLoadError (определена в bridge_load_error.go — отдельный
// файл без CGO dependency, чтобы тестироваться в stub mode). Не считается
// ошибкой для retry-логики (cancel ≠ failure).
var ErrAborted = fmt.Errorf("bridge: inference aborted by user (BRIDGE_ERR_ABORTED)")

// R248/B3: vision-запрос, который мост не может обслужить — модель без mmproj,
// нечитаемая картинка, несогласованные медиа-маркеры. cppworker отвечает
// 415 (или 400 для битой картинки), а не 500: это ограничение возможностей,
// а не сбой сервера.
const ErrCodeVisionUnsupported = 7 // == BRIDGE_ERR_VISION_UNSUPPORTED (c/bridge/bridge.h)

var ErrVisionUnsupported = fmt.Errorf("bridge: model cannot process images (BRIDGE_ERR_VISION_UNSUPPORTED)")

// BridgeErrorInfo — Go-представление C BridgeErrorInfo (см. bridge.h).
// Заполняется C-кодом при любом не-OK-возврате из bridge_infer/bridge_infer_stream.
// Доступно через GetLastErrorInfo() сразу после такого возврата.
type BridgeErrorInfo struct {
	Code         int // один из ErrCode* выше
	CurrentNCtx  int // фактический n_ctx загруженной модели
	RequiredNCtx int // минимальный n_ctx, который нужен для запроса
	ActualTokens int // размер prompt в токенах
	NPredict     int // запрошенное число генерируемых токенов
	NCtxOverride int // значение n_ctx_override из params (0 если не задан)
	MaxVRAMNCtx  int // оценочный максимум n_ctx для текущей VRAM (0 если неизвестно)
	// R593 (2026-11-19): справочная «тень» — потолок с резервом под compute-buffer
	// и размер этого резерва. Решение принимается по MaxVRAMNCtx (выше).
	MaxVRAMNCtxReserved  int
	MaxVRAMNCtxReserveMB int
	Message              string // человекочитаемое описание ошибки
}

// formatBridgeNumbers — числовой хвост ошибки моста: ТОЛЬКО измеренные значения.
//
// R493 (2026-11-17). Живой факт второго стенда: клиент получал текст
//
//	stream inference failed with code 1: llama_decode failed for prompt batch
//	(...) (current_n_ctx=0, required_n_ctx=0, max_vram_n_ctx=218989)
//
// при загруженном окне 131072 и промпте 80878 токенов. Числа не измерялись:
// generic-ошибки C-моста кладут в структуру нули (и, бывает, оставляют
// max_vram_n_ctx от предыдущей ошибки). Ноль в current_n_ctx читался оператором
// как «окно 0», хотя это «неизвестно».
//
// Теперь печатаются только ненулевые поля; если измеренных нет — честная
// подпись вместо нулей. Для ошибок про окно (коды 2/3) числа заполняются
// C-мостом (см. window_fit.c), поэтому там хвост информативный.
func formatBridgeNumbers(info *BridgeErrorInfo) string {
	if info == nil {
		return ""
	}
	var parts []string
	if info.CurrentNCtx > 0 {
		parts = append(parts, fmt.Sprintf("current_n_ctx=%d", info.CurrentNCtx))
	}
	if info.RequiredNCtx > 0 {
		parts = append(parts, fmt.Sprintf("required_n_ctx=%d", info.RequiredNCtx))
	}
	if info.ActualTokens > 0 {
		parts = append(parts, fmt.Sprintf("actual_tokens=%d", info.ActualTokens))
	}
	if info.NPredict > 0 {
		parts = append(parts, fmt.Sprintf("n_predict=%d", info.NPredict))
	}
	if info.MaxVRAMNCtx > 0 {
		parts = append(parts, fmt.Sprintf("max_vram_n_ctx=%d", info.MaxVRAMNCtx))
	}
	// R593: справочный потолок печатается рядом с применяемым и ТОЛЬКО если измерен.
	// Оператор должен видеть оба числа в самом тексте отказа, а не искать их в
	// отдельном запросе: на 27B/A10 окно 201216 при безрезервном потолке 251254
	// съело всю карту (414 MB свободно) и декод упал с `code 1`.
	if info.MaxVRAMNCtxReserved > 0 {
		parts = append(parts, fmt.Sprintf("max_vram_n_ctx_reserved=%d", info.MaxVRAMNCtxReserved))
		if info.MaxVRAMNCtxReserveMB > 0 {
			parts = append(parts, fmt.Sprintf("vram_reserve_mb=%d", info.MaxVRAMNCtxReserveMB))
		}
	}
	if len(parts) == 0 {
		return " (числа не измерены: ошибка не про окно; см. лог cppworker и /api/models)"
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

// GetLastErrorInfo возвращает структурированную информацию о последней ошибке
// из C-bridge. Должна вызываться СРАЗУ после того, как Infer/InferStream вернул
// ошибку. Действительна до следующего вызова C-bridge.
//
// Если ошибки не было (или прошло несколько успешных вызовов), возвращает
// BridgeErrorInfo{Code: ErrCodeOK}.
func GetLastErrorInfo() *BridgeErrorInfo {
	cInfo := C.bridge_get_last_error_info()
	if cInfo == nil {
		return &BridgeErrorInfo{Code: ErrCodeOK}
	}
	return &BridgeErrorInfo{
		Code:         int(cInfo.code),
		CurrentNCtx:  int(cInfo.current_n_ctx),
		RequiredNCtx: int(cInfo.required_n_ctx),
		ActualTokens: int(cInfo.actual_tokens),
		NPredict:     int(cInfo.n_predict),
		NCtxOverride: int(cInfo.n_ctx_override),
		MaxVRAMNCtx:  int(cInfo.max_vram_n_ctx),
		// R593: справочная «тень» резерва VRAM (решение принимается по полю выше).
		MaxVRAMNCtxReserved:  int(cInfo.max_vram_n_ctx_reserved),
		MaxVRAMNCtxReserveMB: int(cInfo.max_vram_n_ctx_reserve_mb),
		Message:              C.GoString(&cInfo.message[0]),
	}
}

// ErrNCtxNeedsReload — sentinel для errors.Is. Возвращается Go-обёрткой
// Infer/InferStream, если C-мост сигнализировал ErrCodeNCtxNeedsReload.
// Используется в balancer для решения: дёрнуть auto-reload на бэкенде
// (если VRAM позволяет) или вернуть 413 клиенту.
var ErrNCtxNeedsReload = fmt.Errorf("n_ctx exceeds loaded model; auto-reload may be possible")

// ErrPromptTooLong — sentinel для errors.Is. C-bridge вернул ErrCodePromptTooLong.
// Это hard error: даже с reload не получится, потому что prompt сам по себе
// слишком длинный (либо n_predict > запрошенного n_ctx).
var ErrPromptTooLong = fmt.Errorf("prompt + n_predict exceeds n_ctx")

// ModelMetadata — метаданные модели
// MTPStats — R1154: накопленные counters MTP-helper'а для загруженной модели.
// Active=false означает, что helper не создан (MTP off/не MTP-модель).
type MTPStats struct {
	Active    bool   `json:"active"`
	Requests  uint64 `json:"requests"`
	Drafted   uint64 `json:"drafted"`
	Accepted  uint64 `json:"accepted"`
	Generated uint64 `json:"generated"`
}

type ModelMetadata struct {
	Description    string
	Architecture   string
	ContextLength  int
	NLayers        int
	NHeads         int
	NKvHeads       int // NEW: GQA kv heads
	HeadDimK       int // R705: реальная ширина головы K (llama_hparams.n_embd_head_k_full)
	HeadDimV       int // R705: реальная ширина головы V (llama_hparams.n_embd_head_v_full)
	NEmbd          int
	NVocab         int
	SizeTotalBytes uint64
	// HeadDimSource — R705: откуда взяты HeadDimK/HeadDimV:
	//   HeadDimSourceGGUF     — из <arch>.attention.key_length/value_length (факт);
	//   HeadDimSourceComputed — прежняя формула n_embd/n_heads (нет ключа, нестандартная
	//                           модель или старый мост);
	//   ""                    — мост не сообщил (старый бинарь); потребитель обязан
	//                           читать это как Computed, а не как факт.
	HeadDimSource string
}

// R705 (2026-11-24): значения HeadDimSource. Одна строка на весь стек: cppworker
// публикует её в /api/models (head_dim_source), балансер разбирает в
// types.LlamaCppModel.HeadDimSource, cppbackend кладёт в ModelInfo.HeadDimSource.
const (
	// HeadDimSourceGGUF — ширина головы взята из GGUF-метаданных модели
	// (<arch>.attention.key_length/value_length), то есть из того же ключа,
	// из которого llama.cpp заполняет llama_hparams при загрузке.
	HeadDimSourceGGUF = "gguf"
	// HeadDimSourceComputed — прежняя формула n_embd/n_heads. Число остаётся
	// рабочим (обратная совместимость), но это ОЦЕНКА, а не измерение.
	HeadDimSourceComputed = "computed"
)

// StreamCallback — функция обратного вызова для стриминга
// Возвращает true для продолжения, false для остановки
type StreamCallback func(token string) bool

// ============================================================
// Bridge — синглтон для доступа к C-функциям
// ============================================================

var (
	mu       sync.Mutex
	initDone bool
)

// Init инициализирует bridge (вызывается один раз)
func Init() error {
	mu.Lock()
	defer mu.Unlock()
	if initDone {
		return nil
	}
	C.bridge_init()
	initDone = true
	return nil
}

// Version возвращает версию bridge
func Version() string {
	cstr := C.bridge_version()
	return C.GoString(cstr)
}

// GetGPUCount возвращает количество доступных GPU
func GetGPUCount() int {
	return int(C.bridge_get_gpu_count())
}

// GetLastGPULayers — R83 §3.2 (2026-09-26): сколько слоёв фактически ушло на
// GPU в последнем успешном LoadModel/LoadModelWithEarlyHandle (после клампа
// C-стороны по свободной VRAM). -1 = загрузки ещё не было.
//
// Зачем: C-bridge может понизить n_gpu_layers, если запрошенный план заведомо
// не помещается в VRAM (модель на CPU). Без чтения этого значения Go-сторона
// не увидела бы подмену плана и логировала бы несуществующий offload.
func GetLastGPULayers() int {
	return int(C.bridge_get_last_gpu_layers())
}

// GetContextSizes — R83-fix (2026-09-30): РЕАЛЬНЫЕ размеры контекста у llama.cpp.
//
// Возвращает (nCtx, nCtxSeq): суммарное окно и окно ОДНОГО слота. llama.cpp
// выравнивает значения (n_ctx_seq = PAD(n_ctx / n_seq_max, 256), затем
// n_ctx = n_ctx_seq * n_seq_max), поэтому «запрошенное при загрузке» может
// отличаться от фактического (на стенде 31974 против 32256). Без этого
// cppworker сообщал балансеру одно число, а модель имела другое: балансер
// отправлял n_ctx_override больше фактического, получал code=2 «exceeds model's
// effective n_ctx» и уходил в auto-reload → 413 клиенту.
func GetContextSizes(m *ModelHandle) (nCtx int, nCtxSeq int, err error) {
	if m == nil || m.ptr == nil {
		return 0, 0, fmt.Errorf("GetContextSizes: nil model handle")
	}
	var cCtx, cSeq C.int32_t
	if ret := C.bridge_get_context_sizes(unsafe.Pointer(m.ptr), &cCtx, &cSeq); ret != 0 {
		return 0, 0, fmt.Errorf("bridge_get_context_sizes: %s", C.GoString(C.bridge_last_error()))
	}
	return int(cCtx), int(cSeq), nil
}

// PrefixReuseStatus — R839 (2026-12-03): умеет ли ЗАГРУЖЕННАЯ модель
// переиспользовать префикс-KV между запросами (наблюдение, а не статическое
// свойство).
//
//	(true,  true)  — переиспользование уже удавалось (откат префикса поддержан);
//	(false, true)  — частичный откат уже НЕ удавался (гибридная память: qwen35);
//	(false, false) — наблюдений нет (модель только загружена).
//
// Нужно воркеру, чтобы решать, сжимать ли историю (CPPWORKER_HISTORY_COMPACT=auto):
// на модели с обычной attention сжатие только рвёт префикс-кэш, на гибридной —
// уменьшает цену каждого хода.
func PrefixReuseStatus(m *ModelHandle) (supported bool, known bool) {
	if m == nil || m.ptr == nil {
		return false, false
	}
	switch int32(C.bridge_prefix_reuse_status(unsafe.Pointer(m.ptr))) {
	case 0:
		return false, true
	case 1:
		return true, true
	}
	return false, false
}

// PrefixStateStats — R860 (2026-12-05): счётчики полного снимка состояния
// последовательности (Qwen4/Qwen3.8, гибридная память). Значения процессные:
// один мост обслуживает одну загруженную модель за раз.
type PrefixStateCounters struct {
	Enabled       uint64
	Saves         uint64
	SaveSkips     uint64
	SaveErrors    uint64
	Bytes         uint64
	Restores      uint64
	RestoreHits   uint64
	RestoreMisses uint64
	RestoreErrors uint64
	ReusedTokens  uint64
	SaveMS        uint64
	RestoreMS     uint64
}

// PrefixStateStats — снимок счётчиков моста. Безопасен и без загруженной
// модели: счётчики живут на уровне процесса.
func PrefixStateStats() PrefixStateCounters {
	var c C.BridgePrefixStateStats
	C.bridge_prefix_state_stats(&c)
	return PrefixStateCounters{
		Enabled:       uint64(c.enabled),
		Saves:         uint64(c.saves),
		SaveSkips:     uint64(c.save_skips),
		SaveErrors:    uint64(c.save_errors),
		Bytes:         uint64(c.bytes),
		Restores:      uint64(c.restores),
		RestoreHits:   uint64(c.restore_hits),
		RestoreMisses: uint64(c.restore_misses),
		RestoreErrors: uint64(c.restore_errors),
		ReusedTokens:  uint64(c.reused_tokens),
		SaveMS:        uint64(c.save_ms),
		RestoreMS:     uint64(c.restore_ms),
	}
}

// GetGPUInfo возвращает информацию о GPU
func GetGPUInfo(index int) (*GPUDevice, error) {
	var info C.GPUDeviceInfo
	ret := C.bridge_get_gpu_info(C.int(index), &info)
	if ret != 0 {
		return nil, fmt.Errorf("bridge_get_gpu_info: %s", C.GoString(C.bridge_last_error()))
	}
	return &GPUDevice{
		Index:           int(info.index),
		VRAMTotalMB:     uint64(info.vram_total_mb),
		VRAMFreeMB:      uint64(info.vram_free_mb),
		Name:            C.GoString(&info.name[0]),
		ComputeCapMajor: int(info.compute_capability_major),
		ComputeCapMinor: int(info.compute_capability_minor),
		VRAMFreeSource:  int(info.vram_free_source),
	}, nil
}

// DeviceInfo — устройство раскладки слоёв: локальная карта (CUDA) или
// устройство подключённого RPC-узла. Порядок элементов совпадает с тем, что
// уходит в llama_model_params.devices (локальные первыми), поэтому по нему
// строится tensor_split.
type DeviceInfo struct {
	Name        string
	Type        int // ggml_backend_dev_type: 0=CPU, 1=GPU, 2=IGPU, 3=ACCEL, 4=META
	IsRemote    bool
	MemoryFree  uint64 // байт (для RPC — с удалённого узла)
	MemoryTotal uint64
}

// maxPlanningDevices — сколько устройств раскладки читает Go-планировщик.
// Двух машин хватает с запасом (локальные + по одному устройству на узел);
// значение нужно только как размер C-массива.
const maxPlanningDevices = 32

// CollectDevices — S1 (2026-10-13): список устройств раскладки ДО загрузки модели.
//
// Зачем Go-стороне: memfit и расчёт tensor_split принимают решение о числе слоёв
// раньше, чем вызывается bridge_load_model. Без этого списка они видят только
// локальную карту и урезают план так, что удалённый узел простаивает (живая
// проба: requested=48 → reduced=20, llama.cpp получил одну строку «using device
// CUDA0»).
//
// Пустой результат = RPC не настроен или ни один узел не подключился: вызывающий
// обязан вести себя как раньше (планировать по локальным GPU), а не считать, что
// устройств нет вовсе.
func CollectDevices(cfg ModelConfig) []DeviceInfo {
	cCfg := C.ModelConfig{}
	cCfg.split_mode = C.int(cfg.SplitMode)
	cleanupRPC := fillRPCEndpointsR108(&cCfg, cfg.RPCServers)
	defer cleanupRPC()

	buf := make([]C.BridgeDeviceInfo, maxPlanningDevices)
	n := C.bridge_collect_devices(&cCfg, &buf[0], C.int(maxPlanningDevices))
	if n <= 0 {
		return nil
	}
	out := make([]DeviceInfo, 0, int(n))
	for i := 0; i < int(n); i++ {
		d := buf[i]
		out = append(out, DeviceInfo{
			Name:        C.GoString(&d.name[0]),
			Type:        int(d.dev_type),
			IsRemote:    d.is_remote != 0,
			MemoryFree:  uint64(d.memory_free),
			MemoryTotal: uint64(d.memory_total),
		})
	}
	return out
}

// LocalGPUDeviceNamesR901 — имена локальных GPU для rpc-server -d. R901:
// default rpc-server отдаёт только ускорители; чтобы донор отдавал ещё и RAM,
// Go-супервизор формирует список GPU + CPU.
func LocalGPUDeviceNamesR901() []string {
	const stride, max = 64, 32
	buf := make([]C.char, stride*max)
	n := C.bridge_collect_local_gpu_names(&buf[0], stride, max)
	if n <= 0 {
		return nil
	}
	out := make([]string, 0, int(n))
	for i := 0; i < int(n); i++ {
		name := C.GoString(&buf[i*stride])
		if name != "" {
			out = append(out, name)
		}
	}
	return out
}

// RPCEndpointForDeviceR901 — точный endpoint RPC-устройства по имени
// (RPC0/RPC1/...), записанный C-мостом при подключении серверов. Нужен, когда
// лог llama.cpp не содержит строки с адресом для каждого удалённого устройства.
func RPCEndpointForDeviceR901(device string) string {
	if device == "" {
		return ""
	}
	cdev := C.CString(device)
	defer C.free(unsafe.Pointer(cdev))
	return C.GoString(C.bridge_rpc_endpoint_for_device(cdev))
}

// fillRPCEndpointsR108 — S1 (2026-10-11): положить RPC-узлы раскладки в C-конфиг.
//
// Возвращает функцию освобождения: C-строки и массив указателей должны жить,
// пока bridge_load_model не вернулся (C-сторона читает их при регистрации
// устройств и при создании модели). Caller обязан сделать defer.
//
// ПОЧЕМУ ОТДЕЛЬНАЯ ФУНКЦИЯ, А НЕ ДВЕ ВСТАВКИ. Конфиг собирается в ДВУХ местах —
// LoadModel и LoadModelWithEarlyHandle. Если заполнить RPC только в одном,
// раскладка останется локальной ровно на том пути, которым ходит cppworker
// (cancellable load), и это будет выглядеть как «RPC не работает» без единой
// ошибки в логе.
func fillRPCEndpointsR108(cCfg *C.ModelConfig, servers []string) func() {
	if len(servers) == 0 {
		return func() {}
	}
	cs := make([]*C.char, len(servers))
	for i, ep := range servers {
		cs[i] = C.CString(ep)
	}
	var pinner runtime.Pinner
	pinner.Pin(&cs[0])
	cCfg.rpc_endpoints = &cs[0]
	cCfg.rpc_endpoints_len = C.int(len(servers))
	return func() {
		for _, p := range cs {
			C.free(unsafe.Pointer(p))
		}
		pinner.Unpin()
	}
}

// applyAdvancedModelConfig — R861: прокинуть расширенные параметры
// llama_model_params/llama_context_params в C. -1 у int-полей означает
// «не задано»; C-сторона оставляет default_params.
func applyAdvancedModelConfig(cCfg *C.ModelConfig, cfg ModelConfig) {
	cCfg.n_ubatch = C.int(cfg.NUbatch)
	cCfg.n_threads_batch = C.int(cfg.NThreadsBatch)
	cCfg.load_mode = C.int(cfg.LoadMode)
	cCfg.offload_kqv = C.int(cfg.OffloadKQV)
	cCfg.op_offload = C.int(cfg.OpOffload)
	cCfg.kv_unified = C.int(cfg.KVUnified)
	cCfg.swa_full = C.int(cfg.SWAFull)
	cCfg.no_perf = C.int(cfg.NoPerf)
	cCfg.n_rs_seq = C.int(cfg.NRsSeq)
	cCfg.ctx_type = C.int(cfg.CtxType)
	cCfg.pooling_type = C.int(cfg.PoolingType)
	cCfg.rope_scaling_type = C.int(cfg.RopeScalingType2)
	cCfg.yarn_ext_factor = C.float(cfg.YarnExtFactor)
	cCfg.yarn_attn_factor = C.float(cfg.YarnAttnFactor)
	cCfg.yarn_beta_fast = C.float(cfg.YarnBetaFast)
	cCfg.yarn_beta_slow = C.float(cfg.YarnBetaSlow)
	cCfg.yarn_orig_ctx = C.int(cfg.YarnOrigCtx)
	cCfg.moe_cache_size = C.uint64_t(cfg.MoECacheSize)
	cCfg.moe_cache_cpu_share = C.float(cfg.MoECacheCPUShare)
	cCfg.load_mtp = C.int(0)
	if cfg.LoadMTP {
		cCfg.load_mtp = C.int(1)
	}
	cCfg.mtp_max_draft = C.int(cfg.MTPMaxDraft)
	cCfg.mtp_parallel = C.int(0)
	if cfg.MTPParallel {
		cCfg.mtp_parallel = C.int(1)
	}
}

// LoadModel загружает GGUF модель
func LoadModel(cfg ModelConfig) (*ModelHandle, error) {
	cCfg := C.ModelConfig{}

	modelPathC := C.CString(cfg.ModelPath)
	defer C.free(unsafe.Pointer(modelPathC))
	cCfg.model_path = modelPathC

	cCfg.n_ctx = C.int(cfg.NContext)
	cCfg.n_batch = C.int(cfg.NBatch)
	cCfg.n_threads = C.int(cfg.NThreads)
	cCfg.n_threads_batch = C.int(cfg.NThreadsBatch)
	cCfg.n_gpu_layers = C.int(cfg.NGPULayers)
	cCfg.main_gpu = C.int(cfg.MainGPU)

	cCfg.flash_attn_type = C.int(cfg.FlashAttnType)
	if cfg.NUMA {
		cCfg.numa = 1
	}
	if cCfg.n_threads <= 0 {
		cCfg.n_threads = C.int(runtime.NumCPU())
	}

	// Tensor split (Phase 8 P.4): array + split_mode.
	//
	// S1 (2026-10-13): массив ОБЯЗАН быть pinned. Раньше здесь был просто
	// `cCfg.tensor_split = &ts[0]`, и как только раскладка реально включалась
	// (несколько устройств), cgo падал с
	//
	//	panic: runtime error: cgo argument has Go pointer to unpinned Go pointer
	//
	// Это живой дефект: до S1 tensor_split не заполнялся (одна карта → GPUCount=1),
	// поэтому паника не воспроизводилась. Pin держим до конца C-вызова.
	var tsPinner runtime.Pinner
	defer tsPinner.Unpin()
	if len(cfg.TensorSplit) > 0 {
		ts := make([]C.float, len(cfg.TensorSplit))
		for i, v := range cfg.TensorSplit {
			ts[i] = C.float(v)
		}
		tsPinner.Pin(&ts[0])
		cCfg.tensor_split = &ts[0]
		cCfg.tensor_split_len = C.int(len(cfg.TensorSplit))
	}
	// split_mode: -1 = use llama.cpp default; 0-3 = explicit value.
	cCfg.split_mode = C.int(cfg.SplitMode)

	// S1: RPC-узлы раскладки (см. fillRPCEndpointsR108).
	cleanupRPC := fillRPCEndpointsR108(&cCfg, cfg.RPCServers)
	defer cleanupRPC()

	if cfg.UseMmap {
		cCfg.use_mmap = 1
	}
	if cfg.UseMlock {
		cCfg.use_mlock = 1
	}

	// Session 16 (2026-06-27): Parallel + KVCacheType.
	// В актуальной llama.cpp (b4500+) "n_parallel" нет — есть n_seq_max
	// (max number of sequences, см. llama_context_params).
	// В C-bridge пробрасываем напрямую в n_seq_max.
	cCfg.n_parallel = C.int(cfg.NParallel)
	// kv_cache_type в Go API: "f16" | "q8_0" | "q4_0" | "" (inherit default).
	// Маппим в int по схеме, документированной в bridge.h:
	//   f16  → 0 (default, наследуется из llama_context_default_params)
	//   q8_0 → 1 (enum ggml_type GGML_TYPE_Q8_0 = 8)
	//   q4_0 → 2 (enum ggml_type GGML_TYPE_Q4_0 = 2)
	// Если строка пустая или неизвестная — 0 (bridge.c интерпретирует как default).
	cCfg.kv_cache_type = C.int(kvCacheTypeToBridgeInt(cfg.KVCacheType))
	applyAdvancedModelConfig(&cCfg, cfg)

	// Round 7: pack OverrideTensors parallel arrays to C.
	// Use runtime.Pinner to keep the slice backing array from being
	// moved by the GC during the C call, and free C-strings inline.
	if len(cfg.OverrideTensors) > 0 && len(cfg.OverrideTensors) == len(cfg.OverrideTensorBufts) {
		pinnedPats := make([]*C.char, len(cfg.OverrideTensors))
		pinnedBufts := make([]*C.char, len(cfg.OverrideTensorBufts))
		for i, p := range cfg.OverrideTensors {
			pinnedPats[i] = C.CString(p)
			defer C.free(unsafe.Pointer(pinnedPats[i]))
		}
		for i, b := range cfg.OverrideTensorBufts {
			pinnedBufts[i] = C.CString(b)
			defer C.free(unsafe.Pointer(pinnedBufts[i]))
		}
		cCfg.override_tensor_count = C.int(len(cfg.OverrideTensors))
		var pinner runtime.Pinner
		defer pinner.Unpin()
		pinner.Pin(&pinnedPats[0])
		pinner.Pin(&pinnedBufts[0])
		cCfg.override_tensor_patterns = &pinnedPats[0]
		cCfg.override_tensor_buft_names = &pinnedBufts[0]
	}

	var errMsg *C.char
	// R60.57 follow-up (2026-09-13): bridge_load_model теперь принимает
	// out_handle* для early handle exposure. Legacy LoadModel (этот путь)
	// передаёт NULL — handle доступен только после возврата C-функции.
	// Для cancellable load используйте LoadModelWithEarlyHandle.
	handle := C.bridge_load_model(&cCfg, &errMsg, nil)
	if handle == nil {
		errStr := ""
		if errMsg != nil {
			errStr = C.GoString(errMsg)
			C.bridge_free_string(errMsg)
		}
		// R60.59 (2026-09-14): use wrapLoadError helper to wrap abort in ErrAborted.
		return nil, wrapLoadError(errStr)
	}

	return &ModelHandle{ptr: handle, path: cfg.ModelPath}, nil
}

// LoadModelWithEarlyHandle загружает GGUF модель и ЗАРАНЕЕ (до blocking
// llama_model_load_from_file) записывает C-уровневый handle в
// earlyHandle.ptr. Это позволяет отдельной горутине (например,
// ctx.Done watcher в cppworker's LoadModelWithOpts) видеть handle
// во время load и вызывать bridge.RequestLoadAbort(handle) для
// отмены.
//
// Семантика:
//
//   - earlyHandle != nil: caller должен pre-allocate ModelHandle (или взять
//     из существующего modelInstance). C записывает (ModelHandle)im в
//     earlyHandle.ptr СРАЗУ после malloc+atomic_init, до llama_model_load_from_file.
//     В error paths earlyHandle.ptr сбрасывается в NULL.
//   - earlyHandle == nil: ошибка (earlyHandle обязателен).
//
// Возвращаемый *ModelHandle — копия, указывающая на тот же C-уровневый
// handle. Caller может использовать любой из них.
//
// Thread-safety: caller обязан синхронизировать доступ к earlyHandle.ptr
// в своей горутине (atomic.Pointer или mutex). C writes to *out_handle —
// pointer-sized write, naturally atomic на платформах Go (x86-64, ARM64).
//
// ВНИМАНИЕ: используется runtime.Pinner для earlyHandle.ptr чтобы GC
// не переместил поле во время C-вызова.
//
// R60.57 follow-up: см. bridge.h:bridge_load_model для детального
// контракта и комментарии в bridge.c (C-bridge implementation).
func LoadModelWithEarlyHandle(cfg ModelConfig, earlyHandle *ModelHandle) (*ModelHandle, error) {
	if earlyHandle == nil {
		return nil, fmt.Errorf("LoadModelWithEarlyHandle: earlyHandle is nil")
	}

	cCfg := C.ModelConfig{}

	modelPathC := C.CString(cfg.ModelPath)
	defer C.free(unsafe.Pointer(modelPathC))
	cCfg.model_path = modelPathC

	cCfg.n_ctx = C.int(cfg.NContext)
	cCfg.n_batch = C.int(cfg.NBatch)
	cCfg.n_threads = C.int(cfg.NThreads)
	cCfg.n_threads_batch = C.int(cfg.NThreadsBatch)
	cCfg.n_gpu_layers = C.int(cfg.NGPULayers)
	cCfg.main_gpu = C.int(cfg.MainGPU)

	cCfg.flash_attn_type = C.int(cfg.FlashAttnType)
	if cfg.NUMA {
		cCfg.numa = 1
	}
	if cCfg.n_threads <= 0 {
		cCfg.n_threads = C.int(runtime.NumCPU())
	}

	// Tensor split (Phase 8 P.4): array + split_mode.
	//
	// S1 (2026-10-13): см. подробный комментарий в LoadModel — массив обязан быть
	// pinned, иначе cgo паникует «Go pointer to unpinned Go pointer» на первой же
	// реальной раскладке (несколько устройств).
	var tsPinner runtime.Pinner
	defer tsPinner.Unpin()
	if len(cfg.TensorSplit) > 0 {
		ts := make([]C.float, len(cfg.TensorSplit))
		for i, v := range cfg.TensorSplit {
			ts[i] = C.float(v)
		}
		tsPinner.Pin(&ts[0])
		cCfg.tensor_split = &ts[0]
		cCfg.tensor_split_len = C.int(len(cfg.TensorSplit))
	}
	cCfg.split_mode = C.int(cfg.SplitMode)

	// S1: RPC-узлы раскладки (см. fillRPCEndpointsR108). Второй путь сборки
	// конфига — именно им ходит cppworker при cancellable load.
	cleanupRPC := fillRPCEndpointsR108(&cCfg, cfg.RPCServers)
	defer cleanupRPC()

	if cfg.UseMmap {
		cCfg.use_mmap = 1
	}
	if cfg.UseMlock {
		cCfg.use_mlock = 1
	}

	// Session 16 (2026-06-27): Parallel + KVCacheType.
	cCfg.n_parallel = C.int(cfg.NParallel)
	cCfg.kv_cache_type = C.int(kvCacheTypeToBridgeInt(cfg.KVCacheType))
	applyAdvancedModelConfig(&cCfg, cfg)

	// R83 §3.2/§3.4: числа KV-кэша от планировщика (см. ModelConfig.KVLayers).
	cCfg.kv_layers = C.int(cfg.KVLayers)
	cCfg.kv_head_dim = C.int(cfg.KVHeadDim)

	// Round 7: pack OverrideTensors parallel arrays to C.
	if len(cfg.OverrideTensors) > 0 && len(cfg.OverrideTensors) == len(cfg.OverrideTensorBufts) {
		pinnedPats := make([]*C.char, len(cfg.OverrideTensors))
		pinnedBufts := make([]*C.char, len(cfg.OverrideTensorBufts))
		for i, p := range cfg.OverrideTensors {
			pinnedPats[i] = C.CString(p)
			defer C.free(unsafe.Pointer(pinnedPats[i]))
		}
		for i, b := range cfg.OverrideTensorBufts {
			pinnedBufts[i] = C.CString(b)
			defer C.free(unsafe.Pointer(pinnedBufts[i]))
		}
		cCfg.override_tensor_count = C.int(len(cfg.OverrideTensors))
		var pinner runtime.Pinner
		defer pinner.Unpin()
		pinner.Pin(&pinnedPats[0])
		pinner.Pin(&pinnedBufts[0])
		cCfg.override_tensor_patterns = &pinnedPats[0]
		cCfg.override_tensor_buft_names = &pinnedBufts[0]
	}

	// CRITICAL: pin earlyHandle.ptr чтобы GC не переместил поле во время
	// blocking C-вызова. C пишет (ModelHandle)im в &earlyHandle.ptr
	// СРАЗУ после malloc, до llama_model_load_from_file.
	var ptrPinner runtime.Pinner
	defer ptrPinner.Unpin()
	ptrPinner.Pin(&earlyHandle.ptr)

	// Установим path сразу (до C-вызова) — caller уже знает путь.
	earlyHandle.path = cfg.ModelPath

	var errMsg *C.char
	handle := C.bridge_load_model(&cCfg, &errMsg, &earlyHandle.ptr)
	if handle == nil {
		// C-bridge в error path сбрасывает *out_handle в NULL — watcher
		// не будет видеть dangling pointer. Здесь — defensive copy
		// earlyHandle.ptr = nil (на случай если C не сбросил).
		earlyHandle.ptr = nil
		errStr := ""
		if errMsg != nil {
			errStr = C.GoString(errMsg)
			C.bridge_free_string(errMsg)
		}
		// R60.59 (2026-09-14): wrap load-abort error in ErrAborted sentinel so
		// callers (backend.LoadModelWithOpts, balancer proxy) can distinguish
		// user-initiated cancel from generic load failure via errors.Is.
		// R60.59 (2026-09-14): use wrapLoadError helper (same as LoadModel).
		return nil, wrapLoadError(errStr)
	}

	// Sanity-check: handle returned by C == *out_handle (early pointer).
	// Если нет — C переаллоцировал im (теоретически не должно быть),
	// defensive copy использует final handle.
	if handle != earlyHandle.ptr {
		earlyHandle.ptr = handle
	}

	return &ModelHandle{ptr: handle, path: cfg.ModelPath}, nil
}

// FreeModel выгружает модель
func (m *ModelHandle) FreeModel() {
	if m == nil || m.ptr == nil {
		return
	}
	C.bridge_free_model(m.ptr)
	m.ptr = nil
}

// SetEmbeddingsMode — Round 39 (2026-08-18): toggle cparams.embeddings on the
// loaded context. Cheap (single bool write in llama.cpp's cparams, no memory
// ops, no KV cache impact — verified in c/llama.cpp/src/llama-context.cpp:1153-1160).
//
// Used by the C-bridge chat and embedding paths internally (chat → ModeChat
// before each llama_decode, embedding → ModeEmbedding at function entry).
// Exposed here for observability and external callers (tests, custom
// integrations).
//
// Returns error only if handle is nil or C-bridge rejects (e.g., model
// unloaded, context is NULL).
func (m *ModelHandle) SetEmbeddingsMode(mode BridgeMode) error {
	if m == nil || m.ptr == nil {
		return fmt.Errorf("SetEmbeddingsMode: model not loaded")
	}
	rc := C.bridge_set_embeddings_mode(m.ptr, C.int(mode))
	if rc != 0 {
		// Pull last error from C-bridge for diagnostics.
		errInfo := C.bridge_get_last_error_info()
		msg := "unknown error"
		if errInfo != nil {
			msg = C.GoString(&errInfo.message[0])
		}
		return fmt.Errorf("bridge_set_embeddings_mode failed (mode=%d): %s", mode, msg)
	}
	return nil
}

// LoadMMProj — R248/B2 (2026-10-27): загрузка mmproj-проектора (vision)
// рядом с уже загруженной текстовой моделью.
//
// Вызывается cppworker'ом после успешного Load, если для модели указан
// mmproj-файл. Успех означает: проектор загружен И mtmd подтвердил vision.
// Ошибка не инвалидирует текстовую модель (честная деградация).
func (m *ModelHandle) LoadMMProj(path string) error {
	if m == nil || m.ptr == nil {
		return fmt.Errorf("LoadMMProj: model not loaded")
	}
	if path == "" {
		return fmt.Errorf("LoadMMProj: empty projector path")
	}
	cPath := C.CString(path)
	defer C.free(unsafe.Pointer(cPath))
	if rc := C.bridge_load_mmproj(m.ptr, cPath); rc != 0 {
		msg := "unknown error"
		if errInfo := C.bridge_get_last_error_info(); errInfo != nil {
			msg = C.GoString(&errInfo.message[0])
		}
		return fmt.Errorf("bridge_load_mmproj failed: %s", msg)
	}
	return nil
}

// MMProjLoaded — R248/B2: загружен ли для модели vision-проектор.
// Наличие проектора — единственный источник правды для capabilities.vision;
// по имени модели capability не выводится.
func (m *ModelHandle) MMProjLoaded() bool {
	if m == nil || m.ptr == nil {
		return false
	}
	return C.bridge_mmproj_loaded(m.ptr) != 0
}

// ============================================================
// Round 31 #6 (2026-08-09): Abort API — Go-side bindings
// ============================================================
//
// Реализация требует C-side патча из c/bridge/ABORT_API_C_PATCH.md
// (atomic_int abort_requested в InternalModel + 3 export-функции).
// До применения C-патча эти функции вызовут cgo linker error.
//
// Семантика:
//   - RequestAbort помечает текущий/следующий infer для данной модели как
//     aborted. C-bridge проверяет atomic flag между llama_decode батчами
//     и возвращает BRIDGE_ERR_ABORTED (= -100) на ближайшей check point.
//   - Cancel latency = single batch time (10-200ms для typical моделей).
//   - Модель НЕ выгружается. После abort флаг сбрасывается в начале
//     следующего infer, модель пригодна для повторного использования.
//   - Thread-safe: можно вызывать из любой горутины (включая ctx.Done
//     watcher goroutine) — atomic_store в C гарантирует memory visibility.
//   - Idempotent: повторный RequestAbort — no-op (атомарный flag уже = 1).
//
// Precondition: model загружен через bridge.LoadModel и не выгружен.
// Postcondition: после возврата из RequestAbort активный infer (если есть)
// вернёт ошибку с errors.Is(err, ErrAborted) == true в течение cancel latency.

// RequestAbort помечает текущий/следующий infer для данной модели как aborted.
// Неблокирующая — atomic_store мгновенный. Сам cancel происходит асинхронно
// в C-bridge на ближайшей check point.
//
// DEPRECATED (R63, 2026-09-15): per-model abort — race condition. Используй
// SetInferAbort(*int32, 1) с per-infer flag из Infer/InferStream.
//
// Возвращает error если model == nil или C-bridge вернул -1 (невалидный handle).
// В нормальной ситуации (model загружен) — возвращает nil.
func RequestAbort(model *ModelHandle) error {
	if model == nil {
		return fmt.Errorf("bridge.RequestAbort: nil model handle")
	}
	if model.ptr == nil {
		return fmt.Errorf("bridge.RequestAbort: model not loaded (ptr is nil)")
	}
	rc := C.bridge_request_abort(model.ptr)
	if rc != 0 {
		return fmt.Errorf("bridge_request_abort failed: rc=%d", rc)
	}
	return nil
}

// R63 (2026-09-15): SetInferAbort — установить per-inference abort flag.
//
// flag — указатель на C atomic_int, полученный через out_abort_flag параметр
// bridge_infer / bridge_infer_stream. Можно безопасно вызывать:
//
//   - из любой горутины (atomic операция)
//   - с NULL flag (no-op)
//   - ПОСЛЕ завершения infer (atomic_store на int32 безопасен; но не
//     деферenced самим C-bridge после free)
//
// Используется AbortWatcher в Go-side для cancel-on-ctx-done.
func SetInferAbort(flag unsafe.Pointer, value int32) {
	if flag == nil {
		return
	}
	C.bridge_set_infer_abort((*C.int32_t)(flag), C.int32_t(value))
}

// R63 (2026-09-15): GetInferAbort — прочитать текущее значение per-infer abort flag.
// Используется для диагностики и тестов. Безопасно с NULL flag (returns 0).
func GetInferAbort(flag unsafe.Pointer) int32 {
	if flag == nil {
		return 0
	}
	return int32(C.bridge_get_infer_abort((*C.int32_t)(flag)))
}

// RequestAbortAll помечает ВСЕ активные инференсы как aborted.
// DECISION Q1 (PLAN.md §8): на данный момент no-op в C-bridge.
// cppworker shutdown итерирует свой Backend.models registry и вызывает
// bridge.RequestAbort на каждую. Эта функция оставлена для API
// completeness и для будущего использования если добавим g_models_list
// в C. Возвращает nil всегда.
func RequestAbortAll() error {
	C.bridge_request_abort_all()
	return nil
}

// IsAborted возвращает true если для данной модели был подан abort request.
// Используется для diagnostics и тестов. После успешного завершения infer
// (даже если ранее был abort) флаг сбрасывается в 0 — так что возвращает
// true только если abort активен прямо сейчас.
func IsAborted(model *ModelHandle) bool {
	if model == nil || model.ptr == nil {
		return false
	}
	return bool(C.bridge_is_aborted(model.ptr))
}

// ============================================================
// R60.57 (2026-09-13): Load-cancel API — Go-side bindings
// ============================================================
//
// Зеркало Round 31 #6 inference abort API для фазы model load.
// bridge_request_load_abort устанавливает atomic flag в InternalModel;
// bridge_load_model проверяет его в 3 checkpoints и возвращает NULL
// при abort. Go-binding ниже предоставляет примитивы; интеграция с
// ctx.Done watcher (Phase 3) — отдельная задача в internal/cppbackend
// (LoadModelWithOpts принимает context.Context, spawn watcher goroutine).
//
// Семантика (mirror bridge.RequestAbort):
//   - RequestLoadAbort помечает in-progress load как aborted.
//   - C-bridge проверяет atomic flag в checkpoints bridge_load_model
//     и возвращает NULL + informative error_msg на ближайшей check point.
//   - Cancel latency = время до ближайшего checkpoint (sub-second для
//     normal load, зависит от фазы: после llama_model_load_from_file
//     ~sub-second, после llama_init_from_model ~100-500ms).
//   - Thread-safe: можно вызывать из любой горутины.
//   - Idempotent: повторный RequestLoadAbort — no-op.
//
// Precondition: handle выдан bridge.LoadModel ИЛИ bridge_load_model ещё
// в процессе выполнения (Phase 3-4 — отдельный plumbing для доступа
// к handle во время load). После bridge_load_model return с abort error
// handle больше не валиден — НЕ вызывайте RequestLoadAbort на нём.
//
// Postcondition: после возврата из RequestLoadAbort активный load (если
// есть) вернёт error с errors.Is(err, ErrAborted) == true в течение
// cancel latency.

// RequestLoadAbort помечает in-progress model load для данной модели как
// aborted. Неблокирующая — atomic_store мгновенный. Сам cancel происходит
// асинхронно в C-bridge на ближайшем checkpoint внутри bridge_load_model.
//
// Используется в Phase 3-4: backend.LoadModelWithOpts spawn watcher
// goroutine которая вызывает bridge.RequestLoadAbort(model) на ctx.Done().
//
// В Phase 1 (текущая): Go-binding просто предоставляет API; реальная
// интеграция с HTTP-handler / WaitForLoad — Phase 3-4 (orchestrator).
//
// Возвращает error если model == nil или C-bridge вернул -1.
// В нормальной ситуации (model handle валиден) — возвращает nil.
func RequestLoadAbort(model *ModelHandle) error {
	if model == nil {
		return fmt.Errorf("bridge.RequestLoadAbort: nil model handle")
	}
	if model.ptr == nil {
		return fmt.Errorf("bridge.RequestLoadAbort: model handle ptr is nil (load not started or already finished)")
	}
	rc := C.bridge_request_load_abort(model.ptr)
	if rc != 0 {
		return fmt.Errorf("bridge_request_load_abort failed: rc=%d", rc)
	}
	return nil
}

// RequestLoadAbortAll помечает ВСЕ активные загрузки как aborted.
// DECISION Q1 (mirror bridge.RequestAbortAll): на данный момент no-op в C-bridge.
// cppworker shutdown итерирует свой Backend.models registry и вызывает
// bridge.RequestLoadAbort на каждую. Эта функция оставлена для API
// completeness. Возвращает nil всегда.
func RequestLoadAbortAll() error {
	C.bridge_request_load_abort_all()
	return nil
}

// IsLoadAborted возвращает true если для данной модели был подан
// load abort request. Используется для diagnostics и тестов.
// После успешного завершения load флаг НЕ сбрасывается автоматически
// (нет post-load resetter) — это OK, поскольку checkpoints в
// bridge_load_model уже отработали, и дальнейшие проверки не релевантны.
func IsLoadAborted(model *ModelHandle) bool {
	if model == nil || model.ptr == nil {
		return false
	}
	return bool(C.bridge_is_load_aborted(model.ptr))
}

// GetLoadProgress возвращает прогресс чтения весов (0..100), который пишет
// progress-callback llama.cpp (R215, 2026-10-21).
//
// ЗАЧЕМ. Пока загрузка идёт, воркер показывал только «loading» и ожидаемое
// время: оператор не знал, осталось 20 секунд или две минуты, и отменял
// загрузку «наугад». Callback даёт реальный процент и, что важнее, позволяет
// прервать чтение весов по RequestLoadAbort - без него отмена срабатывала
// только после возврата llama_model_load_from_file, а веса уже лежали на GPU
// мастера и узлов раскладки.
//
// Возвращает -1, если handle ещё не выставлен, и 0..100 иначе.
func GetLoadProgress(model *ModelHandle) int {
	if model == nil || model.ptr == nil {
		return -1
	}
	return int(C.bridge_get_load_progress(model.ptr))
}

// LoadProgressByPath возвращает прогресс загрузки по пути модели (0..100) или
// -1, если этот путь сейчас не загружается (R215, 2026-10-21).
//
// Читать по пути, а не по handle, обязательно: пока загрузка идёт, её
// InternalModel может быть освобождён на пути ошибки, и разыменование handle из
// другой горутины было бы use-after-free.
func LoadProgressByPath(path string) int {
	if path == "" {
		return -1
	}
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	return int(C.bridge_load_progress_by_path(cpath))
}

// ClearLoadProgress снимает запись реестра прогресса после завершения загрузки
// (успех или ошибка). Без этого слоты реестра кончились бы за четыре загрузки.
func ClearLoadProgress(path string) {
	if path == "" {
		return
	}
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	C.bridge_clear_load_progress(cpath)
}

// fillAntiprompts — копирует Go-строки params.Antiprompts в C-массив const char*.
// Возвращает (*C.char, count) — вызывающий обязан освободить каждый элемент
// через C.free(unsafe.Pointer(...)) после использования.
// antipromptsPtrSize — размер указателя char* (8 на 64-bit, 4 на 32-bit).
var antipromptsPtrSize = unsafe.Sizeof((*C.char)(nil))

func fillAntiprompts(ap []string) (**C.char, C.int) {
	n := C.int(len(ap))
	if n == 0 {
		return nil, 0
	}
	cArr := (**C.char)(C.calloc(C.size_t(n), C.size_t(antipromptsPtrSize)))
	for i, s := range ap {
		// Дублируем строку — C.bridge_infer* использует её синхронно,
		// но Go-исходник может быть освобождён GC после возврата из C-функции.
		cstr := C.CString(s)
		// Пишем указатель в массив через unsafe.Pointer-arith
		slot := (**C.char)(unsafe.Pointer(uintptr(unsafe.Pointer(cArr)) + uintptr(i)*antipromptsPtrSize))
		*slot = cstr
	}
	return cArr, n
}

// freeAntiprompts — освобождает массив C-строк, созданный fillAntiprompts.
func freeAntiprompts(cArr **C.char, n C.int) {
	if cArr == nil || n == 0 {
		return
	}
	for i := C.int(0); i < n; i++ {
		// Читаем указатель обратно
		slot := (**C.char)(unsafe.Pointer(uintptr(unsafe.Pointer(cArr)) + uintptr(i)*antipromptsPtrSize))
		if *slot != nil {
			C.free(unsafe.Pointer(*slot))
		}
	}
	C.free(unsafe.Pointer(cArr))
}

// applyReasoningBudgetR784 — перенести настройки бюджета размышлений в C-параметры.
//
// Строки маркеров аллоцируются в C (C.CString) и ОБЯЗАНЫ быть освобождены после
// возврата из bridge_infer*: возвращаем функцию очистки, вызывающий делает
// `defer applyReasoningBudgetR784(&cParams, params)()` — заполнение происходит
// сразу, освобождение по выходу. Пустая строка = nil: C-сторона трактует nil как
// «маркера нет» (см. rb_setup_r784 в bridge.c).
func applyReasoningBudgetR784(cp *C.GenerationParams, p GenerationParams) func() {
	if cp == nil {
		return func() {}
	}
	cp.reasoning_budget = C.int(p.ReasoningBudget)
	cp.reasoning_starts_inside = C.int(0)
	if p.ReasoningStartsInside {
		cp.reasoning_starts_inside = C.int(1)
	}
	var allocated []unsafe.Pointer
	assign := func(dst **C.char, text string) {
		if text == "" {
			*dst = nil
			return
		}
		cstr := C.CString(text)
		allocated = append(allocated, unsafe.Pointer(cstr))
		*dst = cstr
	}
	assign(&cp.reasoning_start_text, p.ReasoningStartText)
	assign(&cp.reasoning_end_text, p.ReasoningEndText)
	assign(&cp.reasoning_force_text, p.ReasoningForceText)
	return func() {
		for _, ptr := range allocated {
			C.free(ptr)
		}
	}
}

// applyGrammarR862 — R862: GBNF-грамматика структурированного вывода в C.
//
// Строка аллоцируется в C (C.CString) и освобождается по выходу из bridge_infer*:
// вызывающий делает `defer applyGrammarR862(&cParams, params)()`. Пустая строка
// = без грамматики (nil в C, см. build_sampler_chain_from_params).
func applyGrammarR862(cp *C.GenerationParams, p GenerationParams) func() {
	if cp == nil || p.Grammar == "" {
		return func() {}
	}
	cs := C.CString(p.Grammar)
	cp.grammar = cs
	return func() { C.free(unsafe.Pointer(cs)) }
}

// applyLogitBiasR862 — R862: смещения логитов в C-параметры.
//
// Два параллельных C-массива (токены int32, значения float): так подписан
// llama_sampler_init_logit_bias. Память освобождается по выходу из bridge_infer*
// (`defer applyLogitBiasR862(...)()`); сам сэмплер копирует данные к себе, так
// что освобождать сразу после init безопасно.
func applyLogitBiasR862(cp *C.GenerationParams, items []LogitBias) func() {
	if cp == nil || len(items) == 0 {
		return func() {}
	}
	n := len(items)
	tokens := C.malloc(C.size_t(n) * C.size_t(unsafe.Sizeof(C.int32_t(0))))
	values := C.malloc(C.size_t(n) * C.size_t(unsafe.Sizeof(C.float(0))))
	if tokens == nil || values == nil {
		if tokens != nil {
			C.free(tokens)
		}
		if values != nil {
			C.free(values)
		}
		return func() {}
	}
	tokSlice := unsafe.Slice((*C.int32_t)(tokens), n)
	valSlice := unsafe.Slice((*C.float)(values), n)
	for i, it := range items {
		tokSlice[i] = C.int32_t(it.Token)
		valSlice[i] = C.float(it.Bias)
	}
	cp.logit_bias_tokens = (*C.int32_t)(tokens)
	cp.logit_bias_values = (*C.float)(values)
	cp.n_logit_bias = C.int(n)
	return func() {
		C.free(tokens)
		C.free(values)
	}
}

// Infer выполняет синхронный инференс
func (m *ModelHandle) Infer(prompt string, params GenerationParams) (*InferenceResult, error) {
	if m == nil || m.ptr == nil {
		return nil, fmt.Errorf("model not loaded")
	}

	cPrompt := C.CString(prompt)
	defer C.free(unsafe.Pointer(cPrompt))

	cApArr, cApN := fillAntiprompts(params.Antiprompts)
	defer freeAntiprompts(cApArr, cApN)

	// Round 36.1 (2026-08-17) BUGFIX: c/bridge/bridge.c hardcodes n_predict=512 when
	// params->n_predict <= 0 (the C-bridge fallback). When the user/UI sends
	// max_tokens=0 (= "no limit" in WebUI semantics) and Go-side ResolveNPredict
	// returns 0, C-bridge would silently truncate generation to 512 tokens.
	// Defensive: substitute the Go-side default here so the C-bridge fallback
	// never triggers in production code paths.
	if params.NPredict <= 0 {
		params.NPredict = DefaultGenerationParams().NPredict
	}

	cParams := C.GenerationParams{
		n_predict:         C.int(params.NPredict),
		n_keep:            C.int(params.NKeep),
		n_batch:           C.int(params.NBatch),
		temperature:       C.float(params.Temperature),
		top_p:             C.float(params.TopP),
		top_k:             C.float(params.TopK),
		min_p:             C.float(params.MinP),
		typical_p:         C.float(params.TypicalP),
		tfs_z:             C.float(params.TfsZ),
		repeat_last_n:     C.int(params.RepeatLastN),
		mirostat:          C.int(params.Mirostat),
		mirostat_tau:      C.float(params.MirostatTau),
		mirostat_eta:      C.float(params.MirostatEta),
		repeat_penalty:    C.float(params.RepeatPenalty),
		frequency_penalty: C.float(params.FrequencyPenalty),
		presence_penalty:  C.float(params.PresencePenalty),
		seed:              C.int(params.Seed),
		antiprompts:       cApArr,
		n_antiprompts:     cApN,
		n_ctx_override:    C.int(params.NCtxOverride),
		n_ctx_slot_cap:    C.int(params.SlotCap),
		// Round 13: seq_id для multi-slot.
		// params.SeqId 0 = legacy single-slot, > 0 = use slot region.
		seq_id: C.int(params.SeqId),
	}
	// R784: бюджет размышлений (C-строки маркеров освобождаются на выходе).
	defer applyReasoningBudgetR784(&cParams, params)()
	defer applyGrammarR862(&cParams, params)()
	defer applyLogitBiasR862(&cParams, params.LogitBias)()

	// R63 (2026-09-15): per-inference abort flag вместо per-model. C-bridge
	// создаёт локальный atomic_int и возвращает указатель через out_abort_flag.
	// Используем atomic.Int32 через unsafe.Pointer — Go atomic совместим
	// с C11 atomic при условии same memory layout и aligned access.
	var abortFlag unsafe.Pointer
	result := C.bridge_infer(m.ptr, cPrompt, &cParams, &abortFlag)
	defer C.bridge_free_inference_result(&result)

	// Round 31 #6: BRIDGE_ERR_ABORTED = -100 обрабатывается отдельно.
	// Infer — синхронный, поэтому abort обычно приходит из другой горутины
	// (ctx.Done watcher). Возвращаем ErrAborted sentinel для consistency
	// с InferStream.
	if result.status == ErrCodeAborted {
		return nil, fmt.Errorf("inference cancelled (code %d): %w", result.status, ErrAborted)
	}

	if result.status != 0 {
		// C-bridge теперь заполняет структурированный BridgeErrorInfo.
		// Используем GetLastErrorInfo() для классификации ошибки и проброса
		// sentinel ErrNCtxNeedsReload / ErrPromptTooLong (см. InferStream).
		info := GetLastErrorInfo()
		detail := info.Message
		if detail == "" {
			if result.error_msg != nil {
				detail = C.GoString(result.error_msg)
			}
		}
		if detail == "" {
			detail = "(no detail from bridge)"
		}
		// R493 (2026-11-17): печатаем только ИЗМЕРЕННЫЕ числа. Раньше сюда
		// безусловно подставлялись нули (generic-ошибки C-моста их не заполняют),
		// и клиент видел «current_n_ctx=0, required_n_ctx=0» рядом с настоящим
		// текстом — то есть нули читались как измерение.
		base := fmt.Errorf("inference failed: code=%d %s%s", result.status, detail, formatBridgeNumbers(info))
		switch info.Code {
		case ErrCodeNCtxNeedsReload:
			return nil, fmt.Errorf("%w: %w", base, ErrNCtxNeedsReload)
		case ErrCodePromptTooLong:
			return nil, fmt.Errorf("%w: %w", base, ErrPromptTooLong)
		}
		return nil, base
	}

	return &InferenceResult{
		Output:          C.GoStringN(result.output, result.output_len),
		Status:          int(result.status),
		ErrorMsg:        "",
		ReasoningTokens: int(result.reasoning_tokens),
		ReasoningForced: result.reasoning_forced != 0,
	}, nil
}

// MMProjMarker — R248/B3: медиа-маркер загруженного проектора (например,
// "<__media__>" у SmolVLM). Пустая строка, если проектор не загружен.
//
// Вызывающая сторона ставит маркер в промпт на место каждой картинки;
// порядок маркеров обязан совпадать с порядком images в InferWithImages.
func (m *ModelHandle) MMProjMarker() string {
	if m == nil || m.ptr == nil {
		return ""
	}
	marker := C.bridge_mmproj_marker(m.ptr)
	if marker == nil {
		return ""
	}
	return C.GoString(marker)
}

// InferWithImages — R248/B3: синхронный инференс с изображениями.
//
// images — БАЙТЫ ФАЙЛОВ (png/jpg/webp), не base64: декодирование делает
// libmtmd (stb_image) внутри моста. prompt уже содержит MMProjMarker() на
// месте каждой картинки, в том же порядке.
//
// ErrVisionUnsupported — модель загружена без проектора (или картинка не
// декодируется/маркеры не сошлись): cppworker обязан ответить 415/400 с
// причиной, а не 500.
func (m *ModelHandle) InferWithImages(prompt string, images [][]byte, params GenerationParams) (*InferenceResult, error) {
	if m == nil || m.ptr == nil {
		return nil, fmt.Errorf("model not loaded")
	}
	if len(images) == 0 {
		return m.Infer(prompt, params)
	}
	if m.MMProjMarker() == "" {
		return nil, fmt.Errorf("model has no mmproj loaded: %w", ErrVisionUnsupported)
	}

	// cgo не умеет передавать Go-срезы: собираем C-массивы указателей и длин.
	cBufs := make([]*C.uchar, len(images))
	cLens := make([]C.size_t, len(images))
	cAllocs := make([]unsafe.Pointer, 0, len(images))
	defer func() {
		for _, p := range cAllocs {
			C.free(p)
		}
	}()
	for i, img := range images {
		if len(img) == 0 {
			return nil, fmt.Errorf("image %d is empty: %w", i, ErrVisionUnsupported)
		}
		p := C.CBytes(img)
		cAllocs = append(cAllocs, p)
		cBufs[i] = (*C.uchar)(p)
		cLens[i] = C.size_t(len(img))
	}

	cPrompt := C.CString(prompt)
	defer C.free(unsafe.Pointer(cPrompt))

	cApArr, cApN := fillAntiprompts(params.Antiprompts)
	defer freeAntiprompts(cApArr, cApN)

	if params.NPredict <= 0 {
		params.NPredict = DefaultGenerationParams().NPredict
	}

	cParams := C.GenerationParams{
		n_predict:         C.int(params.NPredict),
		n_keep:            C.int(params.NKeep),
		n_batch:           C.int(params.NBatch),
		temperature:       C.float(params.Temperature),
		top_p:             C.float(params.TopP),
		top_k:             C.float(params.TopK),
		min_p:             C.float(params.MinP),
		typical_p:         C.float(params.TypicalP),
		tfs_z:             C.float(params.TfsZ),
		repeat_last_n:     C.int(params.RepeatLastN),
		mirostat:          C.int(params.Mirostat),
		mirostat_tau:      C.float(params.MirostatTau),
		mirostat_eta:      C.float(params.MirostatEta),
		repeat_penalty:    C.float(params.RepeatPenalty),
		frequency_penalty: C.float(params.FrequencyPenalty),
		presence_penalty:  C.float(params.PresencePenalty),
		seed:              C.int(params.Seed),
		antiprompts:       cApArr,
		n_antiprompts:     cApN,
		n_ctx_override:    C.int(params.NCtxOverride),
		n_ctx_slot_cap:    C.int(params.SlotCap),
		seq_id:            C.int(params.SeqId),
	}
	// R784: бюджет размышлений (C-строки маркеров освобождаются на выходе).
	defer applyReasoningBudgetR784(&cParams, params)()
	defer applyGrammarR862(&cParams, params)()
	defer applyLogitBiasR862(&cParams, params.LogitBias)()

	var abortFlag unsafe.Pointer
	var cBufPtr *(*C.uchar)
	if len(cBufs) > 0 {
		cBufPtr = &cBufs[0]
	}
	result := C.bridge_infer_images(
		m.ptr, cPrompt, cBufPtr, &cLens[0], C.int(len(cBufs)), &cParams, &abortFlag,
	)
	defer C.bridge_free_inference_result(&result)

	if result.status == ErrCodeAborted {
		return nil, fmt.Errorf("inference cancelled (code %d): %w", result.status, ErrAborted)
	}
	if result.status != 0 {
		detail := ""
		if result.error_msg != nil {
			detail = C.GoString(result.error_msg)
		}
		if detail == "" {
			detail = "(no detail from bridge)"
		}
		base := fmt.Errorf("image inference failed: code=%d %s", result.status, detail)
		if result.status == ErrCodeVisionUnsupported || strings.HasPrefix(detail, "image_") {
			return nil, fmt.Errorf("%w: %w", base, ErrVisionUnsupported)
		}
		return nil, base
	}

	return &InferenceResult{
		Output:          C.GoStringN(result.output, result.output_len),
		Status:          int(result.status),
		ErrorMsg:        "",
		ReasoningTokens: int(result.reasoning_tokens),
		ReasoningForced: result.reasoning_forced != 0,
	}, nil
}

// InferStream выполняет стриминг-инференс.
//
// R63 (2026-09-15): возвращает (abortFlag, error) — abortFlag это unsafe.Pointer
// на C atomic_int, который Go-side должен использовать для отмены ТОЛЬКО этого
// infer (per-inference cancel). Caller обычно оборачивает abortFlag в
// NewAbortWatcher(ctx, abortFlag), который слушает ctx.Done и вызывает
// bridge.SetInferAbort(abortFlag, 1).
//
// Per-infer abort flag решает R60.58 per-model race, где любая отмена одной
// горутины сбрасывала ВСЕ параллельные infers для той же модели.
func (m *ModelHandle) InferStream(prompt string, params GenerationParams, callback StreamCallback) (unsafe.Pointer, error) {
	return m.inferStreamWithAbortFlag(prompt, params, callback, nil)
}

// NewInferAbortFlag — R83 (2026-09-29): per-inference abort flag, создаваемый ДО
// старта генерации.
//
// Зачем. Раньше флаг был atomic_int на СТЕКЕ внутри bridge_infer_stream, и его
// адрес возвращался через out_abort_flag только при ВХОДЕ в блокирующий C-вызов.
// Go получал его лишь после возврата, то есть когда генерация уже закончилась.
// AbortWatcher в cmd/cppworker/inference.go создавался после GenerateStream и не
// мог ни на что повлиять: клиентский Cancel (Cline/WebUI) не останавливал модель —
// она продолжала считать токены до n_predict. Теперь флаг создаётся заранее,
// передаётся в C и вооружается ДО генерации.
// InferAbortSupported — поддерживает ли ЭТА сборка отмену генерации (R362).
//
// Нужен, чтобы не врать снаружи. В stub-сборке (bridge_stub.go) NewInferAbortFlag
// возвращает nil, то есть отмена физически невозможна — а POST /api/cancel при этом
// отвечал «cancelled: N» и клиент считал, что нажатие Stop сработало (аудит abort, A6).
// Теперь обработчик отмены спрашивает эту функцию и честно сообщает supported=false.
func InferAbortSupported() bool { return true }

func NewInferAbortFlag() unsafe.Pointer {
	flag := C.bridge_infer_abort_create()
	if flag == nil {
		return nil
	}
	// Оборачиваем C-указатель в unsafe.Pointer: cgo разрешает хранить указатели,
	// выделенные в C (это не Go-heap и GC их не перемещает).
	return unsafe.Pointer(flag)
}

// ResetInferAbortFlag — сбросить флаг в 0 (повторная попытка той же генерации).
//
// R83 (2026-09-29): сбрасываем Go-атомиком, а не через C. Флаг — обычный int32
// (C создаёт его как atomic_int, Go пишет в него atomic.StoreInt32 — оба
// используют одинаково выровненный 32-битный слот), поэтому запись из Go
// корректна и в stub-, и в real-сборке. Раньше вызов уходил в C, из-за чего в
// stub-режиме сброса не происходило ВООБЩЕ, и тест на «залипший» флаг это поймал.
func ResetInferAbortFlag(flag unsafe.Pointer) {
	if flag == nil {
		return
	}
	atomic.StoreInt32((*int32)(flag), 0)
}

// InferStreamWithAbort — то же, что InferStream, но с ЗАРАНЕЕ созданным флагом
// отмены (см. NewInferAbortFlag). flag == nil → поведение InferStream.
func (m *ModelHandle) InferStreamWithAbort(prompt string, params GenerationParams, callback StreamCallback, flag unsafe.Pointer) (unsafe.Pointer, error) {
	return m.inferStreamWithAbortFlag(prompt, params, callback, flag)
}

func (m *ModelHandle) inferStreamWithAbortFlag(prompt string, params GenerationParams, callback StreamCallback, preparedAbort unsafe.Pointer) (unsafe.Pointer, error) {
	if m == nil || m.ptr == nil {
		return nil, fmt.Errorf("model not loaded")
	}

	cPrompt := C.CString(prompt)
	defer C.free(unsafe.Pointer(cPrompt))

	cApArr, cApN := fillAntiprompts(params.Antiprompts)
	defer freeAntiprompts(cApArr, cApN)

	// Round 36.1 (2026-08-17) BUGFIX: see Infer() above. Substitute Go-side default
	// when caller passes n_predict=0 to avoid C-bridge hardcoded 512-token fallback
	// (which truncates Qwen3-Instruct and other long-output models mid-response).
	if params.NPredict <= 0 {
		params.NPredict = DefaultGenerationParams().NPredict
	}

	cParams := C.GenerationParams{
		n_predict:         C.int(params.NPredict),
		n_keep:            C.int(params.NKeep),
		n_batch:           C.int(params.NBatch),
		temperature:       C.float(params.Temperature),
		top_p:             C.float(params.TopP),
		top_k:             C.float(params.TopK),
		min_p:             C.float(params.MinP),
		typical_p:         C.float(params.TypicalP),
		tfs_z:             C.float(params.TfsZ),
		repeat_last_n:     C.int(params.RepeatLastN),
		mirostat:          C.int(params.Mirostat),
		mirostat_tau:      C.float(params.MirostatTau),
		mirostat_eta:      C.float(params.MirostatEta),
		repeat_penalty:    C.float(params.RepeatPenalty),
		frequency_penalty: C.float(params.FrequencyPenalty),
		presence_penalty:  C.float(params.PresencePenalty),
		seed:              C.int(params.Seed),
		antiprompts:       cApArr,
		n_antiprompts:     cApN,
		n_ctx_override:    C.int(params.NCtxOverride),
		n_ctx_slot_cap:    C.int(params.SlotCap),
		// Round 13: seq_id для multi-slot.
		seq_id: C.int(params.SeqId),
	}
	// R784: бюджет размышлений (C-строки маркеров освобождаются на выходе).
	defer applyReasoningBudgetR784(&cParams, params)()
	defer applyGrammarR862(&cParams, params)()
	defer applyLogitBiasR862(&cParams, params.LogitBias)()

	// Используем cgo.Handle для безопасной передачи Go-контекста в C.
	// cgo.Handle — это официальный механизм (с Go 1.17) для передачи
	// Go-указателей через границу CGo. Он гарантирует, что GC не переместит
	// ни сам объект, ни вложенные в замыкание ссылки.
	cbData := &streamCallbackData{fn: callback}
	handle := cgo.NewHandle(cbData)
	defer handle.Delete()

	// R63 (2026-09-15): per-inference abort flag вместо per-model.
	// unsafe.Pointer для C atomic_int — Go sync/atomic гарантирует
	// cross-language memory consistency при условии aligned access.
	//
	// R83 (2026-09-29): если Go уже создал флаг (preparedAbort), передаём его в C —
	// тогда отмена работает ВО ВРЕМЯ генерации, а не после её окончания.
	var abortFlag unsafe.Pointer
	var cAbort *C.int32_t
	if preparedAbort != nil {
		cAbort = (*C.int32_t)(preparedAbort)
	}
	ret := C.bridge_infer_stream(
		m.ptr, cPrompt, &cParams,
		C.StreamCallback(C.streamCallbackGo),
		unsafe.Pointer(&handle),
		&abortFlag,
		cAbort)

	if ret != 0 {
		// Round 31 #6: BRIDGE_ERR_ABORTED = -100 обрабатывается отдельно
		// от других error codes. Возвращаем ErrAborted sentinel через
		// errors.Is, чтобы handlerы могли отличить cancelled от failure.
		// Cancel НЕ считается retryable ошибкой (не пытаемся retry).
		if ret == ErrCodeAborted {
			return abortFlag, fmt.Errorf("stream inference cancelled (code %d): %w", ret, ErrAborted)
		}
		// C-bridge возвращает структурированный код ошибки:
		//   0 — OK
		//   1 — generic
		//   2 — BRIDGE_ERR_N_CTX_NEEDS_RELOAD (auto-reload возможен)
		//   3 — BRIDGE_ERR_PROMPT_TOO_LONG (hard error)
		//   4 — BRIDGE_ERR_GPU_OOM
		//   5 — BRIDGE_ERR_BAD_REQUEST
		//   -100 — BRIDGE_ERR_ABORTED (Round 31 #6, обработан выше)
		// До правки ret всегда был 1 на любую ошибку, и balancer не мог
		// отличить n_ctx-need-reload от других ошибок. Теперь
		// GetLastErrorInfo() возвращает полную BridgeErrorInfo для
		// диагностики, а sentinel ErrNCtxNeedsReload / ErrPromptTooLong
		// позволяют использовать errors.Is().
		info := GetLastErrorInfo()
		detail := info.Message
		if detail == "" {
			detail = C.GoString(C.bridge_last_error())
		}
		if detail == "" {
			detail = "(no detail from bridge)"
		}
		// R493 (2026-11-17): факты вместо нулей — см. formatBridgeNumbers.
		base := fmt.Errorf("stream inference failed with code %d: %s%s", ret, detail, formatBridgeNumbers(info))
		switch info.Code {
		case ErrCodeNCtxNeedsReload:
			return abortFlag, fmt.Errorf("%w: %w", base, ErrNCtxNeedsReload)
		case ErrCodePromptTooLong:
			return abortFlag, fmt.Errorf("%w: %w", base, ErrPromptTooLong)
		}
		return abortFlag, base
	}
	return abortFlag, nil
}

// GetEmbeddings получает эмбеддинги текста
func (m *ModelHandle) GetEmbeddings(text string) ([]float32, error) {
	if m == nil || m.ptr == nil {
		return nil, fmt.Errorf("model not loaded")
	}

	cText := C.CString(text)
	defer C.free(unsafe.Pointer(cText))

	result := C.bridge_get_embeddings(m.ptr, cText)
	defer C.bridge_free_inference_result(&result)

	if result.status != 0 {
		errMsg := ""
		if result.error_msg != nil {
			errMsg = C.GoString(result.error_msg)
		}
		return nil, fmt.Errorf("embeddings failed: %s", errMsg)
	}

	outputStr := C.GoStringN(result.output, result.output_len)
	if len(outputStr) == 0 {
		return []float32{}, nil
	}

	var embeddings []float32
	if err := json.Unmarshal([]byte(outputStr), &embeddings); err != nil {
		return nil, fmt.Errorf("embeddings parse error: %w (raw: %s)", err, outputStr)
	}
	return embeddings, nil
}

// ChatMessage — одно сообщение чата для применения chat template.
//
// R246: ToolCallID/ToolCalls — структурная tool-история. Без них шаблон gemma-4
// не видит ни вызова, ни результата инструмента (см. комментарий у
// CBridgeChatMessage в bridge.h).
type ChatMessage struct {
	Role    string
	Content string
	// ToolCallID — id вызова, к которому относится сообщение role="tool".
	ToolCallID string
	// ToolCalls — вызовы инструментов ассистента. Аргументы — JSON-СТРОКА
	// (форма OpenAI), как их и присылает клиент.
	ToolCalls []ChatToolCall
}

// ChatToolCall — один вызов инструмента в структурной истории.
type ChatToolCall struct {
	ID        string
	Name      string
	Arguments string
}

// toolCallsJSONShape — форма OpenAI для передачи вызовов в C: [{"id","function"}].
// Аргументы остаются JSON-строкой, как их прислал клиент: шаблон gemma-4 умеет
// и строку, и объект, а переупаковка здесь только потеряла бы их.
func toolCallsJSONShape(calls []ChatToolCall) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(calls))
	for _, call := range calls {
		out = append(out, map[string]interface{}{
			"id":   call.ID,
			"type": "function",
			"function": map[string]interface{}{
				"name":      call.Name,
				"arguments": call.Arguments,
			},
		})
	}
	return out
}

// ApplyChatTemplate применяет chat template из GGUF к списку сообщений.
//
// R246: роли и содержимое передаются ПАРАМИ в порядке диалога. Прежний код
// раскладывал сообщения в два массива (user[], assistant[]) и терял порядок;
// на tool-истории это ставило ответ модели ПОСЛЕ результата инструмента.
// role="tool" уходит в шаблон как "user": низкоуровневый
// llama_chat_apply_template не умеет tool-результаты, но текст результата
// обязан быть виден модели (иначе она его не получила вовсе).
func (m *ModelHandle) ApplyChatTemplate(system string, messages []ChatMessage, addAss bool) (string, error) {
	if m == nil || m.ptr == nil {
		return "", fmt.Errorf("model not loaded")
	}
	if len(messages) == 0 {
		return "", fmt.Errorf("no messages provided")
	}

	roles := make([]string, 0, len(messages))
	contents := make([]string, 0, len(messages))
	haveUser := false
	for _, msg := range messages {
		role := msg.Role
		switch role {
		case "system":
			// system передаётся отдельным аргументом, не сообщением.
			continue
		case "", "tool":
			role = "user"
		}
		if role == "user" {
			haveUser = true
		}
		roles = append(roles, role)
		contents = append(contents, msg.Content)
	}
	if !haveUser {
		return "", fmt.Errorf("no user messages provided")
	}

	cRolePtrs := make([]*C.char, len(roles))
	cContentPtrs := make([]*C.char, len(contents))
	for i := range roles {
		cRolePtrs[i] = C.CString(roles[i])
		cContentPtrs[i] = C.CString(contents[i])
		defer C.free(unsafe.Pointer(cRolePtrs[i]))
		defer C.free(unsafe.Pointer(cContentPtrs[i]))
	}

	var cSystem *C.char
	if system != "" {
		cSystem = C.CString(system)
		defer C.free(unsafe.Pointer(cSystem))
	}

	const outBufSize = 64 * 1024
	outBuf := (*C.char)(C.malloc(C.size_t(outBufSize)))
	defer C.free(unsafe.Pointer(outBuf))

	ret := C.bridge_apply_chat_template(
		m.ptr,
		cSystem,
		&cRolePtrs[0],
		&cContentPtrs[0],
		C.int32_t(len(cRolePtrs)),
		C.bool(addAss),
		outBuf,
		C.int32_t(outBufSize),
	)

	if ret == -2 {
		return "", ErrNoChatTemplate
	}
	if ret < 0 {
		return "", fmt.Errorf("bridge_apply_chat_template failed: %d", ret)
	}

	// R91 (2026-10-08): ОБРЕЗАЕМ ret до размера буфера.
	//
	// llama_chat_apply_template ведёт себя как snprintf: если отрендеренный
	// промпт не влез, она возвращает ТРЕБУЕМУЮ длину, а не записанную. Прежний
	// код передавал это число в C.GoStringN(outBuf, ret) и читал за пределами
	// 64-килобайтного буфера — чтение чужой памяти, вплоть до SIGSEGV. Сейчас
	// отдаём то, что реально поместилось (промпт длиннее 64 КБ — уже редкость,
	// а падение процесса из-за чтения мимо буфера недопустимо).
	if int(ret) > outBufSize {
		return "", fmt.Errorf("chat prompt too long for buffer: need %d bytes, buffer %d",
			int(ret), outBufSize)
	}

	return C.GoStringN(outBuf, C.int(ret)), nil
}

// GetChatTemplate возвращает raw chat template из GGUF.
func (m *ModelHandle) GetChatTemplate() (string, error) {
	if m == nil || m.ptr == nil {
		return "", fmt.Errorf("model not loaded")
	}

	const bufSize = 16 * 1024
	buf := (*C.char)(C.malloc(C.size_t(bufSize)))
	defer C.free(unsafe.Pointer(buf))

	ret := C.bridge_get_chat_template(m.ptr, buf, C.int32_t(bufSize))
	if ret == -2 {
		return "", ErrNoChatTemplate
	}
	if ret < 0 {
		return "", fmt.Errorf("bridge_get_chat_template failed: %d", ret)
	}
	return C.GoStringN(buf, C.int(ret)), nil
}

// GetSpecialTokens returns the control/user-defined/unknown/EOG token texts of
// this model's vocabulary (R1126). The worker uses this data-driven set to drop
// reserved special tokens not declared by the active chat template; no token
// family names are hardcoded in Go.
func (m *ModelHandle) GetSpecialTokens() ([]string, error) {
	if m == nil || m.ptr == nil {
		return nil, fmt.Errorf("model not loaded")
	}
	n := int(C.bridge_get_special_token_count(unsafe.Pointer(m.ptr)))
	if n < 0 {
		return nil, fmt.Errorf("bridge_get_special_token_count failed: %s", C.GoString(C.bridge_last_error()))
	}
	if n == 0 {
		return nil, nil
	}
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		needed := int(C.bridge_get_special_token_text(unsafe.Pointer(m.ptr), C.int32_t(i), nil, 0))
		if needed < 0 {
			return nil, fmt.Errorf("bridge_get_special_token_text(%d) failed: %s", i, C.GoString(C.bridge_last_error()))
		}
		buf := make([]byte, needed+1)
		got := int(C.bridge_get_special_token_text(
			unsafe.Pointer(m.ptr), C.int32_t(i),
			(*C.char)(unsafe.Pointer(&buf[0])), C.int32_t(len(buf)),
		))
		if got < 0 {
			return nil, fmt.Errorf("bridge_get_special_token_text(%d) failed: %s", i, C.GoString(C.bridge_last_error()))
		}
		out = append(out, string(buf[:got]))
	}
	return out, nil
}

// ApplyChatTemplateWithThinking — Round 14a (2026-07-28): native
// enable_thinking через C++ API common_chat_templates_apply.
//
// В отличие от ApplyChatTemplate (legacy, использует llama_chat_apply_template),
// эта функция поддерживает native enable_thinking — для моделей, у которых
// Jinja template содержит enable_thinking variable (Qwen3-thinking, DeepSeek-R1,
// GLM-Z1 и др.).
//
// Параметры:
//
//	messages              — список chat-сообщений (включая system если нужно)
//	enableThinking        — true = native thinking mode
//	addGenerationPrompt   — true = добавить assistant turn tokens в конец
//
// Возвращает:
//
//	prompt               — formatted prompt
//	supportsThinking     — true если template поддерживает thinking (Jinja variable)
//	error                — nil / ErrNoChatTemplate / generic
//
// Round 14b (next session): интеграция в cmd/cppworker/handlers_chat.go
// — заменить soft prompt injection из Round 11 на этот native вызов.
// applyChatTemplateInternal — общий путь рендера шаблона для обеих публичных
// функций (R434, 2026-11-05).
//
// ВОЗВРАЩАЕМ, ПОМИМО PROMPT'А:
//
//	toolsRendered — шаблон нарисовал секцию инструментов (сравнение рендеров с
//	                tools и без в C-мосте). false → вызывающий обязан включить
//	                текстовую преамбулу как fallback;
//	toolFormat    — common_chat_format, которым llama.cpp видит вызовы этой
//	                модели (0 = CONTENT_ONLY).
func (m *ModelHandle) applyChatTemplateInternal(
	messages []ChatMessage,
	toolsJSON string,
	enableThinking bool,
	addGenerationPrompt bool,
) (prompt string, supportsThinking bool, toolsRendered bool, toolFormat int, err error) {
	if m == nil || m.ptr == nil {
		return "", false, false, 0, fmt.Errorf("model not loaded")
	}
	if len(messages) == 0 {
		return "", false, false, 0, fmt.Errorf("no messages provided")
	}

	// Строим C-массив CBridgeChatMessage.
	cMsgs := make([]C.CBridgeChatMessage, len(messages))
	cRoleStrs := make([]*C.char, len(messages))
	cContentStrs := make([]*C.char, len(messages))
	cToolCallIDStrs := make([]*C.char, len(messages))
	cToolCallsStrs := make([]*C.char, len(messages))
	defer func() {
		for _, p := range cRoleStrs {
			if p != nil {
				C.free(unsafe.Pointer(p))
			}
		}
		for _, p := range cContentStrs {
			if p != nil {
				C.free(unsafe.Pointer(p))
			}
		}
		for _, p := range cToolCallIDStrs {
			if p != nil {
				C.free(unsafe.Pointer(p))
			}
		}
		for _, p := range cToolCallsStrs {
			if p != nil {
				C.free(unsafe.Pointer(p))
			}
		}
	}()

	for i, msg := range messages {
		cRoleStrs[i] = C.CString(msg.Role)
		cContentStrs[i] = C.CString(msg.Content)
		cMsgs[i].role = cRoleStrs[i]
		cMsgs[i].content = cContentStrs[i]
		if msg.ToolCallID != "" {
			cToolCallIDStrs[i] = C.CString(msg.ToolCallID)
			cMsgs[i].tool_call_id = cToolCallIDStrs[i]
		}
		if len(msg.ToolCalls) > 0 {
			if encoded, err := json.Marshal(toolCallsJSONShape(msg.ToolCalls)); err == nil {
				cToolCallsStrs[i] = C.CString(string(encoded))
				cMsgs[i].tool_calls_json = cToolCallsStrs[i]
			}
		}
	}

	// Output buffer: 64KB начальный, retry при -4 (buffer too small).
	const initialBufSize = 64 * 1024
	const maxBufSize = 4 * 1024 * 1024 // 4MB cap — long multi-turn chats
	outBufSize := initialBufSize
	outBuf := (*C.char)(C.malloc(C.size_t(outBufSize)))
	// R83-fix (2026-09-30): освобождаем ИТОГОВЫЙ указатель, а не тот, что был на
	// момент defer.
	//
	// Ниже буфер растёт через C.realloc (случай ret == -4: отрендеренный prompt
	// не влез в 64 KB — обычное дело для запроса Cline/OpenWebUI с system-промптом
	// и tools[]), а realloc освобождает СТАРЫЙ блок. Запись
	// `defer C.free(unsafe.Pointer(outBuf))` вычисляет аргумент в момент defer,
	// то есть запоминает старый указатель; после переезда блока (realloc вернул
	// другой адрес) этот free освобождал уже освобождённую память — glibc
	// «double free or corruption (out)» и SIGABRT ВСЕГО процесса cppworker.
	defer func() {
		if outBuf != nil {
			C.free(unsafe.Pointer(outBuf))
		}
	}()

	// R434: инструменты уходят в шаблон как OpenAI-массив (тот же, что прислал
	// клиент). Пустая строка = без инструментов (прежнее поведение).
	var cTools *C.char
	if toolsJSON != "" {
		cTools = C.CString(toolsJSON)
		defer C.free(unsafe.Pointer(cTools))
	}

	var cSupportsThinking C.bool
	var cToolsRendered C.bool
	var cToolFormat C.int32_t
	// m.ptr имеет тип *C.ModelHandle (typed pointer), но C-функция ожидает
	// void*. CGo не делает auto-cast — нужен явный unsafe.Pointer().
	ret := C.bridge_chat_templates_apply_with_tools(
		unsafe.Pointer(m.ptr),
		cTools,
		&cMsgs[0],
		C.int32_t(len(cMsgs)),
		C.bool(enableThinking),
		C.bool(addGenerationPrompt),
		outBuf,
		C.int32_t(outBufSize),
		&cSupportsThinking,
		&cToolsRendered,
		&cToolFormat,
	)

	// Round 14b: -4 = buffer too small. Retry с 2x buffer size до max.
	for ret == -4 && outBufSize < maxBufSize {
		// Realloc to 2x current size.
		newSize := outBufSize * 2
		if newSize > maxBufSize {
			newSize = maxBufSize
		}
		newBuf := (*C.char)(C.realloc(unsafe.Pointer(outBuf), C.size_t(newSize)))
		if newBuf == nil {
			return "", false, false, 0, fmt.Errorf("realloc to %d bytes failed", newSize)
		}
		outBuf = newBuf
		outBufSize = newSize

		cSupportsThinking = C.bool(false)
		cToolsRendered = C.bool(false)
		ret = C.bridge_chat_templates_apply_with_tools(
			unsafe.Pointer(m.ptr),
			cTools,
			&cMsgs[0],
			C.int32_t(len(cMsgs)),
			C.bool(enableThinking),
			C.bool(addGenerationPrompt),
			outBuf,
			C.int32_t(outBufSize),
			&cSupportsThinking,
			&cToolsRendered,
			&cToolFormat,
		)
	}

	if ret == -4 {
		return "", false, false, 0, fmt.Errorf("output buffer overflow (need >%d bytes, max=%d)", outBufSize, maxBufSize)
	}
	if ret == -3 {
		return "", false, false, 0, fmt.Errorf("common_chat_templates_init failed (no template in GGUF or invalid override)")
	}
	if ret < 0 {
		return "", false, false, 0, fmt.Errorf("bridge_chat_templates_apply_with_tools failed: %d", ret)
	}

	return C.GoStringN(outBuf, C.int(ret)), bool(cSupportsThinking), bool(cToolsRendered), int(cToolFormat), nil
}

// ApplyChatTemplateWithThinking — прежний вид API (prompt, supportsThinking, err).
func (m *ModelHandle) ApplyChatTemplateWithThinking(
	messages []ChatMessage,
	enableThinking bool,
	addGenerationPrompt bool,
) (string, bool, error) {
	prompt, supportsThinking, _, _, err := m.applyChatTemplateInternal(
		messages, "", enableThinking, addGenerationPrompt)
	return prompt, supportsThinking, err
}

// ApplyChatTemplateWithTools — R434 (2026-11-05): рендер шаблона ВМЕСТЕ с
// инструментами запроса.
//
// toolsJSON — OpenAI-массив tools[] как есть из запроса клиента ("" = без
// инструментов, прежнее поведение).
//
// toolsRendered == false означает: шаблон инструменты не отрисовал (нет секции
// tools в jinja-шаблоне модели или шаблон их игнорирует). В этом случае
// вызывающий обязан включить текстовую преамбулу со списком инструментов —
// иначе модель о них просто не узнает.
func (m *ModelHandle) ApplyChatTemplateWithTools(
	messages []ChatMessage,
	toolsJSON string,
	enableThinking bool,
	addGenerationPrompt bool,
) (prompt string, supportsThinking bool, toolsRendered bool, toolFormat int, err error) {
	return m.applyChatTemplateInternal(messages, toolsJSON, enableThinking, addGenerationPrompt)
}

// ErrNoChatTemplate — в GGUF нет tokenizer.chat_template.
var ErrNoChatTemplate = fmt.Errorf("no chat template in GGUF metadata")

// CountTokens возвращает число токенов в тексте для загруженной модели.
//
// Основной путь — реальный токенизатор модели (`bridge_count_tokens`).
// Фолбэк (нет handle / токенизация не удалась) — pkg/tokencount, а НЕ
// len([]rune)/4: прежняя формула занижала счёт на любом измеренном словаре
// (латиница на 63-81%, кириллица до 304%) и возвращала 0 для текста короче
// 4 символов. См. doc-комментарий пакета tokencount с таблицей измерений.
func (m *ModelHandle) CountTokens(text string) int {
	n, _ := m.CountTokensExact(text)
	return n
}

// CountTokensExact — R467b (2026-11-06): то же число, но с честным признаком
// «это РЕАЛЬНЫЙ токенизатор» (exact=true) или оценка pkg/tokencount (exact=false).
//
// ЗАЧЕМ. До этой правки фолбэк на оценку был невидим: наружу уходило только
// число. Живой прогон: сразу после загрузки модели (инстанс ещё не в
// StateLoaded) подсчёт шёл оценкой, а вызывающий считал его точным — на тексте
// из 600 000 символов это дало 300 000 «токенов» вместо 75 000. Ровно та ошибка,
// из-за которой решения про окно и принимались по догадке.
func (m *ModelHandle) CountTokensExact(text string) (int, bool) {
	if m == nil || m.ptr == nil {
		return tokencount.Estimate(text), false
	}
	cText := C.CString(text)
	defer C.free(unsafe.Pointer(cText))
	n := C.bridge_count_tokens(m.ptr, cText)
	if n < 0 {
		// Токенизация недоступна — оценка вместо неё, и это НАЗЫВАЕТСЯ.
		return tokencount.Estimate(text), false
	}
	if n == 0 && text != "" {
		// Токенизатор вернул 0 на непустом тексте (multilingual / сломанный
		// словарь) — тоже не факт.
		return tokencount.Estimate(text), false
	}
	return int(n), true
}

// Tokenize — Round 15.1: конвертирует text в int32 массив токенов. Нужно для
// batched parallel path (BatchedScheduler.RegisterSession принимает []int32).
//
// Возвращает токены или nil + error при сбое. Семантика BOS: НЕ добавляется
// автоматически (chat template обычно вставляет BOS сам).
func (m *ModelHandle) Tokenize(text string) ([]int32, error) {
	if m == nil || m.ptr == nil {
		return nil, fmt.Errorf("model not loaded")
	}
	if text == "" {
		return []int32{}, nil
	}
	cText := C.CString(text)
	defer C.free(unsafe.Pointer(cText))

	// Сначала узнаём нужный размер буфера.
	// bridge_count_tokens объявлен с ModelHandle в bridge.h → cgo биндинг
	// ожидает _Ctype_ModelHandle (=*C.ModelHandle), не unsafe.Pointer.
	needed := C.bridge_count_tokens(m.ptr, cText)
	if needed < 0 {
		return nil, fmt.Errorf("bridge_count_tokens failed: %s", C.GoString(C.bridge_last_error()))
	}
	if needed == 0 {
		return []int32{}, nil
	}

	// Аллоцируем буфер и запрашиваем токенизацию.
	bufSize := int(needed) + 16 // +16 запас (теоретически tokenize может вернуть больше)
	cBuf := (*C.int32_t)(C.malloc(C.size_t(bufSize) * C.sizeof_int32_t))
	if cBuf == nil {
		return nil, fmt.Errorf("malloc failed for %d tokens", bufSize)
	}
	defer C.free(unsafe.Pointer(cBuf))

	// bridge_tokenize объявлен с ModelHandle в bridge.h → typed, не unsafe.Pointer.
	actual := C.bridge_tokenize(m.ptr, cText, cBuf, C.int32_t(bufSize))
	if actual < 0 {
		return nil, fmt.Errorf("bridge_tokenize failed: %s", C.GoString(C.bridge_last_error()))
	}

	// Копируем из C-буфера в Go slice (Go GC будет владеть).
	result := make([]int32, int(actual))
	for i := 0; i < int(actual); i++ {
		result[i] = int32(*(*C.int32_t)(unsafe.Pointer(uintptr(unsafe.Pointer(cBuf)) + uintptr(i)*unsafe.Sizeof(C.int32_t(0)))))
	}
	return result, nil
}

// TokenToPiece конвертирует int32 token ID в UTF-8 текст.
//
// Round 15.1: используется Backend.GenerateBatchedStream для detokenize
// int32 токенов из BatchedScheduler.TokenCh перед отправкой клиенту через
// SSE. Возвращает строку; пустая строка если ошибка или model==nil.
//
// Семантика соответствует llama_token_to_piece с lstrip=0 и special=true
// (сохраняет ведущий space и structural-маркеры). EOG возвращает пустую
// строку, поэтому batched-поток не отдаёт его клиенту.
func (m *ModelHandle) TokenToPiece(token int32) string {
	if m == nil || m.ptr == nil {
		return ""
	}
	const bufSize = 256 // достаточно для одного токена (max ~32 chars обычно)
	cBuf := (*C.char)(C.malloc(C.size_t(bufSize)))
	if cBuf == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(cBuf))

	// bridge_token_to_piece объявлен с ModelHandle в bridge.h → cgo биндинг
	// ожидает _Ctype_ModelHandle (typed), не unsafe.Pointer.
	n := int(C.bridge_token_to_piece(m.ptr, C.int32_t(token), cBuf, C.int32_t(bufSize)))
	if n <= 0 {
		return ""
	}
	return C.GoStringN(cBuf, C.int(n))
}

// SampleToken — Round 15.2 (2026-07-30): temperature sampling для batched path.
//
// Используется BatchedScheduler после BatchedDecode для sampling next token
// из logits последнего токена sequence. Реализует:
//   - greedy argmax при temperature <= 0 (default для chain-of-thought)
//   - temperature scaling + softmax + multinomial sampling при temperature > 0
//
// Параметры:
//
//	logits      — []float32 размера n_vocab (raw logits из BatchedDecode)
//	temperature — 0 или negative = greedy. > 0 = softmax(temp) + multinomial
//	seed        — 0 = time-based (для production), != 0 = reproducible
//
// Round 15.3+ TODO: top_p/top_k/rep_penalty через common_sampler с
// per-session state (для rep_penalty нужно знать сгенерированные токены).
func (m *ModelHandle) SampleToken(logits []float32, temperature float32, seed uint32) (int32, error) {
	_ = m // m не используется — bridge_sample_token работает только с logits
	if len(logits) == 0 {
		return 0, fmt.Errorf("empty logits")
	}
	cLogits := (*C.float)(C.malloc(C.size_t(len(logits)) * C.sizeof_float))
	if cLogits == nil {
		return 0, fmt.Errorf("malloc failed for logits")
	}
	defer C.free(unsafe.Pointer(cLogits))
	cSlice := unsafe.Slice((*C.float)(cLogits), len(logits))
	for i, v := range logits {
		cSlice[i] = C.float(v)
	}
	rc := C.bridge_sample_token(
		cLogits,
		C.int32_t(len(logits)),
		C.float(temperature),
		C.uint32_t(seed),
	)
	if rc < 0 {
		return 0, fmt.Errorf("bridge_sample_token failed")
	}
	return int32(rc), nil
}

// IsEOG — Round 15.2 (2026-07-30): vocab-aware EOG detection.
//
// Заменяет heuristic isEOGToken(t) := t==1 || t==2 (Round 15.1) на
// llama_vocab_is_eog через C-bridge. Корректно для всех vocab (Qwen3,
// Llama, gemma-4, mistral, и т.п.).
//
// Используется BatchedScheduler для определения когда остановить
// generation (token == EOG token).
func (m *ModelHandle) IsEOG(token int32) (bool, error) {
	if m == nil || m.ptr == nil {
		return false, fmt.Errorf("model not loaded")
	}
	rc := C.bridge_token_is_eog(m.ptr, C.int32_t(token))
	if rc < 0 {
		return false, fmt.Errorf("bridge_token_is_eog failed")
	}
	return rc == 1, nil
}

// GetMetadata возвращает метаданные модели
func (m *ModelHandle) GetMetadata() (*ModelMetadata, error) {
	if m == nil || m.ptr == nil {
		return nil, fmt.Errorf("model not loaded")
	}

	cMeta := C.bridge_get_model_metadata(m.ptr)
	defer C.bridge_free_model_metadata(&cMeta)

	// R705: источник ширины головы. 0 (UNKNOWN) у старого моста → "" — потребитель
	// обязан прочитать это как «число посчитано формулой», а не как факт.
	headDimSource := ""
	switch cMeta.head_dim_source {
	case C.BRIDGE_HEAD_DIM_SOURCE_GGUF:
		headDimSource = HeadDimSourceGGUF
	case C.BRIDGE_HEAD_DIM_SOURCE_COMPUTED:
		headDimSource = HeadDimSourceComputed
	}

	return &ModelMetadata{
		Description:    C.GoString(cMeta.description),
		Architecture:   C.GoString(cMeta.architecture),
		ContextLength:  int(cMeta.context_length),
		NLayers:        int(cMeta.n_layers),
		NHeads:         int(cMeta.n_heads),
		NKvHeads:       int(cMeta.n_head_kv),
		HeadDimK:       int(cMeta.n_embd_head_k),
		HeadDimV:       int(cMeta.n_embd_head_v),
		NEmbd:          int(cMeta.n_embd),
		NVocab:         int(cMeta.n_vocab),
		SizeTotalBytes: uint64(cMeta.size_total),
		HeadDimSource:  headDimSource,
	}, nil
}

// GetMTPStats возвращает накопленные counters MTP-helper'а.
func (m *ModelHandle) GetMTPStats() (MTPStats, error) {
	if m == nil || m.ptr == nil {
		return MTPStats{}, fmt.Errorf("model not loaded")
	}
	var cOut C.BridgeMTPStats
	C.bridge_get_mtp_stats(m.ptr, &cOut)
	return MTPStats{
		Active:    cOut.active != 0,
		Requests:  uint64(cOut.requests),
		Drafted:   uint64(cOut.drafted),
		Accepted:  uint64(cOut.accepted),
		Generated: uint64(cOut.generated),
	}, nil
}

// BatchedSequence — Go-представление CBridgeBatchedSeq для batched inference.
//
// Описывает одну sequence (slot) в multi-seq batch. Каждый токен в sequence
// получает seq_id, что позволяет llama_decode выполнить forward pass для всех
// sequences параллельно в одной CUDA-операции.
//
// Round 15.1 (true batched parallel inference): см. дизайн-доку
// docs/archive/plans/round-15-batched-parallel.md.
type BatchedSequence struct {
	Tokens   []int32 // токены этой sequence (borrowed, не копируется)
	SeqID    int32   // llama_seq_id (уникальный в пределах batch)
	StartPos int32   // llama_pos для первого токена (для prompt = 0)
}

// BatchedDecode — Round 15.1: ОДИН llama_decode call для N sequences.
//
// Используется BatchedScheduler (internal/cppbackend/batched_scheduler.go)
// для true parallel inference: один forward pass на GPU, обработка всех
// active sessions в одном matmul.
//
// Параметры:
//   - sequences: массив BatchedSequence, каждая со своими tokens + seq_id
//   - возвращает: [][]float32 (len = len(sequences), inner len = n_vocab)
//     — logits для ПОСЛЕДНЕГО токена каждой sequence
//
// Caller (BatchedScheduler) держит instance.mu на время вызова —
// lock-семантика на стороне Go (как Round 8 для BridgeInferStream).
//
// ВАЖНО: сейчас C-side поддерживает только n_tokens=1 на sequence
// (single-step decode). Для prompt ingestion caller разбивает prompt
// на chunks вне bridge и итерирует.
func (m *ModelHandle) BatchedDecode(sequences []BatchedSequence) ([][]float32, error) {
	return m.batchedDecodeInternal(sequences, false)
}

// R1169: two-phase row count. allLogits=false is the historic API (one row
// per sequence, last token). allLogits=true returns one row per batch token in
// batch order (sequence order, then token order), for MTP verification.
func (m *ModelHandle) BatchedDecodeAll(sequences []BatchedSequence) ([][]float32, error) {
	return m.batchedDecodeInternal(sequences, true)
}

func (m *ModelHandle) batchedDecodeInternal(sequences []BatchedSequence, allLogits bool) ([][]float32, error) {
	if m == nil || m.ptr == nil {
		return nil, fmt.Errorf("model not loaded")
	}
	if len(sequences) == 0 {
		return nil, fmt.Errorf("no sequences")
	}

	// Аллоцируем C-массив CBridgeBatchedSeq (caller-managed, передаётся в C).
	// Освобождаем сразу после C-вызова.
	cSeqs := C.malloc(C.size_t(len(sequences)) * C.sizeof_CBridgeBatchedSeq)
	if cSeqs == nil {
		return nil, fmt.Errorf("malloc failed for batched sequences")
	}
	defer C.free(cSeqs)

	// Каждая sequence получает свой C-буфер токенов. Освобождаем все буферы
	// после C-вызова (включая ранние ошибки): раньше C.free(cTokensPtr) не
	// вызывался вовсе, и каждый batched prefill/шаг оставлял утечку в C-heap.
	cTokenPtrs := make([]unsafe.Pointer, 0, len(sequences))
	defer func() {
		for _, p := range cTokenPtrs {
			C.free(p)
		}
	}()

	// Заполняем C-массив: для каждой BatchedSequence вычисляем указатель
	// на i-й элемент CBridgeBatchedSeq и заполняем его.
	// Используем unsafe.Pointer arithmetic (как в C, cSeqs + i).
	//
	// CBridgeBatchedSeq в bridge.h использует int32_t (а не llama_token/
	// llama_seq_id/llama_pos) чтобы bridge.h не зависел от llama.h. C-bridge
	// (bridge.c) делает explicit cast int32_t → llama_* внутри.
	for i, seq := range sequences {
		if len(seq.Tokens) == 0 {
			return nil, fmt.Errorf("sequences[%d].Tokens is empty", i)
		}

		// Сохраняем Go-слайс в C-heap (C-сторона его borrow, не копирует).
		// Используем C.malloc — Go GC не знает про этот указатель.
		cTokensPtr := C.malloc(C.size_t(len(seq.Tokens)) * C.size_t(unsafe.Sizeof(C.int32_t(0))))
		if cTokensPtr == nil {
			return nil, fmt.Errorf("malloc failed for sequence tokens")
		}
		cTokenPtrs = append(cTokenPtrs, cTokensPtr)
		// Копируем int32 напрямую (tokens — int32_t в C-стороне, не llama_token).
		cTokensSlice := unsafe.Slice((*C.int32_t)(cTokensPtr), len(seq.Tokens))
		for j, t := range seq.Tokens {
			cTokensSlice[j] = C.int32_t(t)
		}

		// Заполняем i-й CBridgeBatchedSeq.
		seqPtr := (*C.CBridgeBatchedSeq)(unsafe.Pointer(uintptr(cSeqs) + uintptr(i)*C.sizeof_CBridgeBatchedSeq))
		seqPtr.tokens = (*C.int32_t)(cTokensPtr)
		seqPtr.n_tokens = C.int32_t(len(seq.Tokens))
		seqPtr.seq_id = C.int32_t(seq.SeqID)
		seqPtr.start_pos = C.int32_t(seq.StartPos)
	}

	// Аллоцируем logits_out буфер: n_sequences * n_vocab float32.
	// bridge_get_n_vocab принимает void* (C → unsafe.Pointer в Go),
	// поэтому нужен явный каст typed pointer → unsafe.Pointer.
	nVocab := int(C.bridge_get_n_vocab(unsafe.Pointer(m.ptr)))
	if nVocab <= 0 {
		return nil, fmt.Errorf("invalid n_vocab=%d from bridge_get_n_vocab", nVocab)
	}
	rows := len(sequences)
	if allLogits {
		rows = 0
		for _, seq := range sequences {
			rows += len(seq.Tokens)
		}
	}
	logitsOut := make([]float32, rows*nVocab)

	// Вызываем C-side: ОДИН llama_decode для всех sequences.
	// bridge_batched_decode принимает void* handle (C → unsafe.Pointer в Go),
	// поэтому нужен явный каст typed pointer → unsafe.Pointer.
	var rc C.int
	if allLogits {
		rc = C.bridge_batched_decode_all(
			unsafe.Pointer(m.ptr),
			(*C.CBridgeBatchedSeq)(cSeqs),
			C.int32_t(len(sequences)),
			C.int32_t(nVocab),
			(*C.float)(unsafe.Pointer(&logitsOut[0])),
		)
	} else {
		rc = C.bridge_batched_decode(
			unsafe.Pointer(m.ptr),
			(*C.CBridgeBatchedSeq)(cSeqs),
			C.int32_t(len(sequences)),
			C.int32_t(nVocab),
			(*C.float)(unsafe.Pointer(&logitsOut[0])),
		)
	}
	if rc != 0 {
		info := GetLastErrorInfo()
		errMsg := info.Message
		if errMsg == "" {
			errMsg = C.GoString(C.bridge_last_error())
		}
		return nil, fmt.Errorf("bridge_batched_decode failed (code=%d): %s", rc, errMsg)
	}

	// Разбиваем плоский logitsOut на [][]float32 по n_vocab.
	result := make([][]float32, rows)
	for i := range result {
		start := i * nVocab
		end := start + nVocab
		// Создаём slice с backing array = logitsOut[start:end] — Go GC
		// не скопирует, но и не освободит logitsOut пока есть ссылка.
		// Можно скопировать если нужна независимость (для batched_decode
		// caller сразу использует logits и logitsOut перезаписывается
		// на следующем tick — copy не нужен).
		result[i] = logitsOut[start:end:end]
	}
	return result, nil
}

// R1170: Go wrappers for the per-seq MTP primitives. These are not yet wired
// into BatchedScheduler; they expose the P2 API with normal error handling and
// keep all C array lifetimes inside the call.
func (m *ModelHandle) MTPSeqBegin(seqID int, tokens []int32) error {
	if m == nil || m.ptr == nil {
		return fmt.Errorf("model not loaded")
	}
	var ptr *C.int32_t
	if len(tokens) > 0 {
		mem := C.malloc(C.size_t(len(tokens)) * C.size_t(unsafe.Sizeof(C.int32_t(0))))
		if mem == nil {
			return fmt.Errorf("malloc failed for MTP prompt tokens")
		}
		defer C.free(mem)
		vals := unsafe.Slice((*C.int32_t)(mem), len(tokens))
		for i, t := range tokens {
			vals[i] = C.int32_t(t)
		}
		ptr = (*C.int32_t)(mem)
	}
	if C.bridge_model_mtp_seq_begin(m.ptr, C.int(seqID), ptr, C.int(len(tokens))) != 0 {
		return fmt.Errorf("bridge_model_mtp_seq_begin failed: %s", bridgeLastError())
	}
	return nil
}

func (m *ModelHandle) MTPSeqProcessBatch(seqIDs []int, tokens []int32, positions []int32) error {
	if m == nil || m.ptr == nil {
		return fmt.Errorf("model not loaded")
	}
	if len(seqIDs) != len(tokens) || len(positions) != len(tokens) {
		return fmt.Errorf("MTP process batch length mismatch")
	}
	if len(tokens) == 0 {
		if C.bridge_model_mtp_seq_process_batch(m.ptr, nil, nil, nil, 0) != 0 {
			return fmt.Errorf("bridge_model_mtp_seq_process_batch failed: %s", bridgeLastError())
		}
		return nil
	}
	tokMem := C.malloc(C.size_t(len(tokens)) * C.size_t(unsafe.Sizeof(C.int32_t(0))))
	seqMem := C.malloc(C.size_t(len(seqIDs)) * C.size_t(unsafe.Sizeof(C.int32_t(0))))
	posMem := C.malloc(C.size_t(len(positions)) * C.size_t(unsafe.Sizeof(C.int32_t(0))))
	if tokMem == nil || seqMem == nil || posMem == nil {
		if tokMem != nil {
			C.free(tokMem)
		}
		if seqMem != nil {
			C.free(seqMem)
		}
		if posMem != nil {
			C.free(posMem)
		}
		return fmt.Errorf("malloc failed for MTP process arrays")
	}
	defer C.free(tokMem)
	defer C.free(seqMem)
	defer C.free(posMem)
	tokVals := unsafe.Slice((*C.int32_t)(tokMem), len(tokens))
	seqVals := unsafe.Slice((*C.int32_t)(seqMem), len(seqIDs))
	posVals := unsafe.Slice((*C.int32_t)(posMem), len(positions))
	for i := range tokens {
		tokVals[i] = C.int32_t(tokens[i])
		seqVals[i] = C.int32_t(seqIDs[i])
		posVals[i] = C.int32_t(positions[i])
	}
	if C.bridge_model_mtp_seq_process_batch(
		m.ptr,
		(*C.int32_t)(tokMem),
		(*C.int32_t)(seqMem),
		(*C.int32_t)(posMem),
		C.int(len(tokens)),
	) != 0 {
		return fmt.Errorf("bridge_model_mtp_seq_process_batch failed: %s", bridgeLastError())
	}
	return nil
}

func (m *ModelHandle) MTPSeqDraft(seqID int, pos0 int, idLast int32, nMax int, outCap int) ([]int32, error) {
	if m == nil || m.ptr == nil {
		return nil, fmt.Errorf("model not loaded")
	}
	if nMax <= 0 {
		nMax = 3
	}
	if outCap <= 0 || outCap < nMax {
		outCap = nMax
	}
	mem := C.malloc(C.size_t(outCap) * C.size_t(unsafe.Sizeof(C.int32_t(0))))
	if mem == nil {
		return nil, fmt.Errorf("malloc failed for MTP draft output")
	}
	defer C.free(mem)
	n := C.bridge_model_mtp_seq_draft(
		m.ptr,
		C.int(seqID),
		C.int(pos0),
		C.int32_t(idLast),
		C.int(nMax),
		(*C.int32_t)(mem),
		C.int(outCap),
	)
	if n < 0 {
		return nil, fmt.Errorf("bridge_model_mtp_seq_draft failed: %s", bridgeLastError())
	}
	if int(n) > outCap {
		return nil, fmt.Errorf("MTP draft returned %d tokens > cap %d", int(n), outCap)
	}
	vals := unsafe.Slice((*C.int32_t)(mem), int(n))
	out := make([]int32, int(n))
	for i := range out {
		out[i] = int32(vals[i])
	}
	return out, nil
}

func (m *ModelHandle) MTPSeqGenerated(nGenerated int) {
	if m == nil || m.ptr == nil || nGenerated <= 0 {
		return
	}
	C.bridge_model_mtp_seq_generated(m.ptr, C.int(nGenerated))
}

func (m *ModelHandle) MTPSeqReset(seqID int) error {
	if m == nil || m.ptr == nil {
		return fmt.Errorf("model not loaded")
	}
	if C.bridge_model_mtp_seq_reset(m.ptr, C.int(seqID)) != 0 {
		return fmt.Errorf("bridge_model_mtp_seq_reset failed: %s", bridgeLastError())
	}
	return nil
}

func (m *ModelHandle) MTPSeqAccept(seqID int, nAccepted int) error {
	if m == nil || m.ptr == nil {
		return fmt.Errorf("model not loaded")
	}
	if C.bridge_model_mtp_seq_accept(m.ptr, C.int(seqID), C.int(nAccepted)) != 0 {
		return fmt.Errorf("bridge_model_mtp_seq_accept failed: %s", bridgeLastError())
	}
	return nil
}

func (m *ModelHandle) MTPSeqCheckpointSave(seqID int, nTokens int64) error {
	if m == nil || m.ptr == nil {
		return fmt.Errorf("model not loaded")
	}
	if C.bridge_model_mtp_seq_ckpt_save(m.ptr, C.int(seqID), C.int64_t(nTokens)) != 0 {
		return fmt.Errorf("bridge_model_mtp_seq_ckpt_save failed: %s", bridgeLastError())
	}
	return nil
}

func (m *ModelHandle) MTPSeqCheckpointRestoreTarget(seqID int) error {
	if m == nil || m.ptr == nil {
		return fmt.Errorf("model not loaded")
	}
	if C.bridge_model_mtp_seq_ckpt_restore_tgt(m.ptr, C.int(seqID)) != 0 {
		return fmt.Errorf("bridge_model_mtp_seq_ckpt_restore_tgt failed: %s", bridgeLastError())
	}
	return nil
}

func (m *ModelHandle) MTPSeqCheckpointRestoreDraft(seqID int) error {
	if m == nil || m.ptr == nil {
		return fmt.Errorf("model not loaded")
	}
	if C.bridge_model_mtp_seq_ckpt_restore_dft(m.ptr, C.int(seqID)) != 0 {
		return fmt.Errorf("bridge_model_mtp_seq_ckpt_restore_dft failed: %s", bridgeLastError())
	}
	return nil
}

func bridgeLastError() string {
	info := GetLastErrorInfo()
	if info.Message != "" {
		return info.Message
	}
	return C.GoString(C.bridge_last_error())
}

// ClearSequence очищает KV-регион одной последовательности (слота) перед
// повторным использованием seq_id в batched-режиме. seq_id=0 — обычный слот,
// а не «очистить весь кэш» (в отличие от legacy reset_inference_state).
func (m *ModelHandle) ClearSequence(seqID int32) error {
	if m == nil || m.ptr == nil {
		return fmt.Errorf("model not loaded")
	}
	if seqID < 0 {
		return fmt.Errorf("invalid seq_id=%d", seqID)
	}
	rc := C.bridge_clear_sequence(unsafe.Pointer(m.ptr), C.int32_t(seqID))
	if rc != 0 {
		info := GetLastErrorInfo()
		errMsg := info.Message
		if errMsg == "" {
			errMsg = C.GoString(C.bridge_last_error())
		}
		return fmt.Errorf("bridge_clear_sequence failed (code=%d): %s", rc, errMsg)
	}
	return nil
}

// ============================================================
// Утилиты
// ============================================================

// streamCallbackData — контекст для Go callback из C
type streamCallbackData struct {
	fn StreamCallback
}

//export streamCallbackGo
func streamCallbackGo(token *C.char, tokenLen C.int, userData unsafe.Pointer) C.int {
	// userData — это указатель на cgo.Handle, созданный в InferStream.
	// Извлекаем handle, затем cbData из него.
	h := *(*cgo.Handle)(userData)
	cbData := h.Value().(*streamCallbackData)
	if cbData == nil || cbData.fn == nil {
		return 0
	}
	tok := C.GoStringN(token, tokenLen)
	if cbData.fn(tok) {
		return 1 // continue
	}
	return 0 // stop
}

// kvCacheTypeToBridgeInt конвертирует Go-side строковое представление
// kv_cache_type в int, ожидаемый C-bridge (см. c/bridge/bridge.c::bridge_load_model
// и c/bridge/bridge.h::ModelConfig.kv_cache_type).
//
// Схема (согласована с bridge.h и cppworker):
//
//	"" / "f16" / неизвестное → 0  (default = llama.cpp F16, наследуется из default_params)
//	"q8_0"                  → 1  (GGML_TYPE_Q8_0 = -50% VRAM)
//	"q4_0"                  → 2  (GGML_TYPE_Q4_0 = -75% VRAM)
//
// Возвращает 0 для пустой или неизвестной строки — это safe default
// (F16, то есть наиболее точный и совместимый режим).
func kvCacheTypeToBridgeInt(s string) int {
	switch s {
	case "", "f16":
		return 0
	case "q8_0":
		return 1
	case "q4_0":
		return 2
	default:
		// Неизвестное значение (например, typo в профиле модели) — логируем
		// warning в stderr cppworker'а и fallback на default (F16).
		// Без warning пользователь не поймёт, почему его q8_0 не применился.
		fmt.Fprintf(stderrFile(), "[bridge] unknown kv_cache_type %q, falling back to default F16\n", s)
		return 0
	}
}

// stderrFile — для warning-логов из kvCacheTypeToBridgeInt и подобных
// утилит, которые не должны ломать основной flow LoadModel.
var stderrFile = func() *os.File { return os.Stderr }

// installLogCapture — поставить C-мосту перехват лог-строк llama.cpp
// (R118.16). Идемпотентно: C-сторона игнорирует повторный вызов.
func installLogCapture() {
	C.bridge_install_log_capture(C.BridgeLogLineFn(C.goBridgeLogLine))
}

// goBridgeLogLine — вызывается из C на каждую строку лога llama.cpp.
//
// ВАЖНО: функция не должна делать ничего, кроме разбора строки: она работает в
// потоке загрузки модели (CGo-колбэк), и любая блокировка здесь удлиняет load.
// Разбор — только строковые операции, спор за map — под своим мьютексом
// (см. layers_plan.go: recordLayerAssignment).
//
//export goBridgeLogLine
func goBridgeLogLine(line *C.char, length C.int) {
	if line == nil || length <= 0 {
		return
	}
	text := C.GoStringN(line, length)
	recordLayerAssignment(text)
	// R521 (§8.3.5): те же строки — в хвост, который попадёт в ошибку декода.
	recordLogLine(text)
}
