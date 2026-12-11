// chat_parse_r867_test.go - R867 (2026-12-09): тесты структурного разбора
// ответа на tools-пути.
//
// ЧТО ПРОВЕРЯЕТСЯ. Правила воркера вокруг llama.cpp-парсера:
//   - content уходит дельтами СРАЗУ и целиком (архив A10: 8 ходов из 33 отдали
//     2 байта при 1.1-1.6 КБ накопленного текста, final_content_len=0);
//   - reasoning не попадает в content и уходит в thinking только по просьбе
//     клиента (политика R470);
//   - tool_calls берутся из структуры парсера, а не из текста;
//   - сбой парсера не дублирует уже отданный текст: фолбэк на текстовый разбор
//     только пока клиенту ничего не ушло;
//   - финальный кадр не повторяет отданный content.
//
// Сессия подменяется scripted-реализацией chatParseSessionR867: правила отдачи
// не зависят от загруженной модели, поэтому проверяются в обычном `go test`.
// Живой парсер (реальная модель + шаблон) проверяется тестом с build-тегом
// llama_live (см. chat_parse_live_r867_test.go), он требует CPPWORKER_TEST_MODEL.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"ollama-loadbalancer/c/bridge"
)

// fakeParseSessionR867 - сессия, которая отдаёт заранее заданные чанки по одному
// на каждый Feed. Последний вызов (isFinal=true) тоже берёт чанк из очереди.
type fakeParseSessionR867 struct {
	chunks  []bridge.ChatParseChunk
	feedIn  []string
	failAt  int
	calls   int
	finaled bool
	closed  bool
}

var errFakeParseR867 = errors.New("fake parse failure")

func (f *fakeParseSessionR867) Feed(chunk string, isFinal bool) (bridge.ChatParseChunk, error) {
	idx := f.calls
	f.calls++
	f.feedIn = append(f.feedIn, chunk)
	if f.failsAtR867(idx) {
		return bridge.ChatParseChunk{}, errFakeParseR867
	}
	if isFinal {
		f.finaled = true
	}
	if idx < len(f.chunks) {
		return f.chunks[idx], nil
	}
	return bridge.ChatParseChunk{}, nil
}

func (f *fakeParseSessionR867) failsAtR867(idx int) bool { return f.failAt >= 0 && idx == f.failAt }

func (f *fakeParseSessionR867) Close() { f.closed = true }

// parseHarnessR867 - состояние хода, на которое смотрят проверки.
type parseHarnessR867 struct {
	firstContentAt time.Time
	holdReleasedAt time.Time
	holdSince      time.Time
	streamErr      error
	run            *toolsStreamRun
	thinkingParser *ReasoningStreamState
	holdReason     string
	thinking       strings.Builder
	content        strings.Builder
	streamed       int
	firstTokenAt   int64
	emittedLen     int
	holdReleasedMs int64
	holdRelBytes   int
	anyStreamed    bool
	holdKept       bool
	reasoningHold  bool
	toolsHold      bool
	thinkingSeen   bool
	contentSeen    bool
}

func newParseHarnessR867(t *testing.T, echo bool) *parseHarnessR867 {
	t.Helper()
	h := &parseHarnessR867{thinkingParser: NewReasoningStreamState()}
	req := httptest.NewRequest("POST", "/api/chat", nil)
	h.run = &toolsStreamRun{
		ctx:                context.Background(),
		sw:                 newSafeStreamWriter(httptest.NewRecorder(), req, "/api/chat", "test-model"),
		r:                  req,
		modelName:          "test-model",
		prompt:             "PROMPT",
		createdAt:          "2026-12-09T00:00:00Z",
		outputBuf:          &strings.Builder{},
		streamedBytes:      &h.streamed,
		firstTokenAt:       &h.firstTokenAt,
		emittedLen:         &h.emittedLen,
		anyStreamed:        &h.anyStreamed,
		contentStreamed:    &h.contentSeen,
		thinkingStreamed:   &h.thinkingSeen,
		reasoningHold:      &h.reasoningHold,
		toolsHold:          &h.toolsHold,
		holdKeptReasoning:  &h.holdKept,
		holdSince:          &h.holdSince,
		holdReleasedAt:     &h.holdReleasedAt,
		holdReleasedMs:     &h.holdReleasedMs,
		holdReleasedBytes:  &h.holdRelBytes,
		holdReleaseReason:  &h.holdReason,
		firstContentAt:     &h.firstContentAt,
		thinkingParserCell: &h.thinkingParser,
		streamErr:          &h.streamErr,
		streamContent:      true,
		reasoningEcho:      echo,
	}
	h.run.emitContentDelta = func(delta string) {
		h.content.WriteString(delta)
		h.streamed += len(delta)
		h.anyStreamed = true
		h.contentSeen = true
		if h.firstContentAt.IsZero() {
			h.firstContentAt = time.Now()
		}
	}
	h.run.emitThinkingDelta = func(delta string) {
		// Политика R470 зашита в боевой emitThinkingDelta: без явной просьбы
		// клиента размышления не уходят. Здесь тот же контракт.
		if !echo {
			return
		}
		h.thinking.WriteString(delta)
		h.thinkingSeen = true
		h.anyStreamed = true
	}
	return h
}

