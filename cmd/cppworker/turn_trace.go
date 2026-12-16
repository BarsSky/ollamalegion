// turn_trace_r889.go — R889 (2026-12-12): детерминированная трасса одного хода.
//
// ЗАЧЕМ. Разборы последних дефектов (R883/R887) упирались в то, что решение
// принималось в пяти разных местах, а видимый результат появлялся одним
// финальным кадром. По логу было нельзя ответить на вопрос «что именно
// произошло с ЭТИМ ходом и в каком порядке»: какие сообщения пришли, что
// вычистил R887, какая инструкция добавлена, сработал ли R776, каким путём
// разобран вывод и что ушло клиенту.
//
// Теперь каждый /api/chat-ход пишет одну структурированную трассу:
//
//	request/received  — что пришло (только счётчики/хеши, без текста клиента)
//	history/received  — состояние истории ДО гигиены
//	history/repaired  — что удалил/схлопнул R887
//	history/guidance  — какая end-инструкция добавлена
//	prompt/built      — длина промпта, tools, n_predict
//	dispatch/selected — какой путь выбран (tools-стрим / текст / буфер)
//	generation/started
//	loop_guard/checked — signature/repeat/trip (главный вопрос R776)
//	generation/summary — итог генерации и разбора
//	response/summary  — что реально ушло клиенту
//	request/finished  — итог и длительность
//
// Трасса доступна по GET /api/v1/cppworker/debug/last-turn. Текст сообщений,
// аргументы команд и prompt в неё НЕ попадают: только длины, хеши, имена
// инструментов и stable-подписи (toolCallSignatureR776).
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/logger"
)

// Версия схемы трассы. Меняется только при несовместимом изменении полей;
// null/отсутствие поля в старом снимке читается как «неизвестно».
const turnTraceVersionR889 = 1

// turnTraceRingMaxR889 — сколько последних завершённых ходов держим в памяти.
const turnTraceRingMaxR889 = 32

// TurnStageR889 — одно событие хода.
type TurnStageR889 struct {
	Seq          int                    `json:"seq"`
	At           time.Time              `json:"at"`
	Stage        string                 `json:"stage"`
	Event        string                 `json:"event"`
	Outcome      string                 `json:"outcome"`
	SinceStartMs int64                  `json:"since_start_ms"`
	Fields       map[string]interface{} `json:"fields,omitempty"`
}

// TurnTraceR889 — трасса одного /api/chat-хода.
type TurnTraceR889 struct {
	mu         sync.Mutex
	Version    int             `json:"version"`
	RequestID  string          `json:"request_id"`
	Endpoint   string          `json:"endpoint"`
	Model      string          `json:"model"`
	TaskKey    string          `json:"task_key,omitempty"`
	StartedAt  time.Time       `json:"started_at"`
	FinishedAt *time.Time      `json:"finished_at,omitempty"`
	Outcome    string          `json:"outcome,omitempty"`
	Stages     []TurnStageR889 `json:"stages"`
}

// turnTraceSnapshotR889 — копия для JSON без mutex.
type turnTraceSnapshotR889 struct {
	Version    int             `json:"version"`
	RequestID  string          `json:"request_id"`
	Endpoint   string          `json:"endpoint"`
	Model      string          `json:"model"`
	TaskKey    string          `json:"task_key,omitempty"`
	StartedAt  time.Time       `json:"started_at"`
	FinishedAt *time.Time      `json:"finished_at,omitempty"`
	Outcome    string          `json:"outcome,omitempty"`
	Stages     []TurnStageR889 `json:"stages"`
}

type turnTraceContextKeyR889 struct{}

func withTurnTraceR889(ctx context.Context, t *TurnTraceR889) context.Context {
	return context.WithValue(ctx, turnTraceContextKeyR889{}, t)
}

func turnTraceFromContextR889(ctx context.Context) *TurnTraceR889 {
	if ctx == nil {
		return nil
	}
	t, _ := ctx.Value(turnTraceContextKeyR889{}).(*TurnTraceR889)
	return t
}

