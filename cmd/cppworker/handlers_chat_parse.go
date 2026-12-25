// handlers_chat_parse.go - R867 (2026-12-09): структурный разбор ответа
// модели на tools-пути через chat-шаблон и PEG-парсер llama.cpp.
//
// ЗАЧЕМ. До R867 воркер сам угадывал границы трёх каналов ответа: искал
// текстовые маркеры размышлений, держал вывод до закрывающего маркера
// (R190/R404/R471/R482), а на таймауте запечатывал content (R827) - и на живом
// стенде A10 2026-12-09 потерял видимый текст в 8 ходах из 33 (final_content_len=0
// при 1.1-1.6 КБ накопленного). Граница каналов - знание ШАБЛОНА модели, а не
// наше: llama.cpp строит из него PEG-парсер (common_chat_session) и отдаёт
// content, reasoning_content и tool_calls отдельными полями.
//
// ЧТО ДЕЛАЕТ ЭТОТ ФАЙЛ. Открывает сессию разбора на ход, кормит её токенами
// генерации и отдаёт клиенту дельты так, как их назвал парсер:
//   - content_delta уходит СРАЗУ (никакого удержания: маркер вызова уже вырезан
//     парсером, а его хвост он держит сам);
//   - reasoning_content_delta уходит в thinking только при явной просьбе клиента
//     (политика R470: Cline сохраняет thinking как текст ответа);
//   - tool_calls приходят структурой в финальном чанке.
//
// ГРАНИЦА ОТВЕТСТВЕННОСТИ. Любая проблема (нет шаблона, auto-parser не построен,
// generation prompt сессии не совпал с хвостом реального промпта) возвращает ход
// на прежний текстовый разбор - это ФОЛБЭК, а не аварийный режим: поведение
// старых сборок остаётся доступным целиком.
package main

import (
	"fmt"
	"os"
	"strings"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
)

// parseHoldbackR867 - сколько последних байт content не отдаём сразу.
//
// Маркер вызова приходит по кускам (`<too`, `<tool`, `<tool_ca`), и до полного
// `<tool_call>` частичный разбор может считать их обычным текстом. Окно в 24
// байта покрывает самый длинный маркер (`<|python_tag|>`, `[TOOL_CALLS]`,
// `[[{"`) и стоит одну-две задержанные дельты: проза уходит, как только байт
// перестаёт быть кандидатом в начало маркера.
const parseHoldbackR867 = 24

// utf8BoundaryFloorR867 - отступить от n назад до границы UTF-8 символа.
//
// Окно удержания режет content по байтам, а deltas уходят в JSON-строку:
// разрез посреди многобайтового символа даёт невалидный UTF-8, и json.Marshal
// заменяет его на U+FFFD - клиент видит `м??жд??` вместо `между`. Токены
// llama.cpp приходят целыми символами, поэтому назад достаточно шага в 1-3 байта.
func utf8BoundaryFloorR867(s string, n int) int {
	if n <= 0 {
		return 0
	}
	if n > len(s) {
		n = len(s)
	}
	for n > 0 && n < len(s) && s[n]&0xC0 == 0x80 {
		n--
	}
	return n
}

// chatParseEnabledR867 - рубильник структурного разбора (по умолчанию включён).
//
// CPPWORKER_CHAT_PARSE=0/off/false/no/legacy возвращает прежний текстовый путь.
// Рубильник нужен на случай модели, чей шаблон auto-parser llama.cpp разбирает
// неверно: тогда поведение откатывается без пересборки образа.
func chatParseEnabledR867() bool {
	// R1129: значение из API/WebUI (или из runtime-overrides) главнее env.
	if currentConfig != nil && currentConfig.ChatParseEnabled != nil {
		return *currentConfig.ChatParseEnabled
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_CHAT_PARSE"))) {
	case "0", "off", "false", "no", "legacy":
		return false
	}
	return true
}

