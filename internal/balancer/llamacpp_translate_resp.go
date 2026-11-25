// llamacpp_translate_resp.go — Translation of OpenAI-compatible responses from llama.cpp/cppworker
// back to Ollama NDJSON format. Includes response-level and SSE-streaming translations.
package balancer

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/redact"
)

// stripReasoningTags — убирает opening/closing reasoning tags из content.
// Используется как defensive cleanup для gemma-4, который иногда leak'ит
// “ теги в content (cppworker's SplitReasoningContent разделяет
// правильно, но close tag `</think>` может остаться в content).
//
// Round 31 (2026-08-09).
// Round 32 (2026-08-09): добавлены gemma-4 native chat-template форматы
// (`<|channel>thought...<channel|>`) и Qwen-style `<|think>...<think|>`.
// cppworker SplitReasoningContent теперь их распознаёт (после фикса в
// reasoning_content.go), но balancer делает defensive cleanup если
// (а) cppworker старой версии, (б) tag разорван между чанками и split
// не сработал, (в) модель вне whitelist IsReasoningModel и reasoning
// не был отделён на стороне cppworker.
//
// ВАЖНО про close-теги: некоторые close разделяются между разными open
// (`<|channel>thought` и `<|channel>analysis` оба используют `<channel|>`).
// Для таких shared close мы НЕ делаем ReplaceAll после pair-strip — иначе
// iter для thought сожрал бы close, нужный для analysis пары.
// См. sharedClose[i] ниже.
//
// Также для orphan strip используем stripWithBoundary (не ReplaceAll)
// чтобы не сожрать prefix более длинного тега. Например, `<think` без
// границы сожрал бы `<think|>` (qwen-style с bar-обёрткой).
func stripReasoningTags(content string) string {
	// Поддерживаем все 4 типа тегов из thinkTagPairs (cppworker/cmd/cppworker/reasoning_content.go).
	openTags := []string{
		"<think>", "<thinking>", "<reasoning>", "<analysis>",
		// Round 31: <think (без ">") — gemma-4 иногда эмитит неполный open.
		// stripWithBoundary защищает от strip'а prefix <think|>.
		"<think",
		// Round 32: gemma-4 native channel format (chat template canonical).
		"<|channel>thought\n", "<|channel>thought",
		// Round 32: gemma-4 alternative analysis channel.
		"<|channel>analysis\n", "<|channel>analysis",
		// Round 32: Qwen-style with |...| wrapping.
		"<|think>",
		// Round 32: message separator (appears inside channel blocks).
		"<|message|>",
		// Round 32 #8 (2026-08-10): bare <|channel>...<channel|> variant.
		// Live test с gemma-4 показал: модель эмитит bare <|channel> (без
		// "thought"/"analysis" суффикса) — Round 32 patterns не матчили,
		// и tag leak'ал в content (пользователь видел "<|channel>Думаю..."
		// в OpenWebUI). ВАЖНО: bare <|channel> добавлен В КОНЕЦ — иначе
		// он бы сожрал prefix <|channel>thought (openTags итерируется
		// последовательно, stripWithBoundary не защищает от prefix'а
		// более длинного тега, начинающегося с того же префикса).
		"<|channel>",
		// R757: блок рассуждений Inkling-2 в конверте сообщения
		// (<|message_model|><|content_thinking|>…<|end_message|>): тело блока —
		// размышления, в видимом ответе его быть не должно.
		"<|content_thinking|>",
	}
	closeTags := []string{
		"</think>", "</thinking>", "</reasoning>", "</analysis>",
		"", // <think — orphan open, no close pair
		"\n<channel|>", "<channel|>",
		"\n<channel|>", "<channel|>",
		"<think|>",
		"",           // <|message|> — не используется как парный close
		"<channel|>", // bare <|channel> → <channel|>
		"<|end_message|>",
	}
	// sharedClose: true = НЕ делать ReplaceAll на close после pair-strip
	// (close используется несколькими open — нужно сохранить для следующего iter).
	// false = close уникален для этого open, можно безопасно strip'ать orphan close.
	sharedClose := []bool{
		false, false, false, false,
		false,      // <think has no close
		true, true, // \n<channel|> and <channel|> used by both thought and analysis
		true, true,
		false, // <think|> is unique
		false, // <|message|> has no close
		true,  // <channel|> is shared with thought/analysis pairs
		false,
	}

	for i, open := range openTags {
		close := closeTags[i]
		// Сначала удаляем пары открытие+закрытие (если close не пустой).
		if close != "" {
			for {
				openIdx := strings.Index(content, open)
				if openIdx < 0 {
					break
				}
				closeIdx := strings.Index(content[openIdx+len(open):], close)
				if closeIdx < 0 {
					break
				}
				// Удаляем пару (ВКЛЮЧАЯ тело между ними).
				// Round 32 (2026-08-09): для gemma-4 channel format это критично —
				// если cppworker не split'нул (старая версия, model не в whitelist),
				// reasoning текст лежит в content, и его надо убрать.
				absClose := openIdx + len(open) + closeIdx + len(close)
				content = content[:openIdx] + content[absClose:]
			}
		}
		// Затем удаляем одиночные opening tags (orphan open — close не нашло пары).
		// Используем stripWithBoundary вместо ReplaceAll, чтобы не сожрать
		// prefix более длинного тега. Например, "<think" без границы сожрал бы
		// "<think|>" (qwen-style с bar-обёрткой).
		content = stripWithBoundary(content, open)
		// Strip orphan close только если close уникален для этого open.
		// Для shared close — оставляем как есть, чтобы не сломать пары с другими open.
		if close != "" && !sharedClose[i] {
			content = stripWithBoundary(content, close)
		}
	}
	// R757: нейтральные маркеры конверта Inkling-2 — не размышления и не части
	// видимого ответа. Вырезаем их после обработки пар.
	for _, marker := range []string{"<|message_model|>", "<|content_text|>"} {
		content = strings.ReplaceAll(content, marker, "")
	}
	// Round 32 #20 (2026-08-11): НЕ делаем collapse "\n\n" → "\n" и НЕ trim'аем
	// leading newlines. Round 31 #4 (2026-08-09) добавил эти операции для
	// defensive cleanup (gemma-4 эмитила "\n" перед первым content токеном
	// после </think>). НО эти операции **уничтожали markdown formatting**:
	// - Collapse "\n\n" → "\n" съедала двойные newlines между параграфами/функциями
	//   в code blocks, делая markdown одной линией.
	// - Trim leading "\n" съедала leading newlines в нормальном контенте.
	//
	// Round 32 #19 (cppworker fix) теперь detokenize'ит `\\n` в `\n` правильно,
	// и SplitReasoningContent корректно отделяет reasoning от content (без
	// утечки тегов). Поэтому collapse и trim больше НЕ нужны — они только
	// вредят. Оставляем только strip реальных reasoning tags.
	return content
}

// stripWithBoundary — заменяет все вхождения needle на "" в content,
// НО только если вхождение является полным тегом. Защищает от strip'а
// prefix более длинного тега (например, "<think" без границы сожрал бы
// "<think|>" (qwen-style с bar-обёрткой)).
//
// Оптимизация: для needle, которые заканчиваются на '>' (полные теги
// вроде `<think>` или `<|message|>`), после '>' не может быть продолжения
// того же тега — используем прямой strings.ReplaceAll.
//
// Для needle без '>' (например, "<think" или "<|channel>thought") нужна
// проверка границы: следующий символ должен быть '>', '\n', пробелом или
// концом строки. Если после needle идёт буква или '|' — это часть
// более длинного тега, оставляем как есть.
//
// Round 32 (2026-08-09): для orphan handling после pair-strip.
func stripWithBoundary(content, needle string) string {
	if needle == "" {
		return content
	}
	// Полные теги (заканчиваются на '>') — после '>' не может быть другого
	// тега с тем же началом, поэтому ReplaceAll безопасен.
	if needle[len(needle)-1] == '>' {
		return strings.ReplaceAll(content, needle, "")
	}
	// Неполные теги (без '>') — нужна проверка границы.
	var sb strings.Builder
	sb.Grow(len(content))
	pos := 0
	for {
		idx := strings.Index(content[pos:], needle)
		if idx < 0 {
			sb.WriteString(content[pos:])
			break
		}
		absIdx := pos + idx
		sb.WriteString(content[pos:absIdx])
		nextIdx := absIdx + len(needle)
		if nextIdx < len(content) {
			nextCh := content[nextIdx]
			// Tag boundary: '>' (full tag), '\n' (partial open), ' ' (rare).
			// NOT boundary: alphanumeric или '|' (part of longer tag).
			if nextCh == '>' || nextCh == '\n' || nextCh == ' ' {
				pos = nextIdx // strip
				continue
			}
			// Not a boundary — оставляем needle на месте
			sb.WriteString(needle)
			pos = absIdx + len(needle)
			continue
		}
		// End of string after needle — complete tag, strip it
		pos = nextIdx
	}
	return sb.String()
}

