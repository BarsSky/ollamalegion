package main

import (
	"context"
	"encoding/json"

	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// ============================================================
// Chat types (Ollama /api/chat)
// ============================================================

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// R66b (2026-09-22): тип изменён с []openAIToolCall на []ollamaToolCall.
	// Ollama-нативные клиенты (Cline CLI, ollama-python, ollama run) шлют и
	// ждут tool_calls[].function.arguments как JSON-ОБЪЕКТ, а не строку
	// (см. openai_types.go: ollamaToolCall принимает обе формы, отдаёт Ollama-форму).
	// Со старым типом запрос второго шага (assistant.tool_calls + tool-результат)
	// падал с 400 `cannot unmarshal object into ... Arguments of type string`.
	ToolCalls  []ollamaToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	Name       string           `json:"name,omitempty"`
	// R66b (2026-09-22): `tool_name` — имя инструмента в tool-сообщении.
	//
	// Ollama-нативная схема для сообщения с результатом инструмента:
	//   {"role":"tool","tool_name":"editor","content":"..."}
	// (OpenAI использует `name` + `tool_call_id`). Реальный Cline CLI 3.0.64 в
	// провайдере "ollama" шлёт ОБА поля: tool_call_id И tool_name — и на втором
	// шаге агентского цикла получал 400 `invalid JSON: json: unknown field
	// "tool_name"`, из-за чего цикл обрывался ровно после первого вызова
	// инструмента (файл создавался, но ответа клиент не получал).
	ToolName string `json:"tool_name,omitempty"`
	// R65d (2026-09-20): images в сообщении (Ollama vision-запросы).
	// До R65d строгий декодер отвечал 400 `unknown field "images"` на любой
	// vision-запрос из OpenWebUI/ollama run. Текстовая часть обрабатывается
	// как обычно; сами изображения требуют mmproj в C-bridge, поэтому пока
	// принимаются и логируются (не падаем — это важнее, чем 400).
	Images []string `json:"images,omitempty"`
	// 2026-07-01: reasoning-контент для reasoning-моделей (qwen3.5, deepseek-r1,
	// gemma-4 и т.п.). В OpenAI-совместимом формате называется `reasoning_content`,
	// в Ollama — `reasoning`. Используется при non-streaming ответе, чтобы клиенты
	// могли отображать think-блок и видимый ответ раздельно.
	Reasoning string `json:"reasoning,omitempty"`

	// R106 (2026-10-11): `thinking` — reasoning-ТЕКСТ ПРЕДЫДУЩЕГО ответа
	// ассистента, который клиент присылает ОБРАТНО в истории сообщений.
	//
	// `message.thinking` — каноническое имя reasoning-поля в Ollama API
	// (docs/architecture/balancer-cppworker-contract.md §4.1). Наши поверхности отдают
	// рассуждения под обоими именами: нативный /api/chat — `reasoning`
	// (handlers_chat.go:1070,1209), трансляция SSE→NDJSON балансера — `thinking`
	// (internal/balancer/llamacpp_translate_resp.go:970), /api/generate —
	// `thinking`. Cline нормализует ответ в своё поле `thinking` и при
	// ПРОДОЛЖЕНИИ СТАРОЙ СЕССИИ отправляет историю назад вместе с ним.
	// Строгий декодер (types.DecodeJSONRequest → DisallowUnknownFields,
	// pkg/types/contract_validation.go:71) отвечал на это
	//
	//	400 {"error":"invalid JSON: json: unknown field \"thinking\""}
	//
	// то есть продолжить сессию было нельзя вообще (живая жалоба 2026-10-11:
	// Cline → балансер :18080, модель qwen3.8-27b).
	//
	// Поле ПРИНИМАЕТСЯ и в промпт НЕ попадает — как и `reasoning` выше: промпт
	// собирается из role+content. Прокинуть thinking в chat template нельзя без
	// расширения bridge.ChatMessage (c/bridge/bridge.go:1272 — только Role и
	// Content), а предыдущие рассуждения большинство шаблонов и не рендерят.
	Thinking string `json:"thinking,omitempty"`

	// ReasoningContent — то же history-echo поле в OpenAI-написании. Клиенты с
	// одним кодом на оба API (и балансер в mixed-режиме) присылают историю в
	// OpenAI-форме и на /api/chat тоже; принимаем, чтобы не ловить тот же 400.
	ReasoningContent string `json:"reasoning_content,omitempty"`
}

type chatRequest struct {
	Model       string        `json:"model"`
	Messages    []chatMessage `json:"messages"`
	Stream      bool          `json:"stream"`
	Temperature *float64      `json:"temperature,omitempty"`
	MaxTokens   *int          `json:"max_tokens,omitempty"`
	NumCtx      *int          `json:"num_ctx,omitempty"`
	Tools       []openAITool  `json:"tools,omitempty"`

	// ===== R65d (2026-09-20): полный Ollama-набор полей =====================
	//
	// Аудит 2026-09-20 (находка 1.1) показал: балансер транслировал /api/chat в
	// /v1/chat/completions, но Ollama-поля терялись/отвергались. После R65d
	// Ollama-пути идут в cppworker НАТИВНО (см. internal/balancer/
	// llamacpp_native_path.go), поэтому этот обработчик обязан принимать всё,
	// что реально шлют Ollama-клиенты (OpenWebUI, ollama run/python, Cline в
	// ollama-режиме), — иначе строгий декодер ниже отвечает 400
	// `unknown field "options"`.
	//
	// Options переиспользует generateOptions (types.go:11-30) — единый источник
	// истины для Ollama options.*. До R65d набор жил только в /api/generate, из-за
	// чего /api/chat молча терял top_k/repeat_penalty/seed/min_p/mirostat*.
	Options generateOptions `json:"options"`

	// KeepAlive — Ollama-семантика времени жизни модели ("5m", "0", "-1").
	// До R65d /api/chat его вообще не принимал → клиент не мог ни выгрузить
	// модель, ни продлить её жизнь.
	KeepAlive json.RawMessage `json:"keep_alive,omitempty"`

	// Format — "json", "" (свободный текст) ИЛИ объект JSON-схемы
	// (structured outputs). RawMessage, потому что Ollama допускает оба типа.
	Format json.RawMessage `json:"format,omitempty"`

	// Grammar — R862 (2026-12-07): GBNF-грамматика структурированного вывода.
	// До R862 поле принималось ради совместимости и терялось: агент, просивший
	// JSON/tool-call по грамматике, получал свободный текст.
	Grammar *string `json:"grammar,omitempty"`

	// LogitBias — R862: смещения логитов по токенам (OpenAI-совместимо,
	// ключи — id токенов). Применяется мостом первым фильтром сэмплеров.
	LogitBias map[string]float64 `json:"logit_bias,omitempty"`

	// Think — включить/выключить reasoning у thinking-моделей (qwen3, gemma-4,
	// deepseek-r1). Может быть bool или строкой ("low"/"medium"/"high").
	Think json.RawMessage `json:"think,omitempty"`

	// System/Template/Raw — Ollama-семантика переопределения промпта.
	System   string `json:"system,omitempty"`
	Template string `json:"template,omitempty"`
	Raw      bool   `json:"raw,omitempty"`

	// Truncate — обрезать историю, чтобы влезть в контекст (Ollama >= 0.1.x).
	Truncate *bool `json:"truncate,omitempty"`

	// Options для logprobs (Ollama 0.9+). Принимаем, чтобы не падать 400;
	// фактическая выдача logprobs зависит от поддержки в C-bridge.
	Logprobs    *bool `json:"logprobs,omitempty"`
	TopLogprobs *int  `json:"top_logprobs,omitempty"`

	// ToolChoice — R66b (2026-09-22): управление выбором инструмента в
	// Ollama-нативном /api/chat ("auto" | "none" | "required" | {"type":"function",...}).
	//
	// Это НЕ поле Ollama-протокола, но реальный Cline CLI (провайдер "ollama",
	// v3.0.63) ВСЕГДА шлёт его вместе с tools[] — зафиксировано захватом payload'а
	// в scripts/mock_capture_server.js:
	//
	//	{"model":..., "messages":[...], "options":{"num_ctx":32768},
	//	 "tools":[...25 функций...], "tool_choice":"auto", "stream":true}
	//
	// До этого фикса строгий декодер отвечал 400 `invalid JSON: json: unknown
	// field "tool_choice"`, Cline получал "Bad Request" на первой же итерации
	// (6 ретраев → agent_error) и не мог вызвать НИ ОДИН инструмент, то есть
	// клиент был полностью неработоспособен против cppworker.
	//
	// Семантика: "none" — tools не инжектятся в system prompt и tool_calls не
	// парсятся (клиент явно просит ответ без инструментов); "auto"/"required"/
	// конкретная функция — прежнее поведение (llama.cpp сам решает по grammar,
	// см. c/llama.cpp/common/chat.cpp: common_chat_tool_choice_parse_oaicompat).
	// OpenAI-путь /v1/chat/completions уже принимал это поле (handlers_openai.go:99).
	ToolChoice json.RawMessage `json:"tool_choice,omitempty"`

	// MaxOutputTokens — R69 (2026-09-23): реальный Cline (VS Code extension +
	// CLI, провайдер "ollama") шлёт ЭТО поле вместе с tools[] — как и
	// tool_choice в R66b. Ollama-протокол такого поля не знает (у него
	// options.num_predict), но строгий декодер отвечал
	//   400 {"error":"invalid JSON: json: unknown field \"max_output_tokens\""}
	// на каждом запросе: клиент показывал ошибку и не мог выполнить ни одного
	// действия (скриншот пользователя 2026-09-23).
	//
	// Принимаем как алиас: используется, если клиент НЕ задал num_predict
	// (options.num_predict) и max_tokens (top-level).
	MaxOutputTokens *int `json:"max_output_tokens,omitempty"`

	// ReasoningBudget — R784 (2026-11-27): сколько токенов модель имеет права
	// думать. -1/отсутствует = выключено (поведение до R784), 0 = закрыть блок
	// немедленно, N > 0 = бюджет. По исчерпании бюджетa генерация ПРИНУДИТЕЛЬНО
	// выдаёт маркер закрытия блока, и остаток num_predict достаётся ответу —
	// так же, как llama.cpp `--reasoning-budget`. Это не «отключить
	// размышления»: они остаются, но перестают съедать весь ответ.
	ReasoningBudget *int `json:"reasoning_budget,omitempty"`

	// _keepAliveDuration — результат parseKeepAlive(req.KeepAliveRaw); не из JSON.
	_keepAliveDuration time.Duration `json:"-"`
}

// toolsDisabledByChoice — true, если клиент явно запретил инструменты// (`tool_choice:"none"`). Все прочие значения ("auto", "required", объект
// конкретной функции, отсутствие поля, невалидный JSON) означают «инструменты
// разрешены» — так же ведёт себя upstream llama.cpp.
func toolsDisabledByChoice(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		// Объект {"type":"function",...} или что-то ещё — инструменты разрешены.
		return false
	}
	return strings.EqualFold(strings.TrimSpace(s), "none")
}

