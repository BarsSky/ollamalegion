// batched_scheduler.go — Round 15.1 (2026-07-29): BatchedScheduler для
// true parallel inference.
//
// Архитектура: single-goroutine scheduler, периодически (по тикеру
// batchedWindowMs) собирает ОДИН токен от каждой active session,
// вызывает bridge_batched_decode (ОДИН llama_process(DECODE) call для всех
// sessions параллельно), сэмплирует следующий токен per-session
// (пока greedy argmax), и рассылает токены в каналы каждой session.
//
// Это шаг 3.3 из дизайн-дока docs/archive/plans/round-15-batched-parallel.md.
// C-side bridge_batched_decode с R909 использует официальный llama_batch_ext +
// llama_process. llama.cpp не разбивает batch по n_batch сам (в
// llama_context::decode стоит GGML_ASSERT n_tokens <= n_batch); его
// common_batch::get_sub_batch — только C++-контейнер для нарезки одного
// caller-owned batch. Межсессионное планирование (generation-first и
// распределение остатка) остаётся здесь.
// Round 13 multi-slot path остаётся default (opt-in через EnableBatchedParallel).
//
// State machine per session:
//   registering → prefill (chunk prompt tokens, multi-step)
//   → generating (1 token per tick until EOG or max_tokens)
//   → finished (close TokenCh + DoneCh)
//
// Concurrency model:
//   - BatchedScheduler.Run(ctx) — ОДНА горутина (tick loop).
//   - RegisterSession / UnregisterSession — concurrent-safe (mu защищает
//     sessions map).
//   - Каждая session имеет свой TokenCh (buffered) + DoneCh (signals close).
//
// Sampling (пока упрощённо):
//   - Greedy argmax: token = argmax(logits). Достаточно для smoke test.
//   - В Round 15.2 (или позже) заменим на полный Sampler chain (temperature,
//     top_p, top_k, repetition_penalty, mirostat, etc.) — pattern как
//     в llama-cli's common_sampler.

package cppbackend

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
)

// defaultBatchedNBatch — значение n_batch, если загрузка не передала его явно.
// Совпадает с дефолтом C-моста (bridge.c: config->n_batch <= 0 → 512).
// R909: n_batch — это лимит ОДНОГО llama_decode, а не окно контекста. Prefill
// длинного промпта обязан резаться на чанки не больше этого числа.
const defaultBatchedNBatch = 512

// defaultBatchedPrefillChunkR1256 — R1256: верхний предел prefill-токенов на
// один tick. R909 уже резал длинный prompt по n_batch (например, 1024), но
// один такой llama_process мог идти десятки секунд, и force-unload ждал его
// окончания, удерживая VRAM. Меньший prefill-чанк ограничивает худшее время
// реакции на отмену; 0 (через PrefillChunk=-1) возвращает прежний размер
// n_batch. Значение можно переопределить CPPWORKER_BATCHED_PREFILL_CHUNK.
const defaultBatchedPrefillChunkR1256 = 128

// BatchedSessionID — уникальный ID сессии в scheduler'е. Выдаётся
// RegisterSession. Используется как ключ в sessions map.
type BatchedSessionID uint64

// BatchedSessionState — состояние одной session в scheduler.
//
// SeqID — уникальный llama_seq_id (slot index в n_parallel range).
// Выдаётся scheduler'ом при RegisterSession, стабильный на всю жизнь сессии.
// Может быть переиспользован после UnregisterSession + RegisterSession
// (но в Round 15.1 — инкрементный counter без reuse).
//
// State machine:
//
//	registering → prefill (ingest prompt tokens, 1 per tick)
//	→ generating (1 token per tick via BatchedDecode + greedy sample)
//	→ finished (close TokenCh + DoneCh)
type BatchedSessionState struct {
	ID        BatchedSessionID
	SeqID     int32   // llama_seq_id для KV-cache routing
	Prompt    []int32 // начальные токены prompt'а
	Generated []int32 // сгенерированные токены (excluding prompt)
	MaxTokens int     // max tokens to generate
	NextToken int32   // следующий токен для feed'а в decode
	NextPos   int32   // позиция в KV-cache для следующего токена
	// PrefillDone — true когда ВСЕ prompt токены ingested в KV-cache.
	// Round 15.1 fix: без prefill модель видит только 1 токен и генерирует
	// бессмыслицу (e.g. "What is 2+2?" → "Okay, the user asked...").
	// Prefill: NextPos от 0 до len(Prompt), на каждом tick ингестим prompt[NextPos].
	// После prefill: переходим в generation phase, NextPos = len(Prompt).
	PrefillDone bool
	// Round 15.2 (2026-07-30): sampling params.
	// Temperature = 0 (default) → greedy argmax. > 0 → softmax+multinomial.
	// Seed для RNG (0 = time-based, non-zero = reproducible).
	Temperature float32
	Seed        uint32
	TokenCh     chan int32    // stream output (sampled tokens)
	DoneCh      chan struct{} // closed when session finishes
	Finished    bool          // true after EOG or MaxTokens
	Err         error         // non-nil if inference failed
	// MTPReady — R1177: prompt был обработан speculative-контекстом и helper
	// получил begin для этого seq_id. MTP-тик не запускается, пока не готовы
	// все активные сессии.
	MTPReady bool
	// Reasoning — R1193: запрос с явным reasoning-бюджетом не идёт в MTP
	// (single-seq R1147). Пока такая сессия активна, весь batched MTP-тик
	// приостановлен, чтобы не рассинхронизировать helper-состояние остальных.
	Reasoning bool
	// R1218: per-session liveness/progress for /api/models and diagnostics.
	// A registered but silent session is now distinguishable from a prefill
	// or decode that is actually advancing.
	StartedAt   time.Time
	LastTokenAt time.Time
	mu          sync.Mutex // protects session state from concurrent reads
}

// BatchedSessionStatusR1218 is the read-only per-session snapshot exposed in
// ModelInfo. It intentionally has no prompt text or request body.
type BatchedSessionStatusR1218 struct {
	ID               uint64    `json:"id"`
	SeqID            int32     `json:"seqId"`
	Phase            string    `json:"phase"` // prefill|decode|finished
	PromptTokens     int       `json:"promptTokens"`
	GeneratedTokens  int       `json:"generatedTokens"`
	MaxTokens        int       `json:"maxTokens"`
	PrefillDone      bool      `json:"prefillDone"`
	Reasoning        bool      `json:"reasoning,omitempty"`
	MTPReady         bool      `json:"mtpReady,omitempty"`
	StartedAt        time.Time `json:"startedAt"`
	LastTokenAt      time.Time `json:"lastTokenAt,omitempty"`
	LastActivityUnix int64     `json:"lastActivityUnix,omitempty"`
}