// buildErrorOllamaResponse — строит корректный Ollama-ответ с ошибкой для случаев,
// deduplicateResponseContent — R60.54 (2026-09-13): убирает дубликаты секций
// в ответах моделей, которые после antiprompt mid-generation рестартуют
// ответ с нового приветствия.
//
// Проблема (user bug-report 2026-09-13): Qwen3-Instruct-2507-q4km при генерации
// длинных HTML+CSS+JS ответов эмитит антипромпт после ~500-800 токенов. cppworker
// возвращает ответ со status=200, но модель УЖЕ в этом ответе успевает:
//  1. Сгенерировать первую секцию (приветствие + intro + начало кода)
//  2. Хит antiprompt → рестартует ответ
//  3. Снова генерирует приветствие + intro + повтор кода
//  4. ... повторяет 2-3 раза
//
// В итоге OpenWebUI получает ответ 2-3x длиннее нормы с 2-3 дублями одного
// и того же кода. С greeting-текстом "Привет! Конечно,..." посреди
// `<div class...` (модель эмитит его как часть HTML атрибута).
//
// Стратегия дедупа:
//  1. Берём "anchor" — первые 80 символов ответа (там обычно приветствие + intro)
//  2. Ищем ВСЕ вхождения этого anchor в тексте
//  3. Если вхождений ≥ 2 — обрезаем response с позиции ВТОРОГО вхождения
//     до конца (оставляем только первую секцию)
//
// Trade-offs:
//   - Агрессивно: может удалить легитимный повтор если юзер сам дублирует текст
//     в промпте (но это редкий случай).
//   - Безопасно: anchor 80 chars → должно быть достаточно специфично чтобы не
//     сматчиться случайно.
//   - Язык-агностично: работает с любым языком т.к. anchor берётся из самого ответа.
//
// Возвращает trimmed content и число удалённых байт для телеметрии.
func deduplicateResponseContent(content string) (string, int) {
	if len(content) < 200 {
		return content, 0 // too short to have meaningful duplicates
	}

	// Anchor: первые 80 chars. Если ответ начинается с whitespace/markdown,
	// берём первую "значимую" фразу.
	anchorLen := 80
	if len(content) < anchorLen {
		anchorLen = len(content)
	}
	anchor := content[:anchorLen]

	// Найти ВСЕ вхождения anchor. Если anchor короче 20 chars — слишком рискованно.
	if len(anchor) < 20 {
		return content, 0
	}

	// Ищем вхождения anchor начиная со 2-й позиции (1-я = сам anchor).
	firstDuplicatePos := -1
	searchStart := anchorLen
	for searchStart < len(content) {
		pos := strings.Index(content[searchStart:], anchor)
		if pos == -1 {
			break
		}
		absPos := searchStart + pos
		if firstDuplicatePos == -1 {
			firstDuplicatePos = absPos
			break // нам нужно только первое дублирующее вхождение
		}
	}

	if firstDuplicatePos == -1 {
		return content, 0
	}

	// Trim trailing whitespace/partial code fence before cut point.
	cutPos := firstDuplicatePos
	// Walk back to find a natural break (newline)
	for cutPos > 0 && content[cutPos-1] != '\n' && cutPos > firstDuplicatePos-100 {
		cutPos--
	}

	trimmed := content[:cutPos]
	trimmed = strings.TrimRight(trimmed, " \t\n\r") // trailing whitespace
	removed := len(content) - len(trimmed)

	return trimmed, removed
}

// когда upstream вернул пустое или невалидное тело. Возвращает JSON в Ollama-формате
// с полями done:true, done_reason:"error", error:"<msg>" и пустым message/response.
func buildErrorOllamaResponse(ollamaPath, modelName, errMsg string) []byte {
	if ollamaPath == "/api/generate" {
		out, _ := json.Marshal(map[string]interface{}{
			"model":       modelName,
			"created_at":  time.Now().UTC().Format(time.RFC3339),
			"done":        true,
			"done_reason": "error",
			"error":       errMsg,
			"response":    "",
		})
		return out
	}
	out, _ := json.Marshal(map[string]interface{}{
		"model":       modelName,
		"created_at":  time.Now().UTC().Format(time.RFC3339),
		"done":        true,
		"done_reason": "error",
		"error":       errMsg,
		"message": map[string]interface{}{
			"role":    "assistant",
			"content": "",
		},
	})
	return out
}

// convertCreatedToRFC3339 — нормализует поле created (Unix timestamp в секундах)

// из OpenAI-ответа в RFC3339-строку, которую ожидает Ollama API.
//
// Проблема: OpenAI возвращает `created` как целое число (Unix timestamp в секундах),
// а Ollama требует ISO-8601 / RFC3339 строку. Если балансер пробрасывает
// число «как есть», ollama-js (используется в Cline) может не разобрать
// created_at, что приводит к ошибке "Invalid API Response".
//
// Поддерживаемые входные форматы:
//   - float64 / int (Unix seconds, опционально .fractional)
//   - string (числовая или RFC3339; для RFC3339 — возвращается как есть)
//   - nil — возвращает текущее время
func convertCreatedToRFC3339(v interface{}) string {
	if v == nil {
		return time.Now().UTC().Format(time.RFC3339)
	}
	switch val := v.(type) {
	case string:
		if val == "" {
			return time.Now().UTC().Format(time.RFC3339)
		}
		// Если строка уже похожа на RFC3339 — возвращаем как есть
		if _, err := time.Parse(time.RFC3339, val); err == nil {
			return val
		}
		// Если строка — числовая, пробуем распарсить как Unix
		if f, err := strconv.ParseFloat(val, 64); err == nil {
			return time.Unix(int64(f), 0).UTC().Format(time.RFC3339)
		}
		return time.Now().UTC().Format(time.RFC3339)
	case float64:
		sec := int64(val)
		nsec := int64((val - float64(sec)) * 1e9)
		return time.Unix(sec, nsec).UTC().Format(time.RFC3339)
	case int:
		return time.Unix(int64(val), 0).UTC().Format(time.RFC3339)
	case int64:
		return time.Unix(val, 0).UTC().Format(time.RFC3339)
	case json.Number:
		if f, err := val.Float64(); err == nil {
			sec := int64(f)
			nsec := int64((f - float64(sec)) * 1e9)
			return time.Unix(sec, nsec).UTC().Format(time.RFC3339)
		}
		return time.Now().UTC().Format(time.RFC3339)
	default:
		return time.Now().UTC().Format(time.RFC3339)
	}
}

// translateOpenAIResponseToOllama — преобразует OpenAI response body в Ollama-формат.
func translateOpenAIResponseToOllama(ollamaPath string, openaiBody []byte, modelName string) ([]byte, error) {
	if len(openaiBody) == 0 {
		logger.Get().Warnw("translateOpenAIResponseToOllama: empty body from upstream",
			"model", modelName, "path", ollamaPath)
		return buildErrorOllamaResponse(ollamaPath, modelName, "upstream returned empty response"), nil
	}
	switch ollamaPath {
	case "/api/chat":
		return translateOpenAIChatToOllama(openaiBody, modelName)
	case "/api/generate":
		return translateOpenAICompletionToOllama(openaiBody, modelName)
	case "/api/embeddings":
		return translateOpenAIEmbeddingsToOllama(openaiBody, modelName)
	default:
		return openaiBody, nil
	}
}

