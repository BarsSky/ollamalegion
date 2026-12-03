// history_hygiene_r830.go — R830 (2026-12-03): обрезка хвостов-обрывков
// разметки в истории ассистента перед рендером промпта.
//
// ЖИВОЙ ДЕФЕКТ (Cline → Qwen3.8-9B, стенд 2026-12-03; дамп `request-last.json`
// и `prompt-last.txt`). Пока разметка вызова протекала в `message.content`
// (R827 закрыл ЭМИТТЕР, но не уже сохранённую историю), клиент навсегда запомнил
// такие ответы ассистента — и каждый следующий промпт переигрывал их модели:
//
//	msg 6:  "ion>"                                  (хвост "</function>")
//	msg 8:  "Отлично, структура создана…\n\n.io\n  \n# Кэширование…\n\n</parameter>\n</function>"
//	msg 14: "Теперь создаю requirements.txt…\n\n.1.0\nwerkzeug>=3.0.0\n</parameter>\n<parameter=path>…"
//
// Модель видит собственные ответы с телом файла и закрывающими тегами внутри
// content и воспроизводит этот жанр: следующий ход пишет заголовок файла в
// ответ, а вызова инструмента не делает — для Cline это «задача завершена»
// («Response without tool calls will considered as completed with final
// answer»), хотя ни один файл не создан. Наблюдалось дважды подряд (msg 16 и
// msg 20) при temperature=0.
//
// ПОЧЕМУ ЧИСТИМ ИСТОРИЮ, А НЕ ТОЛЬКО ЭМИТТЕР. История принадлежит клиенту, но
// в промпт её подаём мы: у нас нет способа попросить Cline её починить, а
// «продолжи» без чистки воспроизводит тот же паттерн. Чистка детерминированная,
// без модели, и трогает ТОЛЬКО сообщения ассистента с tool_calls — то есть
// ровно те, где content не являлся ответом (ответом был вызов).
//
// ЧЕГО НЕ ДЕЛАЕМ. Не трогаем сообщения без tool_calls (там content и есть ответ:
// ответ с примером разметки — законный), не трогаем system/user/tool, не
// переписываем середину текста: режем только ХВОСТ, который дублирует конец
// аргументов этого же вызова либо начинается закрывающим тегом в последней
// части сообщения.
//
// РУБИЛЬНИК: CPPWORKER_HISTORY_HYGIENE=off (или 0/false/no) — чистка выключена.
package main

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"

	"ollama-loadbalancer/pkg/logger"
)

// historyHygieneMinTailR830 — минимальная длина совпадения с концом аргумента,
// при которой считаем текст утечкой (когда других признаков нет).
const historyHygieneMinTailR830 = 24

// historyHygieneShortTailR830 — порог, когда утечка уже доказана тегом разметки:
// там и 15 символов («werkzeug>=3.0.0») — это конец значения параметра.
const historyHygieneShortTailR830 = 10

// historyHygieneMaxSuffixR830 — длину общего суффикса выше этого не ищем:
// тело файла в content бывает и 4 КБ, но проверять столько на каждое сообщение
// незачем — совпадения в 400 символов уже однозначны.
const historyHygieneMaxSuffixR830 = 400

// historyHygieneMarkersR830 — теги, с которых начинается утёкшая разметка
// вызова. Режем от САМОГО РАННЕГО вхождения.
var historyHygieneMarkersR830 = []string{
	"</parameter>", "<parameter=", "</function>", "<function=", "</tool_call>", "<tool_call>",
}

// historyHygieneMarkerZoneR830 — доля сообщения (с конца), в которой маркер
// считается утечкой. Утечка всегда была ХВОСТОМ; сообщение, которое НАЧИНАЕТСЯ
// с примера разметки (документация, ответ про XML), не трогаем.
const historyHygieneMarkerZoneR830 = 0.4

var historyHygieneShortFragmentR830 = regexp.MustCompile(`^[^\s]{0,12}[<>=/]$`)

// historyHygieneEnabledR830 — включена ли чистка.
func historyHygieneEnabledR830() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_HISTORY_HYGIENE"))) {
	case "off", "0", "false", "no", "disabled":
		return false
	}
	return true
}