func (h *parseHarnessR867) activate(sess chatParseSessionR867) {
	h.run.parseSess = sess
	h.run.parseActive = true
}

// driveParseR867 прогоняет токены через onStreamToken, как это делает генерация.
func (h *parseHarnessR867) driveParseR867(t *testing.T, tokens ...string) {
	t.Helper()
	for _, tok := range tokens {
		if !h.run.onStreamToken(tok) {
			t.Fatalf("onStreamToken(%q) = false, ход прерван", tok)
		}
	}
}

// --- content и reasoning ----------------------------------------------------

func TestR867ContentStreamsImmediately(t *testing.T) {
	// Проза длиннее окна удержания маркера: часть обязана уйти ДО финала хода.
	content := strings.Repeat("abcdefghij", 6) // 60 байт
	h := newParseHarnessR867(t, false)
	sess := &fakeParseSessionR867{failAt: -1, chunks: []bridge.ChatParseChunk{
		{Content: content[:30], ContentDelta: content[:30]},
		{Content: content, ContentDelta: content[30:]},
		{Content: content, ReasoningContent: "план", Done: true},
	}}
	h.activate(sess)

	// До первого токена клиенту не ушло ничего.
	if h.streamed != 0 {
		t.Fatalf("streamed=%d до генерации, ожидалось 0", h.streamed)
	}
	h.driveParseR867(t, content[:30], content[30:])

	// Дельта дошла до клиента ДО финализации хода: именно этого не хватало в
	// архиве A10 (first_content_ms=144246 при живом тексте в буфере).
	if h.streamed == 0 {
		t.Fatal("content не начал отдаваться до финала хода")
	}
	if !strings.HasPrefix(content, h.content.String()) {
		t.Fatalf("отданный content=%q не является префиксом ответа", h.content.String())
	}
	if _, ok := h.run.finishParseR867(); !ok {
		t.Fatalf("finishParseR867=false, ошибка: %s", h.run.parseErr)
	}
	if got := h.content.String(); got != content {
		t.Fatalf("после финала content=%q, ожидалось %q", got, content)
	}
	if h.streamed != len(content) {
		t.Fatalf("streamed_bytes=%d, ожидалось %d", h.streamed, len(content))
	}
	// Без think:true размышления не уходят даже в финале.
	if h.thinking.Len() != 0 {
		t.Fatalf("thinking без запроса клиента = %q, ожидалось пусто", h.thinking.String())
	}
}

func TestR867ReasoningEchoOptIn(t *testing.T) {
	h := newParseHarnessR867(t, true)
	sess := &fakeParseSessionR867{failAt: -1, chunks: []bridge.ChatParseChunk{
		{ReasoningContent: "думаю", ReasoningDelta: "думаю"},
		{Content: "ответ", ContentDelta: "ответ", ReasoningContent: "думаю", Done: true},
		{Content: "ответ", ContentDelta: "", ReasoningContent: "думаю", Done: true},
	}}
	h.activate(sess)
	h.driveParseR867(t, "думаю", "ответ")
	if _, ok := h.run.finishParseR867(); !ok {
		t.Fatalf("finishParseR867=false, ошибка: %s", h.run.parseErr)
	}

	if got := h.thinking.String(); got != "думаю" {
		t.Fatalf("thinking при think:true = %q, ожидалось %q", got, "думаю")
	}
	if got := h.content.String(); got != "ответ" {
		t.Fatalf("content = %q, ожидалось %q (размышления не должны попасть в ответ)", got, "ответ")
	}
}

