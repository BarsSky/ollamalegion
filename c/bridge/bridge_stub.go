// Package bridge — заглушка для CGo bridge
//
// Собирается с тегом llama_stub, когда реальный llama.cpp не доступен.
// Возвращает "заглушечные" значения для всех операций.
//
// Build tag: llama_stub
//
// Использование:
//   go build -tags llama_stub -o cppworker ./cmd/cppworker

//go:build llama_stub
// +build llama_stub

package bridge

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"ollama-loadbalancer/pkg/tokencount"
)

// ModelHandle — заглушка
type ModelHandle struct {
	path string
}

// GPUDevice — информация о GPU (заглушка: CPU только)
type GPUDevice struct {
	Index           int
	VRAMTotalMB     uint64
	VRAMFreeMB      uint64
	Name            string
	ComputeCapMajor int
	ComputeCapMinor int
	// VRAMFreeSource — R83 (2026-09-29): в stub VRAM не измеряется (2 = неизвестно).
	// Поле обязано существовать, чтобы код, читающий его, собирался и под llama_stub.
	VRAMFreeSource int
}

// DeviceInfo — stub-двойник реального типа (см. bridge.go): список устройств
// раскладки нужен планировщику, чтобы код собирался и без llama.cpp.
type DeviceInfo struct {
	Name        string
	Type        int
	IsRemote    bool
	MemoryFree  uint64
	MemoryTotal uint64
}

// CollectDevices — stub: устройств раскладки нет, планировщик считает по
// локальным GPU (поведение как до S1).
func CollectDevices(cfg ModelConfig) []DeviceInfo {
	return nil
}

// RPCEndpointForDeviceR901 — stub: C-мост отсутствует, адресов узлов нет.
func RPCEndpointForDeviceR901(device string) string {
	return ""
}

// LocalGPUDeviceNamesR901 — stub: локальные GPU не перечисляются.
func LocalGPUDeviceNamesR901() []string {
	return nil
}

// GenerationParams — параметры генерации
type GenerationParams struct {
	NPredict         int
	NKeep            int
	NBatch           int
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
	Seed             int
	Antiprompts      []string // стоп-последовательности (в stub-режиме игнорируются)
	StopSequences    []string // алиас Ollama для stop-последовательностей
	// NCtxOverride — per-request переопределение n_ctx (см. real bridge.go).
	// В stub-режиме не используется, но должен присутствовать для совместимости
	// типов между bridge.go (build tag !llama_stub) и bridge_stub.go (build tag llama_stub).
	NCtxOverride int
	// R1101: логический предел слота плана; в stub не применяется.
	SlotCap int `json:"-"`
	// ClampedNPredict — true, если clampNPredictToFitContext уменьшил NPredict.
	// В stub-режиме не используется, но должен присутствовать для совместимости типов.
	ClampedNPredict bool `json:"-"`
	// ClampedNPredictOriginal — исходное значение NPredict до клампинга.
	// В stub-режиме не используется, но должен присутствовать для совместимости типов.
	ClampedNPredictOriginal int `json:"-"`
	// Round 13 (2026-07-28): sequence id for multi-slot batched inference.
	// 0 = single-slot legacy. > 0 = use slot seq_id. В stub-режиме не
	// используется, но должен присутствовать для совместимости типов
	// между bridge.go (build tag !llama_stub) и bridge_stub.go (build tag llama_stub).
	SeqId int
	// R1101: явный выбор класса слота (см. real bridge.go). В stub-режиме не
	// используется, но поле обязано совпадать по типу.
	SlotClass string `json:"-"`
	// R784 (2026-11-27): бюджет размышлений (см. c/bridge/reasoning_budget.h).
	// В stub-режиме поля не используются, но обязаны быть: типы GenerationParams
	// и InferenceResult должны совпадать у реальной и stub-сборки, иначе
	// cppworker не соберётся ни под одним тегом.
	ReasoningBudget       int
	ReasoningStartsInside bool
	ReasoningStartText    string
	ReasoningEndText      string
	ReasoningForceText    string
	// Grammar — R862: GBNF-грамматика структурированного вывода. В stub-режиме
	// не применяется, но поле обязано быть: типы реальной и stub-сборки должны
	// совпадать, иначе cppworker не соберётся ни под одним тегом.
	Grammar string
	// LogitBias — R862: смещения логитов по токенам (OpenAI logit_bias).
	// В stub-режиме не применяются, но тип обязан совпадать с реальной сборкой.
	LogitBias []LogitBias
}

// LogitBias — пара «токен → смещение логита» (R862), общая для реальной и
// stub-сборки bridge.
type LogitBias struct {
	Token int32
	Bias  float32
}

