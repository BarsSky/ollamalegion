// truncation_events_r790_test.go — R790 (2026-11-27): «не хватило контекста на
// полный ответ» должно быть ВИДНО, а не только в логе воркера.
//
// Живой архив 2026-11-27: prompt до 50 566 токенов, done_reason=length в кадрах
// воркера, first_content_ms до 379 808 ms — то есть ответы обрезались, но по
// сводке диагностики этого не увидеть: клиенту уходит обычный done-кадр.
package balancer

import (
	"testing"
	"time"
)

// TestR790_RecordsTruncationAndAggregates — событие попадает в счётчики и
// последние события; модель без имени не теряется.
func TestR790_RecordsTruncationAndAggregates(t *testing.T) {
	resetTruncationsR790()
	RecordTruncationR790(TruncationEventR790{
		Time: time.Now(), BackendID: "a10", Model: "qwen3.8-9b", Path: "/api/chat",
		DoneReason: "length", PromptTokens: 50566, EvalTokens: 1024, ContentBytes: 900,
	})
	RecordTruncationR790(TruncationEventR790{
		Time: time.Now(), BackendID: "a10", Model: "qwen3.8-9b", Path: "/api/chat",
		DoneReason: "length", PromptTokens: 51000, EvalTokens: 1024, ContentBytes: 700,
	})
	RecordTruncationR790(TruncationEventR790{BackendID: "x", DoneReason: "length"})

	f := TruncationFieldsR790()
	if got := f["total"].(int); got != 3 {
		t.Fatalf("total = %d, ожидалось 3", got)
	}
	byModel := f["by_model"].(map[string]int)
	if byModel["qwen3.8-9b"] != 2 {
		t.Fatalf("by_model[qwen3.8-9b] = %d, ожидалось 2", byModel["qwen3.8-9b"])
	}
	if byModel["unknown"] != 1 {
		t.Fatalf("событие без модели не учтено: %v", byModel)
	}
	events := f["events"].([]TruncationEventR790)
	if len(events) != 3 {
		t.Fatalf("events = %d", len(events))
	}
	if events[0].Hint == "" {
		t.Fatal("у события нет подсказки оператору")
	}
}

// TestR790_RingIsBounded — кольцо не растёт бесконечно.
func TestR790_RingIsBounded(t *testing.T) {
	resetTruncationsR790()
	for i := 0; i < truncationEventsMaxR790+10; i++ {
		RecordTruncationR790(TruncationEventR790{Model: "m", DoneReason: "length"})
	}
	f := TruncationFieldsR790()
	events := f["events"].([]TruncationEventR790)
	if len(events) != truncationEventsMaxR790 {
		t.Fatalf("events = %d, ожидалось %d", len(events), truncationEventsMaxR790)
	}
	if f["total"].(int) != truncationEventsMaxR790+10 {
		t.Fatalf("total = %d, ожидалось %d (счётчик не обрезается)", f["total"].(int), truncationEventsMaxR790+10)
	}
}

// resetTruncationsR790 — чистое состояние между тестами.
func resetTruncationsR790() {
	truncationMuR790.Lock()
	truncationRingR790 = nil
	truncationCountsR790 = map[string]int{}
	truncationMuR790.Unlock()
}