// BatchedScheduler — single-goroutine scheduler для multi-session parallel
// inference через bridge_batched_decode.
//
// Lifecycle:
//   - Created via NewBatchedScheduler(model, nParallel, windowMs)
//   - Started via Run(ctx) — single goroutine, blocks until ctx.Done
//   - RegisterSession(s) to add a new session (non-blocking, returns session ID)
//   - UnregisterSession(id) to remove (graceful — waits for current tick to finish)
//   - Per-tick: collect 1 token per active session, call BatchedDecode, sample, dispatch
type BatchedScheduler struct {
	model     *bridge.ModelHandle
	nParallel int32 // max concurrent sessions (= llama n_seq_max)
	nBatch    int   // max tokens per single decode (R909)
	// prefillChunk — R1256: максимум prefill-токенов на tick (0 = без
	// дополнительного ограничения, только nBatch).
	prefillChunk int
	windowMs     int32         // batching window (default 5ms)
	interval     time.Duration // = time.Duration(windowMs) * time.Millisecond

	// modelLock — external lock (modelInstance.mu) which scheduler MUST
	// hold на время BatchedDecode (Round 8 BUGFIX: llama.cpp context is
	// not thread-safe, и в batched path единственный Run goroutine
	// обращается к handle, но всё равно держим lock для safety — если
	// кто-то добавит direct inst.handle.Infer() в другом месте).
	modelLock sync.Locker

	mu       sync.Mutex
	sessions map[BatchedSessionID]*BatchedSessionState
	// seq_id — номер слота llama.cpp в диапазоне [0, nParallel). Раньше
	// nextSeq начинался с 1 и только рос: при n_seq_max=2 первый запрос
	// получал seq_id=1, второй — seq_id=2 (вне диапазона) и падал в
	// llama_decode. Теперь свободные номера переиспользуются, а KV старого
	// слота очищается перед новым использованием.
	seqInUse map[int32]bool
	seqDirty map[int32]bool
	nextID   BatchedSessionID

	// stopOnce — single channel для graceful shutdown.
	stopOnce sync.Once
	stop     chan struct{}
	done     chan struct{} // closed after Run() returns

	// Round 16 code-review fix (2026-07-30): мониторинг fallback'ов в
	// sampleFromLogits. Раньше C-bridge ошибки при sampling молча
	// пропадали → production с temperature=0.7 могла выдавать greedy output
	// без видимой причины. Сейчас логируем + атомарный счётчик для
	// observability (можно экспортировать через /metrics).
	sampleFallbackCount atomic.Int64
	sampleOKCount       atomic.Int64

	// R1177: MTP-режим BatchedScheduler. Включается только при явном
	// operatorLoad.mtp + n_parallel>1; helper создаётся с n_seq=n_parallel.
	mtp         bool
	mtpMaxDraft int
	// R1193: an active reasoning-budget session disables MTP for the whole
	// batch until no session remains. This prevents spec state on other seqs
	// from drifting while normal decode runs for the reasoning slot.
	mtpBlocked atomic.Bool
}

// BatchedSchedulerConfig — параметры конструктора.
type BatchedSchedulerConfig struct {
	Model     *bridge.ModelHandle
	NParallel int32 // должно совпадать с n_parallel в ModelConfig
	// NBatch — фактический n_batch загруженного контекста (R909).
	// 0 = defaultBatchedNBatch; меньше NParallel поднимается до NParallel,
	// потому что даже генерационный шаг должен включать все слоты.
	NBatch   int   // max tokens per single decode
	WindowMs int32 // batching window (default 5ms; range 1-50)
	// ModelLock — external lock, держится scheduler'ом на время llama_decode
	// (Round 8 BUGFIX: serialize access к llama.cpp context). nil → scheduler
	// НЕ лочит (deprecated, только для unit-тестов).
	ModelLock sync.Locker
	// R1177: MTP helper активен для этой загрузки. Требует n_parallel>=2 и
	// n_seq helper'а, равного n_parallel; single-seq путь не затрагивается.
	MTP bool
	// MTPMaxDraft — максимум draft-токенов на seq (0 = 3).
	MTPMaxDraft int
	// PrefillChunk — R1256: максимум prefill-токенов на один tick.
	// 0 = defaultBatchedPrefillChunkR1256; <0 = не ограничивать (n_batch).
	PrefillChunk int
}

// NewBatchedScheduler — создаёт scheduler. nParallel должно совпадать с
// n_parallel, переданным в LoadModelWithOpts (для KV-cache sizing).
// windowMs — интервал тикера (default 5ms).
func NewBatchedScheduler(cfg BatchedSchedulerConfig) (*BatchedScheduler, error) {
	if cfg.Model == nil {
		return nil, errors.New("NewBatchedScheduler: Model is nil")
	}
	if cfg.NParallel <= 0 {
		return nil, fmt.Errorf("NewBatchedScheduler: NParallel must be > 0, got %d", cfg.NParallel)
	}
	if cfg.WindowMs <= 0 {
		cfg.WindowMs = 5 // default 5ms (per design doc R3)
	}
	if cfg.WindowMs > 50 {
		return nil, fmt.Errorf("NewBatchedScheduler: WindowMs > 50 not supported (max 50ms), got %d", cfg.WindowMs)
	}
	nBatch := cfg.NBatch
	if nBatch <= 0 {
		nBatch = defaultBatchedNBatch
	}
	mtpMaxDraft := cfg.MTPMaxDraft
	if mtpMaxDraft <= 0 {
		mtpMaxDraft = 3
	}
	if nBatch < int(cfg.NParallel) {
		// llama_decode с параллельными seq_ids всё равно требует хотя бы по
		// одному токену на активную сессию. Если оператор задал n_batch меньше
		// n_parallel, поднимаем лимит до числа слотов, иначе часть сессий
		// голодала бы на каждом generation-тике.
		nBatch = int(cfg.NParallel)
	}
	prefillChunk := cfg.PrefillChunk
	if prefillChunk == 0 {
		prefillChunk = defaultBatchedPrefillChunkR1256
	}
	if prefillChunk < 0 {
		prefillChunk = 0 // явное «без ограничения»: использовать n_batch
	}
	if prefillChunk > nBatch {
		prefillChunk = nBatch
	}
	return &BatchedScheduler{
		model:        cfg.Model,
		nParallel:    cfg.NParallel,
		nBatch:       nBatch,
		prefillChunk: prefillChunk,
		windowMs:     cfg.WindowMs,
		interval:     time.Duration(cfg.WindowMs) * time.Millisecond,
		modelLock:    cfg.ModelLock, // может быть nil для тестов
		mtp:          cfg.MTP,
		mtpMaxDraft:  mtpMaxDraft,
		sessions:     make(map[BatchedSessionID]*BatchedSessionState),
		seqInUse:     make(map[int32]bool),
		seqDirty:     make(map[int32]bool),
		stop:         make(chan struct{}),
		done:         make(chan struct{}),
	}, nil
}