// chatParseSessionR867 - то, что воркеру нужно от сессии разбора.
//
// Интерфейс, а не *bridge.ChatParseSession: правила отдачи дельт и финализации
// обязаны проверяться без загруженной модели (в CI образа нет), а вместе с
// загруженной моделью проверяется только реализация llama.cpp.
type chatParseSessionR867 interface {
	Feed(chunk string, isFinal bool) (bridge.ChatParseChunk, error)
	Close()
}

// requestParseR867 - открыть (или переоткрыть) сессию структурного разбора.
//
// prompt - ФАКТИЧЕСКИЙ промпт, который уйдёт в генерацию: сессия обязана
// закончиться тем же generation prompt, иначе парсер увидит другой префикс
// (llama.cpp дописывает его к выводу перед разбором). При повторах (R188/R406)
// промпт меняется - поэтому он параметр, а не поле.
//
// Возвращает false, если структурный путь для этого хода недоступен; причина
// остаётся в x.parseFallback и печатается в сводке хода.
func (x *toolsStreamRun) requestParseR867(prompt string, enableThinking bool) bool {
	if x.parseSess != nil {
		x.parseSess.Close()
		x.parseSess = nil
	}
	x.parseActive = false
	x.parseContentLen = 0
	x.parseReasonLen = 0
	x.parseCalls = 0
	x.parseLast = bridge.ChatParseChunk{}
	x.parseErr = ""
	x.parseBroken = false
	x.parseDone = false
	x.parseMarkup = false
	x.parseSuppressed = false
	x.parseEmitted = 0
	x.parseMarkupAt = 0
	x.parsePending = ""
	if !chatParseEnabledR867() {
		x.parseFallback = "disabled"
		return false
	}
	sess, format, err := backend.NewChatParseSession(
		x.modelName, x.parseToolsJSON,
		msgsToBridge(x.parseMsgs), enableThinking, true /* addGenerationPrompt */)
	if err != nil {
		x.parseFallback = "create: " + err.Error()
		logger.Get().Debugw(i18n.T("cppworker.handlers_chat.parse_disabled"),
			"model", x.modelName, "reason", x.parseFallback)
		return false
	}
	// CONTENT_ONLY = шаблон не дал PEG-парсера (не чем разделять каналы).
	if format == 0 {
		sess.Close()
		x.parseFallback = "content_only"
		logger.Get().Debugw(i18n.T("cppworker.handlers_chat.parse_no_autoparser"),
			"model", x.modelName)
		return false
	}
	gp, _, _, thinkingEnds, hasTemplate, supportsToolCalls, reasoningModeled, infoErr := sess.Info()
	if infoErr != nil || !hasTemplate || gp == "" {
		sess.Close()
		x.parseFallback = fmt.Sprintf("info: %v has_template=%v gen_prompt_len=%d", infoErr, hasTemplate, len(gp))
		logger.Get().Warnw(i18n.T("cppworker.handlers_chat.parse_info_failed"),
			"model", x.modelName, "error", infoErr)
		return false
	}
	// Шаблон не описывает вызовы: PEG их не увидит, а прежний текстовый разбор
	// находит эвристикой. Остаться на структуре значило бы потерять вызов.
	if strings.TrimSpace(x.parseToolsJSON) != "" && !supportsToolCalls {
		sess.Close()
		x.parseFallback = "tools_not_supported"
		logger.Get().Debugw(i18n.T("cppworker.handlers_chat.parse_tools_not_supported"),
			"model", x.modelName, "tools_json_len", len(x.parseToolsJSON))
		return false
	}
	// Размышления включены, а шаблон их блок не описывает (soft-инструкция):
	// auto-parser положит размышления в content. Прежний путь их вырезает.
	if enableThinking && !reasoningModeled && len(thinkingEnds) == 0 {
		sess.Close()
		x.parseFallback = "reasoning_not_modeled"
		logger.Get().Debugw(i18n.T("cppworker.handlers_chat.parse_reasoning_not_modeled"),
			"model", x.modelName, "thinking_ends", len(thinkingEnds))
		return false
	}
	// Совпадение хвоста - единственная проверка, которая ловит расхождение
	// «сессия рендерит одно, генерация идёт по другому промпту». Для парсера
	// важно именно оно: generation prompt дописывается им к выводу.
	if !strings.HasSuffix(prompt, gp) {
		sess.Close()
		x.parseFallback = fmt.Sprintf("generation_prompt_mismatch prompt_tail=%q",
			truncateForLog(tailOfStringR867(prompt, len(gp)+32), 96))
		logger.Get().Warnw(i18n.T("cppworker.handlers_chat.parse_generation_prompt_mismatch"),
			"model", x.modelName,
			"session_prompt_tail", truncateForLog(gp, 96),
			"prompt_tail", truncateForLog(tailOfStringR867(prompt, len(gp)+32), 96),
			"prompt_len", len(prompt))
		return false
	}
	x.parseSess = sess
	x.parseFormat = format
	x.parseActive = true
	x.parseFallback = ""
	// Событие в кольцо диагностики: по архиву стенда видно, каким путём пошёл
	// ход, без чтения текста лога (в A10-архиве этой строки не хватало).
	surface := x.parseSurface
	if surface == "" {
		surface = "/api/chat"
	}
	recordWorkerEventR483(x.r, surface, "chat_parse_active",
		fmt.Sprintf("format=%d tools=%v reasoning=%v", format, supportsToolCalls, reasoningModeled))
	return true
}

