// inference.go ? Inference core, token counting, RAM fallback, and reload helpers.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"
	"unsafe"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/tokencount"
	"ollama-loadbalancer/pkg/types"
)

// ============================================================
// Token counting
// ============================================================

// minNPredictClamp — минимальный бюджет ответа (n_predict), ниже которого n_predict
// не опускается.
//
// R502 / аудит N-9: то же число, что у балансера
// (types.ContextBudgetMinAnswerTokensR502 = 512). Раньше здесь была своя
// константа 512, а балансер считал по 256 — для остатка 300…511 балансер решал
// «обслужить», а этот путь отвечал 413. Константа на уровне пакета, чтобы тест
// мог проверить, что оба конца берут ОДНО значение.
const minNPredictClamp = types.ContextBudgetMinAnswerTokensR502

func countTokens(modelName, text string) int {
	if text == "" {
		return 0
	}
	return backend.CountTokens(modelName, text)
}

// countModelTokensByLoadedInfo — если модель ещё не загружена, не пытаться
// загружать её ради подсчёта токенов; вернуть грубую оценку.
// Безопасен при backend == nil (например, в unit-тестах): возвращает грубую оценку
// по 4 символа на токен. Раньше здесь был nil pointer panic — см. репро в
// inference_internal_test.go (TestClampNPredictToFitContext_ToolsPromptOverflow).
func countModelTokensByLoadedInfo(modelName, text string) int {
	if text == "" {
		return 0
	}
	if backend == nil {
		// backend не инициализирован (unit-тест, нештатный запуск). Возвращаем
		// грубую оценку — лучше, чем паника.
		return tokencount.Estimate(text)
	}
	if _, err := backend.GetModel(modelName); err != nil {
		return tokencount.Estimate(text)
	}
	return backend.CountTokens(modelName, text)
}

// loadedModelNCtxFn — фактическое окно загруженной модели (0 = неизвестно).
//
// Переменная, а не прямой вызов: unit-тесты подменяют её, чтобы проверить
// решение clamp без поднятого llama.cpp (см. inference_internal_test.go, B3b).
var loadedModelNCtxFn = loadedModelNCtx

// perSeqWindowR504 — окно ОДНОГО слота из метаданных модели.
//
// R504 / аудит N-14. `ContextSize` (n_ctx) — СУММАРНОЕ окно модели: воркер делит
// его между параллельными слотами (`n_ctx_seq = PAD(n_ctx / n_parallel, 256)`).
// Использовать суммарное как окно ЗАПРОСА — значит обещать слоту вдвое больше,
// чем у него есть: при parallel=2 и n_ctx=16384 промпт на 12000 проходит проверку
// (12000 < 16384), а слот получает 8192 — и запрос падает уже ПОСЛЕ HTTP 200
// (клиент видит `finish_reason=error` и пустой ответ; ловит только классификация
// декода в C-bridge).
//
// Поэтому берём `ContextPerSeq` (R83: воркер сам публикует окно на слот), а если
// его нет (старая сборка) — делим сами. Деление с округлением ВНИЗ: реальное окно
// слота — PAD(per, 256), то есть не меньше частного, поэтому недосчёт на <256
// токенов безопаснее пересчёта.
func perSeqWindowR504(contextSize, contextPerSeq, parallel int) int {
	if contextPerSeq > 0 {
		return contextPerSeq
	}
	if contextSize <= 0 {
		return 0
	}
	if parallel > 1 {
		return contextSize / parallel
	}
	return contextSize
}

func loadedModelNCtx(modelName string) int {
	if backend == nil {
		return 0
	}
	info, err := backend.GetModel(modelName)
	if err != nil {
		return 0
	}
	return perSeqWindowR504(info.ContextSize, info.ContextPerSeq, info.Parallel)
}

// ============================================================
// Load options comparison
// ============================================================

// sameLoadOptions сравнивает параметры загруженной модели с запрошенными
// параметрами загрузки. Используется handleLoadModel для защиты от
// повторной загрузки модели с теми же параметрами.
func sameLoadOptions(info cppbackend.ModelInfo, opts cppbackend.LoadModelOpts) bool {
	return len(loadOptionDiffs(info, opts)) == 0
}

// loadOptionDiffs — какие именно параметры загрузки разошлись (R451).
//
// ЗАЧЕМ ОТДЕЛЬНАЯ ФУНКЦИЯ. Строка «reloading model because parameters changed»
// печатала только oldPath/newPath, а у перезагрузки того же файла они СОВПАДАЮТ:
// по логу нельзя было понять, почему модель выгружают и грузят заново. Живой
// разбор: 243 с посреди хода агента, причина — contextSize 32768 → 40134
// (клиент прислал max_tokens, балансер посчитал это требованием к окну). Искать
// это пришлось по параметрам запроса на загрузку и арифметике, а не по логу.
//
// sameLoadOptions теперь выражен через эту функцию: «нет разницы» и «нет причин
// в логе» не могут разойтись по определению.
func loadOptionDiffs(info cppbackend.ModelInfo, opts cppbackend.LoadModelOpts) []string {
	diffs := make([]string, 0, 8)
	add := func(name string, oldValue, newValue interface{}) {
		diffs = append(diffs, fmt.Sprintf("%s %v→%v", name, oldValue, newValue))
	}
	if !sameContextSizeR493(info.ContextSize, opts.ContextSize) {
		add("contextSize", info.ContextSize, opts.ContextSize)
	}
	if info.BatchSize != opts.BatchSize {
		add("batchSize", info.BatchSize, opts.BatchSize)
	}
	// R452: -1/-2 в запросе — это намерение («все слои» / «AUTO»), а у модели
	// хранится фактическое число. Прямое сравнение тянуло перезагрузку на ровном
	// месте; см. sameGPULayersR452.
	if !sameGPULayersR452(info, opts.GPULayers) {
		add("gpuLayers", info.GPULayers, opts.GPULayers)
	}
	if info.FlashAttnType != opts.FlashAttnType {
		add("flashAttnType", info.FlashAttnType, opts.FlashAttnType)
	}
	if info.NUMA != opts.NUMA {
		add("numa", info.NUMA, opts.NUMA)
	}
	if info.UseMmap != opts.UseMmap {
		add("useMmap", info.UseMmap, opts.UseMmap)
	}
	if len(info.TensorSplit) != len(opts.TensorSplit) {
		add("tensorSplit", info.TensorSplit, opts.TensorSplit)
	} else {
		for i := range info.TensorSplit {
			if info.TensorSplit[i] != opts.TensorSplit[i] {
				add("tensorSplit", info.TensorSplit, opts.TensorSplit)
				break
			}
		}
	}
	// Session 16 (2026-06-27): Parallel + KVCacheType.
	// Если профиль модели изменил parallel=2 → kv=q8_0, handleLoadModel/
	// handleReloadModel должны видеть разницу и перезагрузить модель с новыми
	// параметрами. До этой правки сравнение игнорировало parallel/kv, что
	// делало per-model profile частично нерабочим (можно было поменять parallel
	// в UI, но модель продолжала работать со старыми значениями).
	if info.Parallel != opts.Parallel {
		add("parallel", info.Parallel, opts.Parallel)
	}
	if info.KVCacheType != opts.KVCacheType {
		add("kvCacheType", info.KVCacheType, opts.KVCacheType)
	}
	// R862 (2026-12-07): расширенные параметры llama.cpp.
	//
	// Без этой строки «Применить профиль» с изменённым advanced видел «same
	// parameters» и возвращал already_loaded: настройка сохранялась в профиле, но
	// инстанс продолжал работать со старыми n_ubatch/load_mode/kv_unified.
	// Сравнение нормализованное (nil и {} — одно и то же «не задано»), иначе
	// заблокированный reload молча пропускал бы применение.
	if !sameAdvancedR862(info.Advanced, opts.Advanced) {
		add("advanced", describeAdvancedR862(info.Advanced), describeAdvancedR862(opts.Advanced))
	}
	// R1101: смена плана слотов (классы/окна) требует reload.
	if !reflect.DeepEqual(info.SlotPlan, opts.SlotPlan) {
		add("slotPlan", describeSlotPlanR1101(info.SlotPlan), describeSlotPlanR1101(opts.SlotPlan))
	}
	// R1115 A+: смена operator-only MoE/MTP должна вызывать reload, а не
	// «already_loaded». nil и пустой блок — одно и то же «не задано».
	if !sameOperatorLoadR1115(info.OperatorLoad, opts.OperatorLoad) {
		add("operatorLoad", describeOperatorLoadR1115(info.OperatorLoad), describeOperatorLoadR1115(opts.OperatorLoad))
	}
	return diffs
}