// RegisterSession — добавляет новую session. Возвращает session ID и
// каналы для streaming (TokenCh читает сгенерированные токены, DoneCh
// закрывается по завершении).
//
// BatchedSessionParams — параметры для RegisterSession.
// Round 15.2 (2026-07-30): добавлены Temperature/Seed для sampling.
//
// R65d (2026-09-20): добавлены sampler-поля, которые batched-режим НЕ
// поддерживает. Они нужны не для применения (sampleFromLogits учитывает только
// Temperature и Seed), а чтобы ЗАЛОГИРОВАТЬ факт их игнорирования — раньше это
// происходило полностью молча (см. unsupportedBatchedSamplerParams).
type BatchedSessionParams struct {
	Prompt      []int32
	MaxTokens   int
	Temperature float32 // 0 = greedy argmax. > 0 = softmax(temp) + multinomial.
	Seed        uint32  // 0 = time-based. != 0 = reproducible для тестов.
	// Reasoning marks a request with an explicit reasoning_budget (>=0).
	// Such a session falls back to the ordinary batched decode path; MTP is
	// disabled for the whole batch while it is active (single-seq R1147).
	Reasoning bool

	// Поля ниже batched-режимом игнорируются (только для диагностики).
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
	Antiprompts      []string
	StopSequences    []string
}

// Caller обязан:
//  1. Читать TokenCh пока не закроется.
//  2. После close проверить session.Err.
//
// Неблокирующий: возвращает управление сразу. Scheduler начнёт
// обрабатывать session на следующем tick'е (latency = 1 batching window).
func (bs *BatchedScheduler) RegisterSession(params BatchedSessionParams) (BatchedSessionID, *BatchedSessionState, error) {
	return bs.registerSession(params, -1)
}

// RegisterSessionAtSeq — R1101: зарегистрировать сессию с уже выбранным seq_id
// из slotplan.Manager. Scheduler не выделяет другой слот и не проверяет
// capacity плана: он лишь резервирует конкретный seq_id и чистит его KV при
// повторном использовании.
func (bs *BatchedScheduler) RegisterSessionAtSeq(params BatchedSessionParams, seqID int32) (BatchedSessionID, *BatchedSessionState, error) {
	if seqID < 0 || seqID >= bs.nParallel {
		return 0, nil, fmt.Errorf("BatchedScheduler: reserved seq_id=%d outside [0,%d)", seqID, bs.nParallel)
	}
	return bs.registerSession(params, seqID)
}