// translateOpenAIChatToOllama — маппит OpenAI /v1/chat/completions ответ на Ollama /api/chat.
func translateOpenAIChatToOllama(body []byte, modelName string) ([]byte, error) {
	var openaiResp map[string]interface{}
	if err := json.Unmarshal(body, &openaiResp); err != nil {
		// Возвращаем структурированную Ollama-ошибку вместо сырого тела,
		// чтобы клиент (OpenWebUI) получил валидный JSON, а не "Expecting value".
		logger.Get().Warnw("translateOpenAIChatToOllama: failed to unmarshal upstream body",
			"model", modelName, "error", err, "body_len", len(body))
		return buildErrorOllamaResponse("/api/chat", modelName,
			"upstream returned invalid JSON: "+err.Error()), nil
	}
	ollamaResp := map[string]interface{}{
		"model":      modelName,
		"created_at": convertCreatedToRFC3339(openaiResp["created"]),
		"done":       true,
	}
	// ВАЖНО: если бэкенд вернул ошибку (нет поля choices, но есть error),
	// НЕЛЬЗЯ отдавать "done:true" без message — OpenWebUI интерпретирует это
	// как "успешный пустой ответ" и показывает пустое сообщение ассистента.
	if errStr, ok := openaiResp["error"].(string); ok && errStr != "" {
		ollamaResp["done"] = true
		ollamaResp["done_reason"] = "error"
		ollamaResp["error"] = errStr
		ollamaResp["message"] = map[string]interface{}{
			"role":    "assistant",
			"content": "",
		}
		logger.Get().Errorw("translateOpenAIChatToOllama: upstream returned error",
			"model", modelName, "error", errStr)
		return json.Marshal(ollamaResp)
	}
	if choices, ok := openaiResp["choices"].([]interface{}); ok && len(choices) > 0 {
		choice := choices[0].(map[string]interface{})
		if message, ok := choice["message"].(map[string]interface{}); ok {
			role := message["role"]
			if role == nil || role == "" {
				role = "assistant"
			}
			// Round 31 (2026-08-09): cppworker's SplitReasoningContent иногда
			// leak'ит `` теги в content для gemma-4 (model emits
			// "<think\n...answer..." — close tag `</think>` остаётся в content).
			// Защитный strip: если `reasoning_content` заполнен, считаем что
			// cppworker split'ил, но могут быть остатки тегов.
			contentStr, _ := message["content"].(string)
			if msgReasoning, hasReasoning := message["reasoning_content"].(string); hasReasoning && msgReasoning != "" {
				// Есть reasoning — strip opening/closing tags из content.
				contentStr = stripReasoningTags(contentStr)
			}
			msgMap := map[string]interface{}{
				"role":    role,
				"content": contentStr,
			}
			// Round 29 (2026-08-09): reasoning_content → message.reasoning
			// (Ollama API). cppworker эмитит reasoning_content для reasoning-моделей
			// (gemma-4, qwen3.5/qwen3.6, deepseek-r1). OpenWebUI ожидает message.reasoning.
			if rc, ok := message["reasoning_content"].(string); ok && rc != "" {
				msgMap["reasoning"] = rc
			}
			// Handle tool_calls in the response message
			if tc, ok := message["tool_calls"].([]interface{}); ok && len(tc) > 0 {
				// R295: на Ollama-поверхности arguments — ОБЪЕКТ (контракт
				// Ollama), тогда как воркер отдаёт их строкой (форма OpenAI).
				msgMap["tool_calls"] = toOllamaToolCallsObject(tc)
				// Ollama клиенты ожидают content:"" если есть tool_calls
				if msgMap["content"] == nil {
					msgMap["content"] = ""
				}
			} else if contentStr, ok := message["content"].(string); ok && contentStr != "" {
				// Детектируем JSON tool calls в content (для моделей без поддержки tool calling)
				if detectedTC, remainingTC, found := detectAndExtractToolCallsFromContent(contentStr); found && len(detectedTC) > 0 {
					logger.Get().Infow("translateOpenAIChatToOllama: detected tool_calls in content, extracting",
						"model", modelName, "tool_calls_count", len(detectedTC),
						"original_content_len", len(contentStr),
						"remaining_content_len", len(remainingTC))
					msgMap["tool_calls"] = toOllamaToolCallsObject(detectedTC)
					// Clean remaining content: remove service tokens, duplicate tool calls, role markers
					cleaned := stripServiceTokens(remainingTC)
					cleaned = cleanContentAfterToolCallExtraction(cleaned)
					msgMap["content"] = cleaned
					if msgMap["content"] == "" {
						msgMap["content"] = ""
					}
				}
			}
			ollamaResp["message"] = msgMap
			// Round 51.3 (2026-08-20): any non-empty finish_reason means done (non-stream path).
			// Раньше done:true ставился только для "stop" и "tool_calls" → клиенты
			// (Cline/ollama npm) валились с "Did not receive done or success response"
			// когда backend возвращал finish_reason="length" (max_tokens hit) или "".
			// Корректная семантика Ollama: done:true независимо от причины остановки.
			if finishReason, ok := choice["finish_reason"].(string); ok {
				ollamaResp["done"] = true
				ollamaResp["done_reason"] = finishReason
			}
		}
	} else {
		// Нет choices и нет error — пустой/непонятный ответ.
		//
		// R761: тела в логе нет. Это ответ апстрима, и в нём бывает текст (например,
		// когда провайдер вернул не тот конверт). Длины и отпечатка хватает, чтобы
		// отличить «пусто» от «пришло что-то не то».
		logger.Get().Warnw("translateOpenAIChatToOllama: upstream returned no choices and no error",
			"model", modelName, "body_len", len(body),
			"body_digest", redact.SummaryBytes(body),
			"body", redact.Preview(string(body), 500))
		ollamaResp["done"] = true
		ollamaResp["done_reason"] = "error"
		ollamaResp["error"] = "upstream returned empty response"
		ollamaResp["message"] = map[string]interface{}{
			"role":    "assistant",
			"content": "",
		}
		return json.Marshal(ollamaResp)
	}
	if usage, ok := openaiResp["usage"].(map[string]interface{}); ok {
		if completionTokens, ok := usage["completion_tokens"].(float64); ok {
			ollamaResp["eval_count"] = int(completionTokens)
		}
		if promptTokens, ok := usage["prompt_tokens"].(float64); ok {
			ollamaResp["prompt_eval_count"] = int(promptTokens)
		}
		ollamaResp["total_duration"] = 0
	}
	return json.Marshal(ollamaResp)
}

// translateOpenAICompletionToOllama — маппит OpenAI /v1/completions ответ на Ollama /api/generate.
func translateOpenAICompletionToOllama(body []byte, modelName string) ([]byte, error) {
	var openaiResp map[string]interface{}
	if err := json.Unmarshal(body, &openaiResp); err != nil {
		return body, nil
	}
	ollamaResp := map[string]interface{}{
		"model":      modelName,
		"created_at": convertCreatedToRFC3339(openaiResp["created"]),
		"done":       true,
	}
	if choices, ok := openaiResp["choices"].([]interface{}); ok && len(choices) > 0 {
		choice := choices[0].(map[string]interface{})
		if text, ok := choice["text"].(string); ok {
			ollamaResp["response"] = text
		}
		// Round 51.3 (2026-08-20): any non-empty finish_reason means done.
		// Раньше done:true только для "stop" → Cline валился с "Did not receive done
		// or success response" для finish_reason="length" (max_tokens hit).
		if finishReason, ok := choice["finish_reason"].(string); ok {
			ollamaResp["done"] = true
			ollamaResp["done_reason"] = finishReason
		}
	}
	if usage, ok := openaiResp["usage"].(map[string]interface{}); ok {
		if completionTokens, ok := usage["completion_tokens"].(float64); ok {
			ollamaResp["eval_count"] = int(completionTokens)
		}
		if promptTokens, ok := usage["prompt_tokens"].(float64); ok {
			ollamaResp["prompt_eval_count"] = int(promptTokens)
		}
	}
	return json.Marshal(ollamaResp)
}

