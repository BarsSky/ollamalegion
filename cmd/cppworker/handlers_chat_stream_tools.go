// handlers_chat_stream_tools.go — R626 (2026-11-19): стрим-ответ с инструментами
// (`writeChatStreamResponseWithTools`, 985 строк).
//
// ЗАЧЕМ ВЫНЕСЕНО. Это самая большая функция репозитория и одновременно главный
// вкладчик в метрику «функций >300 строк». Перенос в отдельный файл — первый шаг:
// функция остаётся ОДНОЙ (поведение и порядок кадров не меняются), но перестаёт
// делить файл с HTTP-поверхностью чата, а её правки больше не конфликтуют с правками
// `handleChat`/`writeChatStreamResponse`.
//
// ПОВЕДЕНИЕ НЕ МЕНЯЛОСЬ: код перенесён как есть; тесты `cmd/cppworker` (наборы
// tools-совместимости и golden-кадры SSE) зелёные до и после.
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
)

// Правка R867 - только проводка новых хелперов (сессия разбора, восстановление
// незакрытого вызова, финальный content); декомпозиция - шаг R2/R3 плана
// читаемости (docs/plans/2026-11-19-readability-refactor.md), не эта правка.
//
//nolint:funlen // R867: функция уже в долге R526/R527 (245 операторов при лимите 100).
func writeChatStreamResponseWithTools(w http.ResponseWriter, r *http.Request, modelName, prompt string, params bridge.GenerationParams, jsonMode bool, thinkOverride *bool, tools []openAITool, promptNoThink string, clientCapped bool, msgs []chatMessage, enableThinking bool, plainMode bool) {
	// R83 (2026-09-26): тот же safeStreamWriter, что и в writeChatStreamResponse —
	// здесь тоже пишут две горутины (heartbeat + финальные чанки), и на длинной
	// генерации без мьютекса фреймы могли перемешаться.
	sw := newSafeStreamWriter(w, r, "writeChatStreamResponseWithTools", modelName)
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
	// Round 6 Fix 5: do NOT flush headers immediately — buffer the response.
	// Previously every prose token was sent on the wire and then the final
	// chunk tried to set content="" with tool_calls — clients got garbage
	// (raw JSON in chat). New approach: callback ONLY writes to outputBuf,
	// no flushes. After inference, parse tool_calls and emit one final
	// chunk (either tool_calls or content). Heartbeat goroutine keeps
	// the connection alive during long generations.
	sw.Flush()
	ctx := r.Context()
	// R63 (2026-09-15): per-infer AbortWatcher создаётся внутри GenerateStream
	// (inference.go:521), там где доступен abortFlag от C-bridge.
	start := time.Now()
	createdAt := time.Now().UTC().Format(time.RFC3339)
	// R66b: TTFT для prompt_eval_duration (см. writeChatStreamResponse).
	var firstTokenAt int64

	// Buffer full output for final tool_calls detection.
	var outputBuf strings.Builder

	// R482: сторож удержания вывода. См. tools_hold_max_bytes.go: без него шаблон,
	// который не закрывает канал размышлений до конца хода, держит ВЕСЬ ответ
	// до финального чанка («одним огромным куском», живая жалоба на 27B).
	var holdSince time.Time
	holdReleaseReason := ""
	holdReleasedAt := time.Time{}
	holdReleasedBytes := 0
	// R772: длительность снятия удержания, зафиксированная в момент снятия (а не
	// посчитанная в сводке по меткам: holdSince сбрасывается при естественном
	// закрытии блока, и разность давала отрицательное число).
	holdReleasedMs := int64(0)
	// R485: «удержание reasoning не снимали» — чтобы писать это в лог/кольцо один раз.
	holdKeptReasoning := false
	firstContentAt := time.Time{}

	// R404: размышления отдаём ДЕЛЬТАМИ, не дожидаясь закрытия блока.
	//
	// На tools-пути content удерживается окном (там может начаться разметка
	// tool call), но thinking вызовом инструмента быть не может — его можно
	// отдавать сразу. До R404 старт блока размышлений включал reasoningHold, и
	// при исчерпании бюджета ВНУТРИ блока клиент не получал ни байта минутами
	// (живой лог: 16647 символов размышлений, done_reason=length, 362 с, затем
	// повтор R188 ещё на столько же и обрыв).
	thinkingParser := NewReasoningStreamState()
	thinkingParser.SetImpliedOpen(PromptOpensReasoning(prompt))
	// R470 (2026-11-06): эхо размышлений на tools-пути — только по явной просьбе
	// клиента (think:true). Иначе Cline сохраняет их как текст нашего ответа, и
	// модель на следующем ходу видит свои размышления как свой прошлый ответ
	// (разбор — reasoning_echo.go). Разбор вывода и промпт не меняются.
	reasoningEcho := toolsThinkingEchoR470(thinkOverride)
	if plainMode {
		// R1126: plain /api/chat clients keep the native policy (reasoning is
		// delivered unless explicitly disabled), while tools/JSON mode keeps
		// the R470 default of not echoing thinking back into agent history.
		reasoningEcho = ReasoningWantedByClient(thinkOverride)
	}
	thinkingStreamed := false
	// anyStreamed — клиенту ушёл ХОТЬ ОДИН байт (thinking или content).
	// Нужен, чтобы не запускать R188-повтор после уже отданных размышлений:
	// повтор сгенерировал бы их заново и снова съел бюджет.
	anyStreamed := false
	// R406: видимый текст клиенту уже ушёл? Нужно, чтобы аварийный повтор без
	// размышлений не дублировал уже показанный ответ.
	contentStreamed := false

	// R527: кадр «запрос принят» и heartbeat-горутина вынесены вместе с их
	// разбором (startToolsStreamKeepalive): у функции остаётся только проводка.
	stopKeepalive := startToolsStreamKeepalive(sw, ctx, modelName, createdAt)
	defer stopKeepalive()

	// Snapshot for chat streaming (debug endpoint).
	var streamErr error
	defer func() {
		recordLastPromptFromErrorWithContext(modelName, "/api/chat", prompt, &params, len(tools) > 0 || jsonMode, streamErr, r)
	}()

	// R83/v56 (2026-10-01): потоковая отдача content.
	//
	// Round 6 Fix 5 буферизовал ответ целиком («клиент не должен видеть сырой
	// JSON tool call»), из-за чего на медленном инстансе клиент не получал ни
	// одного токена до конца генерации и отваливался по своему таймауту.
	// Теперь prose уходит по мере генерации, а маркер tool call удерживается
	// окном toolsStreamHoldback (см. tools_stream_content.go).
	streamContent := plainMode || toolsStreamContentEnabled()
	// R190 (2026-10-20): удержание из-за блока размышлений снимается, когда блок ЗАКРЫТ.
	// Раньше 	oolsHold после reasoning-маркера больше не снимался, и видимый ответ
	// (content_len=378 в живом логе) уходил клиенту одним кадром в конце хода.
	reasoningHold := false
	var emittedLen int
	// R429 (2026-11-04): РЕАЛЬНО отданные клиенту байты content, а не позиция в
	// буфере. Раньше сводка печатала emittedLen, и она врала в двух случаях:
	//   - хвост из финального чанка (не-tool_calls) отдаётся без сдвига
	//     emittedLen → сводка занижала поток (живой пример сегодня:
	//     streamed_content_bytes=3714 при принятых клиентом 14133);
	//   - сдвиг за маркер размышлений (R414) двигает emittedLen на длину
	//     маркера, которого клиент не получал.
	// Диагностика, по которой разбирают «ответ оборван/не доехал», обязана
	// считать отправленное, а не индексы — иначе разбор ведёт не туда.
	var streamedBytes int
	var toolsHold bool
	// R527: начало tools-стрима (дельты, сторожа удержания, callback, сама
	// генерация) вынесено в startToolsStreamGeneration. Состояние остаётся
	// здесь: финализация ниже читает и меняет те же переменные, а callback
	// меняет их через указатели — поэтому копий состояния нет.
	run := &toolsStreamRun{
		params:             params,
		w:                  w,
		ctx:                ctx,
		trace:              turnTraceFromContextR889(ctx),
		modelName:          modelName,
		createdAt:          createdAt,
		prompt:             prompt,
		outputBuf:          &outputBuf,
		sw:                 sw,
		r:                  r,
		thinkingParserCell: &thinkingParser,
		streamErr:          &streamErr,
		firstTokenAt:       &firstTokenAt,
		emittedLen:         &emittedLen,
		streamedBytes:      &streamedBytes,
		anyStreamed:        &anyStreamed,
		contentStreamed:    &contentStreamed,
		thinkingStreamed:   &thinkingStreamed,
		reasoningHold:      &reasoningHold,
		toolsHold:          &toolsHold,
		holdReleasedBytes:  &holdReleasedBytes,
		// R772: см. комментарий к полю — фиксируем длительность в момент снятия.
		holdReleasedMs:    &holdReleasedMs,
		holdKeptReasoning: &holdKeptReasoning,
		holdSince:         &holdSince,
		holdReleasedAt:    &holdReleasedAt,
		firstContentAt:    &firstContentAt,
		holdReleaseReason: &holdReleaseReason,
		streamContent:     streamContent,
		reasoningEcho:     reasoningEcho,
	}
	if run.trace != nil {
		run.trace.Stage("generation", "started", "ok",
			"stream_content", streamContent,
			"reasoning_echo", reasoningEcho,
			"tools", len(tools),
			"prompt_chars", len(prompt),
			"n_predict", params.NPredict,
		)
	}
	// R867: сессия структурного разбора открывается ДО генерации: callback
	// кормит её токенами по мере поступления. Недоступна (нет шаблона,
	// auto-parser не построен, generation prompt не совпал) - ход идёт прежним
	// текстовым путём, причина остаётся в сводке.
	if chatParseEnabledR867() {
		run.parseMsgs = msgs
		if len(tools) > 0 {
			if encoded, encErr := json.Marshal(tools); encErr == nil {
				run.parseToolsJSON = string(encoded)
			}
		}
		run.requestParseR867(prompt, enableThinking)
	}
	// R867: сессия разбора - C++ объект. Закрываем её на ЛЮБОМ выходе, включая
	// ошибку генерации до первого токена (startToolsStreamGeneration тогда сам
	// пишет кадр ошибки и возвращает false).
	defer func() {
		if run.parseSess != nil {
			run.parseSess.Close()
			run.parseSess = nil
		}
	}()
	if !startToolsStreamGeneration(run) {
		return
	}
	emitContentDelta := run.emitContentDelta
	emitThinkingDelta := run.emitThinkingDelta
	callback := run.callback

	fullOutput := outputBuf.String()
	duration := time.Since(start)

	// ?????????? ?????????? tool_calls ?? ?????????? ??????.
	//
	// R106c (2026-10-12): СНАЧАЛА отделяем reasoning. С включёнными
	// размышлениями модель отдаёт
	//	<|channel>thought … <channel|>[{"name":"read_files", …}]
	// и раньше весь этот текст уходил в message.content: размышления не
	// отделялись, parseToolCallsFromOutput получал строку с thinking-префиксом и
	// часто не находил вызов → клиент (Cline) видел «команду инструмента в
	// квадратных скобках» вместо вызова инструмента.
	//
	// R108 (2026-10-13): разбор безусловный (по тегам, не по имени модели), а при
	// явном think=false размышления не отдаются вовсе — см. «Политика отдачи
	// reasoning» в reasoning_content.go.
	reasoningOut, outputForParse, toolCalls, hasReasoning, toolCallsFromReasoning :=
		run.parseAttemptR867(fullOutput, thinkOverride, tools)
	if hasReasoning {
		logger.Get().Infow(i18n.T("cppworker.handlers_chat.tools_reasoning_split"),
			"model", modelName, "reasoning_len", len(reasoningOut), "reasoning_echo", reasoningEcho, "content_len", len(outputForParse),
			"reasoning_sent", reasoningOut != "" && reasoningEcho,
			"reasoning_echo", reasoningEcho)
	}
	// R406: токены первой попытки нужны для решения о повторе без размышлений
	// и для честного eval_count (если повтор состоится — сложим обе попытки).
	generatedTokens := countTokensSafe(modelName, fullOutput)
	// budgetTokens — токены ПОСЛЕДНЕЙ попытки: по ним решается «упёрлись в
	// n_predict». generatedTokens после повтора — сумма обеих попыток (usage),
	// и по ней бюджет всегда выглядел бы исчерпанным.
	budgetTokens := generatedTokens

	// R909: Qwen4 через Cline - структурный парсер может вернуть пустые
	// content/reasoning/tool_calls при непустом сыром выводе. Восстанавливаем
	// вывод до решения о повторе, иначе ход уходит клиенту как пустой length.
	applyEmptyParseRecoveryR909 := func() {
		if !run.parseActive || len(toolCalls) > 0 || contentStreamed ||
			strings.TrimSpace(reasoningOut) != "" ||
			strings.TrimSpace(cleanFinalContent(outputForParse)) != "" ||
			strings.TrimSpace(fullOutput) == "" {
			return
		}
		rec := recoverEmptyParseR909(prompt, fullOutput, thinkOverride, tools)
		if !rec.hasReasoning && len(rec.toolCalls) == 0 && strings.TrimSpace(cleanFinalContent(rec.outputForParse)) == "" {
			return
		}
		reasoningOut = rec.reasoningOut
		outputForParse = rec.outputForParse
		toolCalls = rec.toolCalls
		hasReasoning = rec.hasReasoning
		toolCallsFromReasoning = rec.fromReasoning
		logger.Get().Infow("writeChatStreamResponseWithTools: пустой структурный разбор восстановлен по сырому выводу (R909)",
			"request_id", getRequestID(r),
			"model", modelName,
			"reasoning_len", len(reasoningOut),
			"content_len", len(cleanFinalContent(outputForParse)),
			"tool_calls", len(toolCalls))
		recordWorkerEventR483(r, "/api/chat", "chat_parse_empty_recovered",
			fmt.Sprintf("reasoning_len=%d content_len=%d tool_calls=%d",
				len(reasoningOut), len(cleanFinalContent(outputForParse)), len(toolCalls)))
	}
	applyEmptyParseRecoveryR909()

	// R83/v59 (2026-10-01) + R110 (2026-10-13): повтор генерации, когда видимого
	// ответа не получилось.
	//
	// Живой факт (пробник debug/streamprobe, gemma-4-E4B-it-Q4_K_M, запрос Cline
	// с 18 tools): модель иногда завершает ход ПЕРВЫМ же токеном EOG — в
	// /debug-логе видно raw_len=0, то есть не сгенерировано ни байта. Клиенту
	// уходил чанк "model produced an empty response", и ни повторить, ни понять
	// причину он не мог.
	//
	// R110: тот же симптом даёт вывод из ОДНИХ служебных токенов шаблона
	// (`<end_of_turn>`) — после чистки видимого текста нет. Повтор безопасен
	// ровно тем же условием, что и раньше: клиенту не отправлено ни байта
	// (emittedLen == 0), иначе он получил бы два ответа подряд.
	//
	// Сэмплирование стохастично, поэтому повторный проход обычно даёт ответ.
	if len(toolCalls) == 0 {
		// R188 (2026-10-20): клиентский лимит длины ответа делает повтор бессмысленным —
		// тот же лимит отрежет тот же вывод. При ограниченном выводе разрешён максимум
		// один повтор (см. handlers_chat_retry.go).
		retryBudget := emptyOutputRetryBudget(clientCapped)
		if clientCapped {
			// R464 (2026-11-06): «клиент задал длину» — это только ЯВНЫЙ
			// num_predict/max_tokens. Наш собственный дефолт (8192 для
			// reasoning-моделей) таким ограничением не является: раньше лог
			// утверждал «клиент задал длину ответа n_predict=8192», хотя клиент
			// длину не задавал, и бюджет повторов урезался без причины.
			logger.Get().Infow(i18n.T("cppworker.handlers_chat.tools_retry_limited_r188"),
				"model", modelName, "n_predict", params.NPredict, "retries_allowed", retryBudget,
				"client_set_limit", true)
		}
		for attempt := 1; attempt <= retryBudget; attempt++ {
			// R404: клиенту уже ушли размышления (или текст) — повтор
			// сгенерировал бы их заново и снова съел бы весь бюджет. Живой
			// случай: 16647 символов thinking, 0 видимого текста, n_predict=4096,
			// повтор R188 — ещё 6 минут тишины и обрыв клиентом.
			if anyStreamed {
				logger.Get().Infow("writeChatStreamResponseWithTools: retry skipped — stream already started (R404)",
					"model", modelName, "attempt", attempt,
					"thinking_streamed", thinkingStreamed,
					"n_predict", params.NPredict)
				break
			}
			emptyOutput := shouldRetryEmptyStreamingOutput(fullOutput, emittedLen, ctx)
			// R113 (2026-10-13): повторяем и тогда, когда модель ВЫДАЛА разметку
			// вызова, но распознать её не удалось. Повтор безопасен по тому же
			// условию: клиенту не отправлено ни байта (emittedLen == 0) — в
			// tools-пути разметка удерживается окном, поэтому обычно так и есть.
			unparsedMarkup := shouldRetryUnparsedToolMarkup(fullOutput, emittedLen, ctx)
			if !emptyOutput && !unparsedMarkup {
				break
			}
			// R483: повтор из-за пустого/нераспознанного вывода — событие хода.
			recordWorkerEventR483(r, "/api/chat", "turn_retry",
				retryReasonLabel(emptyOutput, unparsedMarkup))
			logger.Get().Warnw(i18n.T("cppworker.handlers_chat.tools_retry"),
				"model", modelName, "attempt", attempt, "reason", retryReasonLabel(emptyOutput, unparsedMarkup),
				"raw_len", len(fullOutput),
				"raw_head", truncateForLog(fullOutput, 80),
				"prompt_tokens", countTokensSafe(modelName, prompt))
			outputBuf.Reset()
			emittedLen = 0
			toolsHold = false
			// R404: парсер thinking тоже начинается с чистого листа — иначе
			// дельты второй попытки смешались бы с состоянием первой.
			thinkingParser = NewReasoningStreamState()
			thinkingParser.SetImpliedOpen(PromptOpensReasoning(prompt))
			thinkingStreamed = false
			atomic.StoreInt64(&firstTokenAt, 0)
			// R867: новая попытка - чистая сессия разбора (старая уже закрыта
			// finish'ем), иначе дельты второй попытки смешались бы с первой.
			run.requestParseR867(prompt, enableThinking)
			if retryErr := generateStreamWithRamFallback(ctx, modelName, prompt, params, callback, false); retryErr != nil {
				logger.Get().Warnw(i18n.T("cppworker.handlers_chat.tools_retry_failed"),
					"model", modelName, "attempt", attempt, "error", retryErr)
				break
			}
			fullOutput = outputBuf.String()
			duration = time.Since(start)
			reasoningOut, outputForParse, toolCalls, hasReasoning, toolCallsFromReasoning =
				run.parseAttemptR867(fullOutput, thinkOverride, tools)
			logger.Get().Infow(i18n.T("cppworker.handlers_chat.tools_retry_done"),
				"model", modelName, "attempt", attempt, "raw_len", len(fullOutput),
				"tool_calls", len(toolCalls), "visible_len", len(cleanFinalContent(outputForParse)),
				"has_reasoning", hasReasoning)
			if len(toolCalls) > 0 {
				break
			}
		}
	}

	// R909: повтор R188 мог снова получить пустой структурный разбор.
	applyEmptyParseRecoveryR909()

	// R406 (2026-11-03): АВАРИЙНЫЙ ПОВТОР БЕЗ РАЗМЫШЛЕНИЙ.
	//
	// ЖИВОЙ ДЕФЕКТ (Cline): клиент задаёт max_tokens (4096), модель тратит весь
	// бюджет на thinking и не выдаёт видимого ответа. Мы честно отдаём
	// done_reason=length, Cline трактует это как «output token limit» и
	// запускает overflow-recovery: compacting → compacted, пересказ истории,
	// повтор — и часть переписки исчезает, а клиент падает с
	// «text part … not found».
	//
	// Повтор с ВЫКЛЮЧЕННЫМ thinking (тот же бюджет, тот же запрос, только
	// enable_thinking=false в chat template) даёт модели шанс ответить вместо
	// повторного ухода в размышления. Условие — ничего видимого ещё не ушло
	// (thinking-дельты не считаются: они уже показаны и повторять их не нужно).
	// R493: promptOpensReasoning — шаблон сам открыл <think> в конце промпта;
	// в таком случае сырой вывод БЕЗ маркеров — это размышления, и предикат
	// обязан их видеть (иначе живой «пустой ответ» после 8 минут thinking).
	// R527: повтора ещё не было — блок ниже единственный вход в него, поэтому
	// retried=false. Переменная-флаг удалена: присваивание после повтора ни на что
	// не влияло (ineffassign), и она не переживала свою же область чтения.
	retryWithoutThinking := toolsShouldRetryWithoutThinkingR406(params.NPredict, generatedTokens, fullOutput,
		cleanFinalContent(outputForParse), promptNoThink, contentStreamed, len(toolCalls), false,
		PromptOpensReasoning(prompt), reasoningBudgetTokensR493())
	retryReason := "reasoning_budget_or_output_limit"
	if !retryWithoutThinking {
		retryWithoutThinking = toolsShouldRetryWithoutThinkingR783R909(prompt, fullOutput,
			cleanFinalContent(outputForParse), promptNoThink, contentStreamed, len(toolCalls))
		retryReason = "reasoning_ate_visible_answer"
	}
	if retryWithoutThinking {

		attempt1Tokens := generatedTokens
		logger.Get().Warnw("writeChatStreamResponseWithTools: visible answer is missing after reasoning — retrying with thinking disabled (R406)",
			"request_id", getRequestID(r),
			"model", modelName, "path", "/api/chat",
			"n_predict", params.NPredict,
			"generated_tokens", generatedTokens,
			"reasoning_chars", reasoningCharsRawR394(fullOutput),
			"thinking_streamed", thinkingStreamed,
			// R873: это решение определяет, увидит ли клиент content вообще.
			"content_streamed", contentStreamed,
			"tool_calls", len(toolCalls),
			"prompt_opens_reasoning", PromptOpensReasoning(prompt),
			"reasoning_budget", reasoningBudgetTokensR493(),
			// R909: повтор не только по исчерпанному бюджету: Qwen4 закончил
			// ход внутри размышлений, не отдав ни ответа, ни вызова.
			"retry_reason", retryReason)
		outputBuf.Reset()
		emittedLen = 0
		toolsHold = false
		reasoningHold = false
		// thinkingStreamed НЕ сбрасываем: клиент уже видел размышления первой
		// попытки, в финале их дублировать нельзя.
		thinkingParser = NewReasoningStreamState()
		thinkingParser.SetImpliedOpen(false)
		atomic.StoreInt64(&firstTokenAt, 0)
		// R867: повтор без размышлений - сессия тоже без размышлений: её
		// generation prompt обязан совпасть с promptNoThink (шаблон закроет
		// <think> сразу), иначе ход вернётся на текстовый разбор.
		run.requestParseR867(promptNoThink, false)
		if retryErr := generateStreamWithRamFallback(ctx, modelName, promptNoThink, params, callback, false); retryErr != nil {
			logger.Get().Warnw("writeChatStreamResponseWithTools: no-thinking retry failed (R406)",
				"model", modelName, "error", retryErr)
		} else {
			fullOutput = outputBuf.String()
			duration = time.Since(start)
			reasoningOut, outputForParse, toolCalls, _, toolCallsFromReasoning =
				run.parseAttemptR867(fullOutput, thinkOverride, tools)
			// eval_count — сумма обеих попыток: клиент видел thinking первой и
			// ответ второй; занижать нельзя (по usage он считает контекст).
			// Для решения о бюджете берём ТОЛЬКО вторую попытку: первая уже
			// израсходовала n_predict на размышления, но ответ второй может
			// быть полным.
			retryTokens := countTokensSafe(modelName, fullOutput)
			generatedTokens = attempt1Tokens + retryTokens
			budgetTokens = retryTokens
			logger.Get().Infow("writeChatStreamResponseWithTools: no-thinking retry produced output (R406)",
				"model", modelName,
				"attempt1_tokens", attempt1Tokens,
				"attempt2_tokens", generatedTokens-attempt1Tokens,
				"tool_calls", len(toolCalls),
				"visible_len", len(cleanFinalContent(outputForParse)))
		}
	}

	// R909: повтор без thinking тоже мог вернуть пустой структурный разбор.
	applyEmptyParseRecoveryR909()

	// R247 (2026-10-26), этап A+F плана: STRICT-аргументы.
	//
	// Клиент объявил tools[].function.strict=true — значит аргументы обязаны
	// соответствовать схеме (structured outputs). Ремонт R246 покрывает типовые
	// расхождения, но не все; раньше невалидный вызов уходил клиенту, тот отвечал
	// ошибкой инструмента, и агент тратил ход.
	//
	// Здесь: проверить по схеме и, если клиенту ещё ничего не отправлено, один
	// раз повторить генерацию (тот же промпт — сэмплирование стохастично).
	if len(toolCalls) > 0 {
		violations := toolCallViolationsR1067(toolCalls, tools)
		if len(violations) > 0 {
			logger.Get().Warnw("tool args invalid, retrying generation once",
				"model", modelName, "tool", toolCalls[0].Function.Name,
				"violations", truncateForLog(strings.Join(violations, "; "), 300))
			if emittedLen == 0 && !anyStreamed {
				outputBuf.Reset()
				toolsHold = false
				thinkingParser = NewReasoningStreamState()
				thinkingParser.SetImpliedOpen(PromptOpensReasoning(prompt))
				thinkingStreamed = false
				atomic.StoreInt64(&firstTokenAt, 0)
				// R867: чистый разбор новой попытки (см. R188-повтор выше).
				run.requestParseR867(prompt, enableThinking)
				if retryErr := generateStreamWithRamFallback(ctx, modelName, prompt, params, callback, false); retryErr == nil {
					fullOutput = outputBuf.String()
					duration = time.Since(start)
					reasoningOut, outputForParse, toolCalls, _, toolCallsFromReasoning =
						run.parseAttemptR867(fullOutput, thinkOverride, tools)
					if len(toolCalls) > 0 {
						violations = toolCallViolationsR1067(toolCalls, tools)
					} else {
						violations = nil
					}
				} else {
					logger.Get().Warnw(i18n.T("cppworker.handlers_chat.tools_retry_failed"),
						"model", modelName, "error", retryErr)
				}
			}
			if len(violations) > 0 {
				logger.Get().Warnw("tool args still invalid — explicit error, call not delivered",
					"model", modelName, "violations", truncateForLog(strings.Join(violations, "; "), 300))
				writeNativeToolSchemaStreamErrorR1067(w, sw, modelName, createdAt, violations)
				return
			}
			if len(toolCalls) > 0 {
				logger.Get().Infow("tool args valid after schema check/retry",
					"model", modelName, "tool", toolCalls[0].Function.Name)
			}
		}
	}

	// R909: после strict-повтора разбор мог снова оказаться пустым.
	applyEmptyParseRecoveryR909()

	// R404: выпустить хвост, который парсер thinking удерживал (возможный
	// неполный маркер). Без этого последние символы размышлений терялись бы:
	// они не входили ни в одну дельту, а в финальном чанке thinking мы больше
	// не дублируем, если он уже отдан дельтами.
	if thinkingTail, _ := thinkingParser.FinalizeForStream(); thinkingTail != "" {
		emitThinkingDelta(thinkingTail)
	}

	// R394.2 (2026-11-04): сколько токенов реально сгенерировано — считаем
	// ТОКЕНИЗАТОРОМ по сырому выводу (то же число, что уходит в eval_count).
	//
	// ЖИВОЙ ПРОГОН на стенде показал, почему НЕЛЬЗЯ считать вызовы callback'а:
	// при num_predict=16 воркер выдал eval_count=17, а callback'ов с непустым
	// токеном было 14 (часть токенов приходит пустой строкой/служебной).
	// Счётчик по callback'ам занижал вывод, бюджет считался неизрасходованным,
	// и обрезанный ответ снова закрывался как done_reason=stop — ровно то, что
	// чинит R394. Токенизатор даёт точное число независимо от того, как мост
	// режет поток на куски.
	//
	// R406: generatedTokens посчитан выше и уже учитывает возможный повтор без
	// размышлений (сумма обеих попыток) — второй раз не пересчитываем.

	// R867 (2026-12-09): НЕЗАКРЫТЫЙ БЛОК ВЫЗОВА ВОССТАНАВЛИВАЕТСЯ ТЕКСТОМ.
	//
	// ЖИВОЙ ПРОГОН (Qwen3.8-9B, /api/chat + tools, 2026-12-09): модель выдала
	//	<tool_call><function=editor><parameter=path>…</parameter></function>
	// и оборвалась на `</function>` БЕЗ `</tool_call>`. PEG-парсер llama.cpp
	// такой блок вызовом не считает (шаблон требует закрывающий тег), поэтому
	// структура пустая, а разметка осталась в content. Отдача content на этом
	// пути уже остановлена (applyParseChunkR867), но и вызов терять нельзя:
	// агентский клиент получил бы пояснение «нераспознанный формат» и повторил ход.
	//
	// Поэтому, ТОЛЬКО когда структура пуста, а разметка в выводе есть, вызов
	// восстанавливается прежним текстовым парсером. Это не возврат к угадыванию:
	// основной путь по-прежнему структурный, а здесь шаблон прямо сказал, что
	// вызова нет; восстанавливаем ровно то, что уже распознаётся как блок.
	if run.parseActive && run.parseMarkup && len(toolCalls) == 0 && len(tools) > 0 {
		recovered, trimmed := recoverStructuredCallR867(run, fullOutput, outputForParse, tools)
		if len(recovered) > 0 {
			toolCalls = recovered
			outputForParse = trimmed
			recordWorkerEventR483(r, "/api/chat", "chat_parse_call_recovered",
				fmt.Sprintf("calls=%d content_len=%d", len(recovered), len(outputForParse)))
			logger.Get().Warnw(i18n.T("cppworker.handlers_chat.parse_call_recovered"),
				"model", modelName, "tool_calls", len(recovered),
				"tool", recovered[0].Function.Name,
				"markup_at", run.parseMarkupAt, "raw_len", len(fullOutput))
		} else {
			recordWorkerEventR483(r, "/api/chat", "chat_parse_markup_unrecovered",
				fmt.Sprintf("content_len=%d raw_len=%d", len(outputForParse), len(fullOutput)))
			logger.Get().Warnw(i18n.T("cppworker.handlers_chat.parse_markup_unrecovered"),
				"model", modelName, "content_len", len(outputForParse), "raw_len", len(fullOutput))
		}
	}

	// R113 (2026-10-13): РАЗМЕТКА ВЫЗОВА НЕ ЯВЛЯЕТСЯ ОТВЕТОМ.
	//
	// Проверка стоит ЗДЕСЬ, до ветки «сырой вывод как content»: cleanFinalContent
	// разметку вызова не знает и НЕ делает вывод пустым, поэтому прежняя ветка не
	// срабатывала и разметка уезжала клиенту через финальный чанк (живой прогон:
	// content 2456 символов с сырым JSON вызова). Агентский клиент видит тогда
	// финальный ответ вместо вызова и помечает задачу выполненной — жалоба
	// «инструмент опять оказался в теле ответа».
	//
	// R430 (2026-11-04): если разметка найдена, а вызов не распознан, а проза
	// ЕСТЬ (markup_stripped), клиенту мало одной прозы: агентский клиент считает
	// ход завершённым и задачу — выполненной, хотя инструмент не вызывался
	// (живая жалоба: «Cline пишет COMPLETED, файла нет»). Поэтому к прозе
	// добавляется пояснение — один раз, в одном месте (см. unparsedNoticeR430).
	var unparsedNoticeR430 string
	// R468 (2026-11-06): ПОЧЕМУ вызов не выполнен — две разные причины, и
	// клиенту нельзя называть не ту.
	//
	// Живой артефакт (RAW-20261106-153057): модель выдала нативный вызов
	// call:editor{…}, парсер его РАЗОБРАЛ, но в запросе было объявлено 5
	// инструментов без editor — R428 правильно отбросил вызов. Текст же
	// говорил «нераспознанный формат», и оператор шёл чинить парсер.
	// Здесь считается именно случай «распознали, но не объявлен».
	undeclaredToolCallNames := undeclaredCallNamesR468(outputForParse, tools)
	honestNotice := unparsedToolCallNoticeR430
	if len(undeclaredToolCallNames) > 0 {
		honestNotice = undeclaredCallNoticeR468(undeclaredToolCallNames, tools)
	}
	if len(toolCalls) == 0 && looksLikeToolCallMarkup(outputForParse) {
		visibleAfterStrip := strings.TrimSpace(stripToolCallMarkup(cleanFinalContent(outputForParse)))
		if visibleAfterStrip == "" {
			logger.Get().Warnw(i18n.T("cppworker.handlers_chat.tools_markup_unparsed"),
				"model", modelName,
				"raw_len", len(fullOutput),
				"emitted_len", emittedLen,
				"preview", truncateForLog(outputForParse, 300))
			// R427: СЫРОЙ вывод сохраняем ПЕРЕД принятием решения.
			// R468: reason называет настоящую причину — «вызов распознан, но
			// инструмент не объявлен» отдельно от «разметку не распознали».
			unparsedReason := "markup_unparsed"
			if len(undeclaredToolCallNames) > 0 {
				unparsedReason = "call_undeclared"
			}
			recordUnparsedCaptureFieldsR468(modelName, "/api/chat", unparsedReason,
				fullOutput, outputForParse, emittedLen, generatedTokens, params.NPredict, tools,
				undeclaredToolCallNames)
			if len(undeclaredToolCallNames) > 0 {
				logger.Get().Warnw("R468: вызов распознан, но инструмент не объявлен клиентом",
					"model", modelName,
					"called", strings.Join(undeclaredToolCallNames, ","),
					"declared_count", len(tools))
			}
			// R428: ХОД БОЛЬШЕ НЕ УБИВАЕТСЯ. Раньше здесь уходил errChunk с
			// done_reason:"error" и пустым content: клиент (Cline) сохранял наше
			// сообщение об ошибке как реплику ассистента, ход терялся, а следующий
			// ответ модели строился уже по испорченной истории (живая сессия:
			// после такого срыва обе модели начали писать файлы текстом).
			// Теперь отдаём честное пояснение как обычный финальный ответ —
			// клиент продолжает сессию, а сырой вывод лежит в диагностике.
			// R320: причина НЕ прошивается "stop" — считаем её по контракту
			// (обрезанный reasoning/бюджет = length), иначе клиент считает ход
			// законченным. Контракт R428: этот чанк — обычный финальный ответ.
			noticeReason := toolsTerminalReasonR394(fullOutput, outputForParse, prompt,
				len(toolCalls), params.NPredict, budgetTokens)
			noticeChunk := map[string]interface{}{
				"model":      modelName,
				"created_at": createdAt,
				"message": map[string]string{
					"role":    "assistant",
					"content": honestNotice,
				},
				"done":        true,
				"done_reason": noticeReason,
			}
			noticeJSON, _ := json.Marshal(noticeChunk)
			sw.Writef("%s\n", noticeJSON)
			sw.Flush()
			return
		} else {
			logger.Get().Warnw(i18n.T("cppworker.handlers_chat.tools_markup_stripped"),
				"model", modelName,
				"visible_len", len(visibleAfterStrip),
				"raw_len", len(fullOutput))
			// R427: разметка снята, но проза доставлена — фиксируем СЫРОЙ вывод:
			// так видно, в какой форме модель прислала вызов и почему он не распознан.
			unparsedReason := "markup_stripped"
			if len(undeclaredToolCallNames) > 0 {
				unparsedReason = "call_undeclared"
			}
			recordUnparsedCaptureFieldsR468(modelName, "/api/chat", unparsedReason,
				fullOutput, outputForParse, emittedLen, generatedTokens, params.NPredict, tools,
				undeclaredToolCallNames)
			if len(undeclaredToolCallNames) > 0 {
				logger.Get().Warnw("R468: вызов распознан, но инструмент не объявлен клиентом",
					"model", modelName,
					"called", strings.Join(undeclaredToolCallNames, ","),
					"declared_count", len(tools))
			}
			// R430: пояснение добавляется к прозе (см. unparsedNoticeR430 выше) —
			// клиент видит, что вызов не выполнен, а проза не теряется.
			// R468: текст зависит от причины — «не объявлен» вместо
			// «нераспознанный формат», когда мы его распознали.
			unparsedNoticeR430 = honestNotice
		}
	}

	// 2026-06-24: ???????? ?? ?????? ????? ????? cleanFinalContent (gemma antiprompt).
	if len(toolCalls) == 0 && reasoningOut == "" && strings.TrimSpace(cleanFinalContent(outputForParse)) == "" {
		// R83/v51 (2026-10-12): не врём клиенту "empty response", если модель
		// реально что-то сгенерировала — просто наша очистка/парсер не смогли
		// распознать вывод (например, незакрытый tool-call блок, который срезал
		// antiprompt, или служебные токены, оставшиеся без полезного текста).
		// Отдаём сырой (но безопасный для клиента) вывод как content, чтобы
		// пользователь видел, что именно ответила модель.
		rawPreview := strings.TrimSpace(sanitizeStreamText(outputForParse))
		meaningful := stripKnownServiceTokens(rawPreview)
		// R867 (2026-12-09): НЕЗАКРЫТЫЙ БЛОК ВЫЗОВА ВОССТАНАВЛИВАЕТСЯ ТЕКСТОМ.
		//
		// ЖИВОЙ ПРОГОН (Qwen3.8-9B, /api/chat + tools, 2026-12-09): модель выдала
		//	<tool_call><function=editor><parameter=path>…</parameter></function>
		// и оборвалась на `</function>` БЕЗ `</tool_call>`. PEG-парсер llama.cpp
		// такой блок вызовом не считает (шаблон требует закрывающий тег), поэтому
		// структура пустая, а разметка осталась в content. Отдача content на этом
		// пути уже остановлена (applyParseChunkR867), но и вызов терять нельзя:
		// агентский клиент получил бы пояснение «нераспознанный формат» и повторил ход.
		//
		// Поэтому, ТОЛЬКО когда структура пуста, а разметка в выводе есть, вызов
		// восстанавливается прежним текстовым парсером. Это не возврат к угадыванию:
		// основной путь по-прежнему структурный, а здесь шаблон прямо сказал, что
		// вызова нет; восстанавливаем ровно то, что уже распознаётся как блок.
		if run.parseActive && run.parseMarkup && len(toolCalls) == 0 && len(tools) > 0 {
			recovered := parseToolCallsForRequest(fullOutput, tools)
			if len(recovered) > 0 {
				toolCalls = recovered
				atContent := run.parseMarkupAt
				if atContent <= 0 || atContent > len(outputForParse) {
					atContent = toolCallMarkupStartR429(outputForParse)
				}
				if atContent >= 0 && atContent <= len(outputForParse) {
					outputForParse = outputForParse[:atContent]
				}
				recordWorkerEventR483(r, "/api/chat", "chat_parse_call_recovered",
					fmt.Sprintf("calls=%d content_len=%d", len(recovered), len(outputForParse)))
				logger.Get().Warnw(i18n.T("cppworker.handlers_chat.parse_call_recovered"),
					"model", modelName, "tool_calls", len(recovered),
					"tool", recovered[0].Function.Name,
					"markup_at", atContent, "raw_len", len(fullOutput))
			} else {
				recordWorkerEventR483(r, "/api/chat", "chat_parse_markup_unrecovered",
					fmt.Sprintf("content_len=%d raw_len=%d", len(outputForParse), len(fullOutput)))
				logger.Get().Warnw(i18n.T("cppworker.handlers_chat.parse_markup_unrecovered"),
					"model", modelName, "content_len", len(outputForParse), "raw_len", len(fullOutput))
			}
		}

		// R113 (2026-10-13): РАЗМЕТКА ВЫЗОВА НЕ ЯВЛЯЕТСЯ ОТВЕТОМ.
		//
		// Раньше здесь сырой вывод отдавался как content — и клиент получал в теле
		// ответа текст вызова инструмента (живая жалоба: «инструмент опять оказался
		// в теле ответа»). Для агентского клиента это худший исход: вызова он не
		// видит (tool_calls пуст), считает сообщение финальным ответом и помечает
		// задачу выполненной после первой итерации (COMPLETE).
		//
		// Правильное поведение: если в выводе есть обёртка вызова, а вызов не
		// распознан — сообщить об ошибке, а не отдавать разметку текстом.
		if looksLikeToolCallMarkup(outputForParse) && stripToolCallMarkup(meaningful) == "" {
			logger.Get().Warnw(i18n.T("cppworker.handlers_chat.tools_markup_unparsed"),
				"model", modelName,
				"raw_len", len(fullOutput),
				"emitted_len", emittedLen,
				"preview", truncateForLog(outputForParse, 300))
			// R427: второй вход в ту же ошибку (путь «пустой видимый вывод»).
			// Сырой вывод сохраняем для диагностики.
			recordUnparsedCapture(modelName, "/api/chat", "empty_after_strip",
				fullOutput, outputForParse, emittedLen, generatedTokens, params.NPredict, tools)
			// R428: ход не убиваем — уходим в обычную ветку ниже, которая отдаст
			// пояснение вместо done_reason:"error" (см. комментарий выше).
			// R320: причина НЕ прошивается "stop" — считаем её по контракту
			// (обрезанный reasoning/бюджет = length), иначе клиент считает ход
			// законченным. Контракт R428: этот чанк — обычный финальный ответ.
			noticeReason := toolsTerminalReasonR394(fullOutput, outputForParse, prompt,
				len(toolCalls), params.NPredict, budgetTokens)
			noticeChunk := map[string]interface{}{
				"model":      modelName,
				"created_at": createdAt,
				"message": map[string]string{
					"role":    "assistant",
					"content": honestNotice,
				},
				"done":        true,
				"done_reason": noticeReason,
			}
			noticeJSON, _ := json.Marshal(noticeChunk)
			sw.Writef("%s\n", noticeJSON)
			sw.Flush()
			return
		}
		// R394.2 (2026-11-04): бюджет ушёл в размышления, а клиент их не видит
		// (think=false) — видимого вывода нет вообще. Раньше такой ход закрывался
		// ошибкой «model produced an empty response» (или пустым stop), и агентский
		// клиент терял ход: модель на самом деле рассуждала и упёрлась в лимит.
		// Отдаём пояснение и честную причину — клиент продолжит ход вместо
		// «пустого ответа». Разметку вызова по-прежнему считаем ошибкой (выше).
		// R417 (2026-11-03): если РАСПОЗНАН tool_calls — это валидный ход, а не
		// «пустой ответ». Пояснение «модель сгенерировала только размышления»
		// здесь не нужно: клиент получит его как текст ответа рядом с вызовом
		// инструмента и сохранит в истории (живой случай: Qwen3.8-9B, вызов
		// read_files + пояснение в content).
		if emittedLen == 0 {
			if notice := toolsTerminalContentReasoningR493("", fullOutput, PromptOpensReasoning(prompt)); notice != "" {
				reason := toolsTerminalReasonR394(fullOutput, outputForParse, prompt,
					len(toolCalls), params.NPredict, budgetTokens)
				logger.Get().Warnw(i18n.T("cppworker.handlers_chat.tools_reasoning_only_notice"),
					"request_id", getRequestID(r),
					"model", modelName, "path", "/api/chat", "raw_len", len(fullOutput),
					"reasoning_chars", reasoningCharsRawR394(fullOutput),
					"n_predict", params.NPredict, "generated_tokens", generatedTokens,
					"done_reason", reason,
					// R873: клиент (Cline) видит ТОЛЬКО это пояснение и запускает
					// overflow-recovery (compacting) — именно оттуда берётся
					// «text part … not found». Эти поля показывают состояние
					// стрима в момент решения, чтобы случай находился по логу.
					"emitted_len", emittedLen,
					"content_streamed", contentStreamed,
					"thinking_streamed", thinkingStreamed,
					"tool_calls", len(toolCalls),
					"prompt_opens_reasoning", PromptOpensReasoning(prompt),
					"reasoning_budget", reasoningBudgetTokensR493(),
					"hint", "клиенту уходит пояснение вместо content; Cline может запустить "+
						"overflow-recovery (compacting) и затем упасть на «text part not found»")
				noticeChunk := map[string]interface{}{
					"model":       modelName,
					"created_at":  createdAt,
					"message":     map[string]string{"role": "assistant", "content": notice},
					"done":        true,
					"done_reason": reason,
				}
				noticeJSON, _ := json.Marshal(noticeChunk)
				sw.Writef("%s\n", noticeJSON)
				sw.Flush()
				return
			}
		}
		if rawPreview != "" && meaningful != "" {
			// R83/v56: если часть ответа уже ушла дельтами, повторно её не
			// отправляем — иначе клиент, складывающий чанки, увидит текст дважды.
			tail := rawPreview
			if emittedLen > 0 && emittedLen <= len(fullOutput) {
				// R429/R430: и здесь режем по началу разметки вызова — иначе
				// «сырой вывод как content» снова вернул бы тело вызова клиенту.
				tail, _ = visibleTailR429(fullOutput, emittedLen)
			}
			// R113: даже в «сыром» тексте вырезаем разметку вызова — она не ответ.
			tail = stripToolCallMarkup(tail)
			logger.Get().Warnw(i18n.T("cppworker.handlers_chat.tools_unparsed_raw_content"),
				"model", modelName,
				"raw_len", len(fullOutput),
				"clean_len", len(cleanFinalContent(outputForParse)),
				"emitted_len", emittedLen,
				"preview", truncateForLog(tail, 300))
			// R483: «модель выдала разметку, но вызов не распознан» — в кольцо.
			recordWorkerEventR483(r, "/api/chat", "unparsed_tool_markup",
				fmt.Sprintf("raw_len=%d clean_len=%d emitted=%d", len(fullOutput), len(cleanFinalContent(outputForParse)), emittedLen))
			// R827: после снятия удержания по таймауту сырой хвост — это
			// разметка вызова, а не текст ответа; клиенту он не уходит.
			if !run.contentSealed {
				for _, part := range splitTerminalContentR482(tail, 1024) {
					emitContentDelta(part)
				}
			}
			doneChunk := map[string]interface{}{
				"model":      modelName,
				"created_at": createdAt,
				"message":    map[string]string{"role": "assistant", "content": ""},
				"done":       true,
				// R394: причина считается с учётом исчерпанного клиентского лимита
				// (R320 знал только про незакрытый reasoning и давал stop при обрыве).
				"done_reason": toolsTerminalReasonR394(fullOutput, outputForParse, prompt,
					len(toolCalls), params.NPredict, budgetTokens),
			}
			doneJSON, _ := json.Marshal(doneChunk)
			sw.Writef("%s\n", doneJSON)
			sw.Flush()
			return
		}
		// R83/v56: если что-то уже отдано дельтами, «пустым» ответ назвать
		// нельзя — закрываем стрим без ложной ошибки. Причина при этом честная:
		// при исчерпанном бюджете это length, а не stop (R394).
		if emittedLen > 0 {
			reason := toolsTerminalReasonR394(fullOutput, outputForParse, prompt,
				len(toolCalls), params.NPredict, budgetTokens)
			logger.Get().Warnw(i18n.T("cppworker.handlers_chat.tools_empty_after_prefix"),
				"request_id", getRequestID(r),
				"model", modelName, "path", "/api/chat", "emitted_len", emittedLen, "raw_len", len(fullOutput),
				"n_predict", params.NPredict, "generated_tokens", generatedTokens,
				"visible_len", len(strings.TrimSpace(cleanFinalContent(outputForParse))),
				"reasoning_chars", reasoningCharsRawR394(fullOutput),
				"streamed_content_bytes", streamedBytes,
				"thinking_streamed", thinkingStreamed,
				"any_streamed", anyStreamed,
				"chat_parse", run.parseActive,
				"chat_parse_content_bytes", run.parseContentLen,
				"chat_parse_reasoning_bytes", run.parseReasonLen,
				"chat_parse_tool_calls", run.parseCalls,
				"chat_parse_emitted_bytes", run.parseEmitted,
				"chat_parse_suppressed", run.parseSuppressed,
				"chat_parse_error", run.parseErr,
				"chat_parse_fallback", run.parseFallback,
				"done_reason", reason)
			doneChunk := map[string]interface{}{
				"model":       modelName,
				"created_at":  createdAt,
				"message":     map[string]string{"role": "assistant", "content": ""},
				"done":        true,
				"done_reason": reason,
			}
			doneJSON, _ := json.Marshal(doneChunk)
			sw.Writef("%s\n", doneJSON)
			sw.Flush()
			return
		}
		// R83/v51: сырой вывод тоже пуст или состоит только из служебных
		// токенов — только тогда честно сообщаем об ошибке.
		logger.Get().Warnw(i18n.T("cppworker.handlers_chat.tools_empty_inference"),
			"model", modelName,
			"raw_len", len(fullOutput))
		errChunk := map[string]interface{}{
			"model":       modelName,
			"created_at":  createdAt,
			"message":     map[string]string{"role": "assistant", "content": ""},
			"done":        true,
			"done_reason": "error",
			"error":       "model produced an empty response (inference succeeded but output is empty). This may indicate n_ctx too small, prompt too long, or model issue.",
		}
		errJSON, _ := json.Marshal(errChunk)
		sw.Writef("%s\n", errJSON)
		sw.Flush()
		return
	}

	// R65d (2026-09-20): реальные token counts вместо eval_count:0
	// (та же причина, что и в writeChatStreamResponse — OpenWebUI считает
	// tokens/sec из этих полей и показывал N/A).
	//
	// R394.2: не считаем второй раз — generatedTokens (выше) это ровно то же
	// число токенов сырого вывода, посчитанное тем же токенизатором.
	fullOutputCount := generatedTokens
	promptTokensTools := countTokensSafe(modelName, prompt)

	// R66b (2026-09-22): отделяем prefill (TTFT) от генерации. До фикса
	// eval_duration == total_duration включал prefill, а prompt_eval_duration
	// отсутствовал вовсе — tokens/sec у клиентов считался неверно.
	totalNs := duration.Nanoseconds()
	var promptEvalNsTools int64
	if ts := atomic.LoadInt64(&firstTokenAt); ts > 0 {
		if ttft := ts - start.UnixNano(); ttft >= 0 && ttft <= totalNs {
			promptEvalNsTools = ttft
		}
	}

	// R883 (2026-12-12): РЕШЕНИЕ О ЦИКЛЕ — ДО ПЕРВОЙ ФИНАЛЬНОЙ ДЕЛЬТЫ.
	//
	// ЖИВОЙ ДЕФЕКТ. Предохранитель R776 срабатывал уже ПОСЛЕ того, как видимая
	// проза ушла клиенту дельтами, и подставлял пояснение в content ФИНАЛЬНОГО
	// кадра. Клиент получал два разных представления одного хода: текстовые
	// дельты без пояснения и финальный кадр с ДРУГИМ текстом. Cline в этом
	// случае рвёт ход «text part <id> not found» — ровно тот симптом, ради
	// которого R873 уже логировал источник ответа.
	//
	// ПРАВИЛО. Сначала считаем вызовы и решаем судьбу хода; только потом
	// отдаём хвост удержания и строим финальный кадр. При срабатывании ход
	// целиком становится ОБЫЧНЫМ ТЕКСТОВЫМ ответом: пояснение уходит
	// content-дельтой (см. ниже), финальный кадр — пустой content без
	// tool_calls, а done_reason считает тот же резолвер R320/R394. Ни один
	// канал не смешивается.
	loopTripMessage := ""
	loopTripSignature := ""
	loopTripCount := 0
	// R1061: per-request policy (from balancer) with env defaults as fallback.
	loopMode, loopLimit := runtimeToolLoopPolicyForRequestR1061(r)
	if run.trace != nil {
		run.trace.Stage("loop_guard", "input", "ok",
			"tool_calls", len(toolCalls), "limit", loopLimit, "mode", loopMode)
	}
	// R1064: R776 itself is output-aware (last two observations) and no longer
	// depends on R891 being enabled. The old R891-gated polling shortcut was a
	// cross-layer patch; it must not bypass the delivery guard.
	if len(toolCalls) > 0 {
		if kept, trip, count, shadow := applyToolLoopGuardWithPolicyForRequestR1064(
			modelName, loopSessionKeyForRequestR1064(r), ollamaToolCallsFromOpenAI(toolCalls), loopMode, loopLimit, msgs); trip != "" {
			if run.trace != nil {
				run.trace.Stage("loop_guard", "trip", "trip",
					"signature", trip, "repeat_count", count, "limit", loopLimit,
					"mode", loopMode, "shadow", shadow,
					"kept_calls", len(kept), "tool_calls_before", len(toolCalls),
					"emitted_len", emittedLen, "streamed_content_bytes", streamedBytes,
				)
			}
			if shadow {
				// R1061: shadow is observability only; do not block the call.
				logger.Get().Warnw("R1061: R776 tool-loop guard would trip (shadow)",
					"model", modelName, "path", "/api/chat", "request_id", getRequestID(r),
					"signature", trip, "repeat_count", count, "limit", loopLimit)
				recordWorkerEventR483(r, "/api/chat", "tool_loop_breaker_shadow",
					fmt.Sprintf("signature=%s repeat_count=%d", trip, count))
			} else {
				loopTripMessage = toolLoopTripMessageR776(trip, count)
				loopTripSignature, loopTripCount = trip, count
				run.toolLoopTripped = true
				run.toolLoopSignature = trip
				run.toolLoopRepeatCount = count
				run.toolLoopMessage = loopTripMessage
				logger.Get().Warnw("R776: инструмент вызывается повторно с теми же аргументами — цикл остановлен",
					"model", modelName, "path", "/api/chat", "request_id", getRequestID(r),
					"signature", trip, "repeat_count", count,
					"kept_calls", len(kept), "switch", "X-OllamaLegion-Runtime-Policy",
					// R883: поток к этому моменту уже мог отдать прозу — она остаётся
					// ТЕКСТОМ, а пояснение добавляется в тот же канал дельтой.
					"emitted_len", emittedLen, "streamed_content_bytes", streamedBytes,
					"explanation_len", len(loopTripMessage))
				recordWorkerEventR483(r, "/api/chat", "tool_loop_breaker",
					fmt.Sprintf("signature=%s repeat_count=%d emitted_len=%d streamed_content_bytes=%d",
						trip, count, emittedLen, streamedBytes))
				toolCalls = nil
			}
		} else if run.trace != nil {
			run.trace.Stage("loop_guard", "checked", "pass",
				"tool_calls", len(toolCalls), "limit", loopLimit, "mode", loopMode)
		}
	}

	// R248 (2026-10-27): доехать хвост удержания.
	//
	// Живой симптом у Cline: текст ответа заканчивается посреди фразы, а следом
	// сразу идёт блок завершения — «ответ оборван». Причина: в tools-стриме
	// последние байты держатся в окне toolsStreamHoldback (чтобы не отдать
	// половину маркера вызова), и если ход закончился, пока они в удержании,
	// они НЕ отправлялись клиенту: финальный чанк закрывал стрим, а видимый
	// текст оставался обрезанным. Флашим остаток прозы (разметку вызова
	// вырезаем — она не часть ответа).
	//
	// R827: после снятия удержания по таймауту content скрыт до конца хода —
	// остаток буфера там принадлежит разметке вызова, а `visibleTailR429` на
	// её середине уже не находит начала маркера и отдаёт обрывок
	// (`es/seal-probe.txt`, `</parameter>`) как «прозу». Именно этим каналом
	// живой Cline получил в content тело вызова и сохранил его в историю.
	// R883: при срабатывании предохранителя этот добор не нужен — прозу из
	// удержания и пояснение отдаёт отдельная ветка ниже (одним текстовым
	// каналом), а тело остановленного вызова в content не попадает.
	if loopTripMessage == "" && !run.contentSealed && len(toolCalls) > 0 && emittedLen > 0 && emittedLen < len(fullOutput) {
		// R429 (2026-11-04): добор берёт ТОЛЬКО прозу ДО разметки вызова.
		//
		// Живой дефект (gemma-4 + Cline, сборка R428): вызов распознан
		// (done_reason=tool_calls, editor), но клиент получил в content всё тело
		// вызова — HTML файла целиком, 3254 байта — ОДНОЙ дельтой отсюда.
		// Причина: R248 брал `fullOutput[emittedLen:]` целиком и «чистил»
		// stripToolCallMarkup, а тот снимает только теговые обёртки и
		// ЗАВЕРШЁННЫЕ JSON-объекты; незавершённый JSON вызова (с экранированными
		// кавычками внутри new_text) оставался как есть вместе с `<channel|>`.
		// Теперь хвост режется по началу разметки: тело вызова в content не
		// попадает никогда, а проза перед ним — попадает.
		tail, callStart := visibleTailR429(fullOutput, emittedLen)
		if tail != "" {
			for _, part := range splitTerminalContentR482(tail, 1024) {
				emitContentDelta(part)
			}
			logger.Get().Infow("writeChatStreamResponseWithTools: flushed held tail before done",
				"model", modelName, "tail_len", len(tail), "emitted_len", emittedLen,
				"call_start", callStart, "raw_len", len(fullOutput))
		}
		// Позиция разбора встаёт на начало разметки вызова: всё до неё уже
		// отдано, всё после — тело вызова, его место в message.tool_calls.
		emittedLen = callStart
	}

	finalChunk := map[string]interface{}{
		"model":                modelName,
		"created_at":           createdAt,
		"message":              map[string]interface{}{"role": "assistant"},
		"done":                 true,
		"total_duration":       totalNs,
		"load_duration":        loadDurationNsR493(r.Context()),
		"prompt_eval_count":    promptTokensTools,
		"prompt_eval_duration": promptEvalNsTools,
		"eval_count":           fullOutputCount,
		"eval_duration":        totalNs - promptEvalNsTools,
	}

	// R883: предохранитель цикла сработал — ход отдаётся ОДНИМ каналом.
	//
	// Пояснение уходит content-дельтой, чтобы весь ход был ОДНИМ текстом.
	// Финальный кадр с ДРУГИМ текстом балансер не вычищает: R279 сохраняет
	// несовпавший остаток (потерять реальный текст хуже, чем показать дубль), и
	// клиент получает два текста одного хода — именно это Cline и не может
	// привязать («text part … not found»). Поэтому финал пуст, а пояснение
	// доезжает дельтой; клиент, складывающий чанки, не увидит его дважды.
	//
	// Даже при CPPWORKER_TOOLS_STREAM_CONTENT=false пояснение и проза перед
	// остановленным вызовом идут дельтами: это единственный канал, которым ход
	// остаётся обычным текстовым ответом, а не смесью «дельта + другой финал».
	//
	// tool_calls не отдаются вовсе: смешивать остановленный вызов с текстом —
	// то же нарушение правила «либо валидный вызов, либо текст» (R883).
	if loopTripMessage != "" {
		// Сначала доезжает ПРОЗА, которая уже была в буфере и ещё не ушла
		// клиенту (R248): она — часть текстового ответа и не должна потеряться
		// из-за того, что вызов после неё остановлен. Разметку вызова
		// visibleTailR429 отрезает; тело вызова в content не попадает.
		if !run.contentSealed && emittedLen < len(fullOutput) {
			tail, callStart := visibleTailR429(fullOutput, emittedLen)
			for _, part := range splitTerminalContentR482(tail, 1024) {
				emitContentDelta(part)
			}
			emittedLen = callStart
		}
		msg := finalChunk["message"].(map[string]interface{})
		emitContentDelta(loopTripMessage)
		msg["content"] = ""
		// R404/R470: размышления уже могли уйти дельтами; если клиент их просил,
		// а дельт не было — отдаём отдельным полем, как обычная текстовая ветка.
		if reasoningEcho && reasoningOut != "" && !thinkingStreamed {
			msg["thinking"] = reasoningOut
			msg["reasoning"] = reasoningOut
		}
		// R320/R394: причину считаем тем же резолвером, а не литералом. В
		// обычном случае остановленный вызов — законченный текстовый ход (stop);
		// если генерация реально оборвалась (незакрытый reasoning / бюджет
		// n_predict), честным остаётся length. Литерал "stop" здесь был бы
		// повторением дефекта R320, который этот же путь уже исправлял.
		finalChunk["done_reason"] = toolsTerminalReasonR394(fullOutput, outputForParse, prompt,
			len(toolCalls), params.NPredict, budgetTokens)
		logger.Get().Infow("writeChatStreamResponseWithTools: loop breaker — turn is a plain text answer",
			"model", modelName, "signature", loopTripSignature, "repeat_count", loopTripCount,
			"explanation_len", len(loopTripMessage), "emitted_len", emittedLen,
			"streamed_content_bytes", streamedBytes)
		logToolsStreamSummary(run, sw, r, start, duration, fullOutput, finalChunk, toolCalls, tools,
			budgetTokens, generatedTokens, reasoningOut, toolCallsFromReasoning)
		return
	}

	if len(toolCalls) > 0 {
		// V1/R1067: recovered/fallback calls can appear after the early parse
		// check; validate the final set before any tool_calls frame is emitted.
		if violations := toolCallViolationsR1067(toolCalls, tools); len(violations) > 0 {
			logger.Get().Warnw("final tool args invalid — explicit error, call not delivered",
				"model", modelName, "violations", truncateForLog(strings.Join(violations, "; "), 300))
			writeNativeToolSchemaStreamErrorR1067(w, sw, modelName, createdAt, violations)
			return
		}
		// R891: не отдаём Cline повторяющийся call_<tool> из прошлых ходов —
		// иначе tool result не отличить от старого (Qwen Code: duplicate
		// provider tool-call ids; args-aware replay guard).
		ensureUniqueToolCallIDsR891(toolCalls, msgs)
		// R440: что именно уходит клиенту (включается CPPWORKER_DEBUG_TOOL_ARGS=1).
		logOutgoingToolCalls(modelName, "/api/chat", toolCalls, fullOutput)
		// Tool calls обнаружены — эмитим message.tool_calls и очищаем content.
		// Это критично: OpenWebUI при `done_reason: "tool_calls"` ожидает
		// что content пустой, а tool_calls содержит вызовы функций.
		msg := finalChunk["message"].(map[string]interface{})
		msg["content"] = ""
		// R66b (2026-09-22): нативный Ollama-формат — arguments это JSON-ОБЪЕКТ,
		// а не строка (OpenAI-форма). Cline CLI (провайдер "ollama")/ollama-python
		// читают именно объект; со строкой клиент повторно сериализовал аргументы
		// и tool call приезжал «пустым» → "Model returned empty response".
		msg["tool_calls"] = ollamaToolCallsFromOpenAI(toolCalls)
		// R106c: размышления — отдельным полем (Ollama: message.thinking), а не
		// в content: клиент показывает их как «thinking», а не как ответ.
		// R108: отдаём оба имени (`thinking` — канон §4.1, `reasoning` — legacy).
		// R404: если thinking уже ушёл дельтами — в финале НЕ дублируем его.
		// R470: эхо размышлений — только если клиент их попросил (см. reasoning_echo.go).
		if reasoningEcho && reasoningOut != "" && !thinkingStreamed {
			msg["thinking"] = reasoningOut
			msg["reasoning"] = reasoningOut
		}
		finalChunk["done_reason"] = "tool_calls"
		logger.Get().Infow("writeChatStreamResponseWithTools: detected tool_calls in streamed output",
			"model", modelName, "tool_calls_count", len(toolCalls))
	} else {
		// Нет tool calls — обычный текстовый ответ. КРИТИЧНО: возвращаем
		// полный output в финальном чанке, иначе OpenWebUI видит пустой
		// content и завершает сессию ("один источник найден, ответа нет").
		//
		// Раньше здесь был bug: финальный чанк имел content: "", хотя
		// текст уже был отправлен в streaming chunks. OpenWebUI после
		// done:true берёт content из финального чанка (не агрегирует
		// из streaming chunks), поэтому видел пустой ответ.
		//
		// Делаем минимальную очистку: удаляем хвостовые служебные токены,
		// которые модель могла эмитить (</tool_call>, [TOOL_CALLS], и т.п.).
		msg := finalChunk["message"].(map[string]interface{})
		// R113: разметка вызова не является ответом — вырезаем её из видимого
		// текста, даже если рядом с ней есть проза (иначе клиент получает JSON
		// вызова в теле ответа; живой прогон: 2456 символов такого текста).
		content := stripToolCallMarkup(cleanFinalContent(outputForParse))
		// R66b: format:"json" — снимаем markdown-обёртку ```json ... ```.
		// Отдельного поля в ответе не добавляем: схема Ollama /api/chat его не
		// содержит, а лишние поля ломают строгих клиентов (см. историю с
		// unknown field в R65d).
		if jsonMode {
			content = stripJSONFence(content)
		}
		// R394.1 (2026-11-04): пояснение вместо пустого content — ОДНО место на
		// все ветки ниже. R320 ставил его только при `reasoningOut != ""`, и при
		// явном think=false (размышления клиенту не отдаются, reasoningOut пуст)
		// клиент получал content:"" + done_reason:stop — то же молчание, от
		// которого R314 защищает остальные поверхности. Признак «размышления
		// были» берём из СЫРОГО вывода (reasoningCharsRawR394), до политики.
		// R417: при распознанном tool_calls content обязан остаться пустым.
		// Пояснение «только размышления» — для случая «клиенту нечего показать»;
		// рядом с вызовом инструмента оно превращается в текст ответа и попадает
		// в историю клиента (живой случай: Qwen3.8-9B + read_files).
		content = terminalContentR417(content, fullOutput, len(toolCalls))
		if strings.TrimSpace(content) == "" && len(toolCalls) == 0 {
			content = toolsTerminalContentReasoningR493(content, fullOutput, PromptOpensReasoning(prompt))
		}
		// R430: разметку вызова не распознал парсер, но она ЕСТЬ — видимый текст
		// собираем до её начала + пояснение (см. unparsedNoticeR430 выше). Один раз,
		// ДО всех веток отдачи: и content финального чанка, и единственная дельта
		// короткого ответа (R424) идут из этого значения — без этого тело вызова
		// уезжало клиенту именно этим каналом (живая проба).
		if unparsedNoticeR430 != "" {
			content = visibleContentBeforeMarkupR430(outputForParse)
		}

		// R474 (2026-11-07): АРГУМЕНТЫ ВЫЗОВА, ВЫДАННЫЕ ТЕКСТОМ.
		//
		// ЖИВОЙ ДЕФЕКТ (Cline + Qwen3.8-9B, /api/chat): ход закончился
		// final_content_len=7095, tool_calls=0 — клиент получил ~7 КБ кода как
		// ответ, а в конце шли сериализованные аргументы
		// («…"path":"d:\cline-e2e-web\public\app.js"}]}}»). Файл не создан, Cline
		// следом сообщил «text part … not found» (его реакция на такой ответ).
		// Ни обёрток вызова, ни тела файла в начале текста здесь нет, поэтому
		// прежние детекторы (R430, R457) молчали. Разбор — text_arguments_dump.go.
		// Условие len(tools) > 0 — как у R457: если клиент инструментов не
		// объявлял, «код + JSON в конце» может быть обычным ответом на просьбу
		// «напиши файл», и подменять его пояснением нельзя.
		if len(tools) > 0 && len(toolCalls) == 0 && unparsedNoticeR430 == "" {
			if hint, toolName, dumped := looksLikeDumpedArgumentsR474(outputForParse); dumped {
				logger.Get().Warnw("R474: аргументы вызова выданы текстом — вызов не выполнен",
					"model", modelName, "tool", toolName, "hint", hint,
					"raw_len", len(fullOutput), "visible_len", len(content))
				recordUnparsedCapture(modelName, "/api/chat", "arguments_as_text",
					fullOutput, outputForParse, emittedLen, generatedTokens, params.NPredict, tools)
				content = dumpedArgumentsNoticeR474(toolName, hint)
			}
		}

		// R827: content скрыт после снятия удержания по таймауту. В буфере
		// осталась разметка вызова; видимая проза уже ушла дельтами ДО удержания,
		// поэтому в финальный кадр кладём только пояснение (если оно есть), но не
		// сырой хвост буфера: на середине разметки visibleTailR429 начала маркера
		// не находит и отдаёт обрывок (`</parameter>`) как «прозу».
		if run.contentSealed {
			if unparsedNoticeR430 != "" {
				content = unparsedNoticeR430
			} else {
				content = ""
			}
		}

		// R404: thinking уже мог уйти дельтами — тогда в финале его НЕ дублируем.
		thinkingField := reasoningOut
		if thinkingStreamed || !reasoningEcho {
			thinkingField = ""
		}
		if reasoningOut != "" {
			// R106c: размышления отделены — их место в message.thinking, а в
			// content только ответ.
			// R108: `thinking` — канон (контракт §4.1), `reasoning` — legacy-алиас.
			// R404: если thinking шёл дельтами, оставляем только content; при
			// этом content либо уже стримился (тогда в финал кладём пустое и
			// отдаём хвост), либо его не было — кладём целиком с пояснением.
			if thinkingField != "" {
				msg["thinking"] = thinkingField
				msg["reasoning"] = thinkingField
			}
			if streamContent && !run.contentSealed && emittedLen > 0 && emittedLen <= len(fullOutput) {
				// R429/R430: хвост режется по началу разметки вызова — тело
				// вызова в content не попадает никогда.
				tail, _ := visibleTailR429(fullOutput, emittedLen)
				if unparsedNoticeR430 != "" {
					if tail == "" {
						tail = unparsedNoticeR430
					} else {
						tail = tail + "\n\n" + unparsedNoticeR430
					}
				}
				if jsonMode {
					tail = stripJSONFence(tail)
				}
				tail = stripToolCallMarkup(tail)
				if strings.TrimSpace(tail) == "" {
					// Резать нечего: остаток был только разметкой вызова. Тогда
					// видимый ответ обязан прийти в content финального чанка —
					// иначе клиент не получит ничего (R424: «text part not found»).
					msg["content"] = content
				} else {
					for _, part := range splitTerminalContentR482(tail, 1024) {
						emitContentDelta(part)
					}
					msg["content"] = ""
				}
			} else {
				msg["content"] = content
			}
			logger.Get().Debugw(i18n.T("cppworker.handlers_chat.tools_reasoning_separate_final_chunk"),
				"model", modelName, "reasoning_len", len(reasoningOut), "reasoning_echo", reasoningEcho,
				"thinking_streamed", thinkingStreamed, "content_len", len(content),
				"emitted_len", emittedLen)
		} else if streamContent && !run.contentSealed && emittedLen > 0 {
			// R83/v56: префикс ответа уже ушёл дельтами. В финальный чанк кладём
			// только остаток (клиент, складывающий чанки, не должен получить
			// текст дважды), а сам остаток отдаём отдельной дельтой.
			//
			// Если маркер tool call всё-таки встречался (toolsHold), остаток
			// чистим от служебных токенов; иначе отдаём как есть — иначе
			// cleanFinalContent срезал бы значимый хвостовой пробел/перевод строки.
			tail := content
			if emittedLen <= len(fullOutput) {
				// R429/R430: хвост режется по началу разметки вызова. До этого
				// здесь отдавался ВЕСЬ остаток буфера: живой прогон gemma-4 + Cline
				// (сборка R429) отдал клиенту 3441 из 3442 байт — тело вызова
				// (HTML файла целиком) уехало как «ответ» и осело в истории
				// Cline. Чистки на месте (cleanFinalContent / stripToolCallMarkup)
				// разметку не знают: она была переэкранирована (`\"name\"`) и без
				// баланса скобок, поэтому единственный надёжный признак — её
				// НАЧАЛО, по нему и режем.
				visibleTail, _ := visibleTailR429(fullOutput, emittedLen)
				tail = visibleTail
				if jsonMode {
					tail = stripJSONFence(tail)
				}
				// R113: хвост тоже чистим от разметки вызова.
				tail = stripToolCallMarkup(tail)
			}
			if strings.TrimSpace(tail) == "" {
				// Остаток был только разметкой вызова — видимый текст отдаём в
				// финальном чанке, иначе клиент не получит ничего (R424).
				msg["content"] = content
			} else {
				for _, part := range splitTerminalContentR482(tail, 1024) {
					emitContentDelta(part)
				}
				msg["content"] = ""
			}
			logger.Get().Debugw(i18n.T("cppworker.handlers_chat.tools_text_response_streamed"),
				"model", modelName, "emitted_len", emittedLen, "tail_len", len(tail),
				"tools_hold", toolsHold, "json_mode", jsonMode)
		} else {
			// R424 (2026-11-03): КОРОТКИЙ ОТВЕТ ЦЕЛИКОМ В ОКНЕ УДЕРЖАНИЯ.
			//
			// ЖИВОЙ ДЕФЕКТ (воспроизведён прогоном Cline CLI 3.0.74 через
			// балансер, сессия conv_1793730119921_sd9evze). Tools-путь держит
			// последние toolsStreamHoldback=32 байта вывода, чтобы не отдать
			// клиенту половину маркера вызова. Если весь видимый ответ короче
			// окна (у нас — "FINAL: needle-7f3a", 18 байт), за ход не уходит
			// НИ ОДНОЙ дельты: cppworker писал streamed_content_bytes=0,
			// final_content_len=18. Дальше балансер по умолчанию вычищает
			// content из done-чанка (LB_OLLAMA_DONE_CONTENT=strip), и клиент,
			// читающий ответ дельтами, не получает ничего: Cline CLI падал с
			// «text part <id> not found» — ровно тот симптом, на который
			// жаловался оператор.
			//
			// R248 закрыл ту же дырку для случая «есть tool_calls»; здесь — для
			// обычного короткого ответа. Порядок как в соседних ветках: сначала
			// дельта, затем финальный чанк БЕЗ дубля content (клиент, читающий
			// done, тоже получает текст — но ровно один раз).
			if content != "" && streamContent {
				emitContentDelta(content)
				msg["content"] = ""
			} else {
				msg["content"] = content
			}
			logger.Get().Debugw("writeChatStreamResponseWithTools: text response (no tool_calls)",
				"model", modelName, "content_len", len(content), "json_mode", jsonMode,
				"stream_content", streamContent, "emitted_len", emittedLen)
		}
		// R867: при структурном разборе ВЕСЬ видимый текст уже ушёл дельтами
		// (парсер называет каналы, удержания нет). Дублировать его в финальном
		// кадре нельзя: иначе сумма «отдано дельтами + в финале» посчитает
		// ответ дважды, а клиент, складывающий чанки, покажет его два раза.
		// Если видимого текста не было вовсе (одни размышления), выше уже
		// поставлено пояснение R417/R493 - его не трогаем.
		// R867: правило действует ТОЛЬКО на структурном пути. На прежнем пути
		// ветки выше уже решили, что класть в финальный кадр (R83/R424/R429):
		// безусловная перезапись возвращала туда дубль уже отданного текста.
		if run.parseActive {
			// R875: сколько content парсер не отдал клиенту. Если > 0 — финал
			// обязан донести хвост, иначе ответ обрывается (живой дефект:
			// streamed=174 при content=908, final_content_len=0, done_reason=stop).
			hidden := run.parseContentLen - run.parseEmitted
			if hidden < 0 {
				hidden = 0
			}
			msg["content"] = finalContentForStructuredR867(content, true, streamContent,
				*run.streamedBytes, hidden, unparsedNoticeR430, len(toolCalls))
		}
		// R1126: plain /api/chat historically carries the complete visible text
		// in the done frame (clients such as OpenWebUI read it from there).
		// Keep that delivery contract while using the same parser/writer as the
		// tools path; tools/JSON mode keeps the R1060 delta-only rule below.
		if plainMode {
			msg["content"] = content
		}
		// R394 (2026-11-04): причина остановки — с учётом исчерпанного
		// клиентского лимита. R320 ставил "length" только при незакрытом блоке
		// размышлений; если блок закрыт, а видимый ответ оборван на n_predict,
		// он давал "stop" — по контракту Ollama это «модель закончила», и Cline
		// закрывал ход, не получив продолжения («флаг завершения раньше ответа»).
		finalChunk["done_reason"] = toolsTerminalReasonR394(fullOutput, outputForParse, prompt,
			len(toolCalls), params.NPredict, budgetTokens)
	}

	// R1060: если content уже отдавался дельтами, хвост/пояснение нельзя
	// оставлять в content финального done-кадра. Ollama-провайдер Cline сначала
	// закрывает text part на done, а затем обрабатывает message.content и падает
	// с «text part <id> not found». Отдаём хвост обычной дельтой до финала.
	if len(toolCalls) == 0 && run.streamedBytes != nil && !plainMode {
		finalDoneContentAsDeltaR1060(finalChunk, *run.streamedBytes, emitContentDelta)
	}

	// R113 (2026-10-13): ЯВНОЕ ОТСЛЕЖИВАНИЕ ОТВЕТА — сводка хода одной строкой и
	// финальный кадр вынесены в logToolsStreamSummary (R527): у вызывающей
	// функции осталась только проводка, а поля сводки по-прежнему печатаются
	// там, где значения уже посчитаны.
	logToolsStreamSummary(run, sw, r, start, duration, fullOutput, finalChunk, toolCalls, tools,
		budgetTokens, generatedTokens, reasoningOut, toolCallsFromReasoning)
}