func sameOperatorLoadR1115(a, b *types.OperatorLoadOptions) bool {
	aEmpty := a == nil || a.IsZero()
	bEmpty := b == nil || b.IsZero()
	if aEmpty || bEmpty {
		return aEmpty == bEmpty
	}
	return reflect.DeepEqual(a, b)
}

func describeOperatorLoadR1115(op *types.OperatorLoadOptions) string {
	if op == nil || op.IsZero() {
		return "none"
	}
	if b, err := json.Marshal(op); err == nil {
		return string(b)
	}
	return "set"
}

// describeSlotPlanR1101 — короткое описание старого/нового плана для лога
// «reloading model because parameters changed».
func describeSlotPlanR1101(plan *types.SlotPlan) string {
	if plan == nil {
		return "none"
	}
	if raw, err := json.Marshal(plan); err == nil {
		return string(raw)
	}
	return "set"
}

// sameAdvancedR862 — равны ли расширенные параметры: nil и пустой объект
// означают одно и то же («дефолты llama.cpp»), остальное сравнивается по
// значению полей.
func sameAdvancedR862(a, b *types.LlamaAdvanced) bool {
	aEmpty := a == nil || a.IsZero()
	bEmpty := b == nil || b.IsZero()
	if aEmpty || bEmpty {
		return aEmpty == bEmpty
	}
	return reflect.DeepEqual(a, b)
}

// describeAdvancedR862 — короткое человекочитаемое значение для лога
// «reloading model because parameters changed».
func describeAdvancedR862(a *types.LlamaAdvanced) string {
	if a == nil || a.IsZero() {
		return "none"
	}
	if b, err := json.Marshal(a); err == nil {
		return string(b)
	}
	return "set"
}

// sameGPULayersR452 — «сколько слоёв просят» против ФАКТИЧЕСКОГО числа слоёв у
// загруженной модели.
//
// ЗАЧЕМ. В запросе на загрузку gpuLayers означает НАМЕРЕНИЕ: -2 = AUTO (число
// считает memfit по свободной VRAM), -1 = все слои, 0 = только CPU, >0 = N
// слоёв. У загруженной модели хранится ФАКТ (например 36). Прямое сравнение
// «-1 != 36» объявляло изменение параметров при КАЖДОМ повторном load — живой
// лог после R451: changed: [contextSize 32768→2048, gpuLayers 36→-1], то есть
// слои «изменились» ровно на том значении, которое и означает «все слои».
// В живом случае с ростом окна это было незаметно, но любой повторный load с
// -1/-2 (балансер шлёт -2 по умолчанию) тянул бы unload+load без причины.
//
// AUTO (-2) считается совпадающим ВСЕГДА: систему уже спросили при загрузке, и
// записанный факт — её ответ. Пересчёт имел бы смысл при других VRAM/n_ctx, а
// это другие параметры и они сравниваются отдельно.
func sameGPULayersR452(info cppbackend.ModelInfo, requested int) bool {
	switch {
	case requested == -2:
		return true
	case requested == -1:
		// «Все слои»: факт равен числу слоёв модели (или больше — выходной слой
		// некоторые сборки считают отдельно).
		return info.NLayers > 0 && info.GPULayers >= info.NLayers
	case requested == 0:
		return info.GPULayers == 0
	default:
		return info.GPULayers == requested
	}
}

// ============================================================
// C-bridge error classification
// ============================================================

// isNCtxNeedsReload — true, если последняя ошибка C-bridge говорит
// "requested n_ctx exceeds model's effective n_ctx" (code 2).
func isNCtxNeedsReload() bool {
	info := bridge.GetLastErrorInfo()
	return info != nil && info.Code == bridge.ErrCodeNCtxNeedsReload
}

// isGpuOomOrNCtxNeedsReload — true, если последняя ошибка C-bridge
// требует перезагрузки модели с другими параметрами: либо n_ctx
// недостаточен (code 2), либо GPU OOM (code 4). В обоих случаях
// RAM fallback может помочь, снизив GPU-слои и/или увеличив n_ctx.
func isGpuOomOrNCtxNeedsReload() bool {
	info := bridge.GetLastErrorInfo()
	if info == nil {
		return false
	}
	return info.Code == bridge.ErrCodeNCtxNeedsReload || info.Code == bridge.ErrCodeGPUOOM
}

// reloadInProgress tracks models currently being reloaded by RAM fallback.
// The value is a chan struct{} that is closed when the reload (including any
// rollback) completes. Concurrent requests that encounter "model not loaded"
// during this window wait on this channel and retry instead of returning
// connection reset to the client.
var reloadInProgress sync.Map

// waitReloadInProgress — если для модели modelName сейчас выполняется
// RAM fallback reload (reloadInProgress flag установлен), ждёт его
// завершения. Возвращает true, если дождались; false если канал не найден.
func waitReloadInProgress(modelName string) bool {
	chRaw, ok := reloadInProgress.Load(modelName)
	if !ok {
		return false
	}
	ch, ok := chRaw.(chan struct{})
	if !ok {
		return false
	}
	// Ждём завершения перезагрузки (канал закроется в defer)
	<-ch
	return true
}

// ============================================================
// RAM fallback reload-loop protection
// ============================================================
//
// ???????? (??. docs/plans/archive/remaining-real-plan.md, OpenWebUI tools-flow bug):
// При работе с OpenWebUI tools (web search и т.п.) каждая итерация диалога
// добавляет tool definitions / tool calls / tool results в prompt. Если
// n_ctx модели слишком мал, на КАЖДОЙ итерации происходит n_ctx overflow
// → tryRamFallbackReload → unload + reload модели → это занимает 10-30 сек.
// OpenWebUI при этом не получает ответа, отменяет запрос, шлёт новый —
// и цикл повторяется. В худшем случае бесконечный reload-loop без шансов
// на успех (если n_ctx всё равно недостаточен для system prompt + tools).
//
// Решение: ограничить количество последовательных reload-попыток для
// каждой модели в скользящем окне cycleResetInterval. Если превышен лимит —
// возвращаем ошибку ErrReloadLoopLimit вместо reload. Caller получит
// HTTP 413 с понятным сообщением "model cannot fit prompt even after
// N reload attempts, increase n_ctx or reduce prompt/tool definitions".
//
// Счётчик сбрасывается после успешного инференса без n_ctx ошибки.