// tailOfStringR867 - последние n байт строки (для лога расхождения).
func tailOfStringR867(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// feedParseR867 - скормить парсеру очередной токен и отдать его дельты.
//
// Ошибка парсера НЕ роняет ход: уже отданные клиенту дельты отменить нельзя,
// поэтому финализация возьмёт последнее удачное состояние (parseLast), а вызов
// инструмента потеряется только в этом аварийном случае - с явным WARN.
func (x *toolsStreamRun) feedParseR867(token string) {
	if x.parseSess == nil {
		return
	}
	chunk, err := x.parseSess.Feed(token, false)
	if err != nil {
		x.parseFailR867("feed", err)
		return
	}
	x.applyParseChunkR867(chunk)
}

// applyParseChunkR867 - отдать клиенту дельты и запомнить состояние.
func (x *toolsStreamRun) applyParseChunkR867(chunk bridge.ChatParseChunk) {
	if chunk.ReasoningDelta != "" {
		// Политика R470 зашита в emitThinkingDelta: без явной просьбы клиента
		// размышления не уходят вообще, но их длина всё равно считается.
		x.emitThinkingDelta(chunk.ReasoningDelta)
		x.parseReasonLen = len(chunk.ReasoningContent)
		if !x.parseMarkup && toolCallMarkupStartR429(chunk.ReasoningContent) >= 0 {
			x.parseMarkup = true
		}
	}
	if chunk.ContentDelta != "" {
		x.parseContentLen = len(chunk.Content)
		// R867: content от парсера уже без разметки вызова и без размышлений,
		// поэтому уходит клиенту сразу - удержания целого блока на этом пути нет.
		//
		// НО: если разметка вызова всё-таки попала в content, значит блок НЕ
		// закрыт (модель оборвалась на `</function>` без `</tool_call>`), и
		// парсер не смог назвать вызов структурой. Такое тело вызова нельзя
		// показывать клиенту: агент сохранит его в историю как свой ответ
		// (ровно этот дефект чинили R113/R429/R430). Поэтому с первого байта
		// разметки отдача content прекращается, а проза перед ней уходит.
		//
		// ЖИВОЙ ФАКТ (Qwen3.8-9B, 2026-12-09): маркер приходит по кускам, и
		// парсер успевает отдать первые байты (`<too`, `<tool`) как content -
		// до того, как полный `<tool_call>` станет виден. Поэтому хвост content
		// удерживается окном parseHoldbackR867: клиент получает только байты,
		// которые уже не могут оказаться началом маркера.
		if !x.parseSuppressed {
			at := toolCallMarkupStartR429(chunk.Content)
			if at >= 0 {
				// Проза перед маркером ещё может лежать в окне удержания.
				if off := at - x.parseEmitted; off > 0 && off <= len(x.parsePending) && x.streamContent {
					x.emitContentDelta(x.parsePending[:off])
				}
				x.parseEmitted = at
				x.parseSuppressed = true
				x.parseMarkup = true
				x.parseMarkupAt = at
				x.parsePending = ""
				recordWorkerEventR483(x.r, "/api/chat", "chat_parse_markup_in_content",
					fmt.Sprintf("at=%d content_len=%d", at, len(chunk.Content)))
				logger.Get().Warnw(i18n.T("cppworker.handlers_chat.parse_markup_in_content"),
					"model", x.modelName, "markup_at", at, "content_len", len(chunk.Content))
			} else {
				x.parsePending += chunk.ContentDelta
				if safe := utf8BoundaryFloorR867(x.parsePending, len(x.parsePending)-parseHoldbackR867); safe > 0 {
					if x.streamContent {
						x.emitContentDelta(x.parsePending[:safe])
					}
					x.parseEmitted += safe
					x.parsePending = x.parsePending[safe:]
				}
			}
		}
	}
	x.parseCalls = len(chunk.ToolCalls)
	x.parseLast = chunk
}

// parseFailR867 - аварийное состояние парсера: сессия закрывается, причина
// остаётся в сводке хода.
func (x *toolsStreamRun) parseFailR867(stage string, err error) {
	x.parseErr = stage + ": " + err.Error()
	x.parseBroken = true
	// В окне удержания могли остаться байты уже разобранного content: отдаём
	// их, пока writer жив. Иначе метрика «отдано дельтами» разойдётся с parsed.
	if !x.parseSuppressed && x.parsePending != "" {
		if x.streamContent {
			x.emitContentDelta(x.parsePending)
		}
		x.parseEmitted += len(x.parsePending)
		x.parsePending = ""
	}
	recordWorkerEventR483(x.r, "/api/chat", "chat_parse_failed", x.parseErr)
	logger.Get().Warnw(i18n.T("cppworker.handlers_chat.parse_failed"),
		"model", x.modelName, "stage", stage, "error", err,
		"content_sent", x.parseContentLen, "reasoning_sent", x.parseReasonLen)
	if x.parseSess != nil {
		x.parseSess.Close()
		x.parseSess = nil
	}
}

// finishParseR867 - закрыть ход парсера (finish) и отдать последние дельты.
func (x *toolsStreamRun) finishParseR867() (bridge.ChatParseChunk, bool) {
	if x.parseSess == nil {
		return x.parseLast, false
	}
	chunk, err := x.parseSess.Feed("", true)
	if err != nil {
		x.parseFailR867("finish", err)
		return x.parseLast, false
	}
	x.applyParseChunkR867(chunk)
	// Конец хода: окно удержания отдаётся целиком - разметки в нём уже нет,
	// иначе сработало бы подавление выше.
	if !x.parseSuppressed && x.parsePending != "" {
		if x.streamContent {
			x.emitContentDelta(x.parsePending)
		}
		x.parseEmitted += len(x.parsePending)
		x.parsePending = ""
	}
	x.parseSess.Close()
	x.parseSess = nil
	x.parseDone = true
	return chunk, true
}

// parseAttemptR867 - результат ОДНОЙ попытки генерации: структурный разбор,
// если сессия активна, иначе прежний текстовый splitToolsOutputR482.
//
// Возвращает те же пять значений, что и прежний разбор: вызывающая сторона и
// сводка хода не должны знать, каким путём получены поля.
//
// ВАЖНО про emittedLen: парсер отдаёт клиенту ВЕСЬ видимый текст дельтами, в
// буфере не остаётся неотданной прозы. Позиция разбора ставится в конец
// буфера - иначе финальные ветки (R248/R429) доберут хвост и продублируют
// текст, который клиент уже получил.
// parseAttemptR867 — публичная для вызывающих обёртка: структурный/legacy
// результат плюс R1048-проверка, не отдал ли streaming-парсер обрезанный
// tool-call, который полный raw-вывод восстанавливает целиком.
func (x *toolsStreamRun) parseAttemptR867(
	fullOutput string, thinkOverride *bool, tools []openAITool,
) (reasoningOut, outputForParse string, toolCalls []openAIToolCall, hasReasoning, fromReasoning bool) {
	reasoningOut, outputForParse, toolCalls, hasReasoning, fromReasoning =
		x.parseAttemptR867Base(fullOutput, thinkOverride, tools)
	if x.parseActive {
		if recovered, used := preferCompleteRawToolCallsR1048(fullOutput, toolCalls, tools); used {
			toolCalls = recovered
			logRawToolFallbackR1048(x.modelName, toolCalls)
			recordWorkerEventR483(x.r, "/api/chat", "chat_parse_raw_fallback",
				fmt.Sprintf("tool_calls=%d", len(toolCalls)))
			if x.trace != nil {
				x.trace.Stage("parse", "raw_fallback", "ok", "tool_calls", len(toolCalls))
			}
		}
	}
	return
}

// parseAttemptR867Base — собственно структурный разбор (R867) или legacy
// splitToolsOutputR482. Отделён от R1048-обёртки, чтобы существующие вызовы и
// тесты не зависели от fallback-проверки.
func (x *toolsStreamRun) parseAttemptR867Base(
	fullOutput string, thinkOverride *bool, tools []openAITool,
) (reasoningOut, outputForParse string, toolCalls []openAIToolCall, hasReasoning, fromReasoning bool) {
	if x.parseActive {
		// Ход уже разобран (повторный вызов без новой попытки) - состояние то же.
		if x.parseDone {
			*x.emittedLen = len(fullOutput)
			return x.parseLast.ReasoningContent, x.parseLast.Content,
				chatParseToolCallsWithSchemaR887(x.parseLast.ToolCalls, tools),
				strings.TrimSpace(x.parseLast.ReasoningContent) != "", false
		}
		if x.parseSess != nil {
			if final, ok := x.finishParseR867(); ok {
				*x.emittedLen = len(fullOutput)
				return final.ReasoningContent, final.Content,
					chatParseToolCallsWithSchemaR887(final.ToolCalls, tools),
					strings.TrimSpace(final.ReasoningContent) != "", false
			}
		}
		// Парсер сорвался. Если клиенту уже ушли дельты, повторный текстовый разбор
		// отправил бы тот же текст второй раз: берём последнее удачное состояние.
		// Сорвался до первой дельты - честный текстовый разбор ничего не потеряет.
		if x.parseBroken && (x.parseContentLen > 0 || x.parseReasonLen > 0) {
			*x.emittedLen = len(fullOutput)
			return x.parseLast.ReasoningContent, x.parseLast.Content,
				chatParseToolCallsWithSchemaR887(x.parseLast.ToolCalls, tools),
				strings.TrimSpace(x.parseLast.ReasoningContent) != "", false
		}
		x.parseActive = false
	}
	return splitToolsOutputR482(fullOutput, thinkOverride, tools)
}

// chatParseToolCallsWithSchemaR887 — структурный разбор + приведение аргументов
// к схеме клиента. Раньше R867-путь отдавал calls клиенту без
// coerceToolCallsToSchema: живой ответ после R887 содержал
// commands: ["[\\"cmd\\"]"] и Cline не мог его выполнить. Текстовый путь
// (splitToolsOutputR482 → parseToolCallsFromOutputWithTools) приведение уже
// делал; теперь оба пути ведут себя одинаково.
func chatParseToolCallsWithSchemaR887(
	calls []bridge.ChatParseToolCall, tools []openAITool,
) []openAIToolCall {
	return coerceToolCallsToSchema(chatParseToolCallsR867(calls), tools)
}

// chatParseToolCallsR867 - вызовы парсера в формат OpenAI-совместимых вызовов
// воркера. arguments у llama.cpp - уже строка JSON.
func chatParseToolCallsR867(calls []bridge.ChatParseToolCall) []openAIToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]openAIToolCall, 0, len(calls))
	for i, tc := range calls {
		if strings.TrimSpace(tc.Name) == "" {
			continue
		}
		id := tc.ID
		if id == "" {
			// Прежний текстовый парсер выдавал call_<name>; тот же вид
			// сохраняем, чтобы история и клиент не различали пути.
			id = fmt.Sprintf("call_%s_%d", tc.Name, i)
		}
		args := strings.TrimSpace(tc.Arguments)
		if args == "" {
			args = "{}"
		}
		out = append(out, openAIToolCall{
			ID:   id,
			Type: "function",
			Function: openAIFunctionCall{
				Name:      tc.Name,
				Arguments: args,
			},
		})
	}
	return out
}