// chatStreamFinish — состояние финальной части /api/chat-стрима (R526).
//
// Вынесено из writeChatStreamResponse: ~230 строк финализации перестали быть
// частью 519-строчной функции. Поведение не менялось: тело перенесено дословно,
// изменён только способ доступа к состоянию (поля вместо локальных переменных).
type chatStreamFinish struct {
	// Порядок полей — под fieldalignment (R527: «368 pointer bytes could be 320»):
	// сначала указатели/интерфейсы, затем строки, затем значения и флаги. Порядок
	// ни на что не влияет: конструктор использует именованные поля.
	start                time.Time
	prefillStartTime     time.Time
	ctx                  context.Context
	firstTokenAt         *int64
	thinkOverride        *bool
	streamErr            *error
	contentSeen          *strings.Builder
	callback             func(string) bool
	sw                   *safeStreamWriter
	r                    *http.Request
	emittedContentRawLen *int
	outputBuf            *strings.Builder
	rcParser             *ReasoningStreamState
	modelName            string
	createdAt            string
	prompt               string
	// R783: аварийный повтор без размышлений (см. reasoning_budget.go).
	// noThinkingPrompt пуст, если размышления выключены или шаблон не поддержал
	// native enable_thinking=false — тогда повтор невозможен и остаётся честный
	// done_reason=length с пояснением.
	noThinkingPrompt string
	params           bridge.GenerationParams
	rcSendReasoning  bool
	reasoningEnabled bool
}