func TestR867StopTurnDeliversWholeContent(t *testing.T) {
	// Пропорции хода остановки из архива A10 (10:04:18): raw_len=11980,
	// reasoning_chars_raw=3379, visible ~8568, final_content_len=0.
	reasoning := strings.Repeat("шаг рассуждения: проверяю файл и вывод команды.\n", 80)
	content := strings.Repeat("Готово: файл app.js обновлён, проверка прошла.\n", 180)
	h := newParseHarnessR867(t, true)
	// Токены нарезаны крупно, чтобы не гонять тысячи итераций: для правил
	// отдачи размер куска не важен.
	var chunks []bridge.ChatParseChunk
	chunks = append(chunks, bridge.ChatParseChunk{ReasoningContent: reasoning, ReasoningDelta: reasoning})
	chunks = append(chunks, bridge.ChatParseChunk{ReasoningContent: reasoning, Content: content, ContentDelta: content, Done: true})
	h.activate(&fakeParseSessionR867{failAt: -1, chunks: chunks})

	h.driveParseR867(t, reasoning, content)
	finalChunk, ok := h.run.finishParseR867()
	if !ok {
		t.Fatalf("finishParseR867=false, ошибка: %s", h.run.parseErr)
	}
	_ = finalChunk

	// Каждый видимый байт ушёл дельтой - удержания на структурном пути нет.
	if h.streamed != len(content) {
		t.Fatalf("streamed_content_bytes=%d, ожидалось %d (весь видимый текст)", h.streamed, len(content))
	}
	if h.run.contentSealed {
		t.Fatal("content_sealed=true на структурном пути: запечатывания здесь быть не может")
	}
	// Финальный кадр не повторяет уже отданный текст.
	if got := finalContentR867(content, true, true, h.streamed, 0); got != "" {
		t.Fatalf("content финального кадра = %q, ожидалось пусто", got)
	}
}

// --- tool_calls ------------------------------------------------------------

func TestR867ToolCallsFromStructure(t *testing.T) {
	args := `{"path":"d:\\work\\app.js","old_text":"a","new_text":"b"}`
	h := newParseHarnessR867(t, false)
	sess := &fakeParseSessionR867{failAt: -1, chunks: []bridge.ChatParseChunk{
		{Content: "Обновляю файл. ", ContentDelta: "Обновляю файл. "},
		{Content: "Обновляю файл. ", Done: true, ToolCalls: []bridge.ChatParseToolCall{{ID: "call_1", Name: "editor", Arguments: args}}},
		{Content: "Обновляю файл. ", Done: true, ToolCalls: []bridge.ChatParseToolCall{{ID: "call_1", Name: "editor", Arguments: args}}},
	}}
	h.activate(sess)
	h.driveParseR867(t, "Обновляю файл. ", "<tool_call>…")
	h.run.parseActive = true
	final, ok := h.run.finishParseR867()
	if !ok {
		t.Fatalf("finishParseR867 = false, ошибка: %s", h.run.parseErr)
	}
	calls := chatParseToolCallsR867(final.ToolCalls)
	if len(calls) != 1 {
		t.Fatalf("tool_calls=%d, ожидалось 1", len(calls))
	}
	if calls[0].Function.Name != "editor" || calls[0].Function.Arguments != args {
		t.Fatalf("вызов=%+v, ожидались имя editor и аргументы из структуры", calls[0])
	}
	if calls[0].Type != "function" || calls[0].ID != "call_1" {
		t.Fatalf("type/id=%q/%q, ожидалось function/call_1", calls[0].Type, calls[0].ID)
	}
	// Проза до вызова ушла клиенту, разметка вызова - нет.
	if got := h.content.String(); got != "Обновляю файл. " {
		t.Fatalf("content=%q, ожидалась только проза до вызова", got)
	}
}

func TestR867ToolCallConversion(t *testing.T) {
	cases := []struct {
		name    string
		wantID  string
		wantArg string
		in      []bridge.ChatParseToolCall
		want    int
	}{
		{
			name:    "без id и с пустыми аргументами",
			in:      []bridge.ChatParseToolCall{{Name: "read_files", Arguments: ""}},
			want:    1,
			wantID:  "call_read_files_0",
			wantArg: "{}",
		},
		{
			name:    "id из парсера сохраняется",
			in:      []bridge.ChatParseToolCall{{ID: "call_abc", Name: "editor", Arguments: `{"path":"x"}`}},
			want:    1,
			wantID:  "call_abc",
			wantArg: `{"path":"x"}`,
		},
		{
			name: "вызов без имени отбрасывается",
			in:   []bridge.ChatParseToolCall{{ID: "call_1", Name: " ", Arguments: "{}"}},
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := chatParseToolCallsR867(tc.in)
			if len(got) != tc.want {
				t.Fatalf("tool_calls=%d, ожидалось %d", len(got), tc.want)
			}
			if tc.want == 0 {
				return
			}
			if got[0].ID != tc.wantID || got[0].Function.Arguments != tc.wantArg {
				t.Fatalf("id/args=%q/%q, ожидалось %q/%q",
					got[0].ID, got[0].Function.Arguments, tc.wantID, tc.wantArg)
			}
		})
	}
}