func (bs *BatchedScheduler) registerSession(params BatchedSessionParams, reservedSeqID int32) (BatchedSessionID, *BatchedSessionState, error) {
	bs.mu.Lock()
	defer bs.mu.Unlock()

	if int32(len(bs.sessions)) >= bs.nParallel {
		return 0, nil, fmt.Errorf("BatchedScheduler at capacity: %d/%d sessions active",
			len(bs.sessions), bs.nParallel)
	}

	var seqID int32
	if reservedSeqID >= 0 {
		if bs.seqInUse[reservedSeqID] {
			return 0, nil, fmt.Errorf("BatchedScheduler: reserved seq_id=%d is already in use", reservedSeqID)
		}
		seqID = reservedSeqID
	} else {
		var ok bool
		seqID, ok = bs.allocSeqIDLocked()
		if !ok {
			return 0, nil, fmt.Errorf("BatchedScheduler: no free seq_id (n_parallel=%d)", bs.nParallel)
		}
	}
	// Повторный seq_id обязан начинаться с чистого KV-региона: иначе
	// llama_decode увидит токены прошлой сессии и упадёт «failed to initialize
	// batch». Первое использование слота чистить не нужно.
	if bs.seqDirty[seqID] {
		if bs.modelLock != nil {
			bs.modelLock.Lock()
		}
		clearErr := bs.model.ClearSequence(seqID)
		if bs.modelLock != nil {
			bs.modelLock.Unlock()
		}
		if clearErr != nil {
			return 0, nil, fmt.Errorf("BatchedScheduler: clear seq_id=%d: %w", seqID, clearErr)
		}
		if bs.mtp {
			if bs.modelLock != nil {
				bs.modelLock.Lock()
			}
			resetErr := bs.model.MTPSeqReset(int(seqID))
			if bs.modelLock != nil {
				bs.modelLock.Unlock()
			}
			if resetErr != nil {
				return 0, nil, fmt.Errorf("BatchedScheduler: reset MTP seq_id=%d: %w", seqID, resetErr)
			}
		}
		delete(bs.seqDirty, seqID)
	}
	bs.seqInUse[seqID] = true
	bs.nextID++

	state := &BatchedSessionState{
		ID:          bs.nextID,
		SeqID:       seqID,
		Prompt:      params.Prompt,
		Generated:   make([]int32, 0, params.MaxTokens),
		MaxTokens:   params.MaxTokens,
		NextToken:   params.Prompt[0],        // первый токен = первый токен prompt'а
		NextPos:     0,                       // начинаем с prefill pos 0
		PrefillDone: len(params.Prompt) == 0, // edge case: пустой prompt = prefilled
		MTPReady:    false,                   // R1177: begin только после prefill
		Temperature: params.Temperature,
		Seed:        params.Seed,
		Reasoning:   params.Reasoning,
		StartedAt:   time.Now(),
		// Round 16 code-review fix (2026-07-30): buffer 8 → 128.
		// Round 17.1 fix (2026-07-31): buffer 128 → 4096.
		// Раньше buffer=128: при медленном consumer'е (WebUI через balancer,
		// 2+ parallel sessions) tick drop'ал токены — модель продолжала
		// генерировать, но клиент НИКОГДА не видел dropped токены → truncation
		// ("ответ обрубается в клиенте, модель продолжает работать").
		//
		// 4096 = ~20 секунд при 5ms tick (32x предыдущего). Достаточно чтобы:
		//   - bursty consumers (типичный WebUI SSE chunking) выровнялись
		//   - кратковременные network blips (1-5s) не приводили к drops
		//   - 2-3 параллельных сессии могли одновременно буферизоваться
		// OOM cost: 4 bytes/token × 4096 × 8 sessions = 128KB — ничтожно.
		//
		// Если buffer всё равно заполняется — sampleFromLogits tick drop'нет
		// token (см. tickSendTokenWithDrop) и логирует warning. Теперь
		// с 4096 buffer этот случай будет rare, что:
		//   - (a) лучше UX (нет silent data loss)
		//   - (b) drop counter становится более точным health-сигналом
		//       (если счётчик всё ещё растёт — у нас фундаментальная проблема
		//        с consumer throughput, надо чинить не buffer).
		TokenCh: make(chan int32, 4096),
		DoneCh:  make(chan struct{}),
	}
	bs.sessions[bs.nextID] = state
	if bs.mtp && params.Reasoning {
		bs.mtpBlocked.Store(true)
	}
	logger.Get().Infow("BatchedScheduler: session registered",
		"id", bs.nextID, "seq_id", seqID, "prompt_tokens", len(params.Prompt),
		"max_tokens", params.MaxTokens, "temperature", params.Temperature,
		"seed", params.Seed, "active", len(bs.sessions))

	// R65d (2026-09-20): предупреждаем, если запрос задал sampler-параметры,
	// которые batched-режим НЕ поддерживает.
	//
	// Почему это важно: batched_scheduler сэмплит через
	// sampleFromLogits(model, logits, Temperature, Seed), то есть учитывает
	// ТОЛЬКО temperature и seed. top_p / top_k / min_p / typical_p / tfs_z /
	// repeat_penalty / frequency_penalty / presence_penalty / mirostat* и
	// antiprompts/stop-последовательности молча игнорируются.
	//
	// Раньше это происходило БЕЗ единого сообщения: клиент (OpenWebUI/Cline)
	// задавал, например, top_p=0.5 и stop=["</s>"], а получал иное
	// распределение и отсутствие ранней остановки — без единого следа в логах.
	// Диагностировать такое поведение было практически невозможно.
	//
	// Теперь при входе в batched-режим с такими параметрами пишем WARN с
	// перечнем проигнорированных полей. Отключается через
	// `enableBatchedParallel: false` в профиле модели.
	if ignored := unsupportedBatchedSamplerParams(params); len(ignored) > 0 {
		logger.Get().Warnw(i18n.T("cppbackend.batched_scheduler.unsupported_sampler_params"),
			"id", bs.nextID, "ignored_params", ignored)
	}

	return bs.nextID, state, nil
}

// unsupportedBatchedSamplerParams возвращает список sampler-параметров запроса,
// которые batched_scheduler не умеет применять.
//
// Значения сравниваются с дефолтами bridge.DefaultGenerationParams(): если поле
// отличается от дефолта, значит клиент его задал осознанно, и его игнорирование
// стоит залогировать.
func unsupportedBatchedSamplerParams(params BatchedSessionParams) []string {
	def := bridge.DefaultGenerationParams()
	var ignored []string
	add := func(name string, differs bool) {
		if differs {
			ignored = append(ignored, name)
		}
	}
	add("top_p", params.TopP != 0 && params.TopP != def.TopP)
	// top_k: 0 = «клиент не задал» (bridge подставит дефолт 40), поэтому 0 НЕ
	// считаем переопределением. Ненулевое значение, отличное от дефолта,
	// означает явный выбор клиента, который batched-режим не применит.
	add("top_k", params.TopK != 0 && params.TopK != def.TopK)
	add("min_p", params.MinP != 0 && params.MinP != def.MinP)
	add("typical_p", params.TypicalP != 0 && params.TypicalP != def.TypicalP)
	add("tfs_z", params.TfsZ != 0 && params.TfsZ != def.TfsZ)
	add("repeat_penalty", params.RepeatPenalty != 0 && params.RepeatPenalty != def.RepeatPenalty)
	add("frequency_penalty", params.FrequencyPenalty != 0 && params.FrequencyPenalty != def.FrequencyPenalty)
	add("presence_penalty", params.PresencePenalty != 0 && params.PresencePenalty != def.PresencePenalty)
	add("repeat_last_n", params.RepeatLastN != 0 && params.RepeatLastN != def.RepeatLastN)
	add("mirostat", params.Mirostat != 0 && params.Mirostat != def.Mirostat)
	add("mirostat_tau", params.MirostatTau != 0 && params.MirostatTau != def.MirostatTau)
	add("mirostat_eta", params.MirostatEta != 0 && params.MirostatEta != def.MirostatEta)
	add("stop/antiprompts", len(params.StopSequences) > 0 || len(params.Antiprompts) > 0)
	// Стабильный порядок: список попадёт в лог/метрику, а нестабильный вывод
	// затрудняет сравнение записей и тестов.
	sort.Strings(ignored)
	return ignored
}