// newTurnTraceR889 — создать трассу; request/received пишет вызывающий, потому
// что только у него есть декодированный chatRequest.
func newTurnTraceR889(requestID, model, endpoint string, msgs []chatMessage) *TurnTraceR889 {
	t := &TurnTraceR889{
		Version:   turnTraceVersionR889,
		RequestID: requestID,
		Endpoint:  endpoint,
		Model:     model,
		TaskKey:   taskKeyR889(msgs),
		StartedAt: time.Now().UTC(),
		Outcome:   "in_progress",
		Stages:    make([]TurnStageR889, 0, 16),
	}
	// Публикуем сразу: длинная генерация (3-4 минуты) должна быть видна в
	// /debug/last-turn ещё до завершения, иначе «что происходит сейчас» опять
	// придётся выяснять по трём разным логам.
	publishTurnTraceR889(t)
	return t
}

// Stage — добавить событие. kv — пары key,value. Значения проходят через
// safeTraceValueR889: строки обрезаются, вложенные объекты не принимаются,
// чтобы случайно не утащить prompt/аргументы команды в диагностику.
func (t *TurnTraceR889) Stage(stage, event, outcome string, kv ...interface{}) {
	if t == nil {
		return
	}
	fields := make(map[string]interface{}, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		key, ok := kv[i].(string)
		if !ok || key == "" {
			continue
		}
		if v, ok := safeTraceValueR889(kv[i+1]); ok {
			fields[key] = v
		}
	}
	now := time.Now().UTC()
	t.mu.Lock()
	defer t.mu.Unlock()
	seq := len(t.Stages) + 1
	var since int64
	if !t.StartedAt.IsZero() {
		since = now.Sub(t.StartedAt).Milliseconds()
	}
	if since < 0 {
		since = 0
	}
	t.Stages = append(t.Stages, TurnStageR889{
		Seq:          seq,
		At:           now,
		Stage:        stage,
		Event:        event,
		Outcome:      outcome,
		SinceStartMs: since,
		Fields:       fields,
	})
}

// Finish — зафиксировать итог. Пустой outcome не перетирает уже выставленный
// (summary мог выставить tool_calls/loop_breaker раньше defer'а handleChat).
func (t *TurnTraceR889) Finish(outcome string) {
	if t == nil {
		return
	}
	now := time.Now().UTC()
	t.mu.Lock()
	if outcome != "" {
		t.Outcome = outcome
	} else if t.Outcome == "" {
		t.Outcome = "returned"
	}
	// Не «только если nil»: summary ставит промежуточный Finish, а затем
	// handleChat добавляет request/finished. Итоговое время должно быть временем
	// последней стадии, иначе duration в трассе меньше реальной.
	t.FinishedAt = &now
	t.mu.Unlock()
	publishTurnTraceR889(t)
}