// translateOpenAIEmbeddingsToOllama — маппит OpenAI /v1/embeddings ответ на Ollama /api/embeddings.
func translateOpenAIEmbeddingsToOllama(body []byte, modelName string) ([]byte, error) {
	var openaiResp map[string]interface{}
	if err := json.Unmarshal(body, &openaiResp); err != nil {
		return body, nil
	}
	if data, ok := openaiResp["data"].([]interface{}); ok && len(data) > 0 {
		if item, ok := data[0].(map[string]interface{}); ok {
			if embedding, ok := item["embedding"].([]interface{}); ok {
				return json.Marshal(map[string]interface{}{
					"embedding": embedding,
				})
			}
		}
	}
	if errStr, ok := openaiResp["error"].(string); ok && errStr != "" {
		return json.Marshal(map[string]interface{}{
			"error": errStr,
		})
	}
	return body, nil
}

// translateOpenAISSEDataToOllama — переводит OpenAI SSE streaming data в Ollama NDJSON.
//
// R60.49 (2026-09-12): добавлен параметр accumulatedContent для финального done-чанка.
// Без него usage-чанк эмитил message.content: "" (пустой), и OpenWebUI показывал
// только то, что накопилось из streaming чанков. Если OpenWebUI перезаписывал
// content из done-чанка, user видел пустой/обрезанный ответ. Теперь usage-чанк
// получает накопленный content и эмитит его в message.content.
//
// Параметры:
//   - accumulatedContent — текст накопленный из streaming data:-чанков до этого момента.
//     Передаётся в translateUsageChunkToOllama для done-чанка message.content.
//
// Вызывается из proxyRequestLlamaCpp в цикле чтения SSE-чанков.
//
// Round 35c+ USAGE CHUNK passthrough: cppworker шлёт финальный SSE-чанк с usage +
// пустые choices (OpenAI streaming spec). Без явной обработки usage пропадал и
// OpenWebUI показывал N/A для token counts (R35c bug-report 2026-08-13).
//
// R60.49 fix: usage-чанк теперь ВКЛЮЧАЕТ accumulated content (не ""),
// чтобы OpenWebUI показывал полный ответ (а не обрезанный).
// Если чанк — [DONE], возвращает nil.
//
// seenReasoning — pointer на per-stream state (Round 31 #4): если за всё время стрима
// уже встречался reasoning chunk, translator тримит leading whitespace у content
// (gemma-4 после SplitReasoningContent эмитит "\n" перед первым content токеном).
// nil = stateless (для тестов и non-stream вызовов).
// translateOpenAISSEDataToOllama — converts OpenAI-format SSE chunk to Ollama NDJSON.
//
// Parameters:
//   - ollamaPath — target Ollama endpoint path ("/api/chat" or "/api/generate")
//   - sseData    — raw SSE data line bytes (e.g. {"id":"...","choices":[...]})
//   - modelName  — model name to embed in ollamaChunk
//   - seenReasoning — per-stream flag for reasoning-then-content whitespace strip
//     (gemma-4 после SplitReasoningContent эмитит "\n" перед первым content токеном).
//     nil = stateless (для тестов и non-stream вызовов).
//   - streamStart — request start time (for total_duration in usage chunk)
//   - firstContentTime — R60.22: time of FIRST non-empty content chunk arrival
//     (for prompt_eval_duration = TTFT and eval_duration = total - TTFT).
//     Zero value = no content yet (usage chunk would have eval_duration=total).
func translateOpenAISSEDataToOllama(ollamaPath string, sseData []byte, modelName string, seenReasoning *bool, streamStart time.Time, firstContentTime time.Time, accumulatedContent string) []byte {
	return translateOpenAISSEDataToOllamaWithFlags(ollamaPath, sseData, modelName, seenReasoning, streamStart, firstContentTime, accumulatedContent, nil, nil)
}

// translateOpenAISSEDataToOllamaWithDoneFlag — R60.55 (2026-09-13) compatibility
// wrapper around translateOpenAISSEDataToOllamaWithFlags. Он знает только про
// отправленный done:true; состояние статистики неизвестно, поэтому статистика
// здесь НИКОГДА не подавляется (H2: терять статистику нельзя).
func translateOpenAISSEDataToOllamaWithDoneFlag(ollamaPath string, sseData []byte, modelName string, seenReasoning *bool, streamStart time.Time, firstContentTime time.Time, accumulatedContent string, priorDoneEmitted *bool) []byte {
	return translateOpenAISSEDataToOllamaWithFlags(ollamaPath, sseData, modelName, seenReasoning, streamStart, firstContentTime, accumulatedContent, priorDoneEmitted, nil)
}

// translateOpenAISSEDataToOllamaWithFlags — R60.55 (2026-09-13) + H2 (2026-10-16)
// variant that tracks TWO independent per-stream states:
//
//   - priorDoneEmitted — клиенту уже ушёл чанк с done:true (R51.3/R53.1
//     safety-net на finish_reason+content, либо путь tool_calls через
//     writeStreamingSSEDone).
//   - priorStatsEmitted — клиенту уже ушла статистика (eval_count /
//     prompt_eval_count / total_duration).
//
// R60.55 (баг): без раздельного учёта usage-чанк, пришедший ПОСЛЕ done:true,
// гасился целиком — вместе с ним терялись eval_count / prompt_eval_count /
// total_duration (H2: OpenWebUI показывал нули и N/A).
//
// H2-семантика для usage-чанка (canonical Ollama done-чанк):
//   - статистика уже ушла (priorStatsEmitted=true) → suppress (nil), дубля нет;
//   - done:true уже ушёл, статистики ещё не было → отдаём ТОЛЬКО статистику
//     строкой с done:false (второй done:true сломал бы инвариант R51.3/R53.1);
//   - ничего ещё не уходило → обычный canonical done:true со статистикой.
//
// Почему важен инвариант «ровно один done:true»: два done-чанка дают у
// Ollama-клиентов (Cline, ollama npm) «Did not receive done or success response
// in stream», а OpenWebUI показывает «duplicate response».
//
// Флаги передаются указателями, чтобы caller мог менять их после каждой
// отправки и вести состояние по всему стриму.
func translateOpenAISSEDataToOllamaWithFlags(ollamaPath string, sseData []byte, modelName string, seenReasoning *bool, streamStart time.Time, firstContentTime time.Time, accumulatedContent string, priorDoneEmitted *bool, priorStatsEmitted *bool) []byte {
	return translateOpenAISSEDataToOllamaWindowsR493(ollamaPath, sseData, modelName, seenReasoning,
		legacyWindowsR493(streamStart, firstContentTime), accumulatedContent, priorDoneEmitted, priorStatsEmitted)
}

// legacyWindowsR493 — окна из «старых» двух моментов времени.
//
// R493-12a: транспорт теперь передаёт ЧЕТЫРЕ момента (начало запроса, отправку
// воркеру, первый дельта-чанк ЛЮБОГО вида, конец), и статистика считается по
// своим отрезкам. Эта обёртка нужна старым вызовам (тесты, пути без транспорта):
// у них есть только начало запроса и первый видимый контент, поэтому
// load_duration = 0, а префилл считается от начала запроса — прежнее поведение
// без изменений.
func legacyWindowsR493(streamStart, firstContentTime time.Time) statsWindowsR493 {
	return statsWindowsR493{
		RequestStart: streamStart,
		FirstDelta:   firstContentTime,
		End:          time.Now(),
	}
}