// historyHygieneR830 возвращает НОВЫЙ срез сообщений (входной не мутируется:
// вызывающий может собрать по нему второй промпт, см. handlers_chat.go:511).
func historyHygieneR830(msgs []chatMessage, modelName string) []chatMessage {
	if !historyHygieneEnabledR830() || len(msgs) == 0 {
		return msgs
	}
	var out []chatMessage
	changed := 0
	removedBytes := 0
	for i, m := range msgs {
		if !strings.EqualFold(m.Role, "assistant") || len(m.ToolCalls) == 0 || m.Content == "" {
			if out != nil {
				out = append(out, m)
			}
			continue
		}
		cleaned := cleanAssistantContentR830(m.Content, m.ToolCalls)
		if cleaned == m.Content {
			if out != nil {
				out = append(out, m)
			}
			continue
		}
		if out == nil {
			out = make([]chatMessage, 0, len(msgs))
			out = append(out, msgs[:i]...)
		}
		cp := m
		cp.Content = cleaned
		out = append(out, cp)
		changed++
		removedBytes += len(m.Content) - len(cleaned)
	}
	if changed == 0 {
		return msgs
	}
	logger.Get().Infow("R830: хвосты разметки вызова убраны из истории ассистента",
		"model", modelName, "messages_changed", changed, "bytes_removed", removedBytes)
	return out
}

// cleanAssistantContentR830 — content сообщения ассистента с tool_calls без
// утёкших хвостов. Пустая строка означает «у content не было смысла» (msg 6).
//
// ДВА РЕЖИМА (живой дамп дал оба):
//  1. Content целиком содержит ПОЛНЫЙ дамп вызова (`<tool_call>…</tool_call>`) —
//     это наша же текстовая форма (R475), она обязана остаться дословно. Тогда
//     чистим только прозу ДО него (msg 10/12: тело файла утекло в content перед
//     вызовом; резка по тегу разрезала бы сам дамп и испортила вызов).
//  2. Полного дампа нет — режем утёкший хвост (msg 6/8/14).
func cleanAssistantContentR830(content string, calls []ollamaToolCall) string {
	if prose, dump, ok := splitCompleteCallDumpR830(content); ok {
		cleaned := cleanProseR830(prose, calls)
		if cleaned == "" {
			return strings.TrimSpace(dump)
		}
		return cleaned + "\n\n" + dump
	}
	return cleanLeakedTailR830(content, calls)
}

// splitCompleteCallDumpR830 — отделить прозу от полного дампа вызова.
// dump начинается с "<tool_call>" и включает всё до конца content.
func splitCompleteCallDumpR830(content string) (prose, dump string, ok bool) {
	start := strings.Index(content, "<tool_call>")
	if start < 0 {
		return "", "", false
	}
	if strings.Index(content[start:], "</tool_call>") < 0 {
		return "", "", false
	}
	return content[:start], content[start:], true
}

// cleanProseR830 — проза перед дампом вызова: убрать утёкшее тело файла.
//
// ЖИВОЙ КЕЙС (msg 10/12): «Теперь создаю Docker Compose файл…:\n\ncal\n
// hostname: ${REGISTRY_HOST:-…}\n    ports:\n …» — тело утекло в content и
// кое-где склеено из середины строк. Ловим по СТРОКАМ: первая строка длиной
// >= 12, которая целиком входит в аргументы этого же вызова, — начало утечки.
func cleanProseR830(prose string, calls []ollamaToolCall) string {
	values := toolArgumentStringsR830(calls)
	if len(values) == 0 {
		return strings.TrimSpace(dropTrailingFragmentLinesR830(strings.TrimRight(prose, " \t\r\n"), calls))
	}
	if idx, ok := argumentLineOverlapCutR830(prose, values); ok {
		prose = prose[:idx]
	}
	prose = strings.TrimRight(prose, " \t\r\n")
	prose = dropTrailingFragmentLinesR830(prose, calls)
	prose = strings.TrimSpace(prose)
	if isMarkupFragmentR830(prose) {
		return ""
	}
	return prose
}