// --- фолбэк и сбои ---------------------------------------------------------

func TestR867FallbackToLegacySplit(t *testing.T) {
	h := newParseHarnessR867(t, true)
	h.run.parseActive = false
	raw := "<think>\nплан: прочитать файл\n</think>\n\nЧитаю файл.\n<tool_call>\n<function=read_files>\n<parameter=path>\nd:\\w\\app.js\n</parameter>\n</function>\n</tool_call>"

	reasoningOut, outputForParse, toolCalls, hasReasoning, _ := h.run.parseAttemptR867(raw, nil, nil)
	wantReasoning, wantOutput, wantCalls, wantHas, _ := splitToolsOutputR482(raw, nil, nil)
	if reasoningOut != wantReasoning || outputForParse != wantOutput || hasReasoning != wantHas {
		t.Fatalf("фолбэк разошёлся с прежним разбором: reason=%q/%q content=%q/%q has=%v/%v",
			reasoningOut, wantReasoning, outputForParse, wantOutput, hasReasoning, wantHas)
	}
	if len(toolCalls) == 0 {
		t.Fatal("фолбэк потерял вызов инструмента из текста")
	}
	if len(toolCalls) != len(wantCalls) {
		t.Fatalf("tool_calls=%d, прежний разбор дал %d", len(toolCalls), len(wantCalls))
	}
}

func TestR867ParserFailureBeforeOutputFallsBack(t *testing.T) {
	h := newParseHarnessR867(t, false)
	h.activate(&fakeParseSessionR867{failAt: 0})
	h.driveParseR867(t, "токен")
	if h.run.parseErr == "" {
		t.Fatal("сбой парсера не записан в parseErr")
	}
	if h.streamed != 0 {
		t.Fatalf("клиенту ушло %d байт до сбоя парсера, ожидалось 0", h.streamed)
	}
	raw := "просто ответ без разметки"
	_, outputForParse, _, _, _ := h.run.parseAttemptR867(raw, nil, nil)
	if outputForParse != raw {
		t.Fatalf("фолбэк вернул %q, ожидался сырой вывод %q", outputForParse, raw)
	}
}

func TestR867ParserFailureAfterOutputDoesNotDuplicate(t *testing.T) {
	h := newParseHarnessR867(t, false)
	// Первый токен разобран и отдан клиенту; второй - сбой парсера.
	h.activate(&fakeParseSessionR867{failAt: 1, chunks: []bridge.ChatParseChunk{
		{Content: "первая часть", ContentDelta: "первая часть"},
	}})
	h.driveParseR867(t, "первая часть", "вторая часть")
	if got := h.content.String(); got != "первая часть" {
		t.Fatalf("content до сбоя = %q", got)
	}
	raw := "первая частьвторая часть"
	_, outputForParse, _, _, _ := h.run.parseAttemptR867(raw, nil, nil)
	if outputForParse != "первая часть" {
		t.Fatalf("после сбоя вернулось %q: уже отданный клиенту текст не должен попасть в разбор повторно", outputForParse)
	}
	if *h.run.emittedLen != len(raw) {
		t.Fatalf("emittedLen=%d, ожидалось %d", *h.run.emittedLen, len(raw))
	}
}

func TestR867DisabledByEnv(t *testing.T) {
	t.Setenv("CPPWORKER_CHAT_PARSE", "0")
	h := newParseHarnessR867(t, false)
	if h.run.requestParseR867("PROMPT", true) {
		t.Fatal("requestParseR867 включился при CPPWORKER_CHAT_PARSE=0")
	}
	if h.run.parseFallback != "disabled" {
		t.Fatalf("причина фолбэка=%q, ожидалось disabled", h.run.parseFallback)
	}
}

// --- финальный кадр и сводка ----------------------------------------------