// translateOpenAISSEDataToOllamaWindowsR493 — тот же перевод SSE→Ollama, но с
// ЧЕТЫРЬМЯ моментами времени (R493-12a). Отличие только в статистике: окна
// считаются так, чтобы в «время промпта» не входили очередь/загрузка, а в
// «время генерации» входили размышления.
func translateOpenAISSEDataToOllamaWindowsR493(ollamaPath string, sseData []byte, modelName string, seenReasoning *bool, windows statsWindowsR493, accumulatedContent string, priorDoneEmitted *bool, priorStatsEmitted *bool) []byte {
	if len(sseData) == 0 || bytes.Equal(sseData, []byte("[DONE]")) {
		return nil
	}
	var openaiChunk map[string]interface{}
	if err := json.Unmarshal(sseData, &openaiChunk); err != nil {
		return sseData
	}
	// Round 35c+ (2026-08-13): USAGE CHUNK passthrough — critical для Open WebUI.
	// cppworker (Round 15) эмитит финальный SSE-чанк с `usage: {prompt_tokens,
	// completion_tokens, total_tokens}` и пустым `choices: []` (OpenAI streaming
	// spec). Без явной обработки этот чанк ТЕРЯЛСЯ при трансляции в Ollama
	// формат → Open WebUI показывал "input_tokens: 0, output_tokens: 0,
	// total_duration: 0" (скриншот bug-report 2026-08-13).
	//
	// Раньше (pre-Round 35c+): translator просто возвращал nil для чанков без
	// `choices`, usage блок пропадал. Non-streaming путь (llamacpp_translate_resp.go:388-396)
	// уже корректно маппит usage → eval_count/prompt_eval_count.
	//
	// Streaming fix: детектим usage chunk (есть usage + пустые choices) и эмитим
	// Ollama done-чанк с token counts.
	//
	// R60.49 (2026-09-12): передаём accumulatedContent в translateUsageChunkToOllama
	// чтобы done-чанк имел реальный message.content (= accumulatedContent),
	// а не "" (пустой). Без этого OpenWebUI показывал обрезанный/пустой ответ.
	if usage, hasUsage := openaiChunk["usage"].(map[string]interface{}); hasUsage && !hasNonEmptyChoices(openaiChunk) {
		// H2 (2026-10-16): usage чанк подавляем ТОЛЬКО если статистика уже
		// ушла клиенту. Раньше здесь стояла проверка priorDoneEmitted — и
		// вместе с «лишним» done:true терялись eval_count / prompt_eval_count /
		// total_duration (баг H2), если done:true ушёл раньше (R51.3 safety-net
		// на finish_reason+content или путь tool_calls).
		if priorStatsEmitted != nil && *priorStatsEmitted {
			return nil
		}
		// H2: если done:true уже отправлен, статистику отдаём строкой с
		// done:false — второй done:true нарушил бы инвариант R51.3/R53.1.
		doneAlreadyEmitted := priorDoneEmitted != nil && *priorDoneEmitted
		return translateUsageChunkToOllamaWindowsR493(ollamaPath, modelName, usage, openaiChunk, windows, accumulatedContent, !doneAlreadyEmitted)
	}
	switch ollamaPath {
	case "/api/chat":
		return translateSSEChatToOllama(openaiChunk, modelName, seenReasoning)
	case "/api/generate":
		return translateSSEGenerateToOllama(openaiChunk, modelName, seenReasoning)
	default:
		return sseData
	}
}

// hasNonEmptyChoices — true если чанк содержит НЕпустой массив choices с
// "реальным" содержимым (delta с content/reasoning/tool_calls или text для
// /v1/completions). Используется для отличия обычных content/reasoning/tool_call
// чанков от usage-only чанка.
//
// Round 53.1 (2026-08-24): cppworker может прислать usage chunk с
// `choices: [{finish_reason: "tool_calls", index: 0}]` (без delta) — это
// всё ещё usage chunk (canonical done-чанк), а НЕ content chunk. Старая
// логика (len > 0) ошибочно считала его content чанком и шла в
// translateSSEChatToOllama, который с R53.1 подавляет wrapper-чанки
// (empty delta + finish_reason) → клиент терял done-чанк.
func hasNonEmptyChoices(chunk map[string]interface{}) bool {
	choices, ok := chunk["choices"].([]interface{})
	if !ok || len(choices) == 0 {
		return false
	}
	// Проверяем что ХОТЯ БЫ один choice имеет "реальное" содержимое:
	// delta.content, delta.reasoning_content, delta.tool_calls, delta.role
	// (для /api/chat) или text (для /v1/completions).
	for _, c := range choices {
		ch, ok := c.(map[string]interface{})
		if !ok {
			continue
		}
		if delta, ok := ch["delta"].(map[string]interface{}); ok && len(delta) > 0 {
			return true
		}
		if text, ok := ch["text"].(string); ok && text != "" {
			return true
		}
	}
	return false
}

// translateUsageChunkToOllama — конвертирует OpenAI usage-only chunk в Ollama чанк
// со статистикой.
// usage содержит: prompt_tokens, completion_tokens, total_tokens.
// Ollama поля: prompt_eval_count, eval_count, total_duration (нс) и др.
//
// Параметры:
//   - openaiChunk — нужен чтобы извлечь finish_reason если есть
//   - streamStart — время начала запроса (для real total_duration). Round 35c+
//     передан caller'ом из proxyRequestLlamaCpp. Zero value = legacy (test), total_duration=0.
//   - firstContentTime — R60.22: time of first non-empty content chunk arrival.
//     Zero value = no content yet (e.g. all response was in done-chunk, or
//     never came). If non-zero, we use it to split total_duration into
//     prompt_eval_duration (TTFT) and eval_duration (rest).
//   - accumulatedContent — R60.49: текст, накопленный из streaming чанков
//     до момента, когда пришёл usage-чанк. Используется для message.content
//     в Ollama done-чанке. Без этого content был "" (пустой), и OpenWebUI
//     показывал обрезанный ответ если перезаписывал streaming content.
//   - emitDone — H2 (2026-10-16): true = обычный canonical done-чанк
//     (done:true + статистика). false = done:true уже ушёл раньше, поэтому
//     отдаём ТОЛЬКО статистику строкой с done:false. В этом режиме content
//     намеренно пустой: ответ уже уехал клиенту предыдущим done-чанком, и
//     повтор его в не-финальном чанке дал бы дубль ответа в OpenWebUI.
func translateUsageChunkToOllama(ollamaPath, modelName string, usage map[string]interface{}, openaiChunk map[string]interface{}, streamStart time.Time, firstContentTime time.Time, accumulatedContent string, emitDone bool) []byte {
	return translateUsageChunkToOllamaWindowsR493(ollamaPath, modelName, usage, openaiChunk,
		legacyWindowsR493(streamStart, firstContentTime), accumulatedContent, emitDone)
}