// Snapshot — копия под mutex.
func (t *TurnTraceR889) Snapshot() turnTraceSnapshotR889 {
	if t == nil {
		return turnTraceSnapshotR889{Version: turnTraceVersionR889}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := turnTraceSnapshotR889{
		Version:    t.Version,
		RequestID:  t.RequestID,
		Endpoint:   t.Endpoint,
		Model:      t.Model,
		TaskKey:    t.TaskKey,
		StartedAt:  t.StartedAt,
		FinishedAt: t.FinishedAt,
		Outcome:    t.Outcome,
		Stages:     make([]TurnStageR889, len(t.Stages)),
	}
	for i := range t.Stages {
		out.Stages[i] = t.Stages[i]
		if t.Stages[i].Fields != nil {
			out.Stages[i].Fields = make(map[string]interface{}, len(t.Stages[i].Fields))
			for k, v := range t.Stages[i].Fields {
				out.Stages[i].Fields[k] = v
			}
		}
	}
	return out
}

// safeTraceValueR889 — только скалярные диагностические значения.
func safeTraceValueR889(v interface{}) (interface{}, bool) {
	switch x := v.(type) {
	case nil:
		return nil, true
	case bool:
		return x, true
	case int:
		return x, true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case uint:
		return uint64(x), true
	case uint32:
		return uint64(x), true
	case uint64:
		return x, true
	case float32:
		return float64(x), true
	case float64:
		return x, true
	case time.Duration:
		return x.Milliseconds(), true
	case string:
		if len(x) > 256 {
			x = x[:256]
		}
		return x, true
	case error:
		s := x.Error()
		if len(s) > 256 {
			s = s[:256]
		}
		return s, true
	default:
		return nil, false
	}
}

// ============================================================
// История: детерминированные счётчики без текста клиента
// ============================================================

type historyStatsR889 struct {
	Messages       int
	System         int
	User           int
	Assistant      int
	Tool           int
	ToolCalls      int
	ToolNames      string
	GuardTexts     int
	Resumptions    int
	UniqueCallSigs int
	RepeatedSigs   int
	MaxRepeat      int
	TopRepeatSig   string
	// R891: повтор по ПАРЕ «вызов + наблюдение». Именно это, а не одни
	// аргументы, отличает зацикливание от легитимного polling с меняющимся
	// выводом (Cline/OpenHands: output-aware loop detection).
	ObservedPairs       int
	UniqueObservedSigs  int
	RepeatedObserved    int
	MaxObservedRepeat   int
	TopObservedSig      string
	LastObservedSig     string
	LastTwoObservedSame bool
	LastRole            string
	LastToolName        string
	LastCallSig         string
	LastCallFailed      bool
}

// analyzeHistoryR889 — структурный снимок истории для трассы. Никакого текста:
// только роли, счётчики, имена инструментов и подписи вызовов.
func analyzeHistoryR889(msgs []chatMessage) historyStatsR889 {
	var s historyStatsR889
	s.Messages = len(msgs)
	sigCount := map[string]int{}
	names := map[string]bool{}
	for i := range msgs {
		m := msgs[i]
		switch strings.ToLower(strings.TrimSpace(m.Role)) {
		case "system":
			s.System++
		case "user":
			s.User++
			if isTaskResumptionR887(m.Content) {
				s.Resumptions++
			}
		case "assistant":
			s.Assistant++
			if isLoopTripTextR887(m.Content) {
				s.GuardTexts++
			}
			for _, tc := range m.ToolCalls {
				s.ToolCalls++
				if n := strings.TrimSpace(tc.Function.Name); n != "" {
					names[n] = true
				}
				sig := toolCallSignatureR776(tc.Function.Name, tc.Function.Arguments)
				sigCount[sig]++
			}
		case "tool":
			s.Tool++
		}
	}
	s.UniqueCallSigs = len(sigCount)
	for sig, n := range sigCount {
		if n > 1 {
			s.RepeatedSigs++
		}
		// Детерминированный выбор при равенстве: меньшая подпись. Иначе от
		// порядка обхода карты зависело бы, какой повтор окажется «главным».
		if n > s.MaxRepeat || (n == s.MaxRepeat && n > 1 && sig < s.TopRepeatSig) {
			s.MaxRepeat = n
			s.TopRepeatSig = sig
		}
	}

	// R891: пары «assistant tool_call → следующий tool result». Считаем их
	// отдельно от аргументов: одинаковый polling с МЕНЯЮЩИМСЯ выводом не должен
	// выглядеть зацикливанием. Подпись пары = call signature + sha256 результата.
	obsCount := map[string]int{}
	lastObsSig := ""
	lastTwoObsSame := false
	for i := 0; i < len(msgs); i++ {
		if !strings.EqualFold(strings.TrimSpace(msgs[i].Role), "assistant") || len(msgs[i].ToolCalls) == 0 {
			continue
		}
		j := i + 1
		for _, tc := range msgs[i].ToolCalls {
			for j < len(msgs) {
				role := strings.ToLower(strings.TrimSpace(msgs[j].Role))
				if role == "tool" {
					break
				}
				if role == "assistant" {
					// Следующий assistant без tool-результата: вызов не наблюдался.
					j = len(msgs)
					break
				}
				j++
			}
			if j >= len(msgs) {
				break
			}
			callSig := toolCallSignatureR776(tc.Function.Name, tc.Function.Arguments)
			resSum := sha256.Sum256([]byte(msgs[j].Content))
			obsSig := callSig + "|" + hex.EncodeToString(resSum[:8])
			// Последняя пара важнее «главного повтора»: модель могла дважды
			// ошибиться на editor, затем прочитать файл и успешно выполнить
			// команду. Такой ход уже исправился, terminal по старой паре —
			// ложное срабатывание (живой случай 2026-12-13).
			lastTwoObsSame = lastObsSig != "" && obsSig == lastObsSig
			lastObsSig = obsSig
			obsCount[obsSig]++
			s.ObservedPairs++
			j++
		}
	}
	s.UniqueObservedSigs = len(obsCount)
	s.LastObservedSig = lastObsSig
	s.LastTwoObservedSame = lastTwoObsSame
	for sig, n := range obsCount {
		if n > 1 {
			s.RepeatedObserved++
		}
		if n > s.MaxObservedRepeat || (n == s.MaxObservedRepeat && n > 1 && sig < s.TopObservedSig) {
			s.MaxObservedRepeat = n
			s.TopObservedSig = sig
		}
	}
	if len(msgs) > 0 {
		s.LastRole = strings.ToLower(strings.TrimSpace(msgs[len(msgs)-1].Role))
	}
	// Последний tool-результат и его командный вызов — по позиции, без связи по
	// дублирующимся id: Cline/Ollama отдают call_<tool> на каждый вызов.
	lastToolIdx := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if strings.EqualFold(strings.TrimSpace(msgs[i].Role), "tool") {
			lastToolIdx = i
			break
		}
	}
	if lastToolIdx >= 0 {
		s.LastToolName = strings.TrimSpace(msgs[lastToolIdx].ToolName)
		if s.LastToolName == "" {
			s.LastToolName = strings.TrimSpace(msgs[lastToolIdx].Name)
		}
		if isCommandToolNameR859(s.LastToolName) {
			s.LastCallFailed = commandFailedR455(msgs[lastToolIdx].Content)
		}
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if strings.EqualFold(strings.TrimSpace(msgs[i].Role), "assistant") && len(msgs[i].ToolCalls) > 0 {
			last := msgs[i].ToolCalls[len(msgs[i].ToolCalls)-1]
			s.LastCallSig = toolCallSignatureR776(last.Function.Name, last.Function.Arguments)
			break
		}
	}
	// Имена — стабильный список, не карта (JSON не должен зависеть от порядка).
	nameList := make([]string, 0, len(names))
	for n := range names {
		nameList = append(nameList, n)
	}
	// Простая сортировка вставками: список инструментов короткий (<= 20).
	for i := 1; i < len(nameList); i++ {
		for j := i; j > 0 && nameList[j] < nameList[j-1]; j-- {
			nameList[j], nameList[j-1] = nameList[j-1], nameList[j]
		}
	}
	s.ToolNames = strings.Join(nameList, ",")
	return s
}