func TestR867FinalContentRule(t *testing.T) {
	cases := []struct {
		name          string
		content       string
		want          string
		streamed      int
		parsed        bool
		streamContent bool
	}{
		{name: "структурный разбор, текст отдан дельтами", content: "ответ", parsed: true, streamContent: true, streamed: 10, want: ""},
		{name: "структурный разбор, дельт не было (только пояснение)", content: "размышления без ответа", parsed: true, streamContent: true, streamed: 0, want: "размышления без ответа"},
		{name: "поток выключен - кадр носитель ответа", content: "ответ", parsed: true, streamContent: false, streamed: 0, want: "ответ"},
		{name: "прежний текстовый путь не меняется", content: "ответ", parsed: false, streamContent: true, streamed: 10, want: "ответ"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := finalContentR867(tc.content, tc.parsed, tc.streamContent, tc.streamed, 0); got != tc.want {
				t.Fatalf("finalContentR867=%q, ожидалось %q", got, tc.want)
			}
		})
	}
}

func TestR867SummaryFields(t *testing.T) {
	h := newParseHarnessR867(t, false)
	h.run.parseActive = true
	h.run.parseFormat = 2
	h.run.parseContentLen = 111
	h.run.parseReasonLen = 22
	h.run.parseCalls = 1
	h.run.parseFallback = "content_only"
	h.run.parseErr = "feed: boom"

	fields := h.run.chatParseSummaryFieldsR867()
	got := map[string]interface{}{}
	for i := 0; i+1 < len(fields); i += 2 {
		key, _ := fields[i].(string)
		got[key] = fields[i+1]
	}
	for key, want := range map[string]interface{}{
		"chat_parse":                 true,
		"chat_parse_format":          2,
		"chat_parse_content_bytes":   111,
		"chat_parse_reasoning_bytes": 22,
		"chat_parse_tool_calls":      1,
		"chat_parse_fallback":        "content_only",
		"chat_parse_error":           "feed: boom",
	} {
		if got[key] != want {
			t.Fatalf("%s=%v, ожидалось %v (все поля сводки: %v)", key, got[key], want, got)
		}
	}
}

// --- незакрытый блок вызова (живой случай Qwen3.8-9B, 2026-12-09) -----------

func TestR867IncompleteCallMarkupNotStreamedAsContent(t *testing.T) {
	const prose = "Обновляю файл. "
	const call = "<tool_call>\n<function=editor>\n<parameter=path>\nd:\\tmp\\r867.txt\n</parameter>\n<parameter=old_text>\n\n</parameter>\n<parameter>"
	h := newParseHarnessR867(t, false)
	h.activate(&fakeParseSessionR867{failAt: -1, chunks: []bridge.ChatParseChunk{
		{Content: prose, ContentDelta: prose},
		{Content: prose + call, ContentDelta: call},
		{Content: prose + call + "=new_text>\nhello r867\n</parameter>\n</function>\n",
			ContentDelta: "=new_text>\nhello r867\n</parameter>\n</function>\n"},
	}})
	h.driveParseR867(t, prose, call, "=new_text>\nhello r867\n</parameter>\n</function>\n")

	// Проза ушла, разметка - нет: иначе клиент сохранит тело вызова как ответ.
	if got := h.content.String(); got != prose {
		t.Fatalf("content клиенту = %q, ожидалась только проза %q", got, prose)
	}
	if !h.run.parseSuppressed || !h.run.parseMarkup {
		t.Fatalf("маркер не остановил отдачу: suppressed=%v markup=%v", h.run.parseSuppressed, h.run.parseMarkup)
	}
	if strings.Contains(h.content.String(), "tool_call") || strings.Contains(h.content.String(), "parameter") {
		t.Fatal("разметка вызова утекла в content клиенту")
	}
}