// finalContentR867 - что положить в content финального кадра.
//
// R867: при структурном разборе весь видимый текст уже ушёл дельтами, поэтому
// финальный кадр обязан быть пустым - иначе клиент, складывающий чанки, получит
// ответ дважды, а метрика «отдано дельтами + в финале» посчитает его два раза.
// Если content не отдавался дельтами (streamContent выключен) или дельт не было
// вовсе (например, клиенту показано только пояснение R417/R493) - кадр остаётся
// носителем ответа.
// R875 (2026-12-11): hiddenBytes — сколько байт content парсер НЕ отдал клиенту
// (подавление при виде разметки или ошибка парсера). Если > 0, клиент видел
// только префикс, и финальный кадр обязан донести ХВОСТ: иначе ответ обрывается
// на середине при done_reason=stop (живой дефект: 908 байт вывода, 174 отданы
// дельтой, финал пуст → Cline показал обрыв после возобновления).
func finalContentR867(content string, parsed, streamContent bool, streamedBytes, hiddenBytes int) string {
	if parsed && streamContent && streamedBytes > 0 && hiddenBytes <= 0 {
		return ""
	}
	if hiddenBytes > 0 && streamedBytes > 0 && streamedBytes < len(content) {
		// Хвост, который клиент ещё не получал. Дубля нет: отданное — префикс.
		return content[streamedBytes:]
	}
	return content
}