const (
	// ramFallbackMaxAttempts — максимум reload-попыток для одной модели
	// в скользящем окне cycleResetInterval.
	ramFallbackMaxAttempts = 3
	// ramFallbackCycleResetInterval — скользящее окно для подсчёта попыток.
	// После успешного инференса без n_ctx ошибки счётчик сбрасывается немедленно.
	ramFallbackCycleResetInterval = 60 * time.Second
)

// ramFallbackAttempts — per-model счётчик reload-попыток с временной меткой.
// Используем sync.Map для потокобезопасности без блокировок на горячем пути.
var ramFallbackAttempts sync.Map

// ramFallbackAttemptState хранит состояние счётчика для одной модели.
type ramFallbackAttemptState struct {
	mu               sync.Mutex
	count            int
	firstAttemptTime time.Time
	lastAttemptTime  time.Time
}

// getReloadAttempts возвращает (count, isCycleLimit) для модели.
// count — число reload-попыток в текущем окне.
// isCycleLimit — true, если превышен лимит (нужно decline reload).
// Автоматически сбрасывает счётчик, если окно истекло.
func getReloadAttempts(modelName string) (count int, isCycleLimit bool) {
	stateRaw, ok := ramFallbackAttempts.Load(modelName)
	if !ok {
		return 0, false
	}
	state, ok := stateRaw.(*ramFallbackAttemptState)
	if !ok {
		return 0, false
	}
	state.mu.Lock()
	defer state.mu.Unlock()

	// Если прошло больше cycleResetInterval с ПЕРВОЙ попытки в окне — сбрасываем.
	if !state.firstAttemptTime.IsZero() &&
		time.Since(state.firstAttemptTime) > ramFallbackCycleResetInterval {
		state.count = 0
		state.firstAttemptTime = time.Time{}
		state.lastAttemptTime = time.Time{}
	}
	if state.count >= ramFallbackMaxAttempts {
		return state.count, true
	}
	return state.count, false
}

// recordReloadAttempt увеличивает счётчик reload-попыток для модели.
// Вызывается в начале каждой tryRamFallbackReload, когда принято решение
// действительно делать reload (после прохождения isCycleLimit check).
func recordReloadAttempt(modelName string) {
	stateRaw, _ := ramFallbackAttempts.LoadOrStore(modelName, &ramFallbackAttemptState{})
	state := stateRaw.(*ramFallbackAttemptState)
	state.mu.Lock()
	defer state.mu.Unlock()
	now := time.Now()
	if state.firstAttemptTime.IsZero() ||
		now.Sub(state.firstAttemptTime) > ramFallbackCycleResetInterval {
		// Начинаем новое окно
		state.count = 1
		state.firstAttemptTime = now
		state.lastAttemptTime = now
		return
	}
	state.count++
	state.lastAttemptTime = now
}