type chatResponse struct {
	Model         string      `json:"model"`
	CreatedAt     string      `json:"created_at"`
	Message       chatMessage `json:"message"`
	Done          bool        `json:"done"`
	TotalDuration int64       `json:"total_duration,omitempty"`
	// R176 (2026-10-19): СОСТАВ ОТВЕТА нативной поверхности.
	//
	// ЧЕГО НЕ ХВАТАЛО. Не-стрим `/api/chat` отдавал model/created_at/message/done/
	// total_duration — и ни одного счётчика токенов, хотя в стриме финальный чанк
	// их отдаёт (см. ниже по файлу), а `/api/generate` отдаёт. Клиенты (OpenWebUI,
	// Cline, localai-совместимые) считают по ним цену и скорость ответа: без полей
	// «tokens/s» в UI не из чего построить, и это ровно та жалоба, из-за которой
	// разбирались с «нереальной скоростью».
	//
	// ЧЕСТНО О ГРАНИЦАХ. Счётчики здесь — результат токенизации текста (тем же
	// токенизатором модели), а не внутренние счётчики llama.cpp: мост в не-стрим
	// пути их не возвращает. Длительностей (eval_duration/prompt_eval_duration) не
	// выдумываем: в не-стриме мы их не измеряем, а подставить total_duration значило
	// бы соврать (клиент получил бы «tokens/s», посчитанный непонятно от чего).
	PromptEvalCount int    `json:"prompt_eval_count,omitempty"`
	EvalCount       int    `json:"eval_count,omitempty"`
	DoneReason      string `json:"done_reason,omitempty"`
}

// effectiveToolName — имя инструмента в tool-сообщении: `name` (OpenAI) или
// `tool_name` (Ollama). R66b: нужно потому, что Ollama-клиенты (Cline CLI,
// ollama-python) заполняют именно `tool_name`.
func (m chatMessage) effectiveToolName() string {
	if m.Name != "" {
		return m.Name
	}
	return m.ToolName
}

// ============================================================
// Chat handler
// ============================================================

func handleChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	var req chatRequest
	// R106c (2026-10-12): КЛИЕНТСКОЕ декодирование — терпимое.
	//
	// Раньше здесь стоял строгий декодер (DisallowUnknownFields), и любой
	// незнакомый ключ давал 400 «invalid JSON: json: unknown field "…"»: у
	// OpenWebUI — options.use_mmap / num_gpu / num_thread из advanced params, у
	// Cline — tool_choice/tool_name/max_output_tokens, у истории сессии —
	// thinking/reasoning_content. Настоящая Ollama такие поля игнорирует;
	// теперь так делаем и мы (имена полей пишем в Debug-лог).
	if err := decodeClientJSON(r, types.MaxStreamingBodyBytes, &req, "handleChat"); err != nil {
		switch {
		case errors.Is(err, types.ErrBodyEmpty):
			writeError(w, http.StatusBadRequest, "empty request body")
		case errors.Is(err, types.ErrBodyTooLarge):
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		default:
			writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		}
		return
	}
	if req.Model == "" {
		writeError(w, http.StatusBadRequest, "model is required")
		return
	}
	if len(req.Messages) == 0 {
		writeError(w, http.StatusBadRequest, "messages array is required")
		return
	}

	// InFlight counter: защищает активные запросы от reload-обрыва.
	if req.Model != "" && backend.InFlight() != nil {
		backend.InFlight().Inc(req.Model)
		defer backend.InFlight().Dec(req.Model)
	}

	// Round 18 P0.3 (2026-08-04): per-user parallel admission (fair-share).
	// 0 = unlimited (default, backward-compat). Слот acquire ДО model load —
	// иначе 100 параллельных запросов вызовут 100 model load'ов до отказа.
	userID := getUserID(r)
	if max := maxParallelPerUser(); max > 0 {
		if !backend.UserTracker().TryAcquire(userID, max) {
			logger.Get().Warnw("handleChat: user exceeded MaxParallelPerUser",
				"user_id", userID, "max", max, "model", req.Model, "remote", r.RemoteAddr)
			writeError(w, http.StatusTooManyRequests,
				fmt.Sprintf("user %q exceeded MaxParallelPerUser=%d (in-flight requests). Wait for current requests to complete.",
					userID, max))
			return
		}
		defer backend.UserTracker().Release(userID)
	}

	// Round 18 P0.2 (2026-08-03): per-request cancel tracking for /api/cancel.
	// ВАЖНО: используем helper setupCancelTracking, который re-bind r к child context —
	// без этого writeChatStreamResponse будет смотреть на parent (r.Context()) и не увидит
	// отмену через /api/cancel (фикс первого P0.2-бага).
	r, requestID, cancelCleanup := setupCancelTracking(r, req.Model, "cppworker-gpu", "chat")
	defer cancelCleanup()
	// R493-12a: ячейка «сколько ушло на загрузку модели» на этот запрос.
	r = r.WithContext(withLoadScopeR493(r.Context()))
	// R889: детерминированная трасса хода. Создаём после request_id и до любой
	// сборки промпта; finish — отдельным defer, чтобы трасса осталась даже на
	// раннем return (ошибка загрузки/декодирования уже прошла, но валидация
	// модели/картинок — ещё нет).
	turnTraceR889 := newTurnTraceR889(requestID, req.Model, "/api/chat", req.Messages)
	r = r.WithContext(withTurnTraceR889(r.Context(), turnTraceR889))
	defer traceFinishOnceR889(turnTraceR889, "")
	turnTraceR889.Stage("request", "received", "ok",
		"stream", req.Stream,
		"messages", len(req.Messages),
		"tools", len(req.Tools),
		"tool_choice", strings.TrimSpace(string(req.ToolChoice)),
		"n_ctx_option", req.Options.NumCtx,
		"max_tokens", req.MaxTokens,
		"num_predict", req.Options.NumPredict,
		"client_ip", clientIPR899(r),
		"client_ua", clientUAR899(r),
	)
	// R890: классификация хода. R891 добавляет ПРИМЕНЕНИЕ решения (clean reset /
	// terminal) под отдельным флагом CPPWORKER_TURN_RESET. Классифицируем и при
	// включённом R891, даже если shadow-режим R890 выключен: решение нужно.
	effectiveMsgsR891 := req.Messages
	var policyDecisionR890 turnPolicyDecisionR890
	if turnPolicyModeR890() != turnPolicyOffR890 || turnResetModeR891() == turnResetOnR891 {
		policyDecisionR890 = classifyTurnPolicyR890(req.Messages)
		policyDecisionR890.Mode = turnPolicyModeR890()
		recordTurnPolicyR890(turnTraceR889, policyDecisionR890, requestID)
	}
	// R898: full-history guard анализирует ИСХОДНУЮ историю до reset и до
	// вызова модели. Так он видит A/B-цикл, который R776 после reset уже не
	// видит. Это не terminal: история не переписывается.
	if guardMode := loopGuardModeR898(); guardMode != loopGuardOffR898 {
		guardDecision := detectLoopR898(req.Messages)
		action := "none"
		if guardDecision.Trip {
			action = "shadow"
			if guardMode == loopGuardOnR898 {
				action = "stop"
			}
		}
		turnTraceR889.Stage("loop_guard", "precheck", action,
			append([]interface{}{"mode", guardMode, "action", action}, guardDecision.fields()...)...)
		logLoopGuardR898(requestID, guardDecision, guardMode, action)
		if guardDecision.Trip && guardMode == loopGuardOnR898 {
			turnTraceR889.Stage("response", "guard", "loop_guard",
				"reason", guardDecision.Reason, "period", guardDecision.Period,
				"tool_names", guardDecision.ToolNames)
			turnTraceR889.Finish("loop_guard")
			writeLoopGuardR898(w, r, req)
			return
		}
	}
	if turnResetModeR891() == turnResetOnR891 {
		resetMsgsR891, resetOutR891 := applyTurnResetR891(req.Messages, policyDecisionR890)
		turnTraceR889.Stage("turn_reset", "decided", resetOutR891.Action, resetOutR891.fields()...)
		logTurnResetR891(requestID, resetOutR891)
		if resetOutR891.Terminal {
			writeTerminalR891(w, r, req)
			return
		}
		if resetOutR891.Action != resetActionNoneR891 {
			effectiveMsgsR891 = resetMsgsR891
		}
	}
	logger.Get().Debugw("handleChat: cancel tracking enabled",
		"request_id", requestID, "model", req.Model, "user_id", userID)

	// Ленивая загрузка модели
	// R83-политика (2026-10-01): окно загрузки = num_ctx запроса (если клиент
	// его указал). Раньше lazy-load брал окно из env/профиля, и клиент получал
	// модель с чужим окном, после чего шли «перезагрузки под клиента».
	//
	// R493-12a (2026-11-12): загрузка измеряется и уезжает в контекст запроса —
	// живой замер показал 40 с ожидания, которых не было ни в одном поле
	// статистики (клиент видел total_duration 1.37 с).
	actualModel, err := loadModelMeasuredR493(r.Context(), req.Model, req.Options.NumCtx)
	if err != nil {
		// R119 (2026-10-15): 503 «грузится» / 404 «нет файла» / 500 «поломка» —
		// одна точка перевода, см. writeModelLoadError. До этого ЛЮБАЯ причина
		// уходила как 500 с пустым телом.
		writeModelLoadError(w, req.Model, err)
		return
	}
	// Заголовок — до первой записи тела: после Flush он уже не уйдёт.
	markLoadHeaderR493(w, r.Context())

	// R442: дамп того, что ПРИСЛАЛ клиент (messages/tools после декодирования).
	if debugRequestDumpEnabledR442() {
		if data, mErr := json.Marshal(req); mErr == nil {
			dumpRequestBodyR442(req.Model, "/api/chat", data)
		}
	}

	// Inject tool definitions into system prompt if tools are provided
	// (R66b: ...и клиент не запретил инструменты через tool_choice:"none").
	//
	// R434 (2026-11-05): здесь БОЛЬШЕ НЕ дописываем преамбулу в system. Инструменты
	// уходят в сборку промпта (promptOpts.Tools) и сначала пробуются в самом chat
	// template; текстовая преамбула добавляется только если шаблон их не отрисовал.
	toolsEnabled := len(req.Tools) > 0 && !toolsDisabledByChoice(req.ToolChoice)
	// R891: в шаблон уходит либо исходная история, либо clean reset/continuation.
	// req.Messages оставляем исходным для request-дампа и аудита.
	msgs := effectiveMsgsR891

	// Собираем prompt через GGUF chat template (если доступен)
	// ApplyChatTemplate использует tokenizer.chat_template из GGUF метаданных,
	// что гарантирует корректную токенизацию и избегает segfault при ручной сборке.
	//
	// R66b (2026-09-22): per-request think / format. Раньше оба поля
	// принимались, но ни на что не влияли: reasoning зависел только от
	// глобального config.EnableReasoning, а format игнорировался полностью.
	promptOpts := chatPromptOptions{
		JSONMode:   formatWantsJSON(req.Format),
		JSONSchema: jsonSchemaText(req.Format),
		Trace:      turnTraceR889,
	}
	// R434 (2026-11-05): инструменты передаём В СБОРКУ ПРОМПТА, а не вставляем в
	// system заранее: решение «шаблон нарисовал секцию инструментов сам» или
	// «нужна текстовая преамбула» принимается там, по факту рендера шаблона.
	if toolsEnabled {
		promptOpts.Tools = req.Tools
		promptOpts.ToolChoice = req.ToolChoice
	}
	if thinkOn, thinkExplicit := thinkEnabledFromRaw(req.Think); thinkExplicit {
		promptOpts.ReasoningOverride = &thinkOn
	}
	// R248/B3: картинки. Payload'ы валидируются ДО сборки промпта, а маркер
	// проектора вставляется в сообщения — тогда chat template увидит текст с
	// маркером на месте каждой картинки, и тот же порядок уйдёт в мост.
	var visionImages [][]byte
	if payloads := chatImages(msgs); len(payloads) > 0 {
		decoded, verr := decodeVisionImages(payloads)
		if verr != nil {
			writeVisionError(w, req.Model, verr)
			return
		}
		if !backend.VisionCapable(actualModel) {
			writeVisionError(w, req.Model,
				fmt.Errorf("vision_not_supported: model %s is loaded without mmproj", actualModel))
			return
		}

		marker := backend.MMProjMarker(actualModel)
		if marker == "" {
			writeVisionError(w, req.Model,
				fmt.Errorf("vision_not_supported: model %s has no media marker", actualModel))
			return
		}
		visionImages = decoded
		msgs = injectMediaMarkers(msgs, marker)
	}
	prompt, err := buildChatPromptWithOptions(msgs, actualModel, promptOpts)
	// R442: дамп СОБРАННОГО промпта — по нему видно, попал ли в модель результат
	// инструмента и нет ли дублей.
	if err == nil && prompt != "" && debugPromptDumpEnabledR442() {
		dumpPromptToFileR442(actualModel, "/api/chat", prompt)
	}
	if err != nil {
		logger.Get().Errorw("handleChat: failed to build prompt", "model", req.Model, "error", err)
		writeError(w, http.StatusInternalServerError, "chat prompt error: "+err.Error())
		return
	}

	logger.Get().Debugw("handleChat: assembled prompt",
		"model", req.Model,
		"messages_count", len(msgs),
		"prompt_len", len(prompt),
		"has_tools", toolsEnabled,
		"json_mode", promptOpts.JSONMode,
		"think_override", promptOpts.ReasoningOverride,
		"stream", req.Stream)

	genReq := buildGenerateRequestFromChat(req, prompt)

	params := buildGenerationParams(genReq)
	// R891: на нативном /api/chat, в отличие от OpenAI-пути, политика
	// tool-followup greedy раньше не применялась. На ходе с результатом
	// инструмента включаем её и здесь: это не «лечение цикла», а корректность
	// сэмплинга (R248).
	toolFollowupGreedyR891 := false
	if toolsEnabled && hasToolResultForLastCall(msgs) {
		toolFollowupGreedyR891 = applyToolFollowupDeterminism(msgs, &params, req.Temperature != nil)
		if toolFollowupGreedyR891 {
			logger.Get().Infow("tool follow-up: greedy for determinism (native /api/chat)",
				"model", req.Model, "request_id", requestID,
				"temperature", params.Temperature, "top_p", params.TopP, "top_k", params.TopK)
		}
	}
	// R891 (диагностика): Cline шлёт options.temperature=0, верхнего поля нет.
	// Нативный normalizeGenerateRequest трактует 0 как «не задано» → в params
	// попадает default 0.7. Пишем это в трассу, чтобы не выяснять по коду.
	tempSourceR891 := "default"
	if req.Temperature != nil {
		tempSourceR891 = "request_top_level"
	} else if req.Options.Temperature != 0 {
		tempSourceR891 = "options_nonzero"
	}
	turnTraceR889.Stage("sampling", "resolved", "ok",
		"temperature", params.Temperature,
		"top_p", params.TopP,
		"top_k", params.TopK,
		"repeat_penalty", params.RepeatPenalty,
		"seed", params.Seed,
		"options_temperature", req.Options.Temperature,
		"options_top_p", req.Options.TopP,
		"top_level_temperature_set", req.Temperature != nil,
		"temperature_source", tempSourceR891,
		"tool_result_for_last_call", hasToolResultForLastCall(msgs),
		"tool_followup_greedy", toolFollowupGreedyR891,
		"tool_followup_policy", func() string {
			if toolFollowupGreedyR891 {
				return "native:greedy_applied"
			}
			return "native:not_applied"
		}(),
	)
	// Round 6 #6: прокидываем HasTools=true чтобы увеличить резерв токенов
	// под tools-prompt в n_ctx clamp (для Ollama-пути), как и в Round 4 для
	// OpenAI handlers. Без этого tools-запросы получают 1024 токен резерва →
	// n_ctx overflow → reload-loop → 413.
	ApplyCppCtxHeaderWithOptions(r, &params, CppCtxApplyOptions{
		HasTools: toolsEnabled,
	})
	// Antiprompts для gemma/non-gemma
	params.Antiprompts = append(params.Antiprompts, defaultAntipromptsForModel(actualModel)...)
	logger.Get().Debugw("handleChat: antiprompts",
		"model", req.Model, "count", len(params.Antiprompts),
		"antiprompts", params.Antiprompts)

	// R783 (2026-11-27): бюджет под размышления. Размышления тратят ТОТ ЖЕ
	// num_predict и идут первыми, поэтому клиентский «короткий» бюджет при
	// reasoning ON означает не короткий ответ, а ПУСТОЙ (живой замер:
	// think:true + num_predict=400 → 1752 символа размышлений, 0 видимого
	// ответа).
	//
	// R784: если задан ЯВНЫЙ бюджет размышлений (поле запроса или env), он
	// решает ту же задачу точнее — по исчерпании блок закрывается принудительно,
	// и n_predict поднимать не нужно (клиентский бюджет соблюдается дословно).
	// Поэтому подъём из R783 включается только когда бюджет размышлений выключен.
	reasoningOnR783 := requestReasoningMode(actualModel, promptOpts)
	budgetR784, budgetSourceR784 := resolveReasoningBudgetR784(req.ReasoningBudget, reasoningOnR783)
	if applyReasoningBudgetToParamsR784(&params, budgetR784, prompt, reasoningOnR783) {
		logger.Get().Infow("reasoning budget armed (R784)",
			"surface", "/api/chat", "model", actualModel,
			"budget", budgetR784, "source", budgetSourceR784,
			"starts_inside", params.ReasoningStartsInside,
			"n_predict", params.NPredict)
	} else if raised, ok := raiseBudgetForReasoningR783(params.NPredict, reasoningOnR783); ok {
		logReasoningBudgetRaisedR783("/api/chat", actualModel, params.NPredict, raised)
		params.NPredict = raised
	}

	// Round 26 v0.5.13: n_ctx overflow detection + X-Model-Context-Warning.
	// Проверяем, помещается ли prompt + n_predict в n_ctx. Если нет —
	// 1) корректируем n_predict чтобы избежать overflow (Round 18 retry-loop)
	// 2) ставим X-Model-Context-Warning header чтобы клиент (OpenWebUI/Cline/Hermes)
	//    мог показать предупреждение пользователю ДО обрыва ответа.
	// Это объясняет cutoff-баг из Round 26: при длинной беседе prompt > n_ctx,
	// reload-loop после 3 попыток → 413 + abrupt stop.
	warning, adjustedNPredict := ComputeContextWarning(actualModel, prompt, params.NPredict, params.NCtxOverride)
	if warning.NPredict != params.NPredict {
		logger.Get().Warnw("handleChat: clamping n_predict to fit n_ctx",
			"model", req.Model, "old_n_predict", params.NPredict,
			"new_n_predict", warning.NPredict, "n_ctx", warning.NCtx,
			"prompt_tokens", warning.PromptTokens, "used_pct", warning.UsedPercent)
		params.NPredict = warning.NPredict
	}
	_ = adjustedNPredict
	SetContextWarningHeader(w, warning)
	turnTraceR889.Stage("prompt", "built", "ok",
		"prompt_chars", len(prompt),
		"input_messages", len(msgs),
		"tools_enabled", toolsEnabled,
		"tools", len(req.Tools),
		"json_mode", promptOpts.JSONMode,
		"n_predict", params.NPredict,
		"n_ctx_warning", warning.NCtx,
		"prompt_tokens_warning", warning.PromptTokens,
		"used_pct", int(warning.UsedPercent),
	)

	// R65d (2026-09-20): применяем keep_alive, как это делает /api/generate
	// (handlers_generate.go:353-355). До R65d /api/chat не принимал keep_alive
	// вообще, поэтому клиент (OpenWebUI, ollama run) не мог ни выгрузить модель
	// ("0"), ни продлить её жизнь ("5m") — модель жила по дефолту cppworker.
	//
	// req._keepAliveDuration заполняется в buildGenerateRequestFromChat.
	// Семантика applyKeepAlive: 0 → UnloadModel, >0 → UpdateLastUsed(+dur).
	defer func() {
		applyKeepAlive(actualModel, genReq._keepAliveDuration)
	}()

	// R248/B3: image-запросы стримингуются буферизованно (префилл libmtmd
	// синхронный): считаем ответ и отдаём валидным NDJSON из двух чанков —
	// content + done. Вместо прежнего отказа 400 на stream+картинку.
	if len(visionImages) > 0 && req.Stream {
		result, verr := generateBufferedOrImages(r.Context(), actualModel, prompt, params, toolsEnabled, visionImages)
		if verr != nil {
			if handleInferenceError(w, verr) {
				return
			}
			writeCppWorkerErrorWithBridgeInfo(w, http.StatusInternalServerError, "vision generate failed", verr)
			return
		}
		writeChatNDJSONFromResult(w, r, req.Model, result)
		return
	}

	dispatchPathR889 := "buffered"
	if req.Stream {
		dispatchPathR889 = "text_stream"
		if toolsEnabled || promptOpts.JSONMode {
			dispatchPathR889 = "tools_stream"
		}
	}
	turnTraceR889.Stage("dispatch", "selected", "ok",
		"path", dispatchPathR889, "stream", req.Stream,
		"tools", toolsEnabled, "json_mode", promptOpts.JSONMode)
	if req.Stream {
		// При stream=true && tools!=[] стримим токены как обычно, но накапливаем
		// полный output параллельно. После завершения генерации проверяем tool_calls
		// и эмитим финальный чанк с done:true + message.tool_calls при необходимости.
		// Раньше здесь был bug: cppworker возвращал non-streaming JSON через writeJSON,
		// что ломало OpenWebUI (он ждал NDJSON чанки).
		//
		// R66b: JSON-режим (format:"json"/схема) идёт через ТОТ ЖЕ буферизованный
		// путь, что и tools: снять markdown-обёртку ```json ... ``` можно только
		// зная весь ответ целиком, поэтому для format:json поток отдаётся двумя
		// чанками (content + done) — это валидный Ollama NDJSON, клиенты
		// (OpenWebUI, ollama-python, Cline) его принимают.
		if toolsEnabled || promptOpts.JSONMode {
			// R406: альтернативный промпт БЕЗ размышлений — аварийный выход,
			// когда модель потратила весь клиентский бюджет на thinking и не
			// сказала ни слова. Строим из тех же сообщений (tools уже внедрены)
			// через native chat template c enable_thinking=false: LEGACY-путь
			// оставил бы thinking включённым по умолчанию шаблона.
			promptNoThink := ""
			if toolsEnabled {
				promptNoThink = buildChatPromptNoThinkingR406(msgs, actualModel)
			}
			writeChatStreamResponseWithTools(w, r, actualModel, prompt, params, promptOpts.JSONMode, promptOpts.ReasoningOverride, req.Tools, promptNoThink, clientSetOutputLimitChat(req.MaxTokens, req.Options.NumPredict), msgs, reasoningOnR783)
			return
		}
		writeChatStreamResponse(w, r, actualModel, prompt, params, promptOpts.ReasoningOverride, noThinkingPromptForRetryR783(actualModel, msgs, promptOpts))
		return
	}

	start := time.Now()
	hasTools := toolsEnabled
	result, err := generateBufferedOrImages(r.Context(), actualModel, prompt, params, hasTools, visionImages)
	// 2026-06-25: записываем snapshot последнего inference для endpoint /debug/last-prompt.
	// Это помогает диагностировать случаи "prompt_exceeds_context" в Cline/OpenWebUI.
	// Round 16 P2 fix (2026-07-30): closure form (consistent со всеми другими endpoints).
	defer func() {
		recordLastPromptFromError(actualModel, "/api/chat", prompt, &params, hasTools, err)
	}()
	if err != nil {
		// 2026-06-24: PromptExceedsNCtxError → HTTP 413 (см. inference.go).
		if handleInferenceError(w, err) {
			return
		}
		// Специальная обработка reload-loop-limit (HTTP 413 с понятным message).
		if rllErr, ok := err.(*ReloadLoopLimitError); ok {
			writeReloadLoopLimitResponse(w, rllErr)
			return
		}
		statusCode := http.StatusInternalServerError
		if info := bridge.GetLastErrorInfo(); info.Code == bridge.ErrCodeNCtxNeedsReload || info.Code == bridge.ErrCodePromptTooLong || info.Code == bridge.ErrCodeBadRequest {
			statusCode = http.StatusBadRequest
		}
		writeCppWorkerErrorWithBridgeInfo(w, statusCode, "chat generate failed", err)
		return
	}
	duration := time.Since(start)

	// Parse tool_calls from output if tools were provided
	resp := chatResponse{
		Model:     req.Model,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Message: chatMessage{
			Role:    "assistant",
			Content: result.Output,
		},
		Done:          true,
		TotalDuration: duration.Nanoseconds(),
		// R176: счётчики токенов и причина завершения - состав, по которому клиент
		// считает цену и скорость. Считаем токенизатором модели; длительности не
		// выдумываем (в не-стриме не измеряем).
		PromptEvalCount: countTokensSafe(actualModel, prompt),
		EvalCount:       countTokensSafe(actualModel, result.Output),
		// R394: пересчитывается ниже по факту бюджета — «stop» здесь только
		// значение по умолчанию, а не утверждение о причине.
		DoneReason: "stop",
	}
	// R106c (2026-10-12): reasoning отделяем ВСЕГДА, в том числе при tools.
	//
	// ЖИВОЙ ДЕФЕКТ: с включёнными размышлениями gemma-4 отвечает
	//	<|channel>thought … <channel|>[{"name":"read_files", …}]
	// Раньше развилка была «toolsEnabled → parse tool_calls, иначе → split
	// reasoning», поэтому при tools thinking вообще не отделялся: он оставался в
	// message.content, а parseToolCallsFromOutput получал строку с
	// thinking-префиксом и часто не находил вызов. Cline показывал «команду
	// инструмента в квадратных скобках» и инструмент не вызывался.
	output := result.Output
	if rsn, cnt, has := SplitReasoningContentFromPrompt(prompt, output); has {
		resp.Message.Reasoning = rsn
		// R108 (2026-10-13): каноническое имя поля в Ollama — `thinking`
		// (docs/architecture/balancer-cppworker-contract.md §4.1). Отдаём оба имени:
		// `thinking` понимают Ollama-клиенты (Cline/OpenWebUI), `reasoning`
		// остаётся для обратной совместимости с прежними сборками.
		resp.Message.Thinking = rsn
		output = cnt
	}
	if toolsEnabled {
		// R113: схема инструментов запроса — для приведения arguments к объекту.
		if calls := parseToolCallsForRequest(output, req.Tools); len(calls) > 0 {
			// R440: дамп исходящих аргументов (CPPWORKER_DEBUG_TOOL_ARGS=1).
			logOutgoingToolCalls(actualModel, "/api/chat(nonstream)", calls, output)
			resp.Message.ToolCalls = ollamaToolCallsFromOpenAI(calls)
			resp.Message.Content = ""
		} else {
			// R106c (2026-10-12): чистим хвостовые служебные токены шаблона и в
			// NON-STREAM пути. Живой ответ на простой вопрос выглядел как
			// «ок<end_of_turn>»: cleanFinalContent вызывался только в
			// streaming-ветке, поэтому токен gemma-шаблона оставался в content.
			//
			// R113: плюс вырезаем разметку нераспознанного вызова — она не ответ
			// (в content клиента ей места нет).
			// R430 (2026-11-04): и режем по НАЧАЛУ разметки. Раньше здесь стоял
			// только stripToolCallMarkup, а он не знает переэкранированную форму
			// (`\"name\"`) и питоновскую `call:NAME(` — живая проба вернула в
			// content `[[{\"function\":{\"name\":\"editor\"…`. Теперь клиенту
			// достаётся проза + пояснение «вызов не выполнен», а сырой вывод
			// сохраняется в диагностику (R427).
			content, unparsedMarkup := nonStreamVisibleContentR430(output)
			resp.Message.Content = content
			if unparsedMarkup {
				recordUnparsedCapture(req.Model, "/api/chat", "nonstream_markup",
					result.Output, output, 0, resp.EvalCount, params.NPredict, req.Tools)
			}
		}
	} else {
		resp.Message.Content = cleanFinalContent(output)
	}

	// R66b: format:"json" — снимаем markdown-обёртку ```json ... ```, иначе
	// клиент, который делает json.Unmarshal на content, получает ошибку
	// парсинга (раньше поле format игнорировалось целиком).
	if promptOpts.JSONMode {
		resp.Message.Content = stripJSONFence(resp.Message.Content)
	}

	// R66b: think=false — клиент явно не хочет видеть рассуждения. Модель может
	// всё равно вернуть <think>/<reasoning> блок (native template), поэтому
	// вырезаем его из content и НЕ отдаём в message.reasoning.
	// R314: сколько символов размышлений пришло — считаем ДО того, как их скроют
	// (think=false). Нужно для пояснения ниже: клиент должен узнать, что видимого
	// текста нет именно потому, что бюджет ушёл в размышления.
	reasoningCharsForNotice := len([]rune(strings.TrimSpace(resp.Message.Thinking)))
	if reasoningCharsForNotice == 0 {
		reasoningCharsForNotice = len([]rune(strings.TrimSpace(resp.Message.Reasoning)))
	}

	if promptOpts.ReasoningOverride != nil && !*promptOpts.ReasoningOverride {
		if r, c, has := SplitReasoningContent(resp.Message.Content); has {
			resp.Message.Content = c
			resp.Message.Reasoning = ""
			resp.Message.Thinking = ""
			_ = r
		}
	}

	// R314 (2026-10-30): пустой ответ, когда весь бюджет ушёл в размышления.
	//
	// ЖИВОЙ ФАКТ. /api/chat (gemma-4, reasoning включён, num_predict=160) вернул
	// content:"" и 592 символа в message.thinking при done_reason:"length". Для
	// клиента это «пустой ответ»: Cline показывает «Model returned empty
	// response», оператор идёт искать поломку. У OpenAI-поверхности такое
	// пояснение есть с R261, но нативная поверхность идёт passthrough'ом и его
	// не получала.
	//
	// ПОЧЕМУ ПОСЛЕ think=false: при явном «не показывай размышления» ответ тоже
	// остаётся пустым, и объяснить это надо тем же текстом — иначе клиент с
	// think=false получает ровно то же молчание. Признак «размышления были»
	// считаем ДО того, как их скрыли.
	// R394 (2026-11-04): причина остановки в НЕ-стриме тоже обязана быть честной.
	//
	// Видимый ответ для правила берём ДО подстановки пояснения (R314 ниже):
	// пояснение — наш текст, а не ответ модели, и по нему нельзя судить об обрыве.
	visibleForReason := resp.Message.Content
	// R417 (2026-11-03): при распознанном tool_calls это НЕ «пустой ответ» —
	// пояснение рядом с вызовом инструмента клиент сохранит как сообщение
	// ассистента (живой случай: Qwen3.8-9B + read_files, stream:false).
	resp.Message.Content = nonStreamContentR417(visibleForReason,
		len(resp.Message.ToolCalls), reasoningCharsForNotice)
	// До R394 здесь было жёстко DoneReason:"stop" — даже когда модель упиралась
	// в клиентский n_predict (ровно тот случай, который описывает комментарий
	// R314: num_predict=160, 592 символа размышлений, видимого ответа нет).
	// Агентский клиент по «stop» закрывает ход и продолжения не просит.
	resp.DoneReason = toolsTerminalReasonR394(result.Output, visibleForReason, prompt,
		len(resp.Message.ToolCalls), params.NPredict, resp.EvalCount)

	// R496 (2026-11-18): сторож «слабый ход агента» — warn по умолчанию.
	//
	// Живой случай: Qwen3.8-9B на агентском клиенте заканчивает ход текстом
	// «сейчас сделаю …» без вызова инструмента, клиент видит завершённый ответ и
	// цикл останавливается. Здесь ход уже измерен (tool_calls, done_reason,
	// видимый текст), поэтому проверка детерминированная: заголовки видны клиенту,
	// Warn с числами — оператору. Догенерации в режиме warn нет (решение владельца
	// 2026-11-18); retry — отдельный шаг.
	toolGuardVerdict := observeToolGuardR496(req.Model, "/api/chat(nonstream)", ToolGuardInputR496{
		ToolsOffered:   len(req.Tools) > 0,
		ToolCalls:      len(resp.Message.ToolCalls),
		DoneReason:     resp.DoneReason,
		VisibleContent: visibleForReason,
		// Бюджет исчерпан, если модель встала по n_predict: тогда пустой ответ —
		// следствие бюджета, а не срыва хода (пояснения R314/R394 уже есть).
		BudgetExhausted: resp.EvalCount >= params.NPredict && params.NPredict > 0,
	})
	applyToolGuardHeaderR496(w, toolGuardVerdict)

	writeJSON(w, http.StatusOK, resp)
}