// recoverStructuredCallR867 - восстановить вызов из разметки, когда структурный
// разбор вызовов не дал (незакрытый блок).
//
// Возвращает найденные вызовы и content, обрезанный по началу разметки. Пустой
// срез вызовов означает: разметка есть, но вызов из неё не собирается - тогда
// вызывающая сторона оставляет content как есть, и R430 отдаст клиенту
// пояснение вместо тела вызова.
func recoverStructuredCallR867(
	x *toolsStreamRun,
	fullOutput, content string,
	tools []openAITool,
) ([]openAIToolCall, string) {
	recovered := parseToolCallsForRequest(fullOutput, tools)
	if len(recovered) == 0 {
		return nil, content
	}
	at := x.parseMarkupAt
	if at <= 0 || at > len(content) {
		at = toolCallMarkupStartR429(content)
	}
	if at < 0 || at > len(content) {
		// Маркер был в канале размышлений: видимого content до вызова нет.
		return recovered, ""
	}
	return recovered, content[:at]
}

// finalContentForStructuredR867 - content финального кадра на структурном пути.
//
// Отличие от finalContentR867 - пояснение о нераспознанном вызове: проза уже
// ушла дельтами, поэтому в финале остаётся ТОЛЬКО пояснение. Иначе клиент,
// читающий done-кадр, не узнает, что вызов не выполнен (агентский клиент
// считает ход завершённым и задачу выполненной).
func finalContentForStructuredR867(
	content string, parsed, streamContent bool, streamedBytes, hiddenBytes int, notice string, toolCalls int,
) string {
	if parsed && notice != "" && toolCalls == 0 && streamContent && streamedBytes > 0 && hiddenBytes <= 0 {
		return notice
	}
	return finalContentR867(content, parsed, streamContent, streamedBytes, hiddenBytes)
}