// translateUsageChunkToOllamaWindowsR493 — R493-12a: та же сборка Ollama-чанка
// статистики, но окна времени передаются четырьмя моментами (statsWindowsR493).
//
// ЗАЧЕМ ОТДЕЛЬНАЯ ФУНКЦИЯ. Старые вызовы знают только «начало запроса» и
// «первый видимый контент» — по ним load_duration неоткуда взять. Транспорт
// знает все четыре и передаёт их сюда; обёртка выше сохраняет прежнее поведение
// для тестов и путей без транспорта.
func translateUsageChunkToOllamaWindowsR493(ollamaPath, modelName string, usage map[string]interface{}, openaiChunk map[string]interface{}, windows statsWindowsR493, accumulatedContent string, emitDone bool) []byte {
	promptTokens := intFromUsage(usage, "prompt_tokens")
	completionTokens := intFromUsage(usage, "completion_tokens")

	doneReason := "stop"
	// extract finish_reason from openaiChunk choices if present (на всякий случай)
	if choices, ok := openaiChunk["choices"].([]interface{}); ok && len(choices) > 0 {
		if ch, ok := choices[0].(map[string]interface{}); ok {
			if fr, ok := ch["finish_reason"].(string); ok && fr != "" {
				doneReason = fr
			}
		}
	}

	ollamaChunk := map[string]interface{}{
		"model":             modelName,
		"created_at":        time.Now().UTC().Format(time.RFC3339Nano),
		"done":              emitDone,
		"prompt_eval_count": promptTokens,
		"eval_count":        completionTokens,
	}
	// H2: done_reason имеет смысл только у финального (done:true) чанка.
	if emitDone {
		ollamaChunk["done_reason"] = doneReason
	}

	// Round 35c+ (2026-08-13): real duration tracking.
	// Ollama-формат ожидает durations в наносекундах (Unix epoch ns).
	// cppworker НЕ отдаёт durations в OpenAI usage chunk (только token counts),
	// поэтому мы вычисляем их сами из start of request time, переданного caller'ом.
	//
	// R60.22 (2026-09-08): вычисляем prompt_eval_duration (TTFT) и eval_duration
	// (rest) на основе firstContentTime. Без этого OpenWebUI показывает
	// "N/A" для tokens_per_second / response_token/s / prompt_t/s.
	//
	// - total_duration: полное время запроса (startRequest → usage chunk arrived)
	// - load_duration: 0 (cppworker не возвращает эту инфу, cppworker loaded
	//   model async до usage chunk; Open WebUI интерполирует)
	// - prompt_eval_duration: TTFT (time to first content chunk) = firstContentTime - streamStart
	// - eval_duration: total_duration - prompt_eval_duration
	//
	// R60.22: tokens_per_second — OpenWebUI / Ollama webui показывают
	// "tokens/sec" в stats panel. Без этого поля OpenWebUI показывает N/A.
	// R493-12a: считается от eval_duration, в которую теперь входит и время
	// размышлений (их токены всегда были в eval_count — раньше делили на
	// слишком короткое окно и получали 104 t/s вместо ~8).
	d := windows.Durations()
	ollamaChunk["total_duration"] = d.Total
	ollamaChunk["load_duration"] = d.Load
	ollamaChunk["prompt_eval_duration"] = d.PromptEval
	ollamaChunk["eval_duration"] = d.Eval
	if d.Eval > 0 && completionTokens > 0 {
		ollamaChunk["tokens_per_second"] = float64(completionTokens) / (float64(d.Eval) / 1e9)
	}

	// Ollama schema compliance (Round 53.1): оба endpoint'а должны иметь
	// канонические поля в done-чанке.
	//   - /api/chat: message.{role, content} (Ollama NDJSON spec)
	//   - /api/generate: response (string, даже если пустая)
	// Без этого OpenWebUI показывает пустой response на 2-м запросе (regression
	// из TestTranslateSSEGenerateToOllama_DoneHasModel).
	switch ollamaPath {
	case "/api/chat":
		// H2 (2026-10-16): stats-only строка (done:false) не повторяет content —
		// ответ уже уехал предыдущим done:true чанком, дубль привёл бы к
		// «duplicate response» в OpenWebUI.
		if !emitDone {
			ollamaChunk["message"] = map[string]interface{}{
				"role":    "assistant",
				"content": "",
			}
			break
		}
		// R60.49 (2026-09-12): используем накопленный content из streaming
		// чанков вместо "" (пустого). До этого фикса OpenWebUI показывал
		// обрезанный/пустой content когда брал message.content из done-чанка
		// вместо accumulated content из streaming чанков.
		//
		// R60.54 (2026-09-13): deduplicateResponseContent — убираем дубли секций
		// (Qwen3-Instruct antipattern restart). Без этого OpenWebUI получал
		// ответ 2-3x длиннее нормы с greeting-текстом посреди кода.
		dedupedContent, removedBytes := deduplicateResponseContent(accumulatedContent)
		if removedBytes > 0 {
			// TBD: log dedup stats — помогает мониторить Qwen3 antipattern частоту
		}
		ollamaChunk["message"] = map[string]interface{}{
			"role":    "assistant",
			"content": dedupedContent,
		}
	case "/api/generate":
		// H2: та же логика, что и для /api/chat — stats-only строка без content.
		if !emitDone {
			ollamaChunk["response"] = ""
			break
		}
		// Same fix: accumulatedContent вместо "".
		// R60.54: dedup применяется так же.
		dedupedContent, _ := deduplicateResponseContent(accumulatedContent)
		ollamaChunk["response"] = dedupedContent
	}
	// totalTokens сейчас НЕ отдаём в Ollama-чанк (Ollama его не ожидает, total = prompt+eval).

	result, _ := json.Marshal(ollamaChunk)
	return append(result, '\n')
}

// intFromUsage safely extracts int from usage map (handles float64 vs int).
func intFromUsage(usage map[string]interface{}, key string) int {
	if v, ok := usage[key].(float64); ok {
		return int(v)
	}
	if v, ok := usage[key].(int); ok {
		return v
	}
	return 0
}