func (s historyStatsR889) kv() []interface{} {
	return []interface{}{
		"messages", s.Messages,
		"system", s.System,
		"user", s.User,
		"assistant", s.Assistant,
		"tool", s.Tool,
		"tool_calls", s.ToolCalls,
		"tool_names", s.ToolNames,
		"guard_texts", s.GuardTexts,
		"resumptions", s.Resumptions,
		"unique_call_sigs", s.UniqueCallSigs,
		"repeated_sigs", s.RepeatedSigs,
		"max_repeat", s.MaxRepeat,
		"top_repeat_sig", s.TopRepeatSig,
		"observed_pairs", s.ObservedPairs,
		"unique_observed_sigs", s.UniqueObservedSigs,
		"repeated_observed", s.RepeatedObserved,
		"max_observed_repeat", s.MaxObservedRepeat,
		"top_observed_sig", s.TopObservedSig,
		"last_observed_sig", s.LastObservedSig,
		"last_two_observed_same", s.LastTwoObservedSame,
		"last_role", s.LastRole,
		"last_tool_name", s.LastToolName,
		"last_call_sig", s.LastCallSig,
		"last_call_failed", s.LastCallFailed,
	}
}

// taskKeyR889 — стабильный (не секретный) ключ задачи: хеш первого настоящего
// user-сообщения. Нужен, чтобы связывать ходы одной задачи, не печатая текст.
func taskKeyR889(msgs []chatMessage) string {
	for _, m := range msgs {
		if !strings.EqualFold(strings.TrimSpace(m.Role), "user") {
			continue
		}
		s := strings.TrimSpace(m.Content)
		if s == "" || isTaskResumptionR887(s) {
			continue
		}
		sum := sha256.Sum256([]byte(s))
		return "task:" + hex.EncodeToString(sum[:8])
	}
	return ""
}