// SessionStatusesR1218 returns a read-only per-session snapshot for the model
// API/diagnostics. It never waits for a decode tick longer than the short
// per-session lock.
func (bs *BatchedScheduler) SessionStatusesR1218() []BatchedSessionStatusR1218 {
	if bs == nil {
		return nil
	}
	bs.mu.Lock()
	defer bs.mu.Unlock()
	out := make([]BatchedSessionStatusR1218, 0, len(bs.sessions))
	for _, s := range bs.sessions {
		s.mu.Lock()
		phase := "decode"
		if s.Finished {
			phase = "finished"
		} else if !s.PrefillDone {
			phase = "prefill"
		}
		item := BatchedSessionStatusR1218{
			ID:              uint64(s.ID),
			SeqID:           s.SeqID,
			Phase:           phase,
			PromptTokens:    len(s.Prompt),
			GeneratedTokens: len(s.Generated),
			MaxTokens:       s.MaxTokens,
			PrefillDone:     s.PrefillDone,
			Reasoning:       s.Reasoning,
			MTPReady:        s.MTPReady,
			StartedAt:       s.StartedAt,
			LastTokenAt:     s.LastTokenAt,
		}
		if !s.LastTokenAt.IsZero() {
			item.LastActivityUnix = s.LastTokenAt.Unix()
		}
		s.mu.Unlock()
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// UnregisterSession — удаляет session. НЕ дожидается завершения (caller
// должен прочитать TokenCh до EOF).
func (bs *BatchedScheduler) UnregisterSession(id BatchedSessionID) {
	bs.mu.Lock()
	defer bs.mu.Unlock()
	if state, ok := bs.sessions[id]; ok {
		// Если session ещё не finished — закрываем с ошибкой. Оба канала
		// закрываются атомарно с выставлением Finished: tick и
		// markAllSessionsFinished видят флаг и не закрывают их повторно.
		state.mu.Lock()
		if !state.Finished {
			state.Err = errors.New("session unregistered before completion")
			state.Finished = true
			close(state.DoneCh)
			close(state.TokenCh)
		}
		state.mu.Unlock()
		delete(bs.sessions, id)
		delete(bs.seqInUse, state.SeqID)
		bs.seqDirty[state.SeqID] = true
		if len(bs.sessions) == 0 {
			bs.mtpBlocked.Store(false)
		}
		logger.Get().Infow("BatchedScheduler: session unregistered",
			"id", id, "active", len(bs.sessions))
	}
}

// allocSeqIDLocked — самый младший свободный seq_id в [0, nParallel).
// Вызывается под bs.mu при RegisterSession.
func (bs *BatchedScheduler) allocSeqIDLocked() (int32, bool) {
	for id := int32(0); id < bs.nParallel; id++ {
		if !bs.seqInUse[id] {
			return id, true
		}
	}
	return 0, false
}

// Stop — graceful shutdown. Закрывает scheduler (Run() возвращается).
// Безопасно вызывать несколько раз.
func (bs *BatchedScheduler) Stop() {
	bs.stopOnce.Do(func() {
		close(bs.stop)
	})
}

// Done — возвращает канал, который закрывается после Run() return.
func (bs *BatchedScheduler) Done() <-chan struct{} {
	return bs.done
}

// ActiveSessions — возвращает список active session IDs (для мониторинга).
func (bs *BatchedScheduler) ActiveSessions() []BatchedSessionID {
	bs.mu.Lock()
	defer bs.mu.Unlock()
	ids := make([]BatchedSessionID, 0, len(bs.sessions))
	for id := range bs.sessions {
		ids = append(ids, id)
	}
	return ids
}

// Run — главный цикл scheduler'а. Блокирует до ctx.Done() или Stop().
//
// Tick loop:
//  1. Собрать active sessions (filter Finished).
//  2. Для каждой session подготовить BatchedSequence (1 token, pos = NextPos).
//  3. Вызвать model.BatchedDecode (ОДИН llama_process(DECODE) для всех sessions).
//  4. Для каждой session сэмплировать next token (greedy argmax пока).
//  5. Отправить token в session.TokenCh, инкрементировать NextPos/NextToken.
//  6. Если EOG (или MaxTokens) — пометить Finished, close DoneCh + TokenCh.
func (bs *BatchedScheduler) Run(ctx context.Context) {
	defer close(bs.done)

	ticker := time.NewTicker(bs.interval)
	defer ticker.Stop()

	logger.Get().Infow("BatchedScheduler: starting",
		"interval_ms", bs.windowMs, "n_parallel", bs.nParallel,
		"prefill_chunk", bs.prefillChunk)

	for {
		select {
		case <-ctx.Done():
			logger.Get().Infow("BatchedScheduler: ctx done, stopping")
			bs.markAllSessionsFinished(ctx.Err())
			return
		case <-bs.stop:
			logger.Get().Infow("BatchedScheduler: stop signaled")
			bs.markAllSessionsFinished(errors.New("scheduler stopped"))
			return
		case <-ticker.C:
			// R1254: select может выбрать ticker одновременно с уже закрытым
			// ctx/stop. После force-detach unload'ом handle может быть освобождён,
			// поэтому отменённый scheduler не должен входить в новый tick.
			if err := ctx.Err(); err != nil {
				logger.Get().Infow("BatchedScheduler: ctx done, stopping")
				bs.markAllSessionsFinished(err)
				return
			}
			select {
			case <-bs.stop:
				logger.Get().Infow("BatchedScheduler: stop signaled")
				bs.markAllSessionsFinished(errors.New("scheduler stopped"))
				return
			default:
			}
			bs.tick(ctx)
		}
	}
}

// markAllSessionsFinished — helper для graceful shutdown.
func (bs *BatchedScheduler) markAllSessionsFinished(err error) {
	bs.mu.Lock()
	defer bs.mu.Unlock()
	for _, s := range bs.sessions {
		s.mu.Lock()
		if !s.Finished {
			s.Err = err
			s.Finished = true
			close(s.DoneCh)
			// TokenCh обязан быть закрыт вместе с DoneCh: handler читает
			// TokenCh до EOF. Раньше при ошибке BatchedDecode закрывался
			// только DoneCh, HTTP-запрос висел вечно, слот не освобождался,
			// а монитор показывал фантомную активную сессию.
			close(s.TokenCh)
		}
		s.mu.Unlock()
	}
}

// batchedWorkView — снимок одной активной сессии для планировщика шага.
type batchedWorkView struct {
	// Prefill — сессия ещё ingest'ит prompt; Remaining — сколько токенов
	// промпта осталось. Для generation Prefill=false, Remaining не используется.
	Prefill   bool
	Remaining int
}

// batchedWorkTicket — разрешённая работа для одной сессии в текущем
// llama_decode. Tokens для generation всегда 1; для prefill — размер чанка.
type batchedWorkTicket struct {
	Index        int
	Tokens       int
	Generate     bool
	FinalPrefill bool
}

// planBatchedWork — R909: разложить суммарный бюджет n_batch между active
// сессиями. Функция чистая: C-мост, сэмплирование и состояние здесь не нужны,
// поэтому chunking можно тестировать без реальной модели.
//
// Правила:
//   - generation-сессии получают по одному токену (иначе следующий токен
//     задержится на тик);
//   - prefill-сессии делят остаток бюджета; маленькие остатки добираются
//     следующими проходами, чтобы бюджет не простаивал;
//   - ни один ticket не превышает остаток промпта;
//   - сумма Tokens по всем tickets не превышает nBatch.
func planBatchedWork(views []batchedWorkView, nBatch int) []batchedWorkTicket {
	return planBatchedWorkCappedR1256(views, nBatch, 0)
}

// planBatchedWorkCappedR1256 — как planBatchedWork, но prefill-часть не
// превышает prefillCap токенов за тик. prefillCap <= 0 = без отдельного cap
// (только nBatch). R1256: prefill-чанк ограничен, чтобы отмена/unload не
// ждали один длинный llama_process десятки секунд.
func planBatchedWorkCappedR1256(views []batchedWorkView, nBatch, prefillCap int) []batchedWorkTicket {
	if nBatch <= 0 {
		nBatch = defaultBatchedNBatch
	}
	counts := make([]int, len(views))
	budget := nBatch

	// Generation идёт первым: клиент уже видит поток и не должен ждать prefill
	// другой сессии. nBatch >= NParallel гарантируется конструктором.
	for i := range views {
		if views[i].Prefill {
			continue
		}
		if budget > 0 {
			counts[i] = 1
			budget--
		}
	}

	prefillBudget := budget
	if prefillCap > 0 && prefillBudget > prefillCap {
		prefillBudget = prefillCap
	}

	// Prefill: справедливо распределяем остаток. Первый проход даёт равную долю,
	// последующие добирают остаток у сессий, которым доля не нужна целиком
	// (например, prompt 10 токенов при бюджете 1024).
	for prefillBudget > 0 {
		indices := make([]int, 0, len(views))
		for i := range views {
			if views[i].Prefill && counts[i] < views[i].Remaining {
				indices = append(indices, i)
			}
		}
		if len(indices) == 0 {
			break
		}
		share := prefillBudget / len(indices)
		if share < 1 {
			share = 1
		}
		progressed := false
		for _, i := range indices {
			if prefillBudget <= 0 {
				break
			}
			leftInPrompt := views[i].Remaining - counts[i]
			take := share
			if take > leftInPrompt {
				take = leftInPrompt
			}
			if take > prefillBudget {
				take = prefillBudget
			}
			if take <= 0 {
				continue
			}
			counts[i] += take
			prefillBudget -= take
			progressed = true
		}
		if !progressed {
			break
		}
	}

	tickets := make([]batchedWorkTicket, 0, len(views))
	for i := range views {
		if counts[i] <= 0 {
			continue
		}
		if views[i].Prefill {
			tickets = append(tickets, batchedWorkTicket{
				Index:        i,
				Tokens:       counts[i],
				FinalPrefill: counts[i] >= views[i].Remaining,
			})
			continue
		}
		tickets = append(tickets, batchedWorkTicket{
			Index:    i,
			Tokens:   1,
			Generate: true,
		})
	}
	return tickets
}

// tick — один цикл batched inference.
//
// Phase 1: PREFILL (Round 15.2 — multi-token; R909 — chunked).
//
//	Round 15.2 отправлял ВСЕ оставшиеся prompt-токены за один call, но
//	llama.cpp требует n_tokens <= n_batch; длинный prompt (25 057 при
//	1024) ронял процесс через GGML_ASSERT. R909 режет prefill на чанки по
//	бюджету n_batch (суммарно по всем активным сессиям) и сэмплирует только
//	на финальном чанке. Промежуточные чанки лишь двигают NextPos.
//
// Phase 2: GENERATION.
//
//	Когда PrefillDone=true — каждая session предоставляет NextToken
//	(последний сгенерированный) для BatchedDecode (1 token за call).
//	После decode делаем greedy argmax и диспатчим в TokenCh.
func (bs *BatchedScheduler) tick(ctx context.Context) {
	// R1254: отменённый context не должен заходить в decode. В частности,
	// unload уже мог снять handle после force-detach.
	if ctx != nil && ctx.Err() != nil {
		return
	}
	// Шаг 1: собираем active sessions в детерминированном порядке.
	bs.mu.Lock()
	active := make([]*BatchedSessionState, 0, len(bs.sessions))
	for _, s := range bs.sessions {
		s.mu.Lock()
		if !s.Finished {
			active = append(active, s)
		}
		s.mu.Unlock()
	}
	bs.mu.Unlock()

	if len(active) == 0 {
		return // нечего декодить
	}
	sort.Slice(active, func(i, j int) bool {
		return active[i].SeqID < active[j].SeqID
	})

	// R1177: если все активные сессии уже прошли prefill и MTP begin, весь
	// generation-тик делает спекулятивный путь. Иначе работает обычный
	// однотокенный путь (в том числе для temperature > 0).
	if bs.mtp && bs.mtpAllReady(active) {
		bs.tickMTP(ctx, active)
		return
	}

	// Шаг 2: snapshot для чистой планировки. R909: prefill длинного промпта
	// режется на чанки по бюджета n_batch. Раньше сюда попадал весь остаток
	// prompt'а, и llama.cpp падал на GGML_ASSERT(n_tokens_all <= n_batch).
	views := make([]batchedWorkView, len(active))
	for i, s := range active {
		s.mu.Lock()
		if !s.PrefillDone {
			remaining := len(s.Prompt) - int(s.NextPos)
			if remaining <= 0 {
				// Defensive: NextPos уже == len(prompt). Не должно происходить
				// после chunked prefill, но старый код имел этот edge-case.
				s.PrefillDone = true
				if len(s.Prompt) > 0 {
					s.NextToken = s.Prompt[len(s.Prompt)-1]
				}
			} else {
				views[i] = batchedWorkView{Prefill: true, Remaining: remaining}
			}
		}
		s.mu.Unlock()
	}

	tickets := planBatchedWorkCappedR1256(views, bs.nBatch, bs.prefillChunk)
	if len(tickets) == 0 {
		return // все сессии уже завершены или ждут следующего тика
	}

	// Шаг 3: собираем sequences строго в порядке tickets. Именно этот порядок
	// задаёт соответствие logits[i] → session.
	//
	// BatchedSequence.Tokens — borrow (без копирования), C-мост копирует их в
	// C-heap на время вызова. Промежуточный prefill-чанк не сэмплируется:
	// logits последнего токена чанка нужны только для финального чанка.
	type batchedInFlight struct {
		ticket   batchedWorkTicket
		startPos int32
		session  *BatchedSessionState
	}
	sequences := make([]bridge.BatchedSequence, 0, len(tickets))
	inFlight := make([]batchedInFlight, 0, len(tickets))
	for _, ticket := range tickets {
		s := active[ticket.Index]
		s.mu.Lock()
		if s.Finished {
			s.mu.Unlock()
			continue
		}
		startPos := s.NextPos
		if ticket.Generate || s.PrefillDone {
			sequences = append(sequences, bridge.BatchedSequence{
				Tokens:   []int32{s.NextToken}, // borrow — НЕ копируется
				SeqID:    s.SeqID,
				StartPos: startPos,
			})
			inFlight = append(inFlight, batchedInFlight{ticket: ticket, startPos: startPos, session: s})
		} else {
			if startPos < 0 || int(startPos) >= len(s.Prompt) {
				s.mu.Unlock()
				continue
			}
			end := int(startPos) + ticket.Tokens
			if end > len(s.Prompt) {
				end = len(s.Prompt)
			}
			ticket.Tokens = end - int(startPos)
			ticket.FinalPrefill = end >= len(s.Prompt)
			sequences = append(sequences, bridge.BatchedSequence{
				Tokens:   s.Prompt[startPos:end], // borrow — НЕ копируется
				SeqID:    s.SeqID,
				StartPos: startPos,
			})
			inFlight = append(inFlight, batchedInFlight{ticket: ticket, startPos: startPos, session: s})
		}
		s.mu.Unlock()
	}

	if len(sequences) == 0 {
		return
	}

	// Шаг 3: ОДИН llama_process(DECODE) для всех sequences.
	// Round 8 BUGFIX: llama.cpp context is not thread-safe. Держим
	// modelLock (modelInstance.mu) на время BatchedDecode.
	if bs.modelLock != nil {
		bs.modelLock.Lock()
	}
	logits, err := bs.model.BatchedDecode(sequences)
	if bs.modelLock != nil {
		bs.modelLock.Unlock()
	}
	if err != nil {
		logger.Get().Errorw("BatchedScheduler: BatchedDecode failed", "error", err)
		bs.markAllSessionsFinished(fmt.Errorf("batched decode failed: %w", err))
		return
	}
	// R1256: между prefill-чанками проверяем отмену до MTP/обновления
	// состояния; Run() затем закроет сессии штатным путём.
	if ctx != nil && ctx.Err() != nil {
		return
	}

	// R1177: speculative state должен увидеть ту же цельную batch-выборку,
	// которую только что получил target context. Это делается и для prefill,
	// и для обычных generation-тиков (пока не все сессии готовы к MTP).
	if bs.mtp {
		if bs.modelLock != nil {
			bs.modelLock.Lock()
		}
		procErr := bs.mtpProcessSequences(sequences)
		if bs.modelLock != nil {
			bs.modelLock.Unlock()
		}
		if procErr != nil {
			logger.Get().Errorw("BatchedScheduler: MTP process failed", "error", procErr)
			bs.markAllSessionsFinished(fmt.Errorf("batched MTP process failed: %w", procErr))
			return
		}
	}

	// Шаг 4: per-session update + dispatch.
	// PREFILL: промежуточный чанк только двигает NextPos; финальный чанк
	//   сэмплирует первый токен (logits последнего prompt-токена) и переводит
	//   сессию в GENERATION.
	// GENERATION: сэмплируем следующий токен и диспатчим его.
	for i, work := range inFlight {
		s := work.session
		s.mu.Lock()
		if s.Finished {
			s.mu.Unlock()
			continue
		}

		// Промежуточный prefill-чанк: никакого сэмплирования и никакого
		// клиентского токена. Только фиксируем, сколько prompt'а уже ingested.
		if !work.ticket.Generate && !work.ticket.FinalPrefill {
			s.NextPos = work.startPos + int32(work.ticket.Tokens)
			s.mu.Unlock()
			continue
		}

		firstToken := sampleFromLogits(bs.model, logits[i], s.Temperature, s.Seed)

		if work.ticket.Generate {
			// GENERATION: temperature sampling (Round 15.2).
			s.Generated = append(s.Generated, firstToken)
			s.LastTokenAt = time.Now()
			s.NextPos++
			// Round 15.2: vocab-aware EOG detection через C-bridge.
			isFinished := isEOGTokenModel(bs.model, firstToken) || len(s.Generated) >= s.MaxTokens
			// Готовим NextToken для следующего tick'а.
			s.NextToken = firstToken
			if isFinished {
				s.Finished = true
			}
			s.mu.Unlock()

			// Шаг 5: non-blocking dispatch; TokenCh полон → токен пропускается,
			// чтобы медленный consumer не блокировал остальные сессии.
			select {
			case s.TokenCh <- firstToken:
			case <-ctx.Done():
				return
			default:
				dropCnt := tickDropCounter.Add(1)
				if dropCnt == 1 || dropCnt%1000 == 0 {
					logger.Get().Warnw("BatchedScheduler: TokenCh full, dropping token (consumer too slow)",
						"session_id", s.ID, "seq_id", s.SeqID,
						"generated_tokens", len(s.Generated),
						"drop_count_total", dropCnt)
				}
			}

			if isFinished {
				close(s.TokenCh)
				close(s.DoneCh)
				logger.Get().Infow("BatchedScheduler: session finished",
					"id", s.ID, "seq_id", s.SeqID, "generated_tokens", len(s.Generated),
					"eog", isEOGTokenModel(bs.model, firstToken), "max_reached", len(s.Generated) >= s.MaxTokens)
			}
			continue
		}

		// ФИНАЛЬНЫЙ PREFILL-ЧАНК: prompt ingested полностью, сэмплируем
		// первый сгенерированный токен.
		s.PrefillDone = true
		s.NextPos = int32(len(s.Prompt))
		s.NextToken = firstToken
		s.Generated = append(s.Generated, firstToken)
		s.LastTokenAt = time.Now()
		isFinished := isEOGTokenModel(bs.model, firstToken) || len(s.Generated) >= s.MaxTokens
		if isFinished {
			s.Finished = true
		}
		s.mu.Unlock()

		// R1177: prompt уже в target context, и target batch прошёл
		// MTPSeqProcessBatch выше. Теперь helper может привязать seq_id к
		// этому prompt; следующий тик (если готовы все сессии) уйдёт в MTP.
		if !isFinished && bs.mtp && !bs.mtpBlocked.Load() && !s.Reasoning {
			if err := bs.mtpBeginSeq(s.SeqID, s.Prompt); err != nil {
				logger.Get().Errorw("BatchedScheduler: MTP begin failed", "seq_id", s.SeqID, "error", err)
				bs.markAllSessionsFinished(fmt.Errorf("batched MTP begin failed: %w", err))
				return
			}
			s.mu.Lock()
			if !s.Finished {
				s.MTPReady = true
			}
			s.mu.Unlock()
		}

		if isFinished {
			close(s.TokenCh)
			close(s.DoneCh)
			logger.Get().Infow("BatchedScheduler: session finished (during prefill→gen transition)",
				"id", s.ID, "seq_id", s.SeqID, "first_token", firstToken,
				"eog", isEOGTokenModel(bs.model, firstToken), "max_reached", len(s.Generated) >= s.MaxTokens)
		} else {
			select {
			case s.TokenCh <- firstToken:
			case <-ctx.Done():
				return
			}
		}
	}
}

// sampleFromLogits — Round 15.2 (2026-07-30): temperature sampling.
//
// Использует C-bridge bridge_sample_token (см. c/bridge/bridge.h + bridge.c):
//
//	temperature <= 0  → greedy argmax (быстро, deterministic)
//	temperature > 0   → softmax с temperature, multinomial sampling с std::mt19937
//
// При ошибке C-вызова (например n_vocab=0 или malloc OOM) fallback на
// argmax — лучше плохой ответ чем паника.
//
// Round 16 code-review fix (2026-07-30): fallback теперь ЛОГИРУЕТСЯ (раньше
// молча) + инкрементит atomic counter для observability. Без логов production
// с temperature=0.7 могла выдавать greedy output без видимой причины — баг,
// который невозможно диагностировать post-mortem.
func sampleFromLogits(model *bridge.ModelHandle, logits []float32, temperature float32, seed uint32) (result int32) {
	if len(logits) == 0 {
		return 0
	}
	// Используем C-bridge (там proper log-sum-exp + std::mt19937).
	tok, err := model.SampleToken(logits, temperature, seed)
	if err != nil {
		// Fallback на greedy argmax (Go-side, без C-вызова).
		// Round 16 fix: логируем (но не на каждом тике — иначе заспамит при
		// массовом OOM). Используем counter-based throttle: логируем только
		// каждую 1000-ную ошибку, и summary каждые 10 сек. Простая эвристика —
		// логировать первую ошибку и потом каждую 1000-ную.
		fbCount := sampleFallbackCounter.Add(1)
		if fbCount == 1 || fbCount%1000 == 0 {
			logger.Get().Warnw("sampleFromLogits: C-bridge SampleToken failed, falling back to greedy argmax",
				"error", err,
				"logits_len", len(logits),
				"temperature", temperature,
				"fallback_count_total", fbCount)
		}
		return argmaxToken(logits)
	}
	sampleOKCounter.Add(1)
	return tok
}

// sampleFallbackCounter / sampleOKCounter — process-global мониторинг fallback'ов
// sampleFromLogits. Round 16 code-review fix. Можно экспортировать через /metrics
// или /status endpoint для production observability.
var (
	sampleFallbackCounter atomic.Int64
	sampleOKCounter       atomic.Int64
)

// SampleStats — snapshot для /metrics endpoint.
type SampleStats struct {
	OKCount       int64 `json:"sample_ok_count"`
	FallbackCount int64 `json:"sample_fallback_count"`
	TickDropCount int64 `json:"tick_drop_count"` // HoL: tokens dropped because consumer slow
}

// GetSampleStats возвращает текущее количество OK/fallback sampling calls
// + tick drop counter для HoL observability.
func GetSampleStats() SampleStats {
	return SampleStats{
		OKCount:       sampleOKCounter.Load(),
		FallbackCount: sampleFallbackCounter.Load(),
		TickDropCount: tickDropCounter.Load(),
	}
}

// tickDropCounter — Round 16 code-review fix: счётчик token drops при
// head-of-line blocking. Если растёт в production — consumer (batchedInferStream)
// медленнее scheduler tick rate. Увеличить TokenCh buffer (Round 16 уже
// 8→128) или оптимизировать consumer.
var tickDropCounter atomic.Int64

// argmaxToken — greedy sampling. Возвращает индекс argmax'а во float массиве.
// Round 15.2: теперь это fallback для sampleFromLogits (если C-вызов упал).
// Для primary path используется sampleFromLogits с temperature.
func argmaxToken(logits []float32) int32 {
	if len(logits) == 0 {
		return 0
	}
	bestIdx := 0
	bestVal := float32(math.Inf(-1))
	for i, v := range logits {
		if v > bestVal {
			bestVal = v
			bestIdx = i
		}
	}
	return int32(bestIdx)
}

// isEOGTokenModel — Round 15.2 (2026-07-30): vocab-aware EOG detection
// через C-bridge llama_vocab_is_eog. Корректно для всех моделей (Qwen3,
// Llama, gemma-4, mistral, и т.п.) — не зависит от magic token IDs.
//
// При ошибке C-вызова (например model=nil в unit-тестах) fallback на
// heuristic isEOGToken.
func isEOGTokenModel(model *bridge.ModelHandle, t int32) bool {
	if model == nil {
		return isEOGToken(t)
	}
	isEOG, err := model.IsEOG(t)
	if err != nil {
		return isEOGToken(t)
	}
	return isEOG
}

// isEOGToken — простой fallback для unit-тестов и случаев когда model=nil.
// Token 1 (обычно <eos>) и 2 (<bos> для некоторых моделей) считаются EOG.
// В production используйте isEOGTokenModel (Round 15.2+).
func isEOGToken(t int32) bool {
	return t == 1 || t == 2
}