// argumentLineOverlapCutR830 — начало утечки тела файла в прозе.
//
// ЖИВОЙ КЕЙС (msg 10/12 дампа): content = «Теперь создаю Docker Compose
// файл…:\n\ncal\n    hostname: …\n    ports:\n…» — тело файла попало в ответ
// целиком (кое-где обрывками строк). Ловим по СТРОКАМ: первая строка длиной
// >= 12 символов, которая целиком входит в аргументы этого же вызова, — начало
// утечки. Индекс 0 намеренно не считаем: проза тоже может совпасть со строкой
// файла, а резать сообщение целиком (и терять весь ход) — хуже, чем оставить.
func argumentLineOverlapCutR830(text string, values []string) (int, bool) {
	if strings.TrimSpace(text) == "" || len(values) == 0 {
		return -1, false
	}
	pos := 0
	for _, line := range strings.Split(text, "\n") {
		t := strings.TrimSpace(line)
		if len(t) >= 12 && pos > 0 && argumentContainsR830(values, t) {
			return pos, true
		}
		pos += len(line) + 1
	}
	return -1, false
}

// argumentContainsR830 — строка целиком входит в один из аргументов.
func argumentContainsR830(values []string, line string) bool {
	for _, v := range values {
		if strings.Contains(v, line) {
			return true
		}
	}
	return false
}

// cleanLeakedTailR830 — прежний режим: резка утёкшего хвоста разметки и значений.
func cleanLeakedTailR830(content string, calls []ollamaToolCall) string {
	body := content
	cut := false

	// 0. Утёкшее тело файла в прозе (msg 10/12: content = проза + тело файла).
	//    Режем по первой строке, которая целиком входит в аргументы вызова —
	//    это и есть начало утечки. Ставим ПЕРВЫМ: маркеры лежат уже ПОСЛЕ тела,
	//    и резка по ним оставила бы тело в content.
	if values := toolArgumentStringsR830(calls); len(values) > 0 {
		if idx, ok := argumentLineOverlapCutR830(body, values); ok {
			body = body[:idx]
			cut = true
		}
	}

	// 1. Теги разметки вызова. ЗАКРЫВАЮЩИЙ тег легитимен в ответе не бывает —
	//    режем от него в любом месте; ОТКРЫВАЮЩИЙ ищем только в хвостовой зоне,
	//    чтобы не сломать сообщение, которое начинается с примера разметки.
	if idx := firstMarkupMarkerR830(body); idx >= 0 {
		body = body[:idx]
		cut = true
	}

	// 2. Хвост, дублирующий КОНЕЦ аргументов этого же вызова (живой кейс msg 8:
	//    тело YAML; msg 14: две строки requirements). Порог снижен, если маркер
	//    уже найден: там утечка доказана тегом, и суффикс в 15 символов — тоже
	//    утечка («werkzeug>=3.0.0»). Хвостовые пробелы снимаем ДО сравнения:
	//    иначе "\n\n" перед "</parameter>" обнуляет общий суффикс.
	body = strings.TrimRight(body, " \t\r\n")
	minLen := historyHygieneMinTailR830
	if cut {
		minLen = historyHygieneShortTailR830
	}
	if idx, ok := argumentSuffixCutR830(body, calls, minLen); ok {
		body = body[:idx]
		cut = true
	}

	body = strings.TrimRight(body, " \t\r\n")
	// 3. Неполные строки перед местом разреза — обрывки значений параметров
	//    (".io" от "mirror.gcr.io", ".1.0" от "-dotenv>=1.0.0"): убираем, пока
	//    строка не станет прозой.
	if cut {
		body = dropTrailingFragmentLinesR830(body, calls)
	}
	body = strings.TrimSpace(body)

	// 4. Content целиком состоял из обрывка разметки (msg 6: "ion>").
	if isMarkupFragmentR830(body) {
		body = ""
	}
	return body
}

// firstMarkupMarkerR830 — позиция самого раннего маркера разметки, от которого
// надо резать (-1, если резать нечего).
func firstMarkupMarkerR830(s string) int {
	if len(s) == 0 {
		return -1
	}
	zoneStart := int(float64(len(s)) * (1 - historyHygieneMarkerZoneR830))
	if zoneStart < 0 {
		zoneStart = 0
	}
	best := -1
	for _, marker := range historyHygieneMarkersR830 {
		idx := strings.Index(s, marker)
		if idx < 0 {
			continue
		}
		// Закрывающие теги — утечка в любом месте; открывающие — только в хвосте.
		if idx < zoneStart && !isClosingMarkerR830(marker) {
			continue
		}
		if best < 0 || idx < best {
			best = idx
		}
	}
	return best
}

