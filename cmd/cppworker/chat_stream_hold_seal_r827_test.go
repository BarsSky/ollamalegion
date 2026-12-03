// chat_stream_hold_seal_r827_test.go — R827 (2026-12-02): после снятия
// удержания вывода по таймауту в content не уходит хвост разметки вызова.
//
// ЖИВОЙ ФАКТ (Cline → Qwen3.8-9B, стенд 2026-12-02). Семь ходов из двенадцати
// закончились строкой R482 «удержание вывода снято … накопленное не отдаётся»,
// после чего следующие токены шли в content. Удержание в тех ходах держало ОКНО
// ВЫЗОВА инструмента (в буфере стояла разметка `<tool_call><function=editor>`),
// поэтому клиент получал не текст ответа, а обрывок вызова:
//
//	.1.0
//	werkzeug>=3.0.0
//	</parameter>
//	<parameter=path>
//	d:/docker_view_reg/docker-hub/web-panel/requirements.txt
//	</parameter>
//	</function>
//
// Cline сохранил это как assistant-сообщение, и следующий ход модель продолжила
// из этого мусора (в prompt-last.txt он виден дословно).
//
// ПРАВИЛО R827: удержание снято по таймауту, накопленное отброшено, удержание
// держало окно вызова (НЕ размышления) → content до конца хода скрыт. Сам вызов
// не теряется: разбор идёт по полному буферу и вызов доезжает финальным кадром.
//
// Проверяется ПОВЕДЕНЧЕСКИ на настоящем объекте хода (toolsStreamRun):
//  1. снятие по таймауту на окне вызова ставит печать и НЕ отдаёт следующие
//     токены в content;
//  2. снятие удержания РАЗМЫШЛЕНИЙ (аварийный тумблер R485) печать НЕ ставит:
//     после него видимый ответ отдавать обязано;
//  3. без удержания ничего не меняется (обычный потоковый ход не задет);
//  4. статическая проверка проводки: гейт стоит в onStreamToken до выдачи
//     content, и сводка хода называет печать (`content_sealed`).
package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// newSealTestRun — toolsStreamRun, готовый к onStreamToken/releaseHoldIfOverdue.
// Возвращает записанный ответ (fakeFlusherResponseWriter из safe_stream_writer_test.go)
// и указатели на счётчик отданного, чтобы проверять «клиенту не ушло ничего».
func newSealTestRun(t *testing.T, buf string, emittedLen int, toolsHold, reasoningHold bool) (*toolsStreamRun, *fakeFlusherResponseWriter, *int, *bool) {
	t.Helper()
	fw := newFakeWriter()
	r := httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	sw := newSafeStreamWriter(fw, r, "test", "model-x")

	var sb strings.Builder
	sb.WriteString(buf)

	emitted := emittedLen
	streamed := 0
	contentStreamed := false
	firstContentAt := time.Time{}
	anyStreamed := false
	thinkingStreamed := false
	var parser *ReasoningStreamState
	parserCell := &parser
	var releasedAt time.Time
	var releasedMs int64
	var releasedBytes int
	var releaseReason string
	var keptReasoning bool
	holdSince := time.Now().Add(-time.Minute) // сторож уже должен сработать
	firstToken := int64(0)
	streamErr := error(nil)

	x := &toolsStreamRun{
		ctx:                r.Context(),
		w:                  fw,
		firstTokenAt:       &firstToken,
		holdReleasedAt:     &releasedAt,
		holdReleaseReason:  &releaseReason,
		firstContentAt:     &firstContentAt,
		streamedBytes:      &streamed,
		emitThinkingDelta:  func(string) {},
		callback:           func(string) bool { return true },
		outputBuf:          &sb,
		sw:                 sw,
		r:                  nil, // события хода в тесте не нужны
		thinkingParserCell: parserCell,
		streamErr:          &streamErr,
		emittedLen:         &emitted,
		holdSince:          &holdSince,
		emitContentDelta: func(d string) {
			if d == "" {
				return
			}
			_ = sw.Writef(`%s`, d)
			streamed += len(d)
			anyStreamed = true
			contentStreamed = true
			if firstContentAt.IsZero() {
				firstContentAt = time.Now()
			}
		},
		holdReleasedBytes: &releasedBytes,
		holdReleasedMs:    &releasedMs,
		anyStreamed:       &anyStreamed,
		contentStreamed:   &contentStreamed,
		thinkingStreamed:  &thinkingStreamed,
		reasoningHold:     &reasoningHold,
		toolsHold:         &toolsHold,
		holdKeptReasoning: &keptReasoning,
		modelName:         "model-x",
		prompt:            "<|im_start|>assistant\n",
		createdAt:         time.Now().UTC().Format(time.RFC3339),
		streamContent:     true,
		reasoningEcho:     false,
	}
	_ = r
	return x, fw, &streamed, &contentStreamed
}