// translateSSEChatToOllama — переводит OpenAI streaming чанк в Ollama NDJSON.
//
// OpenAI streaming может присылать:
//  1. {"delta": {"role": "assistant"}}               — первый чанк, без контента
//  2. {"delta": {"content": "token"}}                — обычный токен
//  3. {"delta": {"content": "tok", "role": "..."}}   — токен с ролью
//  4. {"delta": {}, "finish_reason": "stop"}         — финальный
//  5. {"error": "...", "choices":[{"delta":{},"finish_reason":"error"}]} — ошибка от upstream
//  6. {"delta": {"reasoning_content": "..."}}       — reasoning (gemma-4/qwen3.6/deepseek-r1)
//  7. {"delta": {"reasoning_content": "...", "content": "..."}} — mixed reasoning+content
//
// seenReasoning — pointer на per-stream state (Round 31 #4). Translator обновляет
// его когда видит reasoning chunk, и тримит leading whitespace content'а
// если reasoning уже был в этом стриме (gemma-4 после SplitReasoningContent
// эмитит "\n" перед первым content токеном).
// nil = stateless mode (для тестов).
func translateSSEChatToOllama(chunk map[string]interface{}, modelName string, seenReasoning *bool) []byte {
	ollamaChunk := map[string]interface{}{
		"model":      modelName,
		"created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"done":       false,
	}
	var hasContent bool
	var hasReasoning bool
	var hasRoleOnly bool
	var hasToolCalls bool
	var roleStr string
	var contentStr string
	var reasoningStr string
	var toolCallsJSON json.RawMessage

	// Проброс ошибки от upstream.
	if errStr, ok := chunk["error"].(string); ok && errStr != "" {
		logger.Get().Errorw("translateSSEChatToOllama: upstream SSE chunk with error",
			"model", modelName, "error", errStr)
		// R295 (2026-10-29): ошибка больше не ПОДМЕНЯЕТ ход ответа «флагом
		// завершения» на месте. Живая жалоба Cline: cppworker присылает
		// error-чанк ПОСРЕДИ генерации (например n_ctx/context overflow), и
		// клиент, получив done:true, закрывал ход — дальше модель «генерировала
		// в пустоту». Теперь отдаём ДВА кадра: сначала error с done:false (клиент
		// видит причину и продолжает принимать), затем терминатор done:true с
		// done_reason:"error" — поток всё равно обязан закрыться ровно один раз,
		// иначе клиент зависнет.
		errChunk := map[string]interface{}{
			"model":      modelName,
			"created_at": time.Now().UTC().Format(time.RFC3339Nano),
			"done":       false,
			"error":      errStr,
			"message": map[string]interface{}{
				"role":    "assistant",
				"content": "",
			},
		}
		errLine, _ := json.Marshal(errChunk)
		terminal := map[string]interface{}{
			"model":       modelName,
			"created_at":  time.Now().UTC().Format(time.RFC3339Nano),
			"done":        true,
			"done_reason": "error",
			"error":       errStr,
			"message": map[string]interface{}{
				"role":    "assistant",
				"content": "",
			},
		}
		terminalLine, _ := json.Marshal(terminal)
		out := make([]byte, 0, len(errLine)+len(terminalLine)+2)
		out = append(out, errLine...)
		out = append(out, '\n')
		out = append(out, terminalLine...)
		out = append(out, '\n')
		return out
	}

	if choices, ok := chunk["choices"].([]interface{}); ok && len(choices) > 0 {
		choice := choices[0].(map[string]interface{})
		if delta, ok := choice["delta"].(map[string]interface{}); ok {
			if r, ok := delta["role"].(string); ok && r != "" {
				roleStr = r
			}
			if c, ok := delta["content"].(string); ok {
				contentStr = c
			}
			// Round 29 (2026-08-09): extract reasoning_content для reasoning-моделей
			// (gemma-4, qwen3.5/qwen3.6, deepseek-r1). cppworker эмитит отдельный
			// chunk с delta.reasoning_content — маппим в message.thinking (Ollama API).
			if rc, ok := delta["reasoning_content"].(string); ok && rc != "" {
				reasoningStr = rc
				// Round 31 #4 (2026-08-09): per-stream state — если в стриме уже был
				// reasoning, content получит defensive strip от leading whitespace.
				if seenReasoning != nil {
					*seenReasoning = true
				}
			}
			hasContent = contentStr != ""
			hasReasoning = reasoningStr != ""
			hasRoleOnly = !hasContent && !hasReasoning && roleStr != ""
			// Detect delta.tool_calls in SSE chunks from cppworker
			if tc, ok := delta["tool_calls"]; ok && tc != nil {
				hasToolCalls = true
				if tcRaw, err := json.Marshal(tc); err == nil {
					toolCallsJSON = tcRaw
				}
			}
		}
		// Round 51.3 (2026-08-20): любой непустой finish_reason означает конец стрима,
		// не только "stop" и "tool_calls". Cline (через ollama npm package / langchain)
		// валит с "Did not receive done or success response in stream" если в финальном
		// чанке done=false, что случалось для finish_reason="length" (max_tokens hit),
		// "content_filter" или "" (пустая строка).
		//
		// Round 53.1 (2026-08-24): уточнение R51.3 — НЕ помечать done:true на
		// "wrapper"-чанке (no content/tool_calls + finish_reason), потому что
		// cppworker шлёт ЭТОТ чанк ПЕРЕД usage-чанком. Если пометить оба как done:true,
		// клиент (Cline / ollama npm) получает "phantom done" (без total_duration,
		// без eval_count), затем usage-чанк (тоже done:true, со статами) →
		// парсер Ollama видит ДВА done:true подряд и ругается "Did not receive
		// done or success response in stream" (Cline) или показывает stats из
		// первого done-чанка (там их нет) и теряет реальные (OpenWebUI).
		//
		// ВАЖНО: cppworker шлёт wrapper как
		//   {"choices":[{"delta":{"content":null,"role":"assistant"},"finish_reason":"stop"}]}
		// — content=null, role="assistant" (т.е. hasRoleOnly=true). Мой R53.1
		// первоначальный фикс проверял isEmptyDelta через !hasRoleOnly, что
		// ошибочно НЕ подавляло wrapper. Правильный критерий wrapper'а —
		// "нет полезной нагрузки" = !hasContent && !hasToolCalls. role/reasoning
		// в delta — это служебные поля, не контент.
		//
		// Корректная семантика Ollama: ровно ОДИН done:true чанк на стрим, с
		// полным набором статов. Этот done:true эмитится:
		//   1. translateUsageChunkToOllama — когда cppworker шлёт usage-чанк
		//      ПОСЛЕ finish_reason-чанка (нормальный случай)
		//   2. writeStreamingSSEDone — fallback на [DONE] SSE маркере, если
		//      cppworker не прислал usage-чанк
		//
		// Для редкого случая когда finish_reason="length"/"content_filter"
		// приходит В ТОМ ЖЕ чанке что и последний content (некоторые upstreams
		// комбинируют) — ставим done:true здесь как safety net, чтобы клиент
		// не завис без done.
		if finishReason, ok := choice["finish_reason"].(string); ok && finishReason != "" {
			// wrapper chunk (cppworker pattern) = empty content, no tool_calls,
			// no reasoning, just role+finish_reason or just finish_reason.
			// Этот чанк ПРЕДШЕСТВУЕТ usage-чанку — не помечаем done:true, чтобы
			// не было double-done.
			//
			// R295 (2026-10-29): и НЕ-wrapper чанки здесь done:true больше НЕ
			// получают. Живая жалоба Cline «получаю флаг о завершении»: чанк с
			// content+finish_reason НЕ последний — после него приходит usage-чанк
			// со статистикой, и клиент, увидев done:true, переставал принимать
			// кадры (а если вызов инструмента шёл следом — «инструмент не
			// применился»). Семантика Ollama: done:true РОВНО один и он
			// ПОСЛЕДНИЙ; терминатор пишут transport-guard'ы, которые видят конец
			// потока (translateUsageChunkToOllama / writeStreamingSSEDone).
			// Содержимое этого чанка отдаётся как обычный чанк с done:false.
			_ = finishReason
		}
	}

	// Reasoning-only chunk (cppworker separates reasoning from content for gemma-4 et al).
	// Emit NDJSON with message.thinking only — content stays empty.
	// Round 29 (2026-08-09): if reasoning comes WITH tool_calls, merge into single chunk.
	if hasReasoning && !hasContent {
		// ОТКРЫТЫЙ ПУНКТ C4 (аудит клиентского API): здесь форма всегда
		// chat-ная (`message.thinking`). У /api/generate рассуждения обязаны быть
		// полем ВЕРХНЕГО уровня, но эта функция (`translateSSEChatToOllama`) не
		// знает пути и вообще не вызывается для generate: ветка /api/generate идёт
		// через translateOpenAICompletionToOllama, которая `delta.reasoning_content`
		// НЕ разбирает вовсе. Правка требует добавить поддержку reasoning в
		// generate-путь (а не поменять место в этой функции) — см. характеризующий
		// тест TestR118_19_C4_…_KnownLimitation.
		msg := map[string]interface{}{
			"role":     roleStr,
			"content":  "",
			"thinking": reasoningStr,
		}
		if msg["role"] == "" {
			msg["role"] = "assistant"
		}
		if hasToolCalls && len(toolCallsJSON) > 0 {
			var toolCallsArr []interface{}
			if err := json.Unmarshal(toolCallsJSON, &toolCallsArr); err == nil {
				msg["tool_calls"] = toOllamaToolCallsObject(toolCallsArr)
			}
		}
		ollamaChunk["message"] = msg
		result, _ := json.Marshal(ollamaChunk)
		return append(result, '\n')
	}

	// Content-чанк
	if hasContent {
		// R48 (2026-08-19): Round 31 #4 (2026-08-09) defensive strip когда reasoning
		// был в этом стриме. gemma-4 после SplitReasoningContent эмитит "\n"
		// ПЕРЕД первым content токеном (как separator после </think>). Если
		// reasoning уже был — strip'аем только ОДИН leading "\n" (не любой
		// whitespace — это бы сожрало leading space в " is the answer.").
		//
		// Прежний код вызывал stripReasoningTags (которая убирает ТЕГИ типа
		// <think>, <|channel|>thought, и т.д.) — неправильная функция для
		// этой задачи. 4 теста в
		// llamacpp_translate_resp_strip_streaming_test.go были FAIL начиная
		// с момента написания Round 31 #4. R48 фиксит.
		if seenReasoning != nil && *seenReasoning && strings.HasPrefix(contentStr, "\n") {
			contentStr = contentStr[1:]
		}
		// R65d (2026-09-20): вырезаем ТОЛЬКО служебные токены, сохраняя
		// окружающий текст. Раньше при любом вхождении токена content
		// обнулялся целиком (shouldFilterLlamaCppContent → msg["content"] = ""),
		// поэтому ответы, где такой токен упомянут как текст (документация по
		// chat-шаблонам, код парсеров, разбор спец-токенов), теряли слова и
		// целые предложения у пользователя.
		// R231: маркеры размышлений в видимом content — на границе балансера
		// тоже не пропускаем (см. stripReasoningMarkersFromVisible).
		if strippedMarkers, markersRemoved := stripReasoningMarkersFromVisible(contentStr); markersRemoved > 0 {
			logger.Get().Debugw("translateSSEChatToOllama: stripped reasoning markers from content",
				"model", modelName, "markers_removed", markersRemoved)
			contentStr = strippedMarkers
		}
		if stripped, removed := stripLlamaCppServiceTokens(contentStr); removed > 0 {
			logger.Get().Debugw("translateSSEChatToOllama: stripped service tokens from content",
				"model", modelName, "tokens_removed", removed,
				"original_len", len(contentStr), "cleaned_len", len(stripped))
			contentStr = strings.TrimSpace(stripped)
			if contentStr == "" {
				// Остались только служебные токены — показывать нечего, но чанк
				// отдаём (клиенты ожидают валидную форму ответа с done:false).
				msg := map[string]interface{}{"content": ""}
				if roleStr != "" {
					msg["role"] = roleStr
				} else {
					msg["role"] = "assistant"
				}
				ollamaChunk["message"] = msg
				result, _ := json.Marshal(ollamaChunk)
				return append(result, '\n')
			}
			hasContent = true
		}

		// Детектируем JSON tool calls в content (для моделей без поддержки tool calling)
		if detectedTC, remainingTC, found := detectAndExtractToolCallsFromContent(contentStr); found && len(detectedTC) > 0 {
			logger.Get().Infow("translateSSEChatToOllama: detected tool_calls in content, extracting",
				"model", modelName, "tool_calls_count", len(detectedTC),
				"original_content_len", len(contentStr),
				"remaining_content_len", len(remainingTC))

			// Clean remaining: remove service tokens, duplicate tool calls, role markers
			cleanRemaining := stripServiceTokens(remainingTC)
			cleanRemaining = cleanContentAfterToolCallExtraction(cleanRemaining)
			msg := map[string]interface{}{"content": cleanRemaining}
			if roleStr != "" {
				msg["role"] = roleStr
			} else {
				msg["role"] = "assistant"
			}
			msg["tool_calls"] = toOllamaToolCallsObject(detectedTC)
			ollamaChunk["message"] = msg
			result, _ := json.Marshal(ollamaChunk)
			return append(result, '\n')
		}

		msg := map[string]interface{}{"content": contentStr}
		if roleStr != "" {
			msg["role"] = roleStr
		} else {
			msg["role"] = "assistant"
		}
		// Round 29 (2026-08-09): preserve reasoning_content when emitted in same chunk
		// as content (some cppworker emit formats include both).
		if hasReasoning {
			msg["thinking"] = reasoningStr
		}
		ollamaChunk["message"] = msg
		result, _ := json.Marshal(ollamaChunk)
		return append(result, '\n')
	}

	// Role-only чанк с tool_calls (первый от OpenAI при finish_reason="tool_calls").
	// CppWorker при стриминге с tools отправляет SSE chunk с delta.role + delta.tool_calls
	// (но без content). Этот чанк надо сконвертировать в NDJSON с message.tool_calls.
	if hasRoleOnly && hasToolCalls && len(toolCallsJSON) > 0 {
		msgMap := map[string]interface{}{
			"role":    roleStr,
			"content": "",
		}
		// Парсим toolCallsJSON обратно в []interface{} для корректной сериализации
		var toolCallsArr []interface{}
		if err := json.Unmarshal(toolCallsJSON, &toolCallsArr); err == nil {
			msgMap["tool_calls"] = toOllamaToolCallsObject(toolCallsArr)
		}
		ollamaChunk["message"] = msgMap
		result, _ := json.Marshal(ollamaChunk)
		return append(result, '\n')
	}

	// Tool-call content чанк (с content + tool_calls одновременно, если delta содержит оба).
	// В cppworker такого не бывает (tools стриминг всегда буферизированный), но
	// на случай future-совместимости — конвертируем как content + tool_calls.
	if hasContent && hasToolCalls && len(toolCallsJSON) > 0 {
		msgMap := map[string]interface{}{
			"role":    roleStr,
			"content": contentStr,
		}
		var toolCallsArr []interface{}
		if err := json.Unmarshal(toolCallsJSON, &toolCallsArr); err == nil {
			msgMap["tool_calls"] = toOllamaToolCallsObject(toolCallsArr)
		}
		ollamaChunk["message"] = msgMap
		result, _ := json.Marshal(ollamaChunk)
		return append(result, '\n')
	}

	// Role-only чанк (первый от OpenAI)
	if hasRoleOnly {
		ollamaChunk["message"] = map[string]interface{}{
			"role":    roleStr,
			"content": "",
		}
		result, _ := json.Marshal(ollamaChunk)
		return append(result, '\n')
	}

	// Финальный чанк с finish_reason и без контента
	if ollamaChunk["done"] == true {
		ollamaChunk["done"] = true
		ollamaChunk["message"] = map[string]interface{}{
			"role":    "assistant",
			"content": "",
		}
		result, _ := json.Marshal(ollamaChunk)
		return append(result, '\n')
	}

	return nil
}

