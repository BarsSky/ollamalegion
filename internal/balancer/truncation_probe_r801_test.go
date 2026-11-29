// truncation_probe_r801_test.go — R801 (2026-11-29): прогрев с num_predict=1 не
// должен выглядеть обрезанным ответом.
//
// ЖИВАЯ КАРТИНКА. Панель «Требует внимания» показывала три предупреждения
// «Не хватает размера на полный ответ» по food-1.5b-v2-f16: prompt 30 токенов,
// ответ 1 токен, /api/chat. Это прогрев клиента (D:\Food, lib/llm.js warmup()
// шлёт maxTokens: 1), а не нехватка размера: модель исполнила контракт —
// done_reason=length тут ожидаем.
//
// Здесь проверяем правило: крошечный ЯВНЫЙ бюджет клиента + ответ в него
// уложился → ни уведомления, ни учёта в «Обрезанных ответах»; настоящий обрыв
// (бюджет большой или окно кончилось) идёт прежним путём; обе ручки окружения
// работают.
package balancer

import (
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// truncationEventsR801 — снимок опубликованных событий (без гонки с горутиной).
func truncationEventsR801(t *testing.T, counter *eventCounter) []types.Event {
	t.Helper()
	counter.mu.Lock()
	defer counter.mu.Unlock()
	return append([]types.Event(nil), counter.events...)
}

// TestR801_ProbeBudgetSuppressesNotice — живой случай прогрева: уведомления и
// учёта нет.
func TestR801_ProbeBudgetSuppressesNotice(t *testing.T) {
	resetTruncationsR790()
	ResetTruncationNoticesR793()
	truncationNoticeEveryR793 = 0
	t.Setenv("LB_TRUNCATION_PROBE_BUDGET", "")
	t.Setenv("LB_TRUNCATION_NOTICE", "")
	t.Cleanup(func() {
		truncationNoticeEveryR793 = time.Minute
		ResetTruncationNoticesR793()
	})

	bus, counter := newCountingBus(t)
	p := &Proxy{eventBus: bus}
	p.noteTruncationR793(TruncationEventR790{
		BackendID: "cppworker-gpu-bundled-agent", Model: "food-1.5b-v2-f16", Path: "/api/chat",
		DoneReason: "length", PromptTokens: 30, EvalTokens: 1, RequestedBudget: 1,
	})
	time.Sleep(60 * time.Millisecond)

	if events := truncationEventsR801(t, counter); len(events) != 0 {
		t.Fatalf("событий = %d, ожидалось 0: прогрев не повод для «не хватает размера»", len(events))
	}
	if got := TruncationFieldsR790()["total"].(int); got != 0 {
		t.Fatalf("truncations.total = %d, ожидалось 0: проба не должна попадать в «Обрезанные ответы»", got)
	}
}

// TestR801_RealTruncationStillNotified — длинный ответ с большим бюджетом
// по-прежнему даёт уведомление (обратная совместимость R793).
func TestR801_RealTruncationStillNotified(t *testing.T) {
	resetTruncationsR790()
	ResetTruncationNoticesR793()
	truncationNoticeEveryR793 = 0
	t.Setenv("LB_TRUNCATION_PROBE_BUDGET", "")
	t.Cleanup(func() {
		truncationNoticeEveryR793 = time.Minute
		ResetTruncationNoticesR793()
	})

	bus, counter := newCountingBus(t)
	p := &Proxy{eventBus: bus}
	p.noteTruncationR793(TruncationEventR790{
		BackendID: "b", Model: "Qwen3.8-9B-Distill", Path: "/api/chat",
		DoneReason: "length", PromptTokens: 50566, EvalTokens: 1024, RequestedBudget: 1024,
	})
	waitEvents(t, counter, 1)
	if events := truncationEventsR801(t, counter); len(events) != 1 {
		t.Fatalf("событий = %d, ожидалось 1", len(events))
	}
	if got := TruncationFieldsR790()["total"].(int); got != 1 {
		t.Fatalf("truncations.total = %d, ожидалось 1", got)
	}
}

// TestR801_ProbeRuleCanBeDisabled — LB_TRUNCATION_PROBE_BUDGET=0 возвращает
// старое поведение: даже одномоментный ответ считается обрезанием.
func TestR801_ProbeRuleCanBeDisabled(t *testing.T) {
	resetTruncationsR790()
	ResetTruncationNoticesR793()
	truncationNoticeEveryR793 = 0
	t.Setenv("LB_TRUNCATION_PROBE_BUDGET", "0")
	t.Cleanup(func() {
		truncationNoticeEveryR793 = time.Minute
		ResetTruncationNoticesR793()
	})

	bus, counter := newCountingBus(t)
	p := &Proxy{eventBus: bus}
	p.noteTruncationR793(TruncationEventR790{
		Model: "m", Path: "/api/chat", DoneReason: "length",
		PromptTokens: 30, EvalTokens: 1, RequestedBudget: 1,
	})
	waitEvents(t, counter, 1)
	if got := TruncationFieldsR790()["total"].(int); got != 1 {
		t.Fatalf("truncations.total = %d, ожидалось 1 при выключенном правиле", got)
	}
}

// TestR801_NoticeCanBeMuted — LB_TRUNCATION_NOTICE=0: оператор не получает
// уведомлений, но диагностика продолжает считать реальные обрезания.
func TestR801_NoticeCanBeMuted(t *testing.T) {
	resetTruncationsR790()
	ResetTruncationNoticesR793()
	truncationNoticeEveryR793 = 0
	t.Setenv("LB_TRUNCATION_NOTICE", "0")
	t.Cleanup(func() {
		truncationNoticeEveryR793 = time.Minute
		ResetTruncationNoticesR793()
	})

	bus, counter := newCountingBus(t)
	p := &Proxy{eventBus: bus}
	p.noteTruncationR793(TruncationEventR790{
		Model: "m", Path: "/api/chat", DoneReason: "length",
		PromptTokens: 900, EvalTokens: 1024, RequestedBudget: 1024,
	})
	time.Sleep(60 * time.Millisecond)
	if events := truncationEventsR801(t, counter); len(events) != 0 {
		t.Fatalf("событий = %d, ожидалось 0 при LB_TRUNCATION_NOTICE=0", len(events))
	}
	if got := TruncationFieldsR790()["total"].(int); got != 1 {
		t.Fatalf("truncations.total = %d, ожидалось 1: mute касается только уведомлений", got)
	}
}

// TestR801_NonStreamProbeFromRequestBody — бюджет читается из тела ЗАПРОСА:
// не-стриминговый прогрев (num_predict=1) не даёт уведомления.
func TestR801_NonStreamProbeFromRequestBody(t *testing.T) {
	resetTruncationsR790()
	ResetTruncationNoticesR793()
	truncationNoticeEveryR793 = 0
	t.Setenv("LB_TRUNCATION_PROBE_BUDGET", "")
	t.Cleanup(func() {
		truncationNoticeEveryR793 = time.Minute
		ResetTruncationNoticesR793()
	})

	bus, counter := newCountingBus(t)
	p := &Proxy{eventBus: bus}
	reqBody := []byte(`{"model":"food-1.5b-v2-f16","messages":[{"role":"user","content":"ok"}],"stream":false,"options":{"num_predict":1,"num_ctx":2048}}`)
	respBody := []byte(`{"model":"food-1.5b-v2-f16","done":true,"done_reason":"length","prompt_eval_count":30,"eval_count":1}`)
	p.noteTruncationFromBodyR793(respBody, "food-1.5b-v2-f16", "cppworker-gpu-bundled-agent", "/api/chat", reqBody)
	time.Sleep(60 * time.Millisecond)

	if events := truncationEventsR801(t, counter); len(events) != 0 {
		t.Fatalf("событий = %d, ожидалось 0: прогрев с num_predict=1", len(events))
	}
	if got := TruncationFieldsR790()["total"].(int); got != 0 {
		t.Fatalf("truncations.total = %d, ожидалось 0", got)
	}

	// Тот же ответ, но клиент бюджет не ставил — это уже настоящий обрыв.
	p.noteTruncationFromBodyR793(respBody, "food-1.5b-v2-f16", "cppworker-gpu-bundled-agent", "/api/chat", nil)
	waitEvents(t, counter, 1)
	if got := TruncationFieldsR790()["total"].(int); got != 1 {
		t.Fatalf("truncations.total = %d, ожидалось 1 без клиентского бюджета", got)
	}
}

// TestR801_ClientOutputBudget — бюджет читается из обеих поверхностей и не
// путается с «без ограничения».
func TestR801_ClientOutputBudget(t *testing.T) {
	cases := []struct {
		name string
		body string
		want int
	}{
		{"ollama num_predict", `{"options":{"num_predict":1}}`, 1},
		{"ollama без ограничения", `{"options":{"num_predict":-1}}`, 0},
		{"голый n_predict", `{"n_predict":256}`, 256},
		{"openai max_tokens", `{"max_tokens":1500}`, 1500},
		{"openai max_completion_tokens", `{"max_completion_tokens":64}`, 64},
		{"бюджета нет", `{"messages":[]}`, 0},
		{"пустое тело", ``, 0},
		{"битый json", `{"options":`, 0},
	}
	for _, c := range cases {
		if got := ClientOutputBudget([]byte(c.body)); got != c.want {
			t.Errorf("%s: ClientOutputBudget = %d, ожидалось %d", c.name, got, c.want)
		}
	}
}