// emptyAnswerNoticeForNativeR314 — пояснение вместо пустого content на нативной
// поверхности (/api/chat, /api/generate).
//
// ЗАЧЕМ ОТДЕЛЬНАЯ ФУНКЦИЯ. Правило простое, но его надо ПРОВЕРЯТЬ без поднятого
// бэкенда: «видимого ответа нет, а размышления были» — единственный случай, когда
// подменяем пустоту. Всё остальное (пусто и размышлений нет; непустой content)
// остаётся как есть, иначе мы начнём дописывать текст в чужие ответы.
func emptyAnswerNoticeForNativeR314(content string, reasoningChars int) string {
	if strings.TrimSpace(content) != "" || reasoningChars <= 0 {
		return ""
	}
	return i18n.T("cppworker.handlers_chat.empty_answer_reasoning_only", reasoningChars)
}

// buildGenerateRequestFromChat — R65d (2026-09-20): переносит ПОЛНЫЙ набор
// Ollama-параметров из /api/chat запроса в generateRequest, чтобы
// buildGenerationParams (handlers_generate.go:130-189) применил их так же, как
// для /api/generate.
//
// До R65d /api/chat переносил только temperature / max_tokens / num_ctx —
// top_k, repeat_penalty, seed, min_p, typical_p, tfs_z, mirostat*,
// repeat_last_n, frequency_penalty, presence_penalty, stop и keep_alive
// молча терялись (аудит 2026-09-20, находка 1.2).
//
// Порядок разрешения конфликтов:
//  1. Значения из Options.* (Ollama-канонический вложенный блок) — база.
//  2. Top-level поля запроса (temperature/max_tokens/num_ctx) переопределяют
//     Options.*, если заданы явно — так же, как normalizeGenerateRequest
//     делает для /api/generate (`req.X == nil && Options.X != 0`).
//
// Prompt передаётся уже собранным вызывающим (buildChatPrompt).
// System/Raw намеренно НЕ прокидываются: /api/chat собирает system из
// messages[] и не должен повторно префиксовать его к готовому промпту.
func writeChatStreamResponse(w http.ResponseWriter, r *http.Request, modelName, prompt string, params bridge.GenerationParams, thinkOverride *bool, noThinkingPrompt string) {
	// R83 (2026-09-26): ВСЕ записи в ответ — через safeStreamWriter.
	//
	// Почему это критично именно здесь. В этой функции пишут ДВЕ горутины: колбэк
	// токенов (ниже) и heartbeat раз в 15 с («Round 6 Fix 5»). Раньше обе писали
	// в один http.ResponseWriter через fmt.Fprintf БЕЗ синхронизации, а
	// ResponseWriter не потокобезопасен: на длинной генерации (32 мин, 130+
	// heartbeat'ов) записи могли перемешаться внутри одного NDJSON-фрейма →
	// клиент получал невалидный JSON и падал с «Invalid control character».
	// safeStreamWriter держит мьютекс, а заодно:
	//   - проверяет ctx.Done() перед каждой записью;
	//   - логирует первый обрыв клиента (markBroken → Warnw + /debug/last-stream);
	//   - отдаёт IsBroken(), по которому колбэк прекращает генерацию
	//     (без этого cppworker молотил ещё секунды после ухода клиента — ровно то,
	//     что видно в живом логе: обрыв в 15:53:57, HTTP-лог в 15:54:05).
	sw := newSafeStreamWriter(w, r, "writeChatStreamResponse", modelName)
	// 2026-06-24: preflight n_ctx check BEFORE flushing headers.
	if err := clampNPredictToFitContext(modelName, prompt, &params); err != nil {
		var perr *PromptExceedsNCtxError
		if errors.As(err, &perr) {
			writePromptExceedsNCtxResponse(w, perr)
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	sw.SetHeader("Content-Type", "application/x-ndjson")
	sw.SetHeader("Cache-Control", "no-cache")
	sw.SetHeader("Connection", "keep-alive")
	// Round 32 (2026-08-09): emit immediate "prefill" heartbeat перед inference.
	// C-bridge prefill занимает 5-30s на reasoning моделях. Без heartbeat клиент
	// не видит никаких данных в течение всего prefill ("зависший спиннер").
	// С heartbeat клиент получает валидный NDJSON {"done":false} event мгновенно —
	// connection "alive" с точки зрения EventSource, и пользователь видит
	// что запрос "пошёл". Heartbeat совместим с OpenWebUI (игнорирует строки
	// без "message" поля) и aiohttp/Cline (NDJSON парсер tolerates done:false).
	prefillStartTime := time.Now()
	// R334 (2026-10-30, поймано живой матрицей API): prefill-heartbeat обязан
	// быть кадром КОНТРАКТА Ollama, а не {"done":false}.
	//
	// Round 32 писал минимальный кадр без model/created_at/message, чтобы
	// OpenWebUI не принял "message":{"role":"assistant"} за начало нового
	// сообщения. Но кадр без message — не объект контракта: строгий разборщик
	// видит нарушение формы (матрица это и показала), а клиент не может связать
	// кадр с моделью. Компромисс, который устраивает оба случая: кадр контракта,
	// но с ПУСТЫМ content и без role (role клиенту для heartbeat не нужен, а
	// именно он сбивал OpenWebUI).
	prefillHB := map[string]interface{}{
		"model":      modelName,
		"created_at": time.Now().UTC().Format(time.RFC3339),
		"message":    map[string]interface{}{"content": ""},
		"done":       false,
	}
	prefillHBJSON, _ := json.Marshal(prefillHB)
	sw.Writef("%s\n", prefillHBJSON)
	sw.Flush()
	// R66b (2026-09-22): время ПЕРВОГО сгенерированного токена. Раньше
	// prompt_eval_duration считался как time.Since(prefillStartTime) в самом
	// конце генерации, то есть равнялся всей длительности запроса: условие
	// ttft <= total давало prompt_eval_duration == total_duration, а
	// eval_duration == 0. Клиенты (OpenWebUI) считают tokens/sec из
	// eval_duration и показывали 0/N/A. Теперь TTFT пишется из callback'а в
	// момент первого непустого дельта-токена.
	var firstTokenAt int64 // UnixNano, atomic
	ctx := r.Context()
	// R63 (2026-09-15): per-infer AbortWatcher создаётся внутри GenerateStream
	// (inference.go:521), там где доступен abortFlag от C-bridge. Удаляем
	// старый per-model watcher (R60.58) — был race condition для
	// параллельных infers одной модели.
	var outputBuf strings.Builder
	start := time.Now()
	createdAt := time.Now().UTC().Format(time.RFC3339)

	// 2026-06-25: запись snapshot после streaming (через именованный результат).
	var streamErr error
	defer func() {
		// Round 5 Fix 3: пробрасываем r для детекции client_disconnect.
		recordLastPromptFromErrorWithContext(modelName, "/api/chat", prompt, &params, false, streamErr, r)
	}()

	// 2026-07-01: reasoning-??????.
	//
	// R108 (2026-10-13): разбор идёт ВСЕГДА и только по тегам формата. Раньше
	// здесь стоял гейт IsReasoningModel(modelName) (whitelist префиксов), из-за
	// чего модель вне списка (например Qwen3.8-27B) отдавала ответ целиком в
	// content: клиент (Cline) видел служебные маркеры размышлений как обычный
	// текст. Имя модели/флаг влияют только на промпт, не на разбор — см.
	// «Политика отдачи reasoning» в reasoning_content.go.
	rcParser := NewReasoningStreamState()
	// R216: если шаблон открыл блок размышлений в ПРОМПТЕ, вывод начинается внутри него.
	rcParser.SetImpliedOpen(PromptOpensReasoning(prompt))
	// R470 НЕ применяется на этом пути (исправление R478, 2026-11-09).
	//
	// ЖИВОЙ ДЕФЕКТ (OpenWebUI): «модель генерирует токены, ответ не доходит».
	// Гейт R470 (`rcSendReasoning && reasoningEcho`) стоял в этой ОБЩЕЙ функции,
	// хотя задумывался для tools-пути. Последствие для reasoning-моделей
	// (Qwen3, gemma-4): парсер стартует ВНУТРИ размышлений
	// (`SetImpliedOpen(PromptOpensReasoning(prompt))` выше), и весь вывод до
	// закрывающего маркера — то есть обычно весь ответ — выбрасывался как
	// размышления. Клиент получал пустые кадры и keepalive, а в конце — пояснение
	// «бюджет исчерпан» вместо текста. На tools-пути
	// (writeChatStreamResponseWithTools) гейт остаётся: там клиент — агент,
	// который складывает thinking в текст ответа, и это отдельная проблема (R470).
	rcSendReasoning := ReasoningWantedByClient(thinkOverride)
	// emittedContentRawLen — сколько байт content (ДО замены `\\n`) уже отдано
	// дельтами. Нужен в think=false-ветке ниже, чтобы дослать остаток без
	// R91-фолбэка «незакрытый reasoning → content».
	emittedContentRawLen := 0
	// contentSeen — ровно тот ВИДИМЫЙ текст, который ушёл клиенту (после
	// разделения reasoning/content и замены `\\n`). Из него собирается финальный
	// done-чанк: в нём не должно быть размышлений (R108).
	var contentSeen strings.Builder

	callback := func(token string) bool {
		select {
		case <-ctx.Done():
			// R483: клиент отменил запрос — это событие хода (в кольцо сбоев).
			recordWorkerEventR483(r, r.URL.Path, "client_cancelled", "request context canceled by client")
			return false
		default:
		}
		// R83: если writer сломан (клиент отвалился, ctx.Done или write error) —
		// прекращаем генерацию немедленно. Без этого cppworker продолжал молотить
		// токены после ухода клиента: в живом логе обрыв 15:53:57, а HTTP-лог с
		// status=200 и duration=32m40s появился только в 15:54:05.
		if sw.IsBroken() {
			// R483: обрыв записи клиенту — событие хода, а не только строка в логе.
			recordWorkerEventR483(r, r.URL.Path, "client_gone", "stream write failed or client disconnected")
			return false
		}
		// R83: чистим управляющие символы — клиентские JSON-парсеры (артефакты,
		// tool-call аргументы) на них падают с «Invalid control character».
		// \n, \r, \t сохраняются: их несут markdown и код.
		token = sanitizeStreamText(token)
		outputBuf.WriteString(token)
		// R66b: TTFT — время первого непустого токена (см. firstTokenAt выше).
		if token != "" {
			atomic.CompareAndSwapInt64(&firstTokenAt, 0, time.Now().UnixNano())
		}

		// 2026-07-01: ????? reasoning-??????? ????? ????? ?? (reasoning, content) ?
		// эмитим НЕЗАВИСИМЫЕ NDJSON-чанки с message.reasoning / message.content.
		//
		// R108 (2026-10-13): безусловно (разбор — по тегам, не по имени модели).
		reasoningDelta, contentDelta := rcParser.Feed(token)
		// Счётчик ведём по СЫРЫМ дельтам: Finalize/повторный разбор работает по
		// сырому накопленному тексту, а замена `\\n` ниже меняет длину.
		emittedContentRawLen += len(contentDelta)
		// Round 32 #18 (2026-08-11): workaround для gemma-4 Q4_K_M detokenizer.
		// C-bridge detokenize'ит токены line break (`\n`) как literal `\\n`
		// (2 chars: backslash + n) вместо LF (1 char). Без этой замены
		// content приходит в JSON output как escaped `\\\\n` (4 source chars),
		// что после parsing даёт literal backslash + n (НЕ real newline).
		// В UI это видно как "весь markdown идёт сплошной линией".
		// Post-process: заменяем literal `\\n` на real `\n` ДО json.Marshal.
		// Безопасно — real newlines остаются нетронутыми (только 2-char
		// backslash+n конвертируются).
		reasoningDelta = strings.ReplaceAll(reasoningDelta, `\\n`, "\n")
		contentDelta = strings.ReplaceAll(contentDelta, `\\n`, "\n")
		// Правило 3 политики: think=false → размышления не отдаются вовсе.
		if !rcSendReasoning {
			reasoningDelta = ""
		}
		// R114b (2026-10-13): та же чистка, что в OpenAI-пути — одиночный
		// `</think>` (prefill-канал шаблона) не должен уезжать в message.content.
		// Здесь чистка тем более обязательна: из contentSeen собирается финальный
		// done-чанк, и без неё дельты расходились бы с ним, а балансер вырезал бы
		// расхождение как «дубль».
		if contentDelta != "" {
			contentDelta = stripReasoningTagsInStreamDelta(contentDelta)
		}
		if reasoningDelta != "" {
			rcChunk := map[string]interface{}{
				"model":      modelName,
				"created_at": createdAt,
				"message": map[string]interface{}{
					"role": "assistant",
					// R108: `thinking` — каноническое имя по контракту §4.1;
					// `reasoning` оставляем как legacy-алиас.
					"thinking":  reasoningDelta,
					"reasoning": reasoningDelta,
				},
				"done": false,
			}
			rcJSON, _ := json.Marshal(rcChunk)
			sw.Writef("%s\n", rcJSON)
			sw.Flush()
		}
		if contentDelta != "" {
			contentSeen.WriteString(contentDelta)
			ccChunk := map[string]interface{}{
				"model":      modelName,
				"created_at": createdAt,
				"message": map[string]string{
					"role":    "assistant",
					"content": contentDelta,
				},
				"done": false,
			}
			ccJSON, _ := json.Marshal(ccChunk)
			sw.Writef("%s\n", ccJSON)
			sw.Flush()
		}
		return true
	}

	// /api/chat endpoint: tools НЕ поддерживаются (Ollama-чат), reload разрешён при n_ctx overflow.
	streamErr = generateStreamWithRamFallback(ctx, modelName, prompt, params, callback, false)
	if streamErr != nil {
		maybeRestartOnMemorySlotError(streamErr, modelName)
		// Round 31 #6 (2026-08-09): если streamErr — это ErrAborted (отменено через
		// bridge.RequestAbort), выдаём done_reason="cancelled" + cancelled: true
		// вместо "error" чтобы клиент мог отличить cancel от failure. DECISION Q3.
		if errors.Is(streamErr, bridge.ErrAborted) {
			cancelledChunk := map[string]interface{}{
				"model":       modelName,
				"created_at":  createdAt,
				"message":     map[string]string{"role": "assistant", "content": ""},
				"done":        true,
				"done_reason": "cancelled",
				"cancelled":   true,
			}
			cancelledJSON, _ := json.Marshal(cancelledChunk)
			sw.Writef("%s\n", cancelledJSON)
			sw.Flush()
			return
		}
		// Специальная обработка reload-loop-limit (HTTP 413 в NDJSON-чанке).
		if rllErr, ok := streamErr.(*ReloadLoopLimitError); ok {
			errChunk := map[string]interface{}{
				"model":           modelName,
				"created_at":      createdAt,
				"message":         map[string]string{"role": "assistant", "content": ""},
				"done":            true,
				"done_reason":     "error",
				"error":           rllErr.Error(),
				"code":            "reload_loop_limit",
				"attempts":        rllErr.Count,
				"elapsed_seconds": rllErr.Elapsed.Seconds(),
				"http_status":     http.StatusRequestEntityTooLarge,
			}
			errJSON, _ := json.Marshal(errChunk)
			w.Header().Set("X-CppWorker-Error", "reload_loop_limit")
			w.Header().Set("X-HTTP-Status", "413")
			sw.Writef("%s\n", errJSON)
			sw.Flush()
			return
		}
		errChunk := map[string]interface{}{
			"model":      modelName,
			"created_at": createdAt,
			"message":    map[string]string{"role": "assistant", "content": ""},
			"done":       true,
			"error":      streamErr.Error(),
		}
		errJSON, _ := json.Marshal(errChunk)
		sw.Writef("%s\n", errJSON)
		sw.Flush()
		return
	}

	fin := &chatStreamFinish{
		sw:                   sw,
		r:                    r,
		ctx:                  ctx,
		modelName:            modelName,
		prompt:               prompt,
		params:               params,
		thinkOverride:        thinkOverride,
		start:                start,
		prefillStartTime:     prefillStartTime,
		createdAt:            createdAt,
		outputBuf:            &outputBuf,
		firstTokenAt:         &firstTokenAt,
		rcParser:             rcParser,
		rcSendReasoning:      rcSendReasoning,
		emittedContentRawLen: &emittedContentRawLen,
		contentSeen:          &contentSeen,
		streamErr:            &streamErr,
		callback:             callback,
		// R783: аварийный повтор без размышлений, если бюджет ушёл в них.
		// reasoningEnabled выводим из наличия промпта: он строится ТОЛЬКО когда
		// режим размышлений у этого запроса включён (см. noThinkingPromptForRetryR783).
		reasoningEnabled: strings.TrimSpace(noThinkingPrompt) != "",
		noThinkingPrompt: noThinkingPrompt,
	}
	finishChatStream(fin)
}

// writeChatStreamResponseWithTools — streaming-ответ с поддержкой tool calling.
//
// В отличие от writeChatStreamResponse, эта функция:
//  1. Стримит токены как обычно через generateStreamWithRamFallback (real-time feedback).
//  2. Параллельно накапливает полный output в буфер.
//  3. После завершения генерации проверяет tool_calls через parseToolCallsFromOutput.
//  4. Если есть tool_calls — очищает content и эмитит финальный чанк с done:true,
//     done_reason:"tool_calls" ? message.tool_calls.
//  5. Если нет — эмитит обычный done:true чанк.
//
// Это решает баг, при котором OpenWebUI (stream=true + tools) получал non-streaming
// JSON-ответ и не мог корректно его обработать (видел "источник использован" без ответа).
// jsonMode (R66b, 2026-09-22): клиент запросил format:"json". В этом режиме
// функция вызывается даже БЕЗ tools — потому что снять markdown-обёртку
// ```json ... ``` можно только имея весь ответ целиком (буферизация). Финал:
// один content-чанк (без обёртки) + done-чанк.
// thinkOverride (R108, 2026-10-13): явный think клиента (nil = не задавал).
// Разбор ответа безусловный и тего-зависимый, поэтому при think=false
// размышления не отдаются вовсе (см. «Политика отдачи reasoning» в
// reasoning_content.go).
// startsWithReasoningMarker — R106c (2026-10-12): начинается ли вывод с
// reasoning-блока. Теги распознаёт общий SplitReasoningContent (поддерживает
// <think>, <thinking>, <reasoning>, <analysis>, <|channel>thought — gemma-4),
// включая НЕзакрытый блок: для потоковой отдачи этого достаточно, чтобы решить
// «дельты клиенту не отдаём, это размышления, а не ответ».
func startsWithReasoningMarker(s string) bool {
	trimmed := strings.TrimLeft(s, " \t\r\n")
	if trimmed == "" {
		return false
	}
	if _, _, has := SplitReasoningContent(trimmed); has {
		return true
	}
	return false
}

// toolsReasoningUnclosedR320 — R320 (2026-10-30): закончился ли вывод ВНУТРИ
// незакрытого блока размышлений, НЕ дав видимого ответа.
//
// R320.1 (2026-10-30, найдено аудитом маршрутов): первый вариант правила
// проверял только «в промпте был открыт канал размышлений, а закрывающего тега в
// выводе нет» — и объявлял `length` ЛЮБОМУ нормальному ответу, если шаблон
// открывает канал в промпте (gemma-4). Клиент получал ложное «ответ усечён» на
// каждом ходе: отсюда жалоба «Cline не ловит COMPLETE».
//
// Ключевое условие, которого не хватало: размышления «съели ход» только тогда,
// когда ВИДИМОГО ответа не появилось вовсе. Если ответ есть, блок размышлений
// фактически закрылся (маркер мог не совпасть с тем, что ждёт парсер), и причина
// остановки — обычная.
func toolsReasoningUnclosedR320(fullOutput, visibleOutput, prompt string) bool {
	if strings.TrimSpace(fullOutput) == "" {
		return false
	}
	// Появился видимый ответ — ход не «ушёл в размышления».
	if strings.TrimSpace(visibleOutput) != "" {
		return false
	}
	if hasOpenThink(fullOutput) {
		return true
	}
	return PromptOpensReasoning(prompt) && !hasReasoningCloseTag(fullOutput)
}

// toolsStopReasonR320 — R320: ЧЕСТНАЯ причина остановки на tools-пути.
//
// ЖИВОЙ ДЕФЕКТ (Cline через балансер, 2026-10-30). На tools-пути
// (writeChatStreamResponseWithTools) `done_reason` выставлялся ЖЁСТКО в "stop" —
// и в ветке tool_calls, и в ветке обычного текста. Пока ответ доходил до конца,
// это было незаметно; но когда модель упиралась в бюджет вывода ВНУТРИ
// размышлений, клиент получал done:true + done_reason:"stop" при пустом content.
// По контракту Ollama «stop» означает «модель закончила», а не «обрезано»:
// Cline закрывал ход как полноценный ответ, и всё, что модель собиралась сказать,
// терялось. Именно это оператор описал как «завершение прямо посреди
// рассуждений» и «следующий запрос считается ответом».
//
// Контракт: Ollama для усечения по бюджету отдаёт done_reason:"length"; для
// вызова инструмента — "tool_calls". Оба значения клиенты понимают, и оба
// отличимы от «модель закончила».
func toolsStopReasonR320(fullOutput, visibleOutput, prompt string, toolCalls int) string {
	if toolCalls > 0 {
		return "tool_calls"
	}
	if toolsReasoningUnclosedR320(fullOutput, visibleOutput, prompt) {
		return "length"
	}
	return "stop"
}

// R113 (2026-10-13): tools — определения инструментов из ЗАПРОСА. Нужны, чтобы
// привести arguments вызова к объекту по их схеме (см. tool_args_schema.go):
// без этого клиент получает arguments-массив/голую строку, не может выполнить
// вызов и считает задачу завершённой после первой итерации.
func finishChatStream(in *chatStreamFinish) {
	// r — локальная ссылка на запрос: сторож load_duration_r493 ищет точную
	// строку кадра с loadDurationNsR493(r.Context()), поэтому имя сохранено.
	r := in.r
	fullOutput := in.outputBuf.String()
	duration := time.Since(in.start)

	// R83/v59: пустой вывод модели — один повторный проход (см.
	// empty_output_retry_budget.go). Здесь ничего не потеряно: при raw_len=0 дельт
	// клиенту не отправлялось.
	// R83/v62 (2026-10-02): автоповтор ТОЛЬКО если клиент ещё ждёт.
	// Если контекст запроса уже отменён (клиент ушёл — по своему таймауту, кнопке
	// Stop или обрыву), повторный проход бессмысленен: он мгновенно упадёт на
	// взведённом abort-флаге и в логе появится пугающее «повторная генерация не
	// удалась: BRIDGE_ERR_ABORTED» (живой лог A10, запрос 5 минут в prefill).
	// В этом случае честнее сразу закрыть стрим/отдать ошибку с причиной.
	//
	// R110 (2026-10-13): повторяем не только при raw_len=0, но и когда модель
	// выдала ОДНИ служебные токены шаблона (`<end_of_turn>` и подобные): после
	// чистки видимого текста нет, а клиенту при этом ничего не отправлено.
	// Живой случай: gemma-4 через Cline в ~1 прогоне из 3 отвечала одним
	// `<end_of_turn>`, и клиент получал «model produced an empty response».
	// R783 (2026-11-27): если бюджет ушёл в размышления и видимого ответа нет —
	// один повтор промптом с enable_thinking=false. Порядок важен: сначала
	// reasoning-случай (он осмысленнее простого повтора того же промпта — тот
	// снова уйдёт в размышления), затем обычный «пустой вывод» R110.
	reasoningSwappedR783 := false
	for attempt := 1; attempt <= maxEmptyOutputRetries; attempt++ {
		reasoningCase := !reasoningSwappedR783 &&
			shouldRetryWithoutThinkingR783(in.reasoningEnabled, in.prompt, fullOutput, in.noThinkingPrompt)
		emptyCase := shouldRetryEmptyStreamingOutput(fullOutput, in.contentSeen.Len(), in.ctx)
		if !reasoningCase && !emptyCase {
			break
		}
		if reasoningCase {
			logger.Get().Warnw("finishChatStream: reasoning spent the whole budget — retrying with thinking disabled (R783)",
				"model", in.modelName,
				"attempt", attempt,
				"reasoning_chars", reasoningCharsRawR394(fullOutput),
				"n_predict", in.params.NPredict,
				"visible_len", in.contentSeen.Len())
			// Меняем промпт на вариант без размышлений и логический режим:
			// повтор с тем же промптом снова ушёл бы в размышления.
			in.prompt = in.noThinkingPrompt
			in.reasoningEnabled = false
			reasoningSwappedR783 = true
			// Парсер переводим в состояние «не внутри размышлений»: иначе весь
			// видимый ответ второй попытки был бы отнесён к reasoning и не дошёл
			// бы до клиента (та же причина, что у R406 на tools-пути).
			if in.rcParser != nil {
				*in.rcParser = ReasoningStreamState{}
				in.rcParser.SetImpliedOpen(false)
			}
			in.rcSendReasoning = false
			(*in.contentSeen).Reset()
			(*in.emittedContentRawLen) = 0
		} else {
			logger.Get().Warnw(i18n.T("cppworker.handlers_chat.empty_output_retry"),
				"model", in.modelName, "attempt", attempt, "raw_len", len(fullOutput),
				"raw_head", truncateForLog(fullOutput, 80),
				"prompt_tokens", countTokensSafe(in.modelName, in.prompt))
		}
		in.outputBuf.Reset()
		in.contentSeen.Reset()
		(*in.emittedContentRawLen) = 0
		atomic.StoreInt64(in.firstTokenAt, 0)
		if retryErr := generateStreamWithRamFallback(in.ctx, in.modelName, in.prompt, in.params, in.callback, false); retryErr != nil {
			logger.Get().Warnw(i18n.T("cppworker.handlers_chat.empty_output_retry_failed"),
				"model", in.modelName, "attempt", attempt, "error", retryErr)
			break
		}
		fullOutput = in.outputBuf.String()
		duration = time.Since(in.start)
		logger.Get().Infow(i18n.T("cppworker.handlers_chat.empty_output_retry_done"),
			"model", in.modelName, "attempt", attempt, "raw_len", len(fullOutput),
			"visible_len", in.contentSeen.Len())
	}

	// R83/v67 (2026-10-02): финальный сброс reasoning-парсера — выпускаем
	// удержанный хвост (возможный неполный маркер), иначе последние символы
	// ответа потеряются (см. ReasoningStreamState.Finalize).
	//
	// R108 (2026-10-13): при think=false разбираем накопленный текст заново, но
	// БЕЗ R91-фолбэка «незакрытый reasoning → content» — иначе текст размышлений
	// всё равно уехал бы клиенту как ответ (в non-stream /api/chat в этом случае
	// content пуст: см. handleChat).
	var rTail, cTail string
	if in.rcSendReasoning {
		rTail, cTail = in.rcParser.FinalizeForStream()
	} else {
		_, contentOnly, _ := SplitReasoningContent(in.outputBuf.String())
		if len(contentOnly) > (*in.emittedContentRawLen) {
			cTail = contentOnly[(*in.emittedContentRawLen):]
		}
	}
	rTail = strings.ReplaceAll(rTail, `\\n`, "\n")
	cTail = strings.ReplaceAll(cTail, `\\n`, "\n")
	// R114b: хвост — тот же видимый канал, что и дельты (см. чистку выше).
	cTail = stripReasoningTagsInStreamDelta(cTail)
	if rTail != "" {
		rcChunk := map[string]interface{}{
			"model":      in.modelName,
			"created_at": in.createdAt,
			"message": map[string]interface{}{
				"role":      "assistant",
				"thinking":  sanitizeStreamText(rTail),
				"reasoning": sanitizeStreamText(rTail),
			},
			"done": false,
		}
		rcJSON, _ := json.Marshal(rcChunk)
		in.sw.Writef("%s\n", rcJSON)
		in.sw.Flush()
	}
	if cTail != "" {
		in.contentSeen.WriteString(cTail)
		ccChunk := map[string]interface{}{
			"model":      in.modelName,
			"created_at": in.createdAt,
			"message": map[string]string{
				"role":    "assistant",
				"content": sanitizeStreamText(cTail),
			},
			"done": false,
		}
		ccJSON, _ := json.Marshal(ccChunk)
		in.sw.Writef("%s\n", ccJSON)
		in.sw.Flush()
	}

	// 2026-06-24: ???????? ?? ?????? ????? ????? cleanFinalContent (gemma antiprompt).
	if strings.TrimSpace(cleanFinalContent(fullOutput)) == "" {
		errChunk := map[string]interface{}{
			"model":       in.modelName,
			"created_at":  in.createdAt,
			"message":     map[string]string{"role": "assistant", "content": ""},
			"done":        true,
			"done_reason": "error",
			"error":       "model produced an empty response (inference succeeded but output is empty). This may indicate n_ctx too small, in.prompt too long, or model issue.",
		}
		errJSON, _ := json.Marshal(errChunk)
		in.sw.Writef("%s\n", errJSON)
		in.sw.Flush()
		return
	}

	// R402 (2026-11-05): eval_count — ВСЕ сгенерированные токены, включая
	// размышления.
	//
	// ЖИВОЙ ДЕФЕКТ. Здесь считался countTokensSafe(cleanedOutput), то есть
	// только видимый текст без think-блока. Клиенты (Cline/OpenWebUI) считают
	// заполненность контекста как prompt_eval_count + eval_count: занижение на
	// объём размышлений убеждало клиента, что место ещё есть, — он набивал
	// историю до мнимого предела, получал реальное переполнение окна и показывал
	// «увеличьте контекст вручную». Считаем по СЫРОМУ выводу, как eval_count в
	// Ollama (туда входят все сгенерированные токены).
	generatedTokens := countTokensSafe(in.modelName, fullOutput)
	promptTokens := countTokensSafe(in.modelName, in.prompt)
	evalNs := duration.Nanoseconds()
	promptEvalNs := int64(0)
	// R66b (2026-09-22): TTFT = время от начала запроса до ПЕРВОГО токена.
	// Раньше здесь было time.Since(in.prefillStartTime) в конце генерации, из-за
	// чего prompt_eval_duration совпадал с total_duration, а eval_duration
	// получался 0 → OpenWebUI показывал tokens/sec = 0/N/A.
	if deadline := atomic.LoadInt64(in.firstTokenAt); deadline > 0 {
		ttft := deadline - in.prefillStartTime.UnixNano()
		if ttft >= 0 && ttft <= evalNs {
			promptEvalNs = ttft
		}
	}
	// R108 (2026-10-13): в финальный чанк кладём ТОЛЬКО видимый ответ, собранный
	// из отданных дельт (in.contentSeen), а не сырой fullOutput.
	//
	// Раньше здесь был cleanFinalContent(fullOutput) — весь текст модели вместе с
	// think-блоком. Настоящая Ollama в done-чанке отдаёт сам ответ без
	// размышлений; из-за расхождения балансер вынужден был вырезать этот текст
	// как «дубль» и писать WARN о несовпадении с дельтами (см.
	// internal/balancer/llamacpp_transport.go: stripNativeDoneContent).
	doneContent := cleanFinalContent(in.contentSeen.String())
	// R231: незакрытый блок размышлений = ответ не дописан (см.
	// FinalizeForStream). Честная причина остановки — length.
	doneReason := "stop"
	snapR320 := in.rcParser.Snapshot()
	if snapR320.Unclosed {
		doneReason = "length"
	}
	// R394 (2026-11-04): исчерпанный клиентский лимит тоже даёт length.
	//
	// ЖИВОЙ ПРОГОН на стенде (этот самый путь, /api/chat без tools):
	// options.num_predict=16, eval_count=17, видимый ответ обрезан на середине
	// фразы — а причина была "stop". Cline по "stop" закрывает ход, поэтому
	// продолжения не будет. R320 ставил length только при НЕзакрытом блоке
	// размышлений; закрытый блок + обрыв по бюджету давал ложное «модель
	// закончила».
	//
	// Считаем по СЫРОМУ выводу: бюджет тратится и на размышления, а
	// cleanFinalContent их вырезает — по видимому тексту лимит выглядел бы
	// неизрасходованным. generatedTokens посчитан выше (R402) и уходит в
	// eval_count, чтобы usage и решение о причине завершения были об одном числе.
	if doneReason == "stop" && toolsBudgetExhaustedR394(in.params.NPredict, generatedTokens) {
		doneReason = "length"
	}
	// R320 (2026-10-30): пустая «видимая» часть при непустых размышлениях НЕ
	// должна уезжать клиенту молча.
	//
	// ЖИВАЯ ЖАЛОБА (Cline через балансер): «приходит завершение прямо посреди
	// рассуждений, обрубая всё, что приходит после». Механика: модель ушла в
	// размышления и уперлась в бюджет вывода — дельты thinking отданы, content
	// пуст, и клиент получает done:true. У Cline это выглядит как ЗАКОНЧЕННЫЙ
	// ответ без текста, поэтому он закрывает ход, а следующий запрос «продолжи»
	// модель воспринимает как новый ход.
	//
	// R314 ввёл пояснение для НЕпотокового пути (handleChat); на потоковом его не
	// было вовсе — а Cline ходит именно потоком. Теперь правило одно на обе
	// поверхности: emptyAnswerNoticeForNativeR314.
	//
	// ВАЖНО: текст кладём в done-чанк только когда content-дельт НЕ было, поэтому
	// клиент, складывающий чанки, не получит дубль (у балансера тот же инвариант —
	// stripNativeDoneContent чистит done только при уже отданных дельтах).
	//
	// R461 (2026-11-06): здесь числа ИЗВЕСТНЫ (бюджет num_predict и фактически
	// сгенерированные токены), поэтому пояснение называет проверенный факт
	// «бюджет исчерпан / не исчерпан», а не утверждает исчерпание всегда.
	if notice := emptyAnswerNoticeWithBudgetR461(doneContent, snapR320.ReasoningChars,
		in.params.NPredict, generatedTokens); notice != "" {
		// R873: пояснение «только размышления» — это ВИДИМЫЙ ответ клиенту,
		// который заменяет content. Именно после него Cline запускает
		// overflow-recovery (compacting → compacted) и затем падает на
		// «text part … not found». Фиксируем решение с числами и request_id,
		// чтобы случай находился по логу, а не по скриншоту.
		logger.Get().Warnw("empty_visible_answer: клиенту уходит пояснение вместо content (R873)",
			"request_id", getRequestID(r),
			"model", in.modelName,
			"path", "/api/chat",
			"thinking_len", snapR320.ReasoningChars,
			"n_predict", in.params.NPredict,
			"generated_tokens", generatedTokens,
			"done_reason", doneReason,
			"notice_len", len(notice),
			"hint", "клиент получает текст-пояснение; Cline трактует это как «output token limit» "+
				"и запускает compacting-повтор, где и возникает «text part not found»")
		doneContent = notice
	}
	// R477 (2026-11-09): сводка хода на НЕ-tools пути.
	//
	// Раньше строка "/api/chat stream response summary" была только на
	// tools-пути, поэтому по обычному /api/chat (а это и есть OpenWebUI) нельзя
	// было понять, сколько реально отдано клиенту: «токены генерировались, ответ
	// не дошёл» разбиралось по догадке. Теперь сводка есть на обоих путях и
	// несёт request_id, длину контента и размышлений, причину завершения и
	// побайтовый учёт стрима (при CPPWORKER_STREAM_TRACE=1).
	snapStreamR477 := in.sw.Snapshot()
	chunksR477, traceBytesR477, traceSHAR477 := in.sw.StreamTrace()
	logger.Get().Infow("/api/chat stream response summary (no tools)",
		"request_id", getRequestID(r),
		"model", in.modelName,
		"path", "/api/chat",
		"content_len", len(doneContent),
		"thinking_len", snapR320.ReasoningChars,
		"done_reason", doneReason,
		"generated_tokens", generatedTokens,
		"n_predict", in.params.NPredict,
		"streamed_bytes", snapStreamR477.BytesWritten,
		"stream_chunks", chunksR477,
		"stream_bytes", traceBytesR477,
		"stream_sha256", traceSHAR477,
	)
	if tr := turnTraceFromContextR889(r.Context()); tr != nil {
		outcomeR889 := "text"
		if len(doneContent) == 0 && snapStreamR477.BytesWritten == 0 {
			outcomeR889 = "empty"
		}
		// R892: те же раздельные prefill/generation/load тайминги, что на
		// tools-пути; без них обычный /api/chat (OpenWebUI, E2-матрица) не
		// даёт отличить prefill от генерации.
		loadDurR892 := loadDurationNsR493(r.Context())
		timingR892 := map[string]interface{}{
			"total_duration":       evalNs,
			"load_duration":        loadDurR892,
			"prompt_eval_count":    promptTokens,
			"prompt_eval_duration": promptEvalNs,
			"eval_count":           generatedTokens,
			"eval_duration":        evalNs - promptEvalNs,
		}
		fieldsR889 := []interface{}{
			"content_len", len(doneContent),
			"thinking_len", snapR320.ReasoningChars,
			"done_reason", fmt.Sprint(doneReason),
			"generated_tokens", generatedTokens,
			"n_predict", in.params.NPredict,
			"streamed_bytes", snapStreamR477.BytesWritten,
			"stream_chunks", chunksR477,
		}
		fieldsR889 = append(fieldsR889, traceTimingFieldsR892(timingR892)...)
		tr.Stage("response", "summary", outcomeR889, fieldsR889...)
		tr.Finish(outcomeR889)
	}
	doneChunk := map[string]interface{}{
		"model":                in.modelName,
		"created_at":           in.createdAt,
		"message":              map[string]string{"role": "assistant", "content": doneContent},
		"done":                 true,
		"done_reason":          doneReason,
		"total_duration":       evalNs,
		"load_duration":        loadDurationNsR493(r.Context()),
		"prompt_eval_count":    promptTokens,
		"prompt_eval_duration": promptEvalNs,
		"eval_count":           generatedTokens,
		"eval_duration":        evalNs - promptEvalNs,
	}
	doneJSON, _ := json.Marshal(doneChunk)
	in.sw.Writef("%s\n", doneJSON)
	in.sw.Flush()
}

// toolsStreamRun — состояние tools-стрима, которое живёт в вызывающей функции (R527).
//
// ЗАЧЕМ. writeChatStreamResponseWithTools была 1426 строк — вдвое больше порога
// читаемости (docs/plans/2026-11-19-readability-refactor.md, R2). Начало стрима
// вынесено в startToolsStreamGeneration, но финализация осталась в исходной
// функции И ДОЛЖНА читать те же переменные: callback меняет их во время
// генерации, финализация меняет их после (хвост ответа, чистый парсер на повторе
// R406). Поэтому состояние не копируется, а передаётся указателями, и
// вызывающая функция продолжает работать со своими локальными именами — по ним
// же читают исходник сторожа R394/R404.
//
// Порядок полей — под fieldalignment: значение, интерфейсы и строки, затем
// указатели и функции, затем флаги.
type toolsStreamRun struct {
	// Порядок полей — под fieldalignment (R527: «432 pointer bytes could be 384»):
	// сначала указатели/интерфейсы/функции, затем строки, значение params и флаги.
	ctx                context.Context
	w                  http.ResponseWriter
	trace              *TurnTraceR889
	parseSess          chatParseSessionR867
	firstTokenAt       *int64
	holdReleasedAt     *time.Time
	holdReleaseReason  *string
	firstContentAt     *time.Time
	streamedBytes      *int
	emitThinkingDelta  func(string)
	callback           func(string) bool
	outputBuf          *strings.Builder
	parseMsgs          []chatMessage
	sw                 *safeStreamWriter
	r                  *http.Request
	thinkingParserCell **ReasoningStreamState
	streamErr          *error
	emittedLen         *int
	holdSince          *time.Time
	emitContentDelta   func(string)
	holdReleasedBytes  *int
	// R772: длительность снятого удержания, зафиксированная в момент снятия.
	// Отдельное поле, а не разность меток в сводке: `holdSince` сбрасывается при
	// естественном закрытии блока (R190), и разность давала отрицательное число.
	holdReleasedMs    *int64
	anyStreamed       *bool
	contentStreamed   *bool
	thinkingStreamed  *bool
	reasoningHold     *bool
	toolsHold         *bool
	holdKeptReasoning *bool
	modelName         string
	prompt            string
	createdAt         string
	parseToolsJSON    string
	parsePending      string
	parseFallback     string
	parseErr          string
	params            bridge.GenerationParams
	parseContentLen   int
	parseReasonLen    int
	parseFormat       int
	parseCalls        int
	parseLast         bridge.ChatParseChunk
	streamContent     bool
	reasoningEcho     bool
	// R827 (2026-12-02): content больше не отдаём до конца хода. Ставится,
	// когда удержание снято по таймауту (R482), а держало оно ОКНО ВЫЗОВА
	// инструмента (не размышления): накопленное уже отброшено, и продолжение —
	// хвост разметки вызова (`</parameter>`, `<parameter=...>`), а не текст
	// ответа. Живой факт: хвост уходил клиенту как content и сохранялся в
	// историю следующего хода.
	contentSealed bool
	// R867: ход разобран структурно (chat template + PEG-парсер llama.cpp).
	// Удержаний и запечатывания на этом пути нет: каналы названы шаблоном.
	parseActive bool
	// parseDone - текущая попытка уже закрыта finish'ем (повторный вызов
	// parseAttemptR867 не открывает сессию заново).
	parseDone bool
	// parseBroken - сессия разбора сорвалась на этой попытке (feed/finish).
	// Клиенту уже могли уйти дельты, поэтому повторный текстовый разбор опасен.
	parseBroken bool
	// R867: разметка вызова попала в контент-канал (модель не закрыла блок).
	// parseSuppressed - отдача content остановлена с этого места;
	// parseMarkupAt - позиция маркера в content (для финальной очистки).
	parseMarkup     bool
	parseSuppressed bool
	// parseEmitted - сколько байт content-канала уже отдано клиенту.
	parseEmitted int
	// parseMarkupAt - байтовая позиция маркера в content (0 = с начала).
	parseMarkupAt int
	// R883: сработал предохранитель цикла инструментов (R776). Ход отдан
	// обычным ТЕКСТОВЫМ ответом: пояснение ушло content-дельтой, финальный кадр
	// пуст, tool_calls нет; done_reason считается резолвером R320/R394 (stop,
	// если ход действительно закончен, length — если генерация оборвалась).
	// Поля нужны сводке хода: по ним случай находится одной строкой, без
	// скриншота клиента.
	toolLoopTripped     bool
	toolLoopSignature   string
	toolLoopRepeatCount int
	toolLoopMessage     string
}

// startToolsStreamGeneration — начало tools-стрима (R527): дельты content и
// thinking, сторожа удержания вывода (R482/R485), callback генерации и сама
// генерация с обработкой ошибок.
//
// Тело перенесено дословно (R527), изменён только способ доступа к изменяемому
// состоянию: у вызывающей функции оно остаётся локальными переменными.
//
// Возвращает false, если ответ уже отправлен (ошибка генерации) — вызывающая
// функция обязана выйти.