// DefaultGenerationParams возвращает параметры по умолчанию
func DefaultGenerationParams() GenerationParams {
	return GenerationParams{
		NPredict: 4096, // R64 (2026-09-15): bumped 2048 → 4096 — см. c/bridge/bridge.go
		NKeep:    0,
		// Round 32 (2026-08-09): n_batch default 512 → 64. См. c/bridge/bridge.go.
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

// ModelConfig — конфигурация загрузки модели (заглушка)
type ModelConfig struct {
	ModelPath         string
	NContext          int
	NBatch            int
	NThreads          int
	NThreadsBatch     int
	NGPULayers        int
	MainGPU           int
	FlashAttn         bool
	FlashAttnType     int
	NUMA              bool
	TensorSplit       []float32
	UseMmap           bool
	UseMlock          bool
	RopeFreqBase      float32
	RopeFreqScale     float32
	RopeScalingType   string
	RopeScalingFactor float32
	YarnExtFactor     float32
	YarnAttnFactor    float32
	YarnBetaFast      float32
	YarnBetaSlow      float32
	NoKVOffload       bool
	KVCacheType       string
	// Session 16 (2026-06-27): число параллельных sequences (n_parallel в llama.cpp).
	// В stub-режиме не используется, но должен присутствовать для совместимости
	// типов между bridge.go (build tag !llama_stub) и bridge_stub.go (build tag llama_stub).
	NParallel int
	// R861: advanced context/model knobs (stub keeps the same shape).
	NUbatch          int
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
	RMSNormEps       float32
	NoMemoryMap      bool
	RPCBackend       string
	// RPCServers — R105 (S1 плана 2026-10-07): адреса rpc-server'ов.
	// В stub-режиме не используются, но обязаны присутствовать для совместимости
	// типов между bridge.go (!llama_stub) и bridge_stub.go (llama_stub).
	RPCServers []string
	// SplitMode — S1 (2026-10-13): режим раскладки слоёв между устройствами.
	// -1 = дефолт llama.cpp (LAYER), 0 = NONE, 1 = LAYER, 2 = ROW, 3 = TENSOR.
	// В stub-режиме не используется, но обязан присутствовать для совместимости
	// типов: без него cppbackend не собирается под llama_stub.
	SplitMode int
	// R83 §3.2/§3.4 (2026-09-26): параметры KV-кэша от планировщика.
	// В stub-режиме не используются, но обязаны присутствовать для совместимости
	// типов между bridge.go (!llama_stub) и bridge_stub.go (llama_stub).
	KVLayers  int
	KVHeadDim int
	// R1115 A+: MoE cache (bytes/VRAM) and CPU share (stub keeps shape).
	MoECacheSize     uint64
	MoECacheCPUShare float32
	// R1142: MTP draft context plumbing (stub keeps shape).
	LoadMTP     bool
	MTPMaxDraft int
	MTPParallel bool
	// Round 7: override-tensors (parallel slices; ignored in stub).
	OverrideTensors     []string
	OverrideTensorBufts []string
}

// DefaultModelConfig возвращает конфигурацию по умолчанию
func DefaultModelConfig(path string) ModelConfig {
	return ModelConfig{
		ModelPath:  path,
		NContext:   4096,
		NBatch:     512,
		NThreads:   0,
		NGPULayers: -1,
		MainGPU:    0,
		FlashAttn:  true,
		UseMmap:    true,
	}
}

// InferenceResult — результат инференса
type InferenceResult struct {
	Output   string
	Status   int
	ErrorMsg string
	// R784: диагностика бюджета размышлений (см. real bridge.go). В stub-режиме
	// всегда нули: генерации нет.
	ReasoningTokens int
	ReasoningForced bool
}

// ModelMetadata — метаданные модели
type ModelMetadata struct {
	Description    string
	Architecture   string
	ContextLength  int
	NLayers        int
	NHeads         int
	NKvHeads       int // NEW: GQA kv heads (added 2026-07-06)
	HeadDimK       int // R705: реальная ширина головы K (см. bridge.go)
	HeadDimV       int // R705: реальная ширина головы V (см. bridge.go)
	NEmbd          int
	NVocab         int
	SizeTotalBytes uint64
	// HeadDimSource — R705: в stub-сборке реальной модели нет, поэтому мост не
	// сообщает источник (""); потребитель трактует это как computed, а не как факт.
	HeadDimSource string
}

// MTPStats — R1154: stub-совместимый тип (реального helper'а нет).
type MTPStats struct {
	Active    bool   `json:"active"`
	Requests  uint64 `json:"requests"`
	Drafted   uint64 `json:"drafted"`
	Accepted  uint64 `json:"accepted"`
	Generated uint64 `json:"generated"`
}

// R705: те же значения источника, что в реальном мосту (bridge.go) — нужны,
// чтобы код, собранный с -tags llama_stub, компилировался и не расходился.
const (
	HeadDimSourceGGUF     = "gguf"
	HeadDimSourceComputed = "computed"
)

// StreamCallback — функция обратного вызова для стриминга
type StreamCallback func(token string) bool

// ChatMessage — stub-совместимая структура.
//
// R246: поля tool-истории обязаны существовать и здесь, иначе cppworker не
// соберётся с -tags llama_stub (а тесты гоняются именно так).
type ChatMessage struct {
	Role       string
	Content    string
	ToolCallID string
	ToolCalls  []ChatToolCall
}

// ChatToolCall — stub-совместимая структура вызова инструмента.
type ChatToolCall struct {
	ID        string
	Name      string
	Arguments string
}

// ErrNoChatTemplate — в stub режиме template недоступен
var ErrNoChatTemplate = fmt.Errorf("chat template not available in stub mode")

// ============================================================
// Структурированный error-info API (заглушка)
// ============================================================
// Эти определения должны присутствовать в обоих файлах (bridge.go и
// bridge_stub.go), чтобы balancer и cppworker собирались с любым build tag.

// ErrCode — коды структурированных ошибок (см. bridge.go). В stub-режиме
// C-bridge недоступен, но коды должны существовать для совместимости.
const (
	ErrCodeOK                    = 0
	ErrCodeGeneric               = 1
	ErrCodeNCtxNeedsReload       = 2
	ErrCodePromptTooLong         = 3
	ErrCodeGPUOOM                = 4
	ErrCodeBadRequest            = 5
	ErrCodeInsufficientResources = 6
	// ErrCodeAborted (-100) — Round 31 #6: stub не возвращает abort
	// (нет реального C-bridge), но код должен существовать для совместимости
	// с bridge.go.
	ErrCodeAborted = -100
)

// ErrAborted — stub-sentinel для errors.Is() consistency с bridge.go.
var ErrAborted = fmt.Errorf("bridge: inference aborted by user (BRIDGE_ERR_ABORTED) [stub]")

// R248/B3: stub не умеет изображения — те же константа и sentinel, что в
// bridge.go, чтобы вызывающий код компилировался в обоих режимах.
const ErrCodeVisionUnsupported = 7

var ErrVisionUnsupported = fmt.Errorf("bridge: model cannot process images (BRIDGE_ERR_VISION_UNSUPPORTED) [stub]")

// ErrNCtxNeedsReload — stub-sentinel. В stub-режиме не выбрасывается,

// BridgeErrorInfo — заглушка. В stub-режиме всегда возвращается OK.
type BridgeErrorInfo struct {
	Code         int
	CurrentNCtx  int
	RequiredNCtx int
	ActualTokens int
	NPredict     int
	NCtxOverride int
	MaxVRAMNCtx  int
	// R593: справочный потолок с резервом VRAM и размер резерва (заглушка моста;
	// в stub-сборке VRAM не измеряется, поэтому поля остаются нулевыми).
	MaxVRAMNCtxReserved  int
	MaxVRAMNCtxReserveMB int
	Message              string
}

// GetLastErrorInfo — stub-реализация. Всегда возвращает OK (stub не падает).
func GetLastErrorInfo() *BridgeErrorInfo {
	return &BridgeErrorInfo{Code: ErrCodeOK}
}

// ErrNCtxNeedsReload — stub-sentinel. В stub-режиме не выбрасывается,
// но должен существовать для совместимости типов.
var ErrNCtxNeedsReload = fmt.Errorf("n_ctx exceeds loaded model; auto-reload may be possible (stub)")

// ErrPromptTooLong — stub-sentinel.
var ErrPromptTooLong = fmt.Errorf("prompt + n_predict exceeds n_ctx (stub)")

// ApplyChatTemplate — stub-реализация
func (m *ModelHandle) ApplyChatTemplate(system string, messages []ChatMessage, addAss bool) (string, error) {
	return "", ErrNoChatTemplate
}

// GetChatTemplate — stub-реализация
func (m *ModelHandle) GetChatTemplate() (string, error) {
	return "", ErrNoChatTemplate
}

// GetSpecialTokens — stub-реализация (R1126): словаря нет.
func (m *ModelHandle) GetSpecialTokens() ([]string, error) {
	return nil, nil
}

// ApplyChatTemplateWithThinking — Round 14a (2026-07-28): stub-реализация.
// В stub-режиме нет реального llama.cpp, поэтому всегда возвращает
// ErrNoChatTemplate. Совпадает с поведением GetChatTemplate.
func (m *ModelHandle) ApplyChatTemplateWithThinking(
	messages []ChatMessage,
	enableThinking bool,
	addGenerationPrompt bool,
) (string, bool, error) {
	return "", false, ErrNoChatTemplate
}

// ApplyChatTemplateWithTools — R434 (2026-11-05): stub-реализация.
//
// В stub-режиме llama.cpp нет, поэтому шаблон не рендерится вовсе; toolsRendered
// = false и вызывающий включит текстовую преамбулу — поведение то же, что было
// до R434 (см. cmd/cppworker/buildChatPromptWithOptions).
func (m *ModelHandle) ApplyChatTemplateWithTools(
	messages []ChatMessage,
	toolsJSON string,
	enableThinking bool,
	addGenerationPrompt bool,
) (string, bool, bool, int, error) {
	return "", false, false, 0, ErrNoChatTemplate
}

// ============================================================
// Bridge initialization (stub)
// ============================================================

var initDone bool

// installLogCapture — stub-аналог R118.16. В stub-режиме llama.cpp нет, логов
// нет, перехватывать нечего: точную раскладку получить невозможно, и
// DeviceLayers() останется пустым (вызывающий обязан трактовать это как
// «неизвестно», а не как «слоёв нет»).
func installLogCapture() {}

// Init инициализирует bridge (заглушка)
func Init() error {
	initDone = true
	return nil
}

// Version возвращает версию bridge (stub)
func Version() string {
	return fmt.Sprintf("llama_stub_go%s_%s", runtime.Version()[2:], runtime.GOARCH)
}

// GetGPUCount возвращает количество GPU (stub: 0 — CPU only)
func GetGPUCount() int {
	return 0
}

// GetGPUInfo возвращает информацию о GPU (stub: всегда ошибка)
func GetGPUInfo(index int) (*GPUDevice, error) {
	return nil, fmt.Errorf("GPU not available in stub mode (llama_stub)")
}

// GetContextSizes — R83-fix (2026-09-30): stub-аналог реальной функции.
// В stub-режиме контекста нет; ошибка означает «неизвестно», и вызывающий
// обязан оставить запрошенные значения как есть.
func GetContextSizes(m *ModelHandle) (int, int, error) {
	return 0, 0, fmt.Errorf("context sizes not available in stub mode (llama_stub)")
}

// PrefixReuseStatus — R839 (2026-12-03): stub-аналог. В stub-режиме реального
// префикс-кэша нет, наблюдений тоже — «неизвестно» (false, false), и воркер
// не включает сжатие истории по auto-режиму.
func PrefixReuseStatus(m *ModelHandle) (bool, bool) {
	return false, false
}

// PrefixStateCounters — R860: stub-аналог счётчиков полного снимка состояния.
// В stub-режиме C-моста нет, поэтому все значения нулевые.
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

func PrefixStateStats() PrefixStateCounters {
	return PrefixStateCounters{}
}

// GetLastGPULayers — R83 §3.2 (2026-09-26): stub-аналог реальной bridge.go
// функции. В stub-режиме реального offload нет, поэтому всегда -1
// («неизвестно») — cppworker не должен логировать расхождение плана.
func GetLastGPULayers() int {
	return -1
}

// ============================================================
// Model management (stub)
// ============================================================

// LoadModel загружает модель (stub: всегда успех с заглушкой)
func LoadModel(cfg ModelConfig) (*ModelHandle, error) {
	return &ModelHandle{path: cfg.ModelPath}, nil
}

// LoadModelWithEarlyHandle — R60.57 follow-up (2026-09-13): stub-аналог
// реальной bridge.go функции. В stub-режиме нет реального C-bridge и
// нет блокирующей загрузки, но семантика API идентична для совместимости
// с cppworker's LoadModelWithOpts watcher pattern.
//
// Поведение:
//   - earlyHandle != nil: earlyHandle.path = cfg.ModelPath сразу (имитация
//     «early expose»). earlyHandle.ptr остаётся nil — в stub нет C-уровневого
//     handle для записи. Watcher в cppworker's stub-режиме увидит nil ptr
//     и skip'нет RequestLoadAbort (как и раньше).
//   - earlyHandle == nil: возвращает ошибку (идентично bridge.go).
//
// В stub-build tag нет реальной отмены load (он мгновенный), поэтому
// early handle фактически no-op. Но API-контракт и сигнатура должны
// совпадать с bridge.go для type-safety при сборке cppworker с обоими
// build tags.
func LoadModelWithEarlyHandle(cfg ModelConfig, earlyHandle *ModelHandle) (*ModelHandle, error) {
	if earlyHandle == nil {
		return nil, fmt.Errorf("LoadModelWithEarlyHandle: earlyHandle is nil")
	}
	// Stub: «expose early» = earlyHandle.path. ptr остаётся nil —
	// в stub нет C-уровневого handle.
	earlyHandle.path = cfg.ModelPath

	// R60.57 follow-up: если тест задал stubLoadDelay через SetStubLoadDelay —
	// имитируем долгий load. Это позволяет тестам watcher pattern запустить
	// Load в goroutine, cancel ctx в середине load, и проверить, что
	// RequestLoadAbort был вызван ДО возврата Load.
	//
	// Mirror существующего паттерна stubInferDelay (Round 8 BUGFIX tests).
	if d := getStubLoadDelay(); d > 0 {
		time.Sleep(d)
	}

	return &ModelHandle{path: cfg.ModelPath}, nil
}

// FreeModel выгружает модель (stub: no-op)
func (m *ModelHandle) FreeModel() {
	// no-op
}

// BridgeMode — Round 39 (2026-08-18): embeddings mode для cparams.embeddings
// toggle. В stub-режиме нет реальной llama.cpp, поэтому SetEmbeddingsMode — no-op.
//
// В реальном bridge.go этот тип используется в ModelHandle.SetEmbeddingsMode().
// Здесь определён заново, чтобы stub-build компилировался.
type BridgeMode int

const (
	ModeChat      BridgeMode = 0
	ModeEmbedding BridgeMode = 1
)

// SetEmbeddingsMode — Round 39: stub-реализация. В llama_stub-build нет
// реального llama.cpp контекста, поэтому просто возвращаем nil. Сигнатура
// совпадает с реальной bridge.go реализацией, чтобы callers не менялись.
func (m *ModelHandle) SetEmbeddingsMode(mode BridgeMode) error {
	_ = mode
	return nil
}

// LoadMMProj — R248/B2: в stub-сборке (llama_stub) реального llama.cpp нет,
// поэтому mmproj загрузить нельзя: возвращаем явную ошибку, чтобы cppworker
// не публиковал capability.vision без проектора.
func (m *ModelHandle) LoadMMProj(path string) error {
	if path == "" {
		return fmt.Errorf("LoadMMProj: empty projector path")
	}
	return fmt.Errorf("LoadMMProj: llama_stub build has no mtmd support")
}

// MMProjLoaded — R248/B2: в stub-сборке проектора нет никогда.
func (m *ModelHandle) MMProjLoaded() bool {
	return false
}

// MMProjMarker — R248/B3: в stub-сборке медиа-маркера нет.
func (m *ModelHandle) MMProjMarker() string {
	return ""
}

// InferWithImages — R248/B3: stub-сборка не умеет изображения (нет ни mtmd,
// ни проектора). Возвращаем ErrVisionUnsupported, чтобы вызывающий код
// отвечал 415, а не падал на nil-указателе.
func (m *ModelHandle) InferWithImages(prompt string, images [][]byte, params GenerationParams) (*InferenceResult, error) {
	if len(images) == 0 {
		return m.Infer(prompt, params)
	}
	return nil, fmt.Errorf("InferWithImages: llama_stub build has no mtmd support: %w", ErrVisionUnsupported)
}

// ============================================================
// Round 31 #6 (2026-08-09): Abort API — stub-реализации
// ============================================================
//
// В stub-режиме нет реального C-bridge, поэтому abort — no-op.
// Сигнатуры и sentinel-семантика идентичны bridge.go для совместимости
// с cppworker кодом, который собирается с обоими build tag.

// RequestAbort — stub: no-op (нет реального C-bridge для пометки).
// Не возвращает ошибку — handlerы в stub-режиме работают без abort API.
func RequestAbort(model *ModelHandle) error {
	return nil
}

// RequestAbortAll — stub: no-op.
func RequestAbortAll() error {
	return nil
}

// IsAborted — stub: всегда false (нет abort API в stub-режиме).
func IsAborted(model *ModelHandle) bool {
	return false
}

// ============================================================
// R60.57 (2026-09-13): Load-cancel API — stub-реализации
// ============================================================
//
// В stub-режиме нет реального C-bridge и настоящего load, поэтому
// RequestLoadAbort / RequestLoadAbortAll / IsLoadAborted — no-op.
// Сигнатуры и sentinel-семантика идентичны bridge.go для совместимости
// с cppworker кодом, который собирается с обоими build tag.

// RequestLoadAbort — stub: no-op для реальной C-bridge, но Record'ит
// вызовы для тестов. Возвращает nil всегда (нет реального C-bridge для
// пометки).
//
// R60.57 follow-up: counter (RecordStubLoadAbort) позволяет тестам
// watcher pattern проверить, что watcher действительно вызвал abort
// (не только log'нул). В stub-режиме abort сам по себе no-op, но факт
// вызова RequestLoadAbort — это verification что wiring корректный.
func RequestLoadAbort(model *ModelHandle) error {
	RecordStubLoadAbort()
	return nil
}

// RequestLoadAbortAll — stub: no-op.
func RequestLoadAbortAll() error {
	return nil
}

// IsLoadAborted — stub: всегда false (нет abort API в stub-режиме).
func IsLoadAborted(model *ModelHandle) bool {
	return false
}

// GetLoadProgress — stub: -1 (в stub-режиме загрузки весов нет, поэтому
// прогресса нет; потребитель обязан отличать «неизвестно» от «0%»).
func GetLoadProgress(model *ModelHandle) int {
	return -1
}

// LoadProgressByPath — stub: -1 (прогресса нет).
func LoadProgressByPath(path string) int {
	return -1
}

// ClearLoadProgress — stub: реестра нет, вызов безвреден.
func ClearLoadProgress(path string) {}

// ============================================================
// Inference (stub)
// ============================================================

// Infer выполняет синхронный инференс (stub)
func (m *ModelHandle) Infer(prompt string, params GenerationParams) (*InferenceResult, error) {
	// Round 8 regression (2026-10-02): наблюдаем ФАКТ перекрытия вызовов Infer —
	// см. StubInferMaxOverlap. Инкремент на входе / декремент на выходе дают
	// точную эквивалентность «maxInFlight >= 2 ⟺ два Infer пересекались во
	// времени», то есть тесту сериализации не нужны ни time.Sleep-окна, ни
	// опрос снимков ModelInfo (который всегда ≤1: он пишется под тем же
	// мьютексом, который тест и проверяет).
	cur := stubInferInFlight.Add(1)
	stubSyncInferCalls.Add(1)
	for {
		old := stubInferMaxInFlight.Load()
		if cur <= old || stubInferMaxInFlight.CompareAndSwap(old, cur) {
			break
		}
	}
	defer stubInferInFlight.Add(-1)

	// Round 8 (2026-07-28): если тест задал stubInferDelay через SetStubInferDelay —
	// имитируем долгий inference (нужно для теста concurrent serialization в
	// internal/cppbackend/backend_test.go). В обычной работе delay=0.
	if d := getStubInferDelay(); d > 0 {
		time.Sleep(d)
	}
	output := fmt.Sprintf("[llama_stub] Echo: %s\n\n(Stub mode — no real llama.cpp)\n\nGenerated with %d max tokens, temperature %.2f",
		prompt[:min(len(prompt), 100)],
		params.NPredict,
		params.Temperature)

	return &InferenceResult{
		Output:   output,
		Status:   0,
		ErrorMsg: "",
	}, nil
}

// ============================================================
// Наблюдение параллелизма Infer (Round 8 regression, детерминированно)
// ============================================================

// stubInferInFlight — сколько вызовов Infer находится ВНУТРИ прямо сейчас;
// stubInferMaxInFlight — максимум одновременных вызовов с последнего сброса;
// stubSyncInferCalls — сколько СИНХРОННЫХ вызовов Infer было с последнего
// сброса (не путать с stubInferCalls: тот считает проходы InferStream).
//
// Зачем (R-Image follow-up, 2026-10-02): тест сериализации
// (internal/cppbackend: TestGenerate_ConcurrentSameModel_Serialized) раньше
// выводил факт сериализации косвенно — читал info.ActiveQueries ПОСЛЕ того, как
// Generate вернулся, да ещё и под тем же inst.mu, который сам проверял. Такой
// снимок всегда ≤1 и не может ни поймать регрессию, ни надёжно её исключить.
// Прямой счётчик перекрытия убирает и тайминговые допущения, и сам обходной
// путь: maxOverlap >= 2 ⟺ перекрытие было.
var (
	stubInferInFlight    atomic.Int32
	stubInferMaxInFlight atomic.Int32
	stubSyncInferCalls   atomic.Int64
)

// StubInferMaxOverlap — максимум одновременных вызовов Infer с последнего сброса.
func StubInferMaxOverlap() int32 { return stubInferMaxInFlight.Load() }

// StubSyncInferCalls — сколько раз синхронный Infer вызывался с последнего сброса.
func StubSyncInferCalls() int64 { return stubSyncInferCalls.Load() }

// ResetStubInferOverlap — обнулить наблюдаемые счётчики (вызывать перед
// прогоном теста; текущее число «внутри» сохраняется, чтобы фон не считался).
func ResetStubInferOverlap() {
	stubInferMaxInFlight.Store(stubInferInFlight.Load())
	stubSyncInferCalls.Store(0)
}

// stubInferDelay — искусственная задержка в stub.Infer, нужна для теста
// concurrent serialization (Round 8 BUGFIX: Generate должен удерживать
// inst.mu на всём инференсе, иначе race в llama_decode).
//
// Доступ через SetStubInferDelay/getStubInferDelay (atomic.Int64 наносекунды).
// Используется ТОЛЬКО в тестах (build tag llama_stub).
var stubInferDelay atomic.Int64

// SetStubInferDelay — устанавливает задержку для stub.Infer.
// Возвращает предыдущее значение для восстановления через defer.
func SetStubInferDelay(d time.Duration) time.Duration {
	prev := stubInferDelay.Swap(int64(d))
	return time.Duration(prev)
}

// getStubInferDelay — текущее значение задержки (thread-safe).
//
// R83 (2026-09-27): ENV-хук CPPWORKER_STUB_INFER_DELAY_MS. Зачем: задержка
// раньше задавалась ТОЛЬКО из Go-тестов через SetStubInferDelay, поэтому на
// стенде из docker-контейнеров её выставить было нечем. Из-за этого стаб
// отвечает за десятки миллисекунд, параллельные запросы не перекрываются, и
// проверить распределение нагрузки между бэкендами по-настоящему нельзя:
// балансер выбирает «лучший по score», а при мгновенных ответах счётчик
// активных запросов не успевает вырасти и порог prewarm не включается.
//
// Значение читается один раз (первое обращение) — чтобы не звать os.Getenv на
// каждый токен; в тестах по-прежнему главнее SetStubInferDelay.
var stubInferDelayEnvOnce sync.Once

func getStubInferDelay() time.Duration {
	stubInferDelayEnvOnce.Do(func() {
		if stubInferDelay.Load() != 0 {
			return
		}
		raw := strings.TrimSpace(os.Getenv("CPPWORKER_STUB_INFER_DELAY_MS"))
		if raw == "" {
			return
		}
		ms, err := strconv.Atoi(raw)
		if err != nil || ms <= 0 {
			return
		}
		stubInferDelay.Store(int64(time.Duration(ms) * time.Millisecond))
	})
	return time.Duration(stubInferDelay.Load())
}

// stubEmptyOutput — флаг для тестов: если true, InferStream НЕ вызывает
// callback ни разу (имитирует «модель остановилась на antiprompt сразу
// или вернула 0 токенов из-за проблемы с chat template»). Используется
// в регрессионных тестах cmd/cppworker/empty_stream_response_test.go.
//
// Доступ к флагу только через SetStubEmptyOutput/GetStubEmptyOutput для
// thread-safety (atomic.Bool доступна с Go 1.19+).
var stubEmptyOutput atomic.Bool

// SetStubEmptyOutput — включает/выключает режим «пустой output» для
// stub bridge. Используется ТОЛЬКО в тестах (build tag llama_stub).
// Возвращает предыдущее значение, чтобы тесты могли восстановить его
// через defer.
func SetStubEmptyOutput(enabled bool) bool {
	return stubEmptyOutput.Swap(enabled)
}

// GetStubEmptyOutput — текущее значение флага stubEmptyOutput.
func GetStubEmptyOutput() bool {
	return stubEmptyOutput.Load()
}

// stubEmitTokens — slice токенов, которые должен эмитить stub InferStream.
// Если nil/empty — используется default stub tokens.
// Используется для имитации конкретных сценариев (например, "модель эмитит
// только <end_of_turn> и останавливается" для тестов cleanFinalContent-aware
// empty check).
//
// Доступ через SetStubEmitTokens (thread-safe через mutex).
var (
	stubEmitTokensMu sync.Mutex
	stubEmitTokens   []string
)

// SetStubEmitTokens — устанавливает токены для эмитации в stub InferStream.
// Если передать nil/empty — сбрасывает на default stub tokens.
// Используется ТОЛЬКО в тестах. Возвращает предыдущее значение.
//
// Пример: SetStubEmitTokens([]string{"<end_of_turn>"}) — имитирует,
// что модель единственным токеном сгенерировала antiprompt и остановилась.
func SetStubEmitTokens(tokens []string) []string {
	stubEmitTokensMu.Lock()
	defer stubEmitTokensMu.Unlock()
	prev := stubEmitTokens
	stubEmitTokens = tokens
	return prev
}

// getStubEmitTokens — thread-safe получение текущего набора токенов.
func getStubEmitTokens() []string {
	stubEmitTokensMu.Lock()
	defer stubEmitTokensMu.Unlock()
	if len(stubEmitTokens) == 0 {
		return nil
	}
	// Возвращаем копию, чтобы caller не мог мутировать оригинал.
	out := make([]string, len(stubEmitTokens))
	copy(out, stubEmitTokens)
	return out
}

// defaultStubTokens — стандартный набор токенов для stub (когда не задан SetStubEmitTokens).
var defaultStubTokens = []string{
	"\n[llama_stub] ",
	"Stub ",
	"mode ",
	"— ",
	"no ",
	"real ",
	"llama.cpp\n\n",
}

// ============================================================
// R60.57 follow-up (2026-09-13): Load test hooks
// ============================================================
//
// В stub-режиме LoadModelWithEarlyHandle возвращается мгновенно, но для
// тестирования watcher pattern (ctx.Done → RequestLoadAbort) нужна
// возможность симулировать "долгий load", чтобы тест мог:
//   1. Запустить Load в goroutine
//   2. Cancel ctx в середине load
//   3. Проверить, что watcher успел вызвать RequestLoadAbort до возврата Load
//
// stubLoadDelay / SetStubLoadDelay — искусственная задержка в
// stub.LoadModelWithEarlyHandle (аналогично stubInferDelay для Infer).
//
// stubLoadAbortCount / RecordStubLoadAbort / GetStubLoadAbortCount /
// ResetStubLoadAbortCount — counter вызовов stub.RequestLoadAbort, чтобы
// тесты могли assert "watcher действительно вызвал abort, а не только
// логировал".

// stubLoadDelay — задержка для stub.LoadModelWithEarlyHandle.
// Используется ТОЛЬКО в тестах (build tag llama_stub).
// Доступ через SetStubLoadDelay/getStubLoadDelay (atomic.Int64 наносекунды).
var stubLoadDelay atomic.Int64

// SetStubLoadDelay — устанавливает задержку для stub.LoadModelWithEarlyHandle.
// Возвращает предыдущее значение для восстановления через defer.
func SetStubLoadDelay(d time.Duration) time.Duration {
	prev := stubLoadDelay.Swap(int64(d))
	return time.Duration(prev)
}

// getStubLoadDelay — текущее значение задержки (thread-safe).
func getStubLoadDelay() time.Duration {
	return time.Duration(stubLoadDelay.Load())
}

// stubLoadAbortCount — counter вызовов stub.RequestLoadAbort.
// Используется ТОЛЬКО в тестах (build tag llama_stub).
// Доступ через RecordStubLoadAbort (write) / GetStubLoadAbortCount (read)
// / ResetStubLoadAbortCount (zero).
var stubLoadAbortCount atomic.Int64

// RecordStubLoadAbort — инкрементирует counter при вызове RequestLoadAbort.
// В тестах: проверять через GetStubLoadAbortCount после cancel.
func RecordStubLoadAbort() {
	stubLoadAbortCount.Add(1)
}

// GetStubLoadAbortCount — текущее значение counter (thread-safe).
func GetStubLoadAbortCount() int64 {
	return stubLoadAbortCount.Load()
}

// ResetStubLoadAbortCount — сбрасывает counter в 0. Используется в тестах
// для подготовки к новому test case (изолирует от предыдущих вызовов).
func ResetStubLoadAbortCount() {
	stubLoadAbortCount.Store(0)
}

// InferStream выполняет стриминг-инференс (stub)
//
// R63 (2026-09-15): возвращает (abortFlag, error). Stub не использует abortFlag
// (atomic.Int32 — всегда nil), но сигнатура должна совпадать с non-stub
// реализацией в bridge.go.
func (m *ModelHandle) InferStream(prompt string, params GenerationParams, callback StreamCallback) (unsafe.Pointer, error) {
	// Считаем вызовы: тестам повторной генерации (R83/v59) нужно доказать, что
	// handler действительно сделал ВТОРОЙ проход, а не просто сменил текст ошибки.
	stubInferCalls.Add(1)

	// Режим «пустой output» для тестов: callback не вызывается ни разу,
	// ошибка не возвращается — это имитирует случай, когда модель
	// успешно завершила генерацию (Status=0), но не выдала ни одного
	// токена (например, antiprompt сработал на первом же шаге).
	//
	// stubEmptyFirstCall — то же самое, но ТОЛЬКО для первого вызова: имитирует
	// живое поведение gemma-4, когда модель завершает ход первым же токеном EOG
	// (в логе cppworker это raw_len=0), а повторный проход даёт нормальный ответ.
	if stubEmptyOutput.Load() {
		return nil, nil
	}
	if stubEmptyFirstCall.Load() && stubInferCalls.Load() == 1 {
		return nil, nil
	}

	// Если тест задал специфичные токены через SetStubEmitTokens — эмитим их.
	// Иначе используем default stub tokens.
	tokens := getStubEmitTokens()
	if tokens == nil {
		tokens = defaultStubTokens
	}

	for _, tok := range tokens {
		if !callback(tok) {
			return nil, nil // cancelled
		}
	}
	return nil, nil
}

// stubInferCalls — счётчик вызовов stub-стриминга (для тестов повторной
// генерации). stubEmptyFirstCall — «первый проход пустой, дальше как обычно».
var (
	stubInferCalls     atomic.Int64
	stubEmptyFirstCall atomic.Bool
)

// ResetStubInferCalls обнуляет счётчик вызовов stub-стриминга.
func ResetStubInferCalls() { stubInferCalls.Store(0) }

// StubInferCalls возвращает число вызовов stub-стриминга с последнего сброса.
func StubInferCalls() int64 { return stubInferCalls.Load() }

// SetStubEmptyFirstCall включает режим «первый вызов без токенов» и возвращает
// предыдущее значение (для восстановления через defer).
func SetStubEmptyFirstCall(enabled bool) bool { return stubEmptyFirstCall.Swap(enabled) }

// NewInferAbortFlag — R83 (2026-09-29): в stub-режиме отмена не эмулируется,
// но сигнатура обязана совпадать с non-stub реализацией (bridge.go), иначе
// cmd/cppworker не соберётся под тегом llama_stub.
// InferAbortSupported — в stub-сборке отмены НЕТ (флаг всегда nil), см. R362/A6.
func InferAbortSupported() bool { return false }

func NewInferAbortFlag() unsafe.Pointer { return nil }

// ResetInferAbortFlag — R83 (2026-09-29): сброс делает Go (atomic.StoreInt32), а не
// C, поэтому реализация общая для stub и real. Здесь оставлен вызов того же
// примитива — важно, чтобы «залипший» флаг от предыдущей отмены не убивал
// следующую генерацию и в stub-режиме (иначе тесты на порядок не воспроизводятся).
func ResetInferAbortFlag(flag unsafe.Pointer) {
	if flag == nil {
		return
	}
	atomic.StoreInt32((*int32)(flag), 0)
}

// InferStreamWithAbort — stub-вариант стриминга с заранее созданным флагом.
// Семантика та же, что у InferStream: флаг в stub не используется.
func (m *ModelHandle) InferStreamWithAbort(prompt string, params GenerationParams, callback StreamCallback, flag unsafe.Pointer) (unsafe.Pointer, error) {
	return m.InferStream(prompt, params, callback)
}

// GetEmbeddings получает эмбеддинги (stub)
func (m *ModelHandle) GetEmbeddings(text string) ([]float32, error) {
	// Возвращаем пустой эмбеддинг размером 128
	return make([]float32, 128), nil
}

// CountTokens возвращает оценку числа токенов в stub-режиме.
//
// R66: использует pkg/tokencount вместо len([]rune)/4. Прежняя формула
// занижала счёт на любом измеренном словаре (латиница на 63-81%, кириллица
// до 304%) и возвращала 0 для текста короче 4 символов. См. doc-комментарий
// пакета tokencount с таблицей измерений.
func (m *ModelHandle) CountTokens(text string) int {
	return tokencount.Estimate(text)
}

// CountTokensExact — R467b: в stub-режиме точного токенизатора НЕТ, и это
// говорится прямо (exact=false), а не выдаётся за факт.
func (m *ModelHandle) CountTokensExact(text string) (int, bool) {
	return tokencount.Estimate(text), false
}

// Tokenize возвращает ошибку в stub-режиме (нет словаря).
// Round 15.1: в stub-режиме batched path не используется; сигнатура нужна
// для компиляции пакета.
func (m *ModelHandle) Tokenize(text string) ([]int32, error) {
	return nil, fmt.Errorf("Tokenize not available in llama_stub build")
}

// BatchedSequence — stub-представление CBridgeBatchedSeq (Round 15.1).
// В stub-режиме BatchedScheduler не используется, но тип нужен для компиляции.
type BatchedSequence struct {
	Tokens   []int32
	SeqID    int32
	StartPos int32
}

// BatchedDecode возвращает ошибку в stub-режиме (нет llama.cpp).
func (m *ModelHandle) BatchedDecode(sequences []BatchedSequence) ([][]float32, error) {
	return nil, fmt.Errorf("BatchedDecode not available in llama_stub build")
}

// R1169: stub-аналог all-logits варианта (нужен для компиляции cppbackend).
func (m *ModelHandle) BatchedDecodeAll(sequences []BatchedSequence) ([][]float32, error) {
	return nil, fmt.Errorf("BatchedDecodeAll not available in llama_stub build")
}

// R1177: stub-аналоги per-seq MTP API; helper'а в stub нет.
func (m *ModelHandle) MTPSeqBegin(seqID int, tokens []int32) error {
	return fmt.Errorf("MTPSeqBegin not available in llama_stub build")
}

func (m *ModelHandle) MTPSeqProcessBatch(seqIDs []int, tokens []int32, positions []int32) error {
	return fmt.Errorf("MTPSeqProcessBatch not available in llama_stub build")
}

func (m *ModelHandle) MTPSeqDraft(seqID int, pos0 int, idLast int32, nMax int, outCap int) ([]int32, error) {
	return nil, fmt.Errorf("MTPSeqDraft not available in llama_stub build")
}

func (m *ModelHandle) MTPSeqGenerated(nGenerated int) {}

func (m *ModelHandle) MTPSeqReset(seqID int) error {
	return fmt.Errorf("MTPSeqReset not available in llama_stub build")
}

func (m *ModelHandle) MTPSeqAccept(seqID int, nAccepted int) error {
	return fmt.Errorf("MTPSeqAccept not available in llama_stub build")
}

func (m *ModelHandle) MTPSeqCheckpointSave(seqID int, nTokens int64) error {
	return fmt.Errorf("MTPSeqCheckpointSave not available in llama_stub build")
}

func (m *ModelHandle) MTPSeqCheckpointRestoreTarget(seqID int) error {
	return fmt.Errorf("MTPSeqCheckpointRestoreTarget not available in llama_stub build")
}

func (m *ModelHandle) MTPSeqCheckpointRestoreDraft(seqID int) error {
	return fmt.Errorf("MTPSeqCheckpointRestoreDraft not available in llama_stub build")
}

// ClearSequence — no-op в stub-сборке; батчевый путь там не используется.
func (m *ModelHandle) ClearSequence(seqID int32) error {
	return nil
}

// SampleToken возвращает ошибку в stub-режиме (нет RNG/llama.cpp).
// Round 15.2: в stub-режиме BatchedScheduler не используется, но
// сигнатура нужна для компиляции пакета.
func (m *ModelHandle) SampleToken(logits []float32, temperature float32, seed uint32) (int32, error) {
	return 0, fmt.Errorf("SampleToken not available in llama_stub build")
}

// IsEOG возвращает false в stub-режиме (нет vocab). Round 15.2.
func (m *ModelHandle) IsEOG(token int32) (bool, error) {
	return false, fmt.Errorf("IsEOG not available in llama_stub build")
}

// TokenToPiece возвращает пустую строку в stub-режиме (нет словаря).
// Round 15.1: в stub-режиме batched infer path не используется
// (cppworker собирается с реальным llama.cpp через cgo), но сигнатура
// нужна чтобы пакет компилировался.
func (m *ModelHandle) TokenToPiece(token int32) string {
	return ""
}

// GetMTPStats — stub: helper'а нет.
func (m *ModelHandle) GetMTPStats() (MTPStats, error) {
	return MTPStats{}, nil
}

// GetMetadata возвращает метаданные модели (stub)
func (m *ModelHandle) GetMetadata() (*ModelMetadata, error) {
	return &ModelMetadata{
		Description:    "Stub model (llama_stub build tag)",
		Architecture:   "llama_stub",
		ContextLength:  4096,
		NLayers:        32,
		NHeads:         32,
		NEmbd:          4096,
		NVocab:         32000,
		SizeTotalBytes: 0, // неизвестно
	}, nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// R867: структурный разбор ответа в stub-сборке недоступен: реальный парсер
// живёт в libcommon.a (llama.cpp). Возвращаем явную ошибку, чтобы вызывающий
// код мог откатиться на прежний текстовый путь.
type ChatParseToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ChatParseChunk struct {
	Content          string              `json:"content"`
	ReasoningContent string              `json:"reasoning_content"`
	ContentDelta     string              `json:"content_delta"`
	ReasoningDelta   string              `json:"reasoning_content_delta"`
	ToolCalls        []ChatParseToolCall `json:"tool_calls"`
	ToolCallDelta    *ChatParseToolCall  `json:"tool_call_delta"`
	Done             bool                `json:"done"`
}

type ChatParseSession struct{}

func (m *ModelHandle) NewChatParseSession(
	toolsJSON string,
	messages []ChatMessage,
	enableThinking bool,
	addGenerationPrompt bool,
) (*ChatParseSession, int, error) {
	return nil, 0, fmt.Errorf("chat parse session is not available in llama_stub build")
}

func (s *ChatParseSession) Feed(chunk string, isFinal bool) (ChatParseChunk, error) {
	return ChatParseChunk{}, fmt.Errorf("chat parse session is not available in llama_stub build")
}

func (s *ChatParseSession) Info() (string, string, string, []string, bool, bool, bool, error) {
	return "", "", "", nil, false, false, false, fmt.Errorf("chat parse session is not available in llama_stub build")
}

func (s *ChatParseSession) Close() {}