// recoveredEmptyParseR909 - восстановленный результат пустого структурного
// разбора (R909).
type recoveredEmptyParseR909 struct {
	reasoningOut   string
	outputForParse string
	toolCalls      []openAIToolCall
	hasReasoning   bool
	fromReasoning  bool
}

// recoverEmptyParseR909 - пустой структурный разбор при непустом сыром выводе.
//
// ЗАЧЕМ. Qwen4 через Cline: PEG вернул пустые content/reasoning/tool_calls,
// хотя llama.cpp сгенерировал 157-617 токенов. Ход закрывался done_reason=length
// без ответа, и Cline запускал три nudge-повтора. Сырой вывод нельзя терять:
// prompt-aware разбор отделяет размышления от видимого текста, а вызовы
// инструментов восстанавливаются прежним текстовым парсером.
//
// ВАЖНО. Без закрывающего reasoning-маркера весь вывод - размышления, а не
// content: именно это отличает SplitReasoningContentFromPrompt от legacy-пути.
func recoverEmptyParseR909(prompt, fullOutput string, thinkOverride *bool, tools []openAITool) recoveredEmptyParseR909 {
	var out recoveredEmptyParseR909
	if strings.TrimSpace(fullOutput) == "" {
		return out
	}
	reasoning, visible, hasReasoning := SplitReasoningContentFromPrompt(prompt, fullOutput)
	out.hasReasoning = hasReasoning
	if hasReasoning {
		if toolsThinkingEchoR470(thinkOverride) {
			out.reasoningOut = reasoning
		}
		out.outputForParse = visible
	} else {
		out.outputForParse = fullOutput
	}
	if len(tools) > 0 {
		out.toolCalls = parseToolCallsForRequest(out.outputForParse, tools)
		if len(out.toolCalls) == 0 && hasReasoning && strings.TrimSpace(reasoning) != "" {
			if calls := parseToolCallsForRequest(reasoning, tools); len(calls) > 0 {
				out.toolCalls = calls
				out.fromReasoning = true
			}
		}
	}
	if len(out.toolCalls) > 0 {
		if at := toolCallMarkupStartR429(out.outputForParse); at >= 0 {
			out.outputForParse = out.outputForParse[:at]
		}
	}
	return out
}

// chatParseSummaryFieldsR867 - поля структурного разбора для сводки хода.
//
// Пишутся ВСЕГДА (в том числе нули на фолбэке): по ним в архиве диагностики
// видно, каким путём получен ответ, и не приходится искать причину по тексту
// лога - ровно того не хватало при разборе архива A10.
func (x *toolsStreamRun) chatParseSummaryFieldsR867() []interface{} {
	fields := []interface{}{
		"chat_parse", x.parseActive,
		"chat_parse_format", x.parseFormat,
		"chat_parse_content_bytes", x.parseContentLen,
		"chat_parse_reasoning_bytes", x.parseReasonLen,
		"chat_parse_tool_calls", x.parseCalls,
		// R875: подавление content и сколько байт клиент так и не увидел.
		"chat_parse_suppressed", x.parseSuppressed,
		"chat_parse_emitted_bytes", x.parseEmitted,
		"chat_parse_content_hidden_bytes", x.parseContentLen - x.parseEmitted,
	}
	if x.parseFallback != "" {
		fields = append(fields, "chat_parse_fallback", x.parseFallback)
	}
	if x.parseErr != "" {
		fields = append(fields, "chat_parse_error", x.parseErr)
	}
	return fields
}