func TestR867RecoverIncompleteCallFromMarkup(t *testing.T) {
	// Модель оборвалась на </function> без </tool_call>: структура пуста, но
	// вызов восстановим - аргументы полные.
	raw := "Обновляю файл. <tool_call>\n<function=editor>\n<parameter=path>\nd:\\tmp\\r867.txt\n</parameter>\n" +
		"<parameter=old_text>\n\n</parameter>\n<parameter=new_text>\nhello r867\n</parameter>\n</function>\n"
	h := newParseHarnessR867(t, false)
	h.run.parseActive = true
	h.run.parseMarkup = true
	h.run.parseMarkupAt = strings.Index(raw, "<tool_call>")
	tools := []openAITool{{
		Type: "function",
		Function: openAIFunction{
			Name:       "editor",
			Parameters: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"old_text":{"type":"string"},"new_text":{"type":"string"}}}`),
		},
	}}
	calls, trimmed := recoverStructuredCallR867(h.run, raw, raw, tools)
	if len(calls) != 1 {
		t.Fatalf("вызов не восстановлен: calls=%d", len(calls))
	}
	if calls[0].Function.Name != "editor" {
		t.Fatalf("имя вызова=%q, ожидалось editor", calls[0].Function.Name)
	}
	if strings.Contains(trimmed, "<tool_call>") {
		t.Fatalf("content после восстановления содержит разметку: %q", trimmed)
	}
	if trimmed != "Обновляю файл. " {
		t.Fatalf("content=%q, ожидалась проза до вызова", trimmed)
	}
}

func TestR867FinalContentKeepsNotice(t *testing.T) {
	const notice = "Модель вызвала инструмент в нераспознанном формате"
	if got := finalContentForStructuredR867("проза", true, true, 10, 0, notice, 0); got != notice {
		t.Fatalf("content финального кадра=%q, ожидалось пояснение", got)
	}
	// Вызов распознан - пояснение не подменяет пустой content ветки tool_calls.
	if got := finalContentForStructuredR867("проза", true, true, 10, 0, notice, 1); got != "" {
		t.Fatalf("content при tool_calls=%q, ожидалось пусто", got)
	}
	// Ничего не отдавали - финальный кадр несёт content целиком.
	if got := finalContentForStructuredR867("проза", true, true, 0, 0, notice, 0); got != "проза" {
		t.Fatalf("content без дельт=%q, ожидалось %q", got, "проза")
	}
}

func TestR867ContentDeltasAreValidUTF8(t *testing.T) {
	// Окно удержания режет content по байтам. Разрез посреди кириллического
	// символа дал бы U+FFFD в JSON-кадре (живой прогон: "м??жд??" вместо
	// "между"), поэтому граница окна обязана совпадать с границей символа.
	const text = "HTTP — это протокол для обмена данными между клиентами и серверами в сети Интернет."
	h := newParseHarnessR867(t, false)
	var chunks []bridge.ChatParseChunk
	// Куски по 5 байт: на кириллице почти каждый режет символ.
	for pos := 0; pos < len(text); pos += 5 {
		end := pos + 5
		if end > len(text) {
			end = len(text)
		}
		chunks = append(chunks, bridge.ChatParseChunk{Content: text[:end], ContentDelta: text[pos:end]})
	}
	chunks = append(chunks, bridge.ChatParseChunk{Content: text, Done: true})
	h.activate(&fakeParseSessionR867{failAt: -1, chunks: chunks})

	var deltas []string
	h.run.emitContentDelta = func(delta string) {
		deltas = append(deltas, delta)
		h.content.WriteString(delta)
		h.streamed += len(delta)
	}
	for pos := 0; pos < len(text); pos += 5 {
		end := pos + 5
		if end > len(text) {
			end = len(text)
		}
		h.driveParseR867(t, text[pos:end])
	}
	if _, ok := h.run.finishParseR867(); !ok {
		t.Fatalf("finishParseR867=false, ошибка: %s", h.run.parseErr)
	}
	if got := h.content.String(); got != text {
		t.Fatalf("склеенный content (%d байт) != ответу (%d байт)", len(got), len(text))
	}
	for i, d := range deltas {
		if !utf8.ValidString(d) {
			t.Fatalf("дельта #%d не является валидным UTF-8: %q", i, d)
		}
	}
	if len(deltas) < 2 {
		t.Fatalf("долгого текста не хватило на несколько дельт: %d", len(deltas))
	}
}

func TestR867UTF8BoundaryFloor(t *testing.T) {
	const text = "аб" // 4 байта
	if got := utf8BoundaryFloorR867(text, 1); got != 0 {
		t.Fatalf("floor(1)=%d, ожидалось 0 (разрез внутри символа)", got)
	}
	if got := utf8BoundaryFloorR867(text, 2); got != 2 {
		t.Fatalf("floor(2)=%d, ожидалось 2 (граница символа)", got)
	}
	if got := utf8BoundaryFloorR867(text, 3); got != 2 {
		t.Fatalf("floor(3)=%d, ожидалось 2", got)
	}
}