// TestR827_ToolHoldReleaseSealsContent — главное: хвост разметки не уходит клиенту.
func TestR827_ToolHoldReleaseSealsContent(t *testing.T) {
	buf := "Готовлю файл.\n<tool_call>\n<function=editor>\n<parameter=path>"
	// emittedLen — проза уже отдана, буфер стоит на разметке вызова.
	x, fw, _, _ := newSealTestRun(t, buf, len("Готовлю файл.\n"), true, false)

	if !x.releaseHoldIfOverdue() {
		t.Fatal("сторож обязан снять удержание по таймауту (CPPWORKER_TOOLS_HOLD_MAX_SEC=20)")
	}
	if !x.contentSealed {
		t.Fatal("удержание окна ВЫЗОВА снято, а content не скрыт — хвост разметки уйдёт клиенту")
	}
	before := len(fw.written)
	// Модель продолжает вызов: именно эти токены раньше уходили в content.
	for _, tok := range []string{"</parameter>", "\n<parameter=path>", "d:/x.txt", "</function>"} {
		x.onStreamToken(tok)
	}
	if got := len(fw.written); got != before {
		t.Fatalf("после снятия удержания клиенту ушло %d байт разметки: %q",
			got-before, string(fw.written[before:]))
	}
}

// TestR827_ReasoningReleaseDoesNotSeal — размышления: печати нет, ответ отдаётся.
func TestR827_ReasoningReleaseDoesNotSeal(t *testing.T) {
	t.Setenv("CPPWORKER_TOOLS_HOLD_RELEASE_REASONING", "1")
	t.Setenv("CPPWORKER_TOOLS_HOLD_MAX_SEC", "20")
	t.Setenv("CPPWORKER_TOOLS_HOLD_MAX_BYTES", "0")
	buf := "<think>думаю</think>ответ"
	x, _, _, _ := newSealTestRun(t, buf, len(buf), false, true)

	if !x.releaseHoldIfOverdue() {
		t.Fatal("аварийный тумблер R485 обязан снять удержание")
	}
	if x.contentSealed {
		t.Fatal("удержание размышлений не должно ставить печать content: видимый ответ обязан отдаваться")
	}
}

// TestR827_NoHoldNoSeal — обычный ход не задет.
func TestR827_NoHoldNoSeal(t *testing.T) {
	x, _, _, _ := newSealTestRun(t, "", 0, false, false)
	if x.releaseHoldIfOverdue() {
		t.Fatal("без удержания снимать нечего")
	}
	if x.contentSealed {
		t.Fatal("печать поставлена без удержания — обычный ответ перестал бы отдаваться")
	}
}

// TestR827_WiringContentSealed — проводка: гейт в потоковом пути и поле в сводке.
func TestR827_WiringContentSealed(t *testing.T) {
	src := readChatSurfaceR627(t)
	for _, want := range []string{
		"if x.contentSealed {",
		"x.contentSealed = true",
		"\"content_sealed\", x.contentSealed",
		// Терминальные доборы (R248/R430) — второй канал, которым обрывок уходил
		// клиенту: без этих гейтов печать в потоке бесполезна.
		"!run.contentSealed && len(toolCalls) > 0",
		"if !run.contentSealed {",
		"streamContent && !run.contentSealed",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("нет проводки R827 в поверхности чата: %q", want)
		}
	}
}
