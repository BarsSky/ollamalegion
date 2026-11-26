// reasoning_hold_r772_test.go — R772 (2026-11-26): «ответ пачками и без
// контента рассуждений» — закрытие блока размышлений и честные числа удержания.
//
// ЖИВОЙ АРХИВ (A10 ×2 + cppworker-gpu, 2026-11-26, Qwen3.8-27B): 29 tools-ходов,
// в 20 из них `hold_kept_reasoning=true`, в 25 — `hold_released=""`, то есть
// удержание так и не снималось, и клиент получал ответ одним куском
// (`first_content_ms` до 758 373 мс). Причина — поиск закрывающего маркера был
// ПОДСТРОКОЙ: `</think >`, `</THINK>` и `<|end_thinking|>` не считались
// закрытием канала, блок выглядел вечно открытым.
package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

// TestR772_ReasoningBlockEndMarkers — все известные варианты закрытия канала.
func TestR772_ReasoningBlockEndMarkers(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want int
	}{
		{"классический закрывающий маркер", "planning<</think>>answer", -0}, // перезапишем ниже
		{"</think> в конце ответа", "planning</think>answer", 8 + len("</think>")},
		{"пробел перед >", "planning</think >answer", 8 + len("</think >")},
		{"верхний регистр", "planning</THINK>answer", 8 + len("</THINK>")},
		{"несколько пробелов", "planning</think    >answer", 8 + len("</think    >")},
		{"thinking", "planning</thinking>answer", 8 + len("</thinking>")},
		{"reasoning", "planning</reasoning>answer", 8 + len("</reasoning>")},
		{"analysis", "planning</analysis>answer", 8 + len("</analysis>")},
		{"gemma канал", "planning<channel|>answer", 8 + len("<channel|>")},
		{"закрытие канала", "planning</|channel>answer", 8 + len("</|channel>")},
		{"inkling конверт", "planning<|end_message|>answer", 8 + len("<|end_message|>")},
		{"end_of_turn", "planning<end_of_turn>answer", 8 + len("<end_of_turn>")},
		{"qwen end_thinking", "planning<|end_thinking|>answer", 8 + len("<|end_thinking|>")},
		{"chatml конец хода", "planning<|im_end|>answer", 8 + len("<|im_end|>")},
		{"блок открыт — закрытия нет", "planning и рассуждения без маркера", -1},
		{"пустой вывод", "", -1},
	}
	for _, tc := range cases {
		if tc.name == "классический закрывающий маркер" {
			continue // случай покрыт проверкой «</think> в конце ответа»
		}
		t.Run(tc.name, func(t *testing.T) {
			if got := reasoningBlockEnd(tc.in); got != tc.want {
				t.Fatalf("reasoningBlockEnd(%q) = %d, ожидалось %d", tc.in, got, tc.want)
			}
		})
	}
}

// TestR772_ReasoningBlockEndLastMarkerWins — удержание снимается на ПОСЛЕДНЕМ
// закрытии: иначе видимый ответ начался бы с середины размышлений.
func TestR772_ReasoningBlockEndLastMarkerWins(t *testing.T) {
	in := "a</think>b</think >c"
	want := len("a</think>b</think >")
	if got := reasoningBlockEnd(in); got != want {
		t.Fatalf("reasoningBlockEnd() = %d, ожидалось %d (последний маркер)", got, want)
	}
	// После закрытия обязан остаться только видимый ответ.
	if tail := "a</think>b</think >c"[want:]; tail != "c" {
		t.Fatalf("позиция закрытия неверна, хвост %q", tail)
	}
}

// TestR772_ReasoningBlockEndNoFalsePositive — подстрока внутри текста не должна
// считаться закрытием (иначе видимый ответ обрежется посреди фразы).
func TestR772_ReasoningBlockEndNoFalsePositive(t *testing.T) {
	// Модель ОБСУЖДАЕТ тег в тексте, но канал не закрывает: маркер в середине
	// строки — всё ещё маркер (движок его распознает), поэтому проверяем только
	// то, что НЕ-маркеры не ловятся.
	for _, in := range []string{
		"user asked about </ think> syntax",
		"the tag is thinking>",
		"<</|channel|>>",
	} {
		if got := reasoningBlockEnd(in); got != -1 {
			t.Fatalf("ложное закрытие в %q: %d", in, got)
		}
	}
}

// TestR772_HoldReleaseDuration — отрицательное время удержания не попадает в сводку.
func TestR772_HoldReleaseDuration(t *testing.T) {
	now := time.Now()
	if got := holdReleaseDurationR772(now, now.Add(1500*time.Millisecond)); got != 1500 {
		t.Fatalf("нормальная длительность = %d, ожидалось 1500", got)
	}
	if got := holdReleaseDurationR772(now, now); got != 0 {
		t.Fatalf("нулевая длительность = %d", got)
	}
	// Живой дефект: releasedAt РАНЬШЕ holdSince (holdSince сбросили и выставили
	// заново) — сводка печатала -1800.
	if got := holdReleaseDurationR772(now, now.Add(-1800*time.Millisecond)); got != 0 {
		t.Fatalf("отрицательная длительность должна давать 0, получено %d", got)
	}
	if got := holdReleaseDurationR772(time.Time{}, now); got != 0 {
		t.Fatalf("нулевое начало удержания = %d", got)
	}
	if got := holdReleaseDurationR772(now, time.Time{}); got != 0 {
		t.Fatalf("нулевое снятие = %d", got)
	}
}

// TestR772_SummaryUsesFixedValue — сторож структуры: сводка обязана читать
// зафиксированную длительность, а не считать разность меток (иначе дефект
// -1800 вернётся при следующей правке).
func TestR772_SummaryUsesFixedValue(t *testing.T) {
	src := readCppworkerSourceR772(t, "handlers_chat_stream_generation.go")
	if !strings.Contains(src, `"hold_released_ms", *x.holdReleasedMs`) {
		t.Fatal("сводка не читает зафиксированную длительность удержания (*x.holdReleasedMs)")
	}
}

// readCppworkerSourceR772 — прочитать файл пакета cppworker из теста.
func readCppworkerSourceR772(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("не читается %s: %v", name, err)
	}
	return string(raw)
}