// ============================================================
// Кольцо последних трасс
// ============================================================

var turnTraceStoreR889 struct {
	mu     sync.Mutex
	latest *TurnTraceR889
	ring   []*TurnTraceR889
}

func publishTurnTraceR889(t *TurnTraceR889) {
	if t == nil {
		return
	}
	turnTraceStoreR889.mu.Lock()
	defer turnTraceStoreR889.mu.Unlock()
	turnTraceStoreR889.latest = t
	for _, x := range turnTraceStoreR889.ring {
		if x == t {
			// уже в кольце (Finish может вызваться дважды)
			return
		}
	}
	turnTraceStoreR889.ring = append(turnTraceStoreR889.ring, t)
	if len(turnTraceStoreR889.ring) > turnTraceRingMaxR889 {
		turnTraceStoreR889.ring = turnTraceStoreR889.ring[len(turnTraceStoreR889.ring)-turnTraceRingMaxR889:]
	}
}

func latestTurnTraceSnapshotR889() *turnTraceSnapshotR889 {
	turnTraceStoreR889.mu.Lock()
	t := turnTraceStoreR889.latest
	turnTraceStoreR889.mu.Unlock()
	if t == nil {
		return nil
	}
	s := t.Snapshot()
	return &s
}

func turnTraceRingSnapshotsR889(limit int) []turnTraceSnapshotR889 {
	turnTraceStoreR889.mu.Lock()
	ring := append([]*TurnTraceR889(nil), turnTraceStoreR889.ring...)
	turnTraceStoreR889.mu.Unlock()
	if limit <= 0 || limit > len(ring) {
		limit = len(ring)
	}
	out := make([]turnTraceSnapshotR889, 0, limit)
	for i := len(ring) - limit; i < len(ring); i++ {
		out = append(out, ring[i].Snapshot())
	}
	return out
}

// handleDebugLastTurnR889 — GET /api/v1/cppworker/debug/last-turn.
// ?all=1 — последние N (по умолчанию 10) ходов.
func handleDebugLastTurnR889(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "use GET")
		return
	}
	if r.URL.Query().Get("all") == "1" || r.URL.Query().Get("all") == "true" {
		limit := 10
		if raw := r.URL.Query().Get("limit"); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= turnTraceRingMaxR889 {
				limit = n
			}
		}
		traces := turnTraceRingSnapshotsR889(limit)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"version": turnTraceVersionR889,
			"count":   len(traces),
			"traces":  traces,
		})
		return
	}
	snap := latestTurnTraceSnapshotR889()
	if snap == nil {
		writeError(w, http.StatusNotFound, "no turn traces recorded yet")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"version": turnTraceVersionR889,
		"trace":   snap,
	})
}

// logTurnTraceFinishR889 — одна итоговая строка в лог (не вся трасса: она в
// /debug/last-turn). Содержит request_id и итог, чтобы связать с ответом.
func logTurnTraceFinishR889(t *TurnTraceR889) {
	if t == nil {
		return
	}
	s := t.Snapshot()
	var last string
	if len(s.Stages) > 0 {
		last = s.Stages[len(s.Stages)-1].Stage + "/" + s.Stages[len(s.Stages)-1].Event
	}
	logger.Get().Infow("R889: turn trace finished",
		"request_id", s.RequestID, "model", s.Model, "outcome", s.Outcome,
		"stages", len(s.Stages), "last", last, "task_key", s.TaskKey)
}

