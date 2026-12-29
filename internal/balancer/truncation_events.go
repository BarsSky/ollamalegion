// truncation_events.go — R790 (2026-11-27): видимость обрезанных ответов.
//
// ЗАЧЕМ. Владелец проекта: «не хватило на ответ контекста клиенту OpenWebUI, но
// балансер никак это не обработал — к примеру, не отписал, что не хватает
// размера для полного ответа». Из архива 2026-11-27 видно, что такие ходы БЫЛИ:
// done_reason=length в кадрах воркера, prompt до 50 566 токенов, first_content_ms
// до 379 808 ms. Но по сводке диагностики этого не увидеть: длина ответа
// обрезается внутри воркера и клиенту уходит обычный done-кадр.
//
// ЧТО ДЕЛАЕМ. Балансер при завершении нативного стрима смотрит done_reason
// кадра воркера и запоминает событие «ответ обрезан» с числами (prompt/eval
// токены, модель, узел). События попадают в /api/v1/diag/summary (секция
// `truncations`) и в архив — оператор видит частоту обрезаний и их причины.
//
// ЧЕГО СОЗНАННО НЕ ДЕЛАЕМ. Не вставляем синтетический текстовый кадр в стрим:
// контент уже отдан, а лишний кадр клиенты (OpenWebUI/Cline) показывают как
// часть ответа либо считают протокольной ошибкой. Текста клиента здесь нет
// (R761) — только числа и коды.
package balancer

import (
	"sync"
	"time"
)

// truncationEventsMaxR790 — сколько последних событий помнить (кольцо).
const truncationEventsMaxR790 = 32

// TruncationEventR790 — одно событие «ответ обрезан по бюджету/окну».
type TruncationEventR790 struct {
	Time           time.Time `json:"time"`
	BackendID      string    `json:"backend_id,omitempty"`
	Model          string    `json:"model,omitempty"`
	Path           string    `json:"path,omitempty"`
	DoneReason     string    `json:"done_reason,omitempty"`
	PromptTokens   int       `json:"prompt_tokens,omitempty"`
	EvalTokens     int       `json:"eval_tokens,omitempty"`
	ContentBytes   int       `json:"content_bytes,omitempty"`
	ReasoningChars int       `json:"reasoning_chars,omitempty"`
	// RequestedBudget — num_predict/max_tokens из ЗАПРОСА клиента (R801).
	// 0 = клиент бюджет не задавал (или бюджет не удалось прочитать). Нужен,
	// чтобы отличить «ответ обрезан» от «клиент попросил ровно один токен»
	// (прогрев/health-check): во втором случае done_reason=length — исполнение
	// контракта, а не нехватка размера.
	RequestedBudget int `json:"requested_budget,omitempty"`
	// RequestedNCtx — num_ctx из запроса клиента (R1253). Слот может иметь
	// большее физическое окно (например chat 16k), но worker работает с
	// клиентским num_ctx; без этого числа look like "место ещё есть".
	RequestedNCtx int `json:"requested_n_ctx,omitempty"`
	// Hint — человеческая подсказка, что именно кончилось.
	Hint string `json:"hint,omitempty"`
}

var (
	truncationMuR790     sync.Mutex
	truncationRingR790   []TruncationEventR790
	truncationCountsR790 = map[string]int{}
)

// RecordTruncationR790 — запомнить событие обрезки (вызывается из стрима).
func RecordTruncationR790(ev TruncationEventR790) {
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	if ev.Hint == "" {
		ev.Hint = "воркер сообщил done_reason=length; причину (лимит ответа, окно или " +
			"внутренняя пометка воркера) проверьте по backend, профилю и числам prompt/eval — " +
			"сам по себе length не доказывает нехватку max_tokens/num_ctx"
	}
	truncationMuR790.Lock()
	defer truncationMuR790.Unlock()
	truncationRingR790 = append(truncationRingR790, ev)
	if len(truncationRingR790) > truncationEventsMaxR790 {
		truncationRingR790 = truncationRingR790[len(truncationRingR790)-truncationEventsMaxR790:]
	}
	key := ev.Model
	if key == "" {
		key = "unknown"
	}
	truncationCountsR790[key]++
}

// TruncationFieldsR790 — секция диагностики: счётчики по моделям + последние события.
func TruncationFieldsR790() map[string]interface{} {
	truncationMuR790.Lock()
	defer truncationMuR790.Unlock()
	byModel := make(map[string]int, len(truncationCountsR790))
	total := 0
	for m, c := range truncationCountsR790 {
		byModel[m] = c
		total += c
	}
	events := make([]TruncationEventR790, len(truncationRingR790))
	copy(events, truncationRingR790)
	return map[string]interface{}{
		"total":    total,
		"by_model": byModel,
		"events":   events,
		"note": "ответы, помеченные воркером done_reason/finish_reason=length. " +
			"Причину проверяйте по requested_budget/prompt/eval и логу backend: length не всегда означает " +
			"нехватку max_tokens (это может быть окно или внутренняя пометка воркера)",
	}
}
