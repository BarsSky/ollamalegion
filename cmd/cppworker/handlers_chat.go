package main

import (
	"context"
	"encoding/json"

	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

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
		guardDecision := detectLoopR898(req.Messages, readOnlyHintsR1090(req.Tools))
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
	// R1049: строгий помощник включается только для tool-bearing запроса и
	// только если балансер выставил заголовок по политике этого бэкенда.
	promptOpts.StrictAssistant = toolsEnabled && strictAssistantRequestedR1049(r)
	promptOpts.AgentHint = agentHintFromRequestR1099(r)
	// R1061: per-backend client guidance override; empty falls back to env.
	promptOpts.ClientGuidance = runtimeClientGuidanceForRequestR1061(r)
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
	explicitSamplingR1092 := nativeChatHasExplicitSamplingR1092(req)
	if toolsEnabled && hasToolResultForLastCall(msgs) {
		toolFollowupGreedyR891 = applyToolFollowupDeterminism(msgs, &params, explicitSamplingR1092)
		if toolFollowupGreedyR891 {
			logger.Get().Infow("R249: tool follow-up greedy fallback (no effective sampling, native /api/chat)",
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
		"explicit_sampling", explicitSamplingR1092,
		"tool_followup_greedy", toolFollowupGreedyR891,
		"tool_followup_policy", func() string {
			if toolFollowupGreedyR891 {
				return "native:greedy_applied"
			}
			return "native:not_applied"
		}(),
	)
	logger.Get().Infow("sampling resolved",
		"model", req.Model, "surface", "/api/chat", "request_id", requestID,
		"temperature", params.Temperature, "top_p", params.TopP, "top_k", params.TopK,
		"explicit_sampling", explicitSamplingR1092,
		"r249_greedy_fallback", toolFollowupGreedyR891)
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
		// R1126: all /api/chat streams use the same response writer/parser. The
		// plain mode preserves the native client's reasoning-echo policy; tools
		// and JSON mode keep the stricter tools policy.
		streamTools := []openAITool(nil)
		if toolsEnabled {
			streamTools = req.Tools
		}
		promptNoThink := ""
		if toolsEnabled {
			promptNoThink = buildChatPromptNoThinkingR406(msgs, actualModel)
		} else if !promptOpts.JSONMode {
			promptNoThink = noThinkingPromptForRetryR783(actualModel, msgs, promptOpts)
		}
		plainMode := len(streamTools) == 0 && !promptOpts.JSONMode
		writeChatStreamResponseWithTools(w, r, actualModel, prompt, params, promptOpts.JSONMode, promptOpts.ReasoningOverride, streamTools, promptNoThink, clientSetOutputLimitChat(req.MaxTokens, req.Options.NumPredict), msgs, reasoningOnR783, plainMode)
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
	parseTools := []openAITool(nil)
	if toolsEnabled {
		parseTools = req.Tools
	}
	// R1126: one template-driven parser for non-stream chat. If the template
	// parser is unavailable or the generation prompt does not match, the old
	// text split below remains the fallback, exactly as on the streaming path.
	parsed := parseNonStreamChatR1126(actualModel, prompt, result.Output, parseTools, msgs, reasoningOnR783, "/api/chat", r)
	if parsed.used {
		resp.Message.Reasoning = parsed.reasoning
		resp.Message.Thinking = parsed.reasoning
		output = parsed.content
		if toolsEnabled {
			if recovered, used := preferCompleteRawToolCallsR1048(result.Output, parsed.calls, req.Tools); used {
				parsed.calls = recovered
			}
		}
	} else if rsn, cnt, has := SplitReasoningContentFromPrompt(prompt, output); has {
		resp.Message.Reasoning = rsn
		// R108 (2026-10-13): каноническое имя поля в Ollama — `thinking`
		// (docs/architecture/balancer-cppworker-contract.md §4.1). Отдаём оба имени:
		// `thinking` понимают Ollama-клиенты (Cline/OpenWebUI), `reasoning`
		// остаётся для обратной совместимости с прежними сборками.
		resp.Message.Thinking = rsn
		output = cnt
	}
	if toolsEnabled {
		calls := parsed.calls
		if !parsed.used {
			calls = parseToolCallsForRequest(output, req.Tools)
		}
		// R113: схема инструментов запроса — для приведения arguments к объекту.
		if len(calls) > 0 {
			if violations := toolCallViolationsR1067(calls, req.Tools); len(violations) > 0 {
				logger.Get().Warnw("tool args invalid — explicit error (nonstream /api/chat)",
					"model", actualModel, "violations", truncateForLog(strings.Join(violations, "; "), 300))
				writeNativeToolSchemaErrorR1067(w, req.Model, violations)
				return
			}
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
	parseSurface      string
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