func isClosingMarkerR830(marker string) bool {
	switch marker {
	case "</parameter>", "</function>", "</tool_call>":
		return true
	}
	return false
}

// argumentSuffixCutR830 — начало в body общего суффикса с одним из аргументов
// вызова. Возвращает (позиция, true), если найдено совпадение длиной >= minLen.
func argumentSuffixCutR830(body string, calls []ollamaToolCall, minLen int) (int, bool) {
	if strings.TrimSpace(body) == "" || minLen <= 0 {
		return -1, false
	}
	values := toolArgumentStringsR830(calls)
	bestLen := 0
	bestIdx := -1
	for _, v := range values {
		limit := len(v)
		if len(body) < limit {
			limit = len(body)
		}
		if limit > historyHygieneMaxSuffixR830 {
			limit = historyHygieneMaxSuffixR830
		}
		n := 0
		for n < limit && v[len(v)-1-n] == body[len(body)-1-n] {
			n++
		}
		if n >= minLen && n > bestLen {
			bestLen = n
			bestIdx = len(body) - n
		}
	}
	return bestIdx, bestIdx >= 0
}

// dropTrailingFragmentLinesR830 — убрать до двух последних строк, если это
// обрывки значений параметров: без пробелов и либо входят в аргументы вызова,
// либо состоят из символьного «мусора» разметки. Останавливаемся на первой
// строке, похожей на прозу.
func dropTrailingFragmentLinesR830(body string, calls []ollamaToolCall) string {
	values := toolArgumentStringsR830(calls)
	// До шести строк: у живого msg 10 тело занимало 3 строки подряд, а
	// ограничение в две оставляло «services:» как прозу.
	for i := 0; i < 6; i++ {
		body = strings.TrimRight(body, " \t\r\n")
		if body == "" {
			return body
		}
		lineStart := strings.LastIndex(body, "\n") + 1
		line := strings.TrimSpace(body[lineStart:])
		if line == "" || len(line) > 60 {
			return body
		}
		inArgs := false
		for _, v := range values {
			if strings.Contains(v, line) {
				inArgs = true
				break
			}
		}
		// Строка из аргументов этого же вызова — обрывок значения (место разреза
		// может приходиться на её середину). Не из аргументов — пропускаем,
		// только если это явный короткий мусор без пробелов.
		if !inArgs {
			if strings.ContainsAny(line, " \t") {
				return body
			}
			if len(line) > 40 || !strings.ContainsAny(line, ".-=>/<=_:") && len(line) > 8 {
				return body
			}
		}
		body = body[:lineStart]
	}
	return strings.TrimRight(body, " \t\r\n")
}

// isMarkupFragmentR830 — текст без пробелов, короткий и заканчивающийся
// символом разметки (">", "</", "="): "ion>", "</function>", "<parameter=".
func isMarkupFragmentR830(s string) bool {
	if len(s) == 0 || len(s) > 16 {
		return false
	}
	return historyHygieneShortFragmentR830.MatchString(s)
}

// toolArgumentStringsR830 — все строковые значения аргументов вызовов
// (arguments приходит и объектом, и JSON-строкой — разбираем рекурсивно).
func toolArgumentStringsR830(calls []ollamaToolCall) []string {
	var out []string
	var walk func(v interface{}, depth int)
	walk = func(v interface{}, depth int) {
		if depth > 6 || len(out) > 64 {
			return
		}
		switch t := v.(type) {
		case string:
			if len(t) >= historyHygieneMinTailR830 {
				out = append(out, t)
			}
		case map[string]interface{}:
			for _, item := range t {
				walk(item, depth+1)
			}
		case []interface{}:
			for _, item := range t {
				walk(item, depth+1)
			}
		}
	}
	for _, call := range calls {
		raw := []byte(call.Function.Arguments)
		if len(raw) == 0 {
			continue
		}
		var parsed interface{}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			continue
		}
		// OpenAI-форма: arguments — строка с JSON внутри.
		if s, ok := parsed.(string); ok {
			var inner interface{}
			if json.Unmarshal([]byte(s), &inner) == nil {
				walk(inner, 0)
				continue
			}
		}
		walk(parsed, 0)
	}
	return out
}