// translateSSEGenerateToOllama — переводит OpenAI /v1/completions streaming чанк
// в Ollama NDJSON для /api/generate.
//
// seenReasoning — pointer на per-stream state (Round 31 #4). nil = stateless.
func translateSSEGenerateToOllama(chunk map[string]interface{}, modelName string, seenReasoning *bool) []byte {
	ollamaChunk := map[string]interface{}{
		"model":      modelName,
		"created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"done":       false,
	}

	// Проброс ошибки от upstream.
	if errStr, ok := chunk["error"].(string); ok && errStr != "" {
		logger.Get().Errorw("translateSSEGenerateToOllama: upstream SSE chunk with error",
			"model", modelName, "error", errStr)
		ollamaChunk["done"] = true
		ollamaChunk["done_reason"] = "error"
		ollamaChunk["error"] = errStr
		ollamaChunk["response"] = ""
		result, _ := json.Marshal(ollamaChunk)
		return append(result, '\n')
	}

	hasContent := false
	// Round 29 (2026-08-09): reasoning_content в /v1/completions streaming.
	// cppworker может эмитить reasoning_content в choice (legacy) или top-level (новый формат).
	var reasoningStr string
	if choices, ok := chunk["choices"].([]interface{}); ok && len(choices) > 0 {
		choice := choices[0].(map[string]interface{})
		if text, ok := choice["text"].(string); ok && text != "" {
			ollamaChunk["response"] = text
			hasContent = true
		}
		if rc, ok := choice["reasoning_content"].(string); ok && rc != "" {
			reasoningStr = rc
		}
		// R118.23 (2026-10-15), аудит C4: cppworker вправе прислать рассуждение и в
		// chat-форме — `choices[0].delta.reasoning_content` (так он делает на
		// /api/chat SSE, handlers_openai.go:998). На generate-пути эту форму раньше
		// не разбирали, и рассуждение терялось целиком: клиент /api/generate
		// (OpenWebUI, Cline через ollama-провайдер) не видел thinking.
		if delta, ok := choice["delta"].(map[string]interface{}); ok {
			if rc, ok := delta["reasoning_content"].(string); ok && rc != "" {
				reasoningStr = rc
			}
		}
		// Round 51.3 (2026-08-20) + Round 53.1 (2026-08-24): см. translateSSEChatToOllama.
		// Аналогичная защита от double-done: пустой text + finish_reason — это wrapper-чанк
		// ПЕРЕД usage-чанком. Не помечаем done:true здесь, чтобы translateUsageChunkToOllama
		// (или writeStreamingSSEDone как fallback) эмитил единственный канонический done.
		// Исключение: если text непустой + finish_reason в одном чанке (safety net).
		if finishReason, ok := choice["finish_reason"].(string); ok && finishReason != "" {
			if hasContent {
				ollamaChunk["done"] = true
				ollamaChunk["done_reason"] = finishReason
			}
		}
	}
	// Round 53.1: R51.3 для /api/generate — аналогичная логика: только
	// non-wrapper (text непустой) chunk с finish_reason помечает done:true.
	// cppworker шлёт wrapper как {"text":"","finish_reason":"stop"}.
	// Также проверяем top-level reasoning_content (новый формат cppworker)
	if rc, ok := chunk["reasoning_content"].(string); ok && rc != "" {
		reasoningStr = rc
	}
	// Round 31 #4 (2026-08-09): per-stream state — reasoning seen?
	if reasoningStr != "" && seenReasoning != nil {
		*seenReasoning = true
	}
	// R48 (2026-08-19): Round 31 #4 (2026-08-09) defensive strip когда
	// reasoning был в этом стриме. Same fix as translateSSEChatToOllama —
	// strip'аем только ОДИН leading "\n" (cppworker эмитит separator
	// после </think>), а не все whitespace. Иначе сожрёт leading
	// space в " is the answer.".
	if hasContent && seenReasoning != nil && *seenReasoning {
		if s, ok := ollamaChunk["response"].(string); ok && strings.HasPrefix(s, "\n") {
			ollamaChunk["response"] = s[1:]
		}
	}

	if reasoningStr != "" {
		ollamaChunk["thinking"] = reasoningStr
	}
	if !hasContent {
		if ollamaChunk["done"] == true {
			ollamaChunk["response"] = ""
			result, _ := json.Marshal(ollamaChunk)
			return append(result, '\n')
		}
		// Если есть reasoning без content — всё равно эмитим (иначе thinking потеряется)
		if reasoningStr != "" {
			ollamaChunk["response"] = ""
			result, _ := json.Marshal(ollamaChunk)
			return append(result, '\n')
		}
		return nil
	}
	result, _ := json.Marshal(ollamaChunk)
	return append(result, '\n')
}