// traceFinishOnceR889 — defensively finish and log; вызывающий defer может
// сработать после summary, где Finish уже вызван.
func traceFinishOnceR889(t *TurnTraceR889, outcome string) {
	if t == nil {
		return
	}
	s := t.Snapshot()
	finalOutcome := outcome
	if finalOutcome == "" {
		finalOutcome = s.Outcome
	}
	if finalOutcome == "" || finalOutcome == "in_progress" {
		finalOutcome = "returned"
	}
	t.Stage("request", "finished", finalOutcome,
		"outcome", finalOutcome,
		"duration_ms", time.Since(s.StartedAt).Milliseconds(),
		"stages", len(s.Stages)+1,
	)
	t.Finish(finalOutcome)
	logTurnTraceFinishR889(t)
}

// traceTimingFieldsR892 — раздельные prefill/generation/load тайминги из
// финального кадра. tokenLatencyMs в /api/info — это duration/tokens, то есть
// в основном prefill; для оптимизации нужны именно эти поля.
func traceTimingFieldsR892(finalChunk map[string]interface{}) []interface{} {
	if finalChunk == nil {
		return nil
	}
	promptCount := int(traceInt64FieldR892(finalChunk["prompt_eval_count"]))
	evalCount := int(traceInt64FieldR892(finalChunk["eval_count"]))
	promptMs := traceInt64FieldR892(finalChunk["prompt_eval_duration"]) / int64(time.Millisecond)
	evalMs := traceInt64FieldR892(finalChunk["eval_duration"]) / int64(time.Millisecond)
	loadMs := traceInt64FieldR892(finalChunk["load_duration"]) / int64(time.Millisecond)
	totalMs := traceInt64FieldR892(finalChunk["total_duration"]) / int64(time.Millisecond)
	tps := 0.0
	if evalMs > 0 {
		tps = float64(evalCount) / (float64(evalMs) / 1000.0)
	}
	prefillPct := 0
	if totalMs > 0 {
		prefillPct = int(promptMs * 100 / totalMs)
	}
	return []interface{}{
		"prompt_eval_count", promptCount,
		"prompt_eval_ms", promptMs,
		"eval_count", evalCount,
		"eval_ms", evalMs,
		"load_ms", loadMs,
		"total_ms", totalMs,
		"generation_tps", tps,
		"prefill_share_pct", prefillPct,
	}
}

func traceInt64FieldR892(v interface{}) int64 {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int32:
		return int64(x)
	case int64:
		return x
	case uint:
		return int64(x)
	case uint32:
		return int64(x)
	case uint64:
		return int64(x)
	case float64:
		return int64(x)
	case float32:
		return int64(x)
	default:
		return 0
	}
}

// traceSummaryFieldsR889 — небольшой helper, чтобы summary-вызовы не дублировали
// список полей. Значения — только числа/строки/булевы.
func traceSummaryFieldsR889(x *toolsStreamRun, fullOutput, finalContent string, toolCalls []openAIToolCall,
	generatedTokens, budgetTokens int, duration time.Duration, reasoningOut string,
	doneReason interface{},
) []interface{} {
	fields := []interface{}{
		"streamed_content_bytes", *x.streamedBytes,
		"emitted_len", *x.emittedLen,
		"final_content_len", len(finalContent),
		"tool_calls", len(toolCalls),
		"done_reason", fmt.Sprint(doneReason),
		"raw_len", len(fullOutput),
		"generated_tokens", generatedTokens,
		"budget_tokens", budgetTokens,
		"elapsed_ms", duration.Milliseconds(),
		"tool_loop_breaker", x.toolLoopTripped,
		"tool_loop_signature", x.toolLoopSignature,
		"tool_loop_repeat_count", x.toolLoopRepeatCount,
		"thinking_len", len(reasoningOut),
		"chat_parse", x.parseActive,
		"chat_parse_format", x.parseFormat,
		"chat_parse_suppressed", x.parseSuppressed,
		"chat_parse_emitted_bytes", x.parseEmitted,
		"chat_parse_hidden_bytes", x.parseContentLen - x.parseEmitted,
	}
	if len(toolCalls) > 0 {
		names := make([]string, 0, len(toolCalls))
		for _, tc := range toolCalls {
			names = append(names, tc.Function.Name)
		}
		fields = append(fields, "tool_names", strings.Join(names, ","))
	}
	return fields
}