// resetReloadAttempts сбрасывает счётчик reload-попыток для модели.
// Вызывается после успешного инференса без n_ctx ошибки (т.е. prompt
// влез в текущий n_ctx — больше reload не нужен).
func resetReloadAttempts(modelName string) {
	stateRaw, ok := ramFallbackAttempts.Load(modelName)
	if !ok {
		return
	}
	state, ok := stateRaw.(*ramFallbackAttemptState)
	if !ok {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	state.count = 0
	state.firstAttemptTime = time.Time{}
	state.lastAttemptTime = time.Time{}
}

// tryRamFallbackReloadAllowTools — глобальный флаг, разрешающий reload при tools.
//
// Когда true (default с 2026-06-23 в связке с preflight), RAM-fallback
// reload применяется и для tools-запросов: balancer решает, нужен ли reload
// (на основе VRAM и model_max), а cppworker исполняет. Это позволяет
// динамически подстраивать n_ctx под длинный prompt Cline/OpenWebUI.
//
// Флаг задаётся через env/flag --ram-fallback-allow-tools / CPPWORKER_RAM_FALLBACK_ALLOW_TOOLS
// (default: true для совместимости с поведением preflight; см. PR).
var tryRamFallbackReloadAllowTools = true

// ErrReloadLoopLimit возвращается из tryRamFallbackReload, когда
// превышен лимит reload-попыток для модели. Caller (handler) должен
// вернуть HTTP 413 с понятным сообщением.
type ReloadLoopLimitError struct {
	Model   string
	Count   int
	Elapsed time.Duration
}

func (e *ReloadLoopLimitError) Error() string {
	return fmt.Sprintf("RAM fallback reload limit reached for model %q: %d reloads in %s. "+
		"Either the prompt is too large for available n_ctx, or tool definitions + history exceed the configured n_ctx. "+
		"Reduce tools/prompt size, or save a model profile with larger context_length",
		e.Model, e.Count, e.Elapsed)
}

// isReloadLoopLimitError — true, если err это *ReloadLoopLimitError.
// Используется в handlers для трансляции ошибки в HTTP 413.
func isReloadLoopLimitError(err error) bool {
	if err == nil {
		return false
	}
	_, ok := err.(*ReloadLoopLimitError)
	return ok
}

// ============================================================
// Превентивный клампинг n_predict
// ============================================================

// PromptExceedsNCtxError — возвращается из clampNPredictToFitContext,
// когда actual_prompt_tokens сам по себе превышает n_ctx (даже с учётом
// minNPredictClamp). В этом случае ни один разумный n_predict не поможет —
// bridge вернёт code 3 "prompt too long". Лучше сразу вернуть HTTP 413
// с понятным сообщением и подсказкой увеличить n_ctx, чем молча клампить
// n_predict до 512 (как было до 2026-06-24) и получать «пустой ответ»
// с done_reason="stop" (модель эмитит <end_of_turn> на 1-м токене).
//
// ВАЖНО (2026-06-24): MaxVRAMNCtx и NCtxOverride используются writePromptExceedsNCtxResponse
// для формирования bridge_info в JSON-ответе. Без них балансировщик не сможет
// принять решение auto-reload (см. internal/balancer/llamacpp_error.go:ParseCppWorkerError):
//   - NCtxOverride — что клиент прислал в options.num_ctx (нужен для решения
//     "ignore override and reload to required" ? DecideReloadBackend/code 3).
//   - MaxVRAMNCtx — оценочный максимум n_ctx для текущей VRAM (0 = unknown).
//     Если 0 — балансер применит fallback (reject).
type PromptExceedsNCtxError struct {
	ModelName         string
	ActualTokens      int
	RequestedNPredict int
	NCtx              int
	MinNPredictFloor  int
	NCtxOverride      int
	MaxVRAMNCtx       int
}

func (e *PromptExceedsNCtxError) Error() string {
	deficit := e.ActualTokens + e.MinNPredictFloor + 1 - e.NCtx
	return fmt.Sprintf("prompt exceeds n_ctx even with minimum n_predict floor: "+
		"model=%s actual_tokens=%d n_ctx=%d min_n_predict_floor=%d deficit_tokens=%d "+
		"requested_n_predict=%d ? increase n_ctx (save model profile with larger context_length and reload), "+
		"or reduce conversation history / tools[] / system prompt",
		e.ModelName, e.ActualTokens, e.NCtx, e.MinNPredictFloor, deficit, e.RequestedNPredict)
}

// clampNPredictToFitContext — уменьшает params.NPredict так, чтобы
// (actualPromptTokens + params.NPredict + 1) <= n_ctx.
//
// ВАЖНО (2026-06-22): это КРИТИЧНО для tools-запросов. Даже если клиент указал
// max_tokens=31744, при prompt с tools (например 6887 токенов) сумма
// 6887+31744+1 = 38632 > n_ctx 32768 → bridge вернёт code 3 "prompt too long".
// При tools RAM fallback отключён (ReloadDisabledForToolsError в tryRamFallbackReload),
// клиент получит HTTP 413 без шанса на retry — это выглядит как «модель
// выгрузилась», хотя на самом деле это отказ от reload для tools.
//
// Здесь мы ЗАРАНЕЕ уменьшаем params.NPredict на основе actual_prompt_tokens,
// чтобы inference прошёл без code 3. Это лучше, чем ждать ошибку и потом
// отказывать клиенту.
//
// Если actualPromptTokens+1 уже >= n_ctx, оставляем minNPredictClamp (512),
// чтобы модель хоть что-то попыталась сгенерировать (лучше короткий ответ,
// чем 0 токенов). Tokenizer неидеален, и реальный prompt может оказаться
// короче — поэтому используем 512 как минимум, а не 0.
//
// Эта функция безопасна для concurrent вызовов: только читает params.
// Вызывать НЕПОСРЕДСТВЕННО ПЕРЕД backend.Generate / backend.GenerateStream.
//
// Возвращает *PromptExceedsNCtxError, если actual_tokens + minNPredictFloor + 1 > n_ctx
// (то есть prompt сам по себе больше n_ctx даже с учётом минимума).
// В этом случае params не модифицируется — caller должен вернуть HTTP 413.
func clampNPredictToFitContext(modelName, prompt string, params *bridge.GenerationParams) error {
	if params == nil {
		return errors.New("clampNPredictToFitContext: nil params")
	}
	nCtx := params.NCtxOverride
	if nCtx <= 0 {
		// R243 (2026-10-26): клиент НЕ прислал num_ctx - сравниваем с ФАКТИЧЕСКИ
		// загруженным окном модели.
		//
		// ЖИВОЙ ДЕФЕКТ (Cline -> балансер -> cppworker, длинная сессия): история
		// переросла загруженное окно (например 12288), клиент num_ctx не передаёт,
		// clamp выходил по `return nil`, и запрос уходил в bridge. Тот падал уже
		// ПОСЛЕ старта SSE: клиент получал HTTP 200, чанк finish_reason="error" и
		// [DONE] с ПУСТЫМ ответом ("поток завершён, а ответа нет").
		//
		// Теперь такой запрос отбивается ДО первого байта SSE: HTTP 413 с
		// объяснением (writePromptExceedsNCtxResponse), а балансер по коду
		// prompt_too_long умеет перезагрузить окно и повторить запрос.
		nCtx = loadedModelNCtxFn(modelName)
	}
	if nCtx <= 0 {
		// Окно неизвестно (модель не загружена / backend недоступен): оценивать
		// нечем, оставляем прежнее поведение.
		return nil
	}
	if params.NPredict <= 0 {
		// Клиент не задал n_predict - ограничивает дефолт загрузки.
		return nil
	}

	// Считаем токены в prompt через tokenizer модели.
	actualTokens := countModelTokensByLoadedInfo(modelName, prompt)
	if actualTokens <= 0 {
		// Tokenizer не смог посчитать (модель не загружена или ошибка).
		// Грубая оценка: 1 токен ≈ 4 символа.
		actualTokens = tokencount.Estimate(prompt)
	}

	// Запас 1 токен под EOS-маркер.
	maxAllowedNPredict := nCtx - actualTokens - 1

	// 2026-06-24: проверяем, что prompt сам по себе влезает в n_ctx с учётом
	// минимального n_predict. Если нет — это БАГ, который раньше приводил к
	// «пустому ответу с done_reason=stop» в Cline/OpenWebUI на gemma-4 (см.
	// обсуждение корневой причины 2026-06-24). Возвращаем явную ошибку.
	if actualTokens+minNPredictClamp+1 > nCtx {
		logger.Get().Errorw("clampNPredictToFitContext: prompt exceeds n_ctx even with min floor",
			"model", modelName,
			"actual_prompt_tokens", actualTokens,
			"requested_n_predict", params.NPredict,
			"n_ctx", nCtx,
			"min_n_predict_floor", minNPredictClamp,
			"deficit_tokens", actualTokens+minNPredictClamp+1-nCtx,
			"action", "returning PromptExceedsNCtxError so caller can return HTTP 413 with clear message")
		// 2026-06-24: берём MaxVRAMNCtx из bridge.GetLastErrorInfo если есть — это
		// позволит балансировщику (см. internal/balancer/llamacpp_error.go:ParseCppWorkerError)
		// принять решение auto-reload, а не сразу возвращать 413 клиенту.
		maxVRAMNCtx := 0
		if lastErr := bridge.GetLastErrorInfo(); lastErr != nil && lastErr.MaxVRAMNCtx > 0 {
			maxVRAMNCtx = lastErr.MaxVRAMNCtx
		}
		return &PromptExceedsNCtxError{
			ModelName:         modelName,
			ActualTokens:      actualTokens,
			RequestedNPredict: params.NPredict,
			NCtx:              nCtx,
			MinNPredictFloor:  minNPredictClamp,
			NCtxOverride:      params.NCtxOverride, // что прислал клиент в options.num_ctx
			MaxVRAMNCtx:       maxVRAMNCtx,         // 0 если неизвестно — balancer применит fallback
		}
	}

	if maxAllowedNPredict < minNPredictClamp {
		// Эта ветка теперь недостижима (предыдущий if уже вернул ошибку),
		// но оставлена как defense-in-depth.
		maxAllowedNPredict = minNPredictClamp
	}

	if params.NPredict > maxAllowedNPredict {
		reductionPct := float64(params.NPredict-maxAllowedNPredict) / float64(params.NPredict) * 100.0
		logger.Get().Infow("clamping n_predict to fit n_ctx",
			"model", modelName,
			"actual_prompt_tokens", actualTokens,
			"requested_n_predict", params.NPredict,
			"clamped_n_predict", maxAllowedNPredict,
			"n_ctx", nCtx,
			"prompt_chars", len(prompt),
			"min_n_predict_floor", minNPredictClamp,
			"reduction_pct", reductionPct,
			"reason", "prevent code 3 prompt-too-long for tools/long-prompt requests")
		if reductionPct > 50.0 {
			logger.Get().Warnw("n_predict severely clamped (>50% reduction) ? response may be truncated",
				"model", modelName,
				"requested_n_predict", params.NPredict,
				"clamped_n_predict", maxAllowedNPredict,
				"n_ctx", nCtx,
				"actual_prompt_tokens", actualTokens,
				"reduction_pct", reductionPct,
				"advice", "consider increasing n_ctx or reducing conversation history")
		}
		params.NPredict = maxAllowedNPredict
		// Сохраняем флаг для добавления warning в ответ
		params.ClampedNPredict = true
		params.ClampedNPredictOriginal = params.NPredict // уже заменено, сохраняем maxAllowedNPredict как новый
	}
	return nil
}

// ============================================================
// RAM fallback
// ============================================================

// generateWithRamFallback пытается выполнить backend.Generate; если
// получает ErrCodeNCtxNeedsReload или ErrCodeGPUOOM и ram-fallback включён —
// перезагружает модель с запрошенным n_ctx через mmap/RAM и повторяет генерацию.
// Используется для non-streaming эндпоинтов.
// Если concurrent-запрос попадает на модель, которая сейчас перезагружается
// (reloadInProgress), он ждёт завершения reload и повторяет попытку вместо
// возврата "model not loaded" клиенту.
//
// Параметр hasTools=true отключает reload для tools-запросов: при tools каждая
// итерация диалога накапливает history, и reload не поможет — на следующей
// итерации prompt снова переполнит n_ctx. Лучше сразу вернуть ошибку.
//
// ВАЖНО (2026-06-22): вызываем clampNPredictToFitContext ПЕРЕД первым Generate.
// Это уменьшает params.NPredict так, чтобы prompt гарантированно влез в n_ctx,
// даже если reload для tools отключён. Без этого клиент получает code 3 /
// HTTP 413 при tools-сценариях, что воспринимается как «модель выгрузилась».
func generateWithRamFallback(ctx context.Context, modelName, prompt string, params bridge.GenerationParams, hasTools bool) (*bridge.InferenceResult, error) {
	// Превентивный клампинг n_predict: даже если reload при tools отключён,
	// мы можем уменьшить n_predict так, чтобы prompt влез в n_ctx.
	// 2026-06-24: если prompt>n_ctx даже с учётом min floor — возвращаем ошибку,
	// а не молча клампим до 512 (что приводило к пустому ответу в Cline).
	if clampErr := clampNPredictToFitContext(modelName, prompt, &params); clampErr != nil {
		return nil, clampErr
	}
	result, err := backend.GenerateWithContext(ctx, modelName, prompt, params)
	if err == nil {
		if result != nil {
			result.Output = filterSpecialMarkersInOutput(modelName, result.Output)
		}
		// Успешный инференс без n_ctx ошибки — сбрасываем счётчик reload-попыток,
		// чтобы следующий overflow мог снова триггернуть reload (новое окно).
		resetReloadAttempts(modelName)
		return result, nil
	}
	// ???? reload ??? ???? ? ???? ? ?????????
	if waitReloadInProgress(modelName) {
		logger.Get().Debugw("RAM fallback: waiting for concurrent reload to complete before retry",
			"model", modelName)
		res2, err2 := backend.GenerateWithContext(ctx, modelName, prompt, params)
		if err2 == nil && res2 != nil {
			res2.Output = filterSpecialMarkersInOutput(modelName, res2.Output)
		}
		return res2, err2
	}
	if !isGpuOomOrNCtxNeedsReload() || params.NCtxOverride <= 0 {
		return result, err
	}
	if ok, fbErr := tryRamFallbackReload(modelName, params.NCtxOverride, hasTools); !ok {
		return result, err // возвращаем исходную ошибку; fbErr только логируем
	} else if fbErr != nil {
		logger.Get().Warnw("RAM fallback declined", "model", modelName, "error", fbErr)
		return result, err
	}
	result, err = backend.GenerateWithContext(ctx, modelName, prompt, params)
	if err == nil {
		if result != nil {
			result.Output = filterSpecialMarkersInOutput(modelName, result.Output)
		}
		// ???????? retry ????? reload ? ???? ?????????? ???????.
		resetReloadAttempts(modelName)
	}
	return result, err
}

// generateStreamWithRamFallback — аналог generateWithRamFallback для streaming.
// При ErrCodeNCtxNeedsReload или ErrCodeGPUOOM на старте (pre-flight) перезагружает
// модель и запускает стрим заново. Если стрим уже частично начался, fallback не
// применяется (вернётся текущая ошибка).
//
// Параметр hasTools=true отключает reload (см. generateWithRamFallback).
// ВАЖНО (2026-06-22): вызываем clampNPredictToFitContext ПЕРЕД стримом — иначе bridge
// упадёт в первом же prefill-токене при tools/long-prompt запросах.

// streamWithAbort wraps backend.GenerateStream with R63 per-infer AbortWatcher.
// Returns error from GenerateStream.
//
// R83 (2026-09-29): ИСПРАВЛЕН ПОРЯДОК. Раньше здесь было так:
//
//	abortFlag, err := backend.GenerateStream(...)   // блокирует всю генерацию
//	if abortFlag != nil { NewAbortWatcher(ctx, abortFlag) }
//
// то есть watcher создавался ПОСЛЕ возврата из блокирующего C-вызова — когда
// генерация уже закончилась. Клиентский Cancel (Cline закрывает соединение,
// WebUI жмёт Cancel) не останавливал модель: ctx.Done() приходил, но флаг
// ставить было уже некуда и незачем. Живой симптом из отчёта: «перестал
// отрабатывать cancel от клиента — модель продолжает генерацию судя по логам».
//
// Теперь флаг создаётся ДО генерации, watcher вооружается сразу, а флаг
// передаётся в C (bridge_infer_stream использует его вместо стекового).
// Отмена срабатывает на ближайшем checkpoint (проверка флага на каждый токен).
//
// Precondition: ctx must be cancellable (handler context).
// abortFlagFactory — R83 (2026-09-29): точка подмены для тестов.
//
// В production это bridge.NewInferAbortFlag (C side malloc + atomic_init). В тестах
// подменяется, чтобы проверить ПОРЯДОК вооружения AbortWatcher: watcher обязан
// получить флаг ДО старта генерации, иначе клиентский Cancel не остановит модель
// (см. cancel_watcher_order_r83_test.go).
var abortFlagFactory = bridge.NewInferAbortFlag

// beginInferCancellation — R83 (2026-09-29): создать abort-флаг и вооружить
// AbortWatcher ДО старта генерации.
//
// Вынесено отдельной функцией, потому что порядок здесь и есть исправление:
// раньше watcher создавался после возврата из блокирующего C-вызова, то есть
// когда генерация уже завершилась, и клиентский Cancel (Cline закрывает
// соединение, WebUI жмёт Cancel) ни на что не влиял. Тест
// cancel_watcher_order_r83_test.go проверяет именно эту функцию — она не требует
// ни загруженной модели, ни C-bridge.
//
// Возвращает флаг для передачи в C (может быть nil в stub-режиме).
func beginInferCancellation(ctx context.Context) unsafe.Pointer {
	abortFlag := abortFlagFactory()
	if abortFlag == nil {
		return nil
	}
	// Возвращаем флаг в 0 перед каждой попыткой: при RAM-fallback/reload
	// streamWithAbort вызывается повторно, и «залипший» флаг от предыдущей
	// отмены мгновенно убил бы новую генерацию.
	bridge.ResetInferAbortFlag(abortFlag)
	_ = NewAbortWatcher(ctx, abortFlag)
	return abortFlag
}

func streamWithAbort(ctx context.Context, modelName, prompt string, params bridge.GenerationParams, callback bridge.StreamCallback) error {
	// R1124: резервные <SPECIAL_n>, не объявленные активным chat-шаблоном,
	// не отдаём клиенту/парсеру. Обёртка обязана существовать до старта, а
	// finish — после успешной генерации (удержанный хвост).
	wrapped, finish := wrapCallbackForSpecialMarkers(modelName, callback)

	// Флаг создаём и вооружаем ЗАРАНЕЕ — это и есть исправление порядка.
	abortFlag := beginInferCancellation(ctx)

	// R413 (2026-11-03): ctx уходит и в ожидание слота — иначе отменённый клиент
	// висел бы в Acquire вечно, а слот не возвращался.
	_, err := backend.GenerateStreamWithAbort(ctx, modelName, prompt, params, wrapped, abortFlag)
	if err == nil {
		finish()
	}
	return err
}

func generateStreamWithRamFallback(ctx context.Context, modelName, prompt string, params bridge.GenerationParams, callback bridge.StreamCallback, hasTools bool) error {
	// Превентивный клампинг n_predict (для streaming тоже критично — иначе bridge
	// упадёт в первом же prefill-токене).
	// 2026-06-24: если prompt>n_ctx даже с учётом min floor — возвращаем ошибку.
	if clampErr := clampNPredictToFitContext(modelName, prompt, &params); clampErr != nil {
		return clampErr
	}
	err := streamWithAbort(ctx, modelName, prompt, params, callback)
	if err == nil {
		// Успешный стрим без n_ctx ошибки — сбрасываем счётчик reload-попыток.
		resetReloadAttempts(modelName)
		return nil
	}
	// ???? reload ??? ???? ? ???? ? ?????????
	if waitReloadInProgress(modelName) {
		logger.Get().Debugw("RAM fallback: waiting for concurrent reload to complete before stream retry",
			"model", modelName)
		err = streamWithAbort(ctx, modelName, prompt, params, callback)
		if err == nil {
			resetReloadAttempts(modelName)
		}
		return err
	}
	if !isGpuOomOrNCtxNeedsReload() || params.NCtxOverride <= 0 {
		return err
	}
	if ok, fbErr := tryRamFallbackReload(modelName, params.NCtxOverride, hasTools); !ok {
		return err
	} else if fbErr != nil {
		logger.Get().Warnw("RAM fallback declined", "model", modelName, "error", fbErr)
		return err
	}
	err = streamWithAbort(ctx, modelName, prompt, params, callback)
	if err == nil {
		// ???????? retry ????? reload ? ???? ?????????? ???????.
		resetReloadAttempts(modelName)
	}
	return err
}

// effectiveRamFallbackGPULayers возвращает целевое число GPU-слоёв для
// RAM fallback: если пользователь явно задал ram-fallback-gpu-layers >= 0,
// используем его; иначе сохраняем текущее значение (оставляем llama.cpp
// решать, но mmap позволит вытеснить часть в RAM при нехватке VRAM).
func effectiveRamFallbackGPULayers(current int) int {
	if *ramFallbackGpuLayers >= 0 {
		return *ramFallbackGpuLayers
	}
	return current
}

// tryRamFallbackReload пытается перезагрузить модель с запрошенным n_ctx,
// используя RAM через mmap, если VRAM недостаточна. Вызывается только
// после ErrCodeNCtxNeedsReload и только если ram-fallback-n-ctx включён.
// Возвращает (ok=true, nil) если модель успешно перезагружена.
//
// Защита от reload-loop: если для этой модели в скользящем окне
// ramFallbackCycleResetInterval уже было выполнено ramFallbackMaxAttempts
// reload-попыток, возвращается *ReloadLoopLimitError. Caller (handler)
// транслирует его в HTTP 413 с понятным сообщением для клиента.
// ErrReloadDisabledForTools возвращается из tryRamFallbackReload, когда
// запрошен reload для tools-запроса. Reload при tools бесполезен — следующая
// итерация диалога принесёт ещё больше токенов (tool results + history), и
// overflow повторится. Вместо reload лучше сразу вернуть 413 с actionable
// советом (уменьшить tools/history или увеличить n_ctx в профиле).
type ReloadDisabledForToolsError struct {
	Model string
}

func (e *ReloadDisabledForToolsError) Error() string {
	return fmt.Sprintf("RAM fallback reload disabled for tools-request on model %q: "+
		"reload would not help because each chat iteration adds tool results to context. "+
		"Reduce the number of tools, chat history length, or increase n_ctx in the model profile.",
		e.Model)
}

// isReloadDisabledForToolsError — true, если err это *ReloadDisabledForToolsError.
func isReloadDisabledForToolsError(err error) bool {
	if err == nil {
		return false
	}
	_, ok := err.(*ReloadDisabledForToolsError)
	return ok
}

func tryRamFallbackReload(modelName string, requestedNCtx int, hasTools bool) (bool, error) {
	if !*ramFallbackNCtx {
		return false, nil
	}
	// R304 (2026-10-30): RAM-fallback — это unload + load, то есть ПОДНЯТИЕ копии
	// под новое окно. Донору он запрещён так же, как явная загрузка.
	//
	// ЗАЧЕМ ОТДЕЛЬНАЯ ПРОВЕРКА, ЕСЛИ ДОНОР «И ТАК НЕ ГРУЗИТ». Копия могла
	// остаться в памяти с прошлой роли (роль объявили позже), и первая же
	// генерация с большим prompt запустила бы RAM-fallback: донор выгрузил бы
	// модель и поднял её заново, то есть сделал ровно то, что доктрина запрещает.
	// Отказ возвращаем ошибкой — обработчик ответит 409 с причиной
	// (handleInferenceError), а не «внутренней ошибкой».
	if refused, mark := donorOwnCopyRefusedR304("ram-fallback"); refused {
		return false, donorRefusalErrorR304(mark)
	}
	if requestedNCtx <= 0 {
		return false, fmt.Errorf("requested n_ctx must be > 0 for RAM fallback")
	}
	if *ramFallbackMaxNCtx > 0 && requestedNCtx > *ramFallbackMaxNCtx {
		return false, fmt.Errorf("requested n_ctx=%d exceeds ram-fallback-max-n-ctx=%d", requestedNCtx, *ramFallbackMaxNCtx)
	}

	// Шаг 0 (Шаг 4 фикса): при tools-запросах reload по умолчанию отключён —
	// НО с 2026-06-23 для динамической подстройки n_ctx под Cline/OpenWebUI
	// мы разрешаем reload при tools, если глобальный флаг
	// tryRamFallbackReloadAllowTools включён. Balancer через preflight
	// уже оценил VRAM/model_max и решил, что reload влезет; cppworker
	// просто исполняет решение.
	//
	// Если локально флаг выключен (env CPPWORKER_RAM_FALLBACK_ALLOW_TOOLS=false),
	// возвращаем ReloadDisabledForToolsError — для совместимости со
	// старым поведением (operator override).
	if hasTools && !tryRamFallbackReloadAllowTools {
		currentNCtx := 0
		currentInfo, infoErr := backend.GetModel(modelName)
		if infoErr == nil {
			currentNCtx = currentInfo.ContextSize
		}
		bridgeCode := 0
		if lastErr := bridge.GetLastErrorInfo(); lastErr != nil {
			bridgeCode = lastErr.Code
		}
		capRatio := 0.0
		if currentNCtx > 0 {
			capRatio = float64(requestedNCtx) / float64(currentNCtx)
		}
		logger.Get().Warnw("RAM fallback: reload disabled for tools-request (flag off)",
			"model", modelName,
			"reason", "tryRamFallbackReloadAllowTools=false; reduce tools or increase n_ctx in profile",
			"requested_n_ctx", requestedNCtx,
			"current_n_ctx", currentNCtx,
			"cap_ratio", capRatio,
			"bridge_last_error_code", bridgeCode,
			"advice", "reduce tools count / chat history, or increase n_ctx in model profile, "+
				"or enable --ram-fallback-allow-tools")
		return false, &ReloadDisabledForToolsError{Model: modelName}
	}
	if hasTools && tryRamFallbackReloadAllowTools {
		logger.Get().Infow("RAM fallback: tools-request reload allowed (flag on)",
			"model", modelName,
			"requested_n_ctx", requestedNCtx,
			"advice", "balancer preflight evaluated VRAM/model_max; reload should fit")
	}

	// Cycle-limit check: если уже было слишком много reload-попыток за последнее
	// окно — отказываем в reload, чтобы не попасть в бесконечный unload+reload цикл.
	if count, isLimit := getReloadAttempts(modelName); isLimit {
		stateRaw, _ := ramFallbackAttempts.Load(modelName)
		var elapsed time.Duration
		if state, ok := stateRaw.(*ramFallbackAttemptState); ok && state != nil {
			state.mu.Lock()
			if !state.firstAttemptTime.IsZero() {
				elapsed = time.Since(state.firstAttemptTime)
			}
			state.mu.Unlock()
		}
		logger.Get().Errorw("RAM fallback: cycle limit reached, refusing reload",
			"model", modelName,
			"attempts", count,
			"elapsed", elapsed.String(),
			"max_attempts", ramFallbackMaxAttempts,
			"reset_window", ramFallbackCycleResetInterval.String())
		return false, &ReloadLoopLimitError{
			Model:   modelName,
			Count:   count,
			Elapsed: elapsed,
		}
	}
	// Регистрируем попытку ДО начала reload — если что-то пойдёт не так,
	// следующий запрос увидит инкремент и не войдёт в бесконечный цикл.
	recordReloadAttempt(modelName)

	current, err := backend.GetModel(modelName)
	if err != nil {
		return false, fmt.Errorf("cannot get current model info: %w", err)
	}
	modelPath := current.Path
	if modelPath == "" {
		mm := backend.ModelManager()
		if mm != nil {
			foundPath, ferr := mm.FindModelByPath(modelName)
			if ferr == nil {
				modelPath = foundPath
			}
		}
	}
	if modelPath == "" {
		return false, fmt.Errorf("cannot resolve model path for %s", modelName)
	}

	// R906: Pinned-профиль с конкретным numGpuLayers не даёт RAM-fallback
	// автоматически менять GPU-слои. Окно/контекст по-прежнему может быть
	// скорректировано, но слои остаются выбором пользователя.
	gpuLayersLocked := false
	if profileSyncer != nil {
		if prof := profileSyncer.applyPinnedProfileOnLoad(modelName); prof != nil && prof.HasFixedGPULayers() {
			gpuLayersLocked = true
		}
	}
	newGPULayers := effectiveRamFallbackGPULayers(current.GPULayers)
	if gpuLayersLocked {
		newGPULayers = current.GPULayers
	}
	opts := cppbackend.LoadModelOpts{
		GPULayers:       newGPULayers,
		GPULayersLocked: gpuLayersLocked,
		ContextSize:     requestedNCtx,
		BatchSize:       current.BatchSize,
		FlashAttnType:   current.FlashAttnType,
		NUMA:            current.NUMA,
		UseMmap:         true, // RAM fallback через mmap
		TensorSplit:     current.TensorSplit,
		// Session 16+ (gemma-4/qwen3 fix): RAM fallback must use q4_0 KV-cache to fit big n_ctx in 8GB VRAM.
		// Without this, llama.cpp reserves f16 KV and OOMs on 65536+ for any model.
		KVCacheType: "q4_0",
		// Round 15 (2026-07-29): inherit Parallel из current для сохранения multi-slot
		// state isolation после reload (иначе SlotManager пересоздаётся с maxSlots=1).
		Parallel:     current.Parallel,
		OperatorLoad: current.OperatorLoad,
	}

	// === AutoTuneNCtx (Issue: "Cline + 20GB GPU, есть RAM, но VRAM не хватает") ===
	// 2026-06-25: ВСЕГДА активен при RAM-fallback reload (даже без --auto-tune-nctx),
	// потому что без него каскад невозможен и cppworker возвращает generic 500.
	//
	// Каскад (3 уровня):
	//   1. requestedNCtx + current gpu_layers ? VRAM ? use as-is.
	//   2. partial offload: уменьшаем gpu_layers, weights для остальных через mmap.
	//   3. cpu-only (gpu_layers=0) + n_ctx reduction до max viable.
	//
	// Если и 3 не влезает → возвращаем *AutoTuneError, handler транслирует в
	// HTTP 413 + structured JSON (writeInsufficientResourcesResponse).
	tuned := AutoTuneNCtx(*current, requestedNCtx, "")
	opts.ContextSize = tuned.RecommendedNCtx
	if !gpuLayersLocked {
		opts.GPULayers = tuned.RecommendedGPULayers
	}
	opts.UseMmap = tuned.UseMmap
	logger.Get().Infow("AutoTuneNCtx: applied to RAM-fallback reload",
		"model", modelName,
		"requested_n_ctx", requestedNCtx,
		"tuned_n_ctx", tuned.RecommendedNCtx,
		"tuned_gpu_layers", tuned.RecommendedGPULayers,
		"max_viable_n_ctx", tuned.MaxViableNCtx,
		"source", tuned.Source)
	if tuned.RecommendedNCtx == 0 {
		// Не влезает даже cpu-only — возвращаем ошибку с конкретным max.
		// handleInferenceError (utils.go) транслирует в HTTP 413 + JSON.
		return false, &AutoTuneError{
			Model:          modelName,
			RequestedNCtx:  requestedNCtx,
			MaxViableNCtx:  tuned.MaxViableNCtx,
			ModelSizeBytes: int64(current.SizeBytes),
			AvailableRAMMB: availableRAMBytes() / (1024 * 1024),
		}
	}

	reclaimStaleClaimR303(modelName, "ram-fallback")
	lockOk, lockErr := backend.TryLockLoadR303(modelName, "ram-fallback")
	if lockErr != nil {
		// модель уже загружена — RAM fallback тривиально успешен
		return true, nil
	}
	if !lockOk {
		// другая горутина грузит эту модель — ждём
		// R303: ожидание ограничено — иначе мёртвая заявка на загрузку вешает
		// RAM-fallback навсегда (см. load_progress.go).
		if loaded, _ := backend.WaitForLoadTimeoutR303(modelName, loadWaitMaxR303()); loaded {
			return true, nil
		}
		return false, fmt.Errorf("RAM fallback: model is being loaded by another request, but wait failed")
	}
	defer backend.UnlockLoad(modelName)

	// Устанавливаем сигнал reloadInProgress, чтобы concurrent-запросы
	// ждали завершения перезагрузки вместо получения "model not loaded".
	// Канал закрывается в defer после успешной загрузки или rollback'а.
	reloadCh := make(chan struct{})
	reloadInProgress.Store(modelName, reloadCh)
	defer close(reloadCh)
	defer reloadInProgress.Delete(modelName)

	logger.Get().Infow("RAM fallback: reloading model with larger n_ctx",
		"model", modelName,
		"path", modelPath,
		"old_n_ctx", current.ContextSize,
		"new_n_ctx", requestedNCtx,
		"old_gpu_layers", current.GPULayers,
		"new_gpu_layers", newGPULayers,
		"use_mmap", true)

	unloadStart := time.Now()
	if err := backend.UnloadModel(modelName); err != nil {
		return false, fmt.Errorf("RAM fallback unload failed: %w", err)
	}
	logger.Get().Infow("RAM fallback: model unloaded",
		"model", modelName, "unload_ms", time.Since(unloadStart).Milliseconds())

	loadStart := time.Now()
	// R60.57: RAM fallback — context.Background() (auto-triggered по inference error,
	// не привязан к HTTP request ctx).
	loadErr := backend.LoadModelWithOpts(context.Background(), modelName, modelPath, opts)
	if loadErr != nil {
		logger.Get().Errorw("RAM fallback: reload failed",
			"model", modelName,
			"error", loadErr,
			"attempted_ctx", opts.ContextSize,
			"attempted_gpu_layers", opts.GPULayers)

		// 2026-06-25: 2-й уровень каскада. Если AutoTuneNCtx выбрал partial
		// offload, но LoadModel всё равно упал с OOM (например, llama.cpp
		// не смог выделить KV-cache для n_ctx в VRAM даже при partial offload),
		// пробуем второй fallback: gpu_layers=0 + уменьшенный n_ctx + mmap.
		// AutoTuneNCtx уже уменьшил ContextSize до tuned.MaxViableNCtx для
		// cpu-only случая, так что мы просто форсируем GPULayers=0.
		if opts.GPULayers != 0 {
			logger.Get().Warnw("RAM fallback: 2nd cascade attempt (cpu-only + max-viable n_ctx)",
				"model", modelName,
				"previous_gpu_layers", opts.GPULayers,
				"previous_n_ctx", opts.ContextSize,
				"reason", "first load failed, attempting cpu-only fallback")
			cpuOnlyOpts := opts
			// Keep KVCacheType=q4_0 from initial opts (set above) — bridge needs it on 2nd cascade too
			cpuOnlyOpts.GPULayers = 0
			cpuOnlyOpts.UseMmap = true
			// R60.57: 2nd cascade — context.Background().
			retryErr := backend.LoadModelWithOpts(context.Background(), modelName, modelPath, cpuOnlyOpts)
			if retryErr == nil {
				logger.Get().Infow("RAM fallback: cpu-only load succeeded",
					"model", modelName,
					"final_n_ctx", cpuOnlyOpts.ContextSize,
					"gpu_layers", 0)
				// успех — выходим без rollback
			} else {
				logger.Get().Errorw("RAM fallback: cpu-only also failed ? insufficient resources",
					"model", modelName, "first_error", loadErr, "cpu_only_error", retryErr)
				// best-effort rollback к старым параметрам
				oldOpts := cppbackend.LoadModelOpts{
					GPULayers:     current.GPULayers,
					ContextSize:   current.ContextSize,
					BatchSize:     current.BatchSize,
					FlashAttnType: current.FlashAttnType,
					NUMA:          current.NUMA,
					UseMmap:       current.UseMmap,
					TensorSplit:   current.TensorSplit,
					OperatorLoad:  current.OperatorLoad,
				}
				// R60.57: rollback — context.Background() (auto-triggered).
				if rollbackErr := backend.LoadModelWithOpts(context.Background(), modelName, modelPath, oldOpts); rollbackErr != nil {
					logger.Get().Errorw("RAM fallback: rollback failed (model no longer loaded!)",
						"model", modelName, "rollback_error", rollbackErr)
				}
				// InsufficientResourcesError с actionable details для клиента.
				vramMB := int64(0)
				if vram := freeVRAMBytes(); vram > 0 {
					vramMB = vram / (1024 * 1024)
				}
				kvCacheMB := int64(0)
				if opts.ContextSize > 0 && current.NLayers > 0 {
					kvCacheBytes, _ := kvCacheBytesForModel(*current, opts.ContextSize, "")
					kvCacheMB = kvCacheBytes / (1024 * 1024)
				}
				return false, &InsufficientResourcesError{
					Model:              modelName,
					RequestedNCtx:      requestedNCtx,
					MaxViableNCtx:      tuned.MaxViableNCtx,
					AvailableVRAMMB:    vramMB,
					AvailableRAMMB:     availableRAMBytes() / (1024 * 1024),
					ModelSizeBytes:     int64(current.SizeBytes),
					KVCacheRequiredMB:  kvCacheMB,
					GPULayersAttempted: 0,
				}
			}
		} else {
			// Уже cpu-only — 2-й уровень не поможет. Возвращаем InsufficientResources.
			logger.Get().Errorw("RAM fallback: cpu-only load failed ? returning InsufficientResourcesError",
				"model", modelName, "error", loadErr)
			// best-effort rollback к старым параметрам
			oldOpts := cppbackend.LoadModelOpts{
				GPULayers:     current.GPULayers,
				ContextSize:   current.ContextSize,
				BatchSize:     current.BatchSize,
				FlashAttnType: current.FlashAttnType,
				NUMA:          current.NUMA,
				UseMmap:       current.UseMmap,
				TensorSplit:   current.TensorSplit,
				OperatorLoad:  current.OperatorLoad,
			}
			// R60.57: rollback — context.Background().
			if rollbackErr := backend.LoadModelWithOpts(context.Background(), modelName, modelPath, oldOpts); rollbackErr != nil {
				logger.Get().Errorw("RAM fallback: rollback failed (model no longer loaded!)",
					"model", modelName, "rollback_error", rollbackErr)
			}
			vramMB := int64(0)
			if vram := freeVRAMBytes(); vram > 0 {
				vramMB = vram / (1024 * 1024)
			}
			kvCacheMB := int64(0)
			if opts.ContextSize > 0 && current.NLayers > 0 {
				kvCacheBytes, _ := kvCacheBytesForModel(*current, opts.ContextSize, "")
				kvCacheMB = kvCacheBytes / (1024 * 1024)
			}
			return false, &InsufficientResourcesError{
				Model:              modelName,
				RequestedNCtx:      requestedNCtx,
				MaxViableNCtx:      tuned.MaxViableNCtx,
				AvailableVRAMMB:    vramMB,
				AvailableRAMMB:     availableRAMBytes() / (1024 * 1024),
				ModelSizeBytes:     int64(current.SizeBytes),
				KVCacheRequiredMB:  kvCacheMB,
				GPULayersAttempted: 0,
			}
		}
	}
	logger.Get().Infow("RAM fallback: model reloaded successfully",
		"model", modelName,
		"new_n_ctx", requestedNCtx,
		"gpu_layers", newGPULayers,
		"load_ms", time.Since(loadStart).Milliseconds())

	if balancerReg != nil {
		if info, err := backend.GetModel(modelName); err == nil {
			// Round 34 (2026-08-12): runtime params (kvCacheType, flashAttnType,
			// useMmap) для profile mismatch detection в balancer preflight (Phase 2).
			balancerReg.notifyModelLoaded(modelName, info.Path, info.SizeBytes, info.ContextSize, info.GPULayers,
				info.KVCacheType, info.FlashAttnType, info.UseMmap)
		}
	}
	return true, nil
}
