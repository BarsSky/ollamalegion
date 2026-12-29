// truncation_notice_r793_test.go — R793 (2026-11-27): сообщение «не хватает
// размера на полный ответ» должно доходить до WebUI, а не только до секции
// диагностики.
//
// ЖИВАЯ ЖАЛОБА (дважды): «балансер никак это не обработал — не отписал, что не
// хватает размера для полного ответа». R790 собирал числа, но увидеть их можно
// было только открыв страницу «Диагностика». Здесь проверяем сам канал: событие
// публикуется в EventBus (→ SSE → колокольчик и постоянная панель WebUI), имеет
// severity=warning, несёт модель, путь и числа, и не превращается в лавину.
package balancer

import (
	"strings"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// TestR793_PublishesWarningNotification — обрезанный ответ даёт уведомление в
// WebUI с severity=warning и числами, и при этом попадает в счётчики R790.
func TestR793_PublishesWarningNotification(t *testing.T) {
	resetTruncationsR790()
	ResetTruncationNoticesR793()
	truncationNoticeEveryR793 = 0
	t.Cleanup(func() {
		truncationNoticeEveryR793 = time.Minute
		ResetTruncationNoticesR793()
	})

	bus, counter := newCountingBus(t)
	p := &Proxy{eventBus: bus}
	p.noteTruncationR793(TruncationEventR790{
		BackendID: "cppworker-gpu", Model: "Qwen3.8-9B-Distill", Path: "/api/chat",
		DoneReason: "length", PromptTokens: 50566, EvalTokens: 1024, ContentBytes: 900,
	})
	waitEvents(t, counter, 1)

	counter.mu.Lock()
	events := append([]types.Event(nil), counter.events...)
	counter.mu.Unlock()
	if len(events) != 1 {
		t.Fatalf("событий = %d, ожидалось 1", len(events))
	}
	ev := events[0]
	if ev.Severity != types.SeverityWarning {
		t.Errorf("severity = %q, ожидалось %q: панель WebUI показывает warning и выше", ev.Severity, types.SeverityWarning)
	}
	if ev.Source != "truncation" {
		t.Errorf("source = %q, ожидалось truncation", ev.Source)
	}
	if ev.Model != "Qwen3.8-9B-Distill" || ev.BackendID != "cppworker-gpu" {
		t.Errorf("модель/бэкенд потеряны: model=%q backend=%q", ev.Model, ev.BackendID)
	}
	for _, needle := range []string{"Воркер пометил ответ", "Qwen3.8-9B-Distill", "cppworker-gpu", "50566", "1024", "num_predict"} {
		if !strings.Contains(ev.Message, needle) {
			t.Errorf("в сообщении нет %q: %s", needle, ev.Message)
		}
	}
	if kind, _ := ev.Data["event_kind"].(string); kind != "truncation" {
		t.Errorf("data.event_kind = %v, ожидалось truncation (WebUI различает типы)", ev.Data["event_kind"])
	}

	if got := TruncationFieldsR790()["total"].(int); got != 1 {
		t.Fatalf("truncations.total = %d, ожидалось 1: уведомление не отменяет учёт", got)
	}
}

// R1253: уведомление должно называть клиентское num_ctx. Без него оператор
// видит «prompt 11059, ответ 2329» и не понимает, почему 16k-слот не помог:
// worker работал с явным num_ctx=12288 из запроса OpenWebUI.
func TestR1253_TruncationMessageNamesRequestedNCtx(t *testing.T) {
	resetTruncationsR790()
	ResetTruncationNoticesR793()
	truncationNoticeEveryR793 = 0
	t.Cleanup(func() {
		truncationNoticeEveryR793 = time.Minute
		ResetTruncationNoticesR793()
	})
	bus, counter := newCountingBus(t)
	p := &Proxy{eventBus: bus}
	p.noteTruncationR793(TruncationEventR790{
		BackendID: "cppworker-gpu-bundled-agent", Model: "Qwen4",
		Path: "/api/chat", DoneReason: "length",
		PromptTokens: 11059, EvalTokens: 2329, RequestedNCtx: 12288,
	})
	waitEvents(t, counter, 1)
	counter.mu.Lock()
	events := append([]types.Event(nil), counter.events...)
	counter.mu.Unlock()
	if len(events) == 0 || !strings.Contains(events[0].Message, "num_ctx=12288") {
		t.Fatalf("в уведомлении нет клиентского num_ctx: %+v", events)
	}
	if ev := TruncationFieldsR790()["events"]; ev == nil {
		t.Fatal("нет событий в truncations")
	}
}

// TestR793_MismatchDoesNotBlameMaxTokens — R902-fix: воркер отдал
// done_reason=length при eval=62 и клиентском лимите 8192. Цифры не
// подтверждают исчерпание max_tokens, поэтому предупреждение не должно
// советовать увеличивать max_tokens; оно называет backend и предлагает
// проверить окно/профиль/лог.
func TestR793_MismatchDoesNotBlameMaxTokens(t *testing.T) {
	resetTruncationsR790()
	ResetTruncationNoticesR793()
	truncationNoticeEveryR793 = 0
	t.Cleanup(func() {
		truncationNoticeEveryR793 = time.Minute
		ResetTruncationNoticesR793()
	})

	bus, counter := newCountingBus(t)
	p := &Proxy{eventBus: bus}
	p.noteTruncationR793(TruncationEventR790{
		BackendID: "cppworker-gpu-bundled-agent", Model: "Qwen4-35B-A3B-UD-Q4_K_M",
		Path: "/api/chat", DoneReason: "length", PromptTokens: 374, EvalTokens: 62,
		RequestedBudget: 8192,
	})
	waitEvents(t, counter, 1)
	counter.mu.Lock()
	events := append([]types.Event(nil), counter.events...)
	counter.mu.Unlock()
	if len(events) != 1 {
		t.Fatalf("событий = %d, want 1", len(events))
	}
	msg := events[0].Message
	for _, needle := range []string{"не подтверждают", "backend cppworker-gpu-bundled-agent", "num_ctx", "8192"} {
		if !strings.Contains(msg, needle) {
			t.Errorf("в сообщении нет %q: %s", needle, msg)
		}
	}
	if strings.Contains(msg, "Увеличьте max_tokens") {
		t.Errorf("ложный совет при неизрасходованном бюджете: %s", msg)
	}
}

// TestR793_ReasoningOnlyNamesReasoningNotMaxTokens — у ответа нет видимого
// текста, только размышления. Тогда причина — reasoning-бюджет/профиль, а не
// max_tokens клиента; уведомление называет backend и не советует менять
// num_predict.
func TestR793_ReasoningOnlyNamesReasoningNotMaxTokens(t *testing.T) {
	resetTruncationsR790()
	ResetTruncationNoticesR793()
	truncationNoticeEveryR793 = 0
	t.Cleanup(func() {
		truncationNoticeEveryR793 = time.Minute
		ResetTruncationNoticesR793()
	})

	bus, counter := newCountingBus(t)
	p := &Proxy{eventBus: bus}
	body := []byte(`{"model":"m","done":true,"done_reason":"length",` +
		`"prompt_eval_count":374,"eval_count":62,` +
		`"message":{"role":"assistant","content":"","thinking":"long reasoning"}}`)
	reqBody := []byte(`{"model":"m","options":{"num_predict":8192}}`)
	p.noteTruncationFromBodyR793(body, "m", "backend-x", "/api/chat", reqBody)
	waitEvents(t, counter, 1)
	counter.mu.Lock()
	events := append([]types.Event(nil), counter.events...)
	counter.mu.Unlock()
	if len(events) != 1 {
		t.Fatalf("событий = %d, want 1", len(events))
	}
	msg := events[0].Message
	for _, needle := range []string{"внутри размышлений", "backend backend-x", "reasoning"} {
		if !strings.Contains(msg, needle) {
			t.Errorf("в сообщении нет %q: %s", needle, msg)
		}
	}
	if strings.Contains(msg, "Увеличьте max_tokens") {
		t.Errorf("reasoning-only не должен советовать max_tokens: %s", msg)
	}
}

// TestR793_DedupesPerModelPerWindow — одна и та же модель в окне не забивает
// колокольчик: уведомление одно, а в data.repeats_window видно, сколько ещё было.
func TestR793_DedupesPerModelPerWindow(t *testing.T) {
	resetTruncationsR790()
	ResetTruncationNoticesR793()
	truncationNoticeEveryR793 = time.Minute
	t.Cleanup(func() {
		truncationNoticeEveryR793 = time.Minute
		ResetTruncationNoticesR793()
	})

	bus, counter := newCountingBus(t)
	p := &Proxy{eventBus: bus}
	for i := 0; i < 5; i++ {
		p.noteTruncationR793(TruncationEventR790{
			BackendID: "b", Model: "m1", Path: "/api/chat", DoneReason: "length",
			PromptTokens: 100, EvalTokens: 8,
		})
	}
	waitEvents(t, counter, 1)
	time.Sleep(50 * time.Millisecond)
	counter.mu.Lock()
	got := len(counter.events)
	counter.mu.Unlock()
	if got != 1 {
		t.Fatalf("событий = %d, ожидалось 1 (дедупликация по модели в окне)", got)
	}
	if total := TruncationFieldsR790()["total"].(int); total != 5 {
		t.Fatalf("truncations.total = %d, ожидалось 5: учёт идёт по каждому случаю", total)
	}

	// Другая модель — отдельное уведомление.
	p.noteTruncationR793(TruncationEventR790{BackendID: "b", Model: "m2", Path: "/api/chat", DoneReason: "length"})
	waitEvents(t, counter, 2)
	time.Sleep(50 * time.Millisecond)
	counter.mu.Lock()
	got = len(counter.events)
	counter.mu.Unlock()
	if got != 2 {
		t.Fatalf("событий = %d, ожидалось 2: другая модель — другой факт", got)
	}
}

// TestR793_NonStreamBodyDetection — не-стриминговые ответы тоже дают уведомление:
// Ollama-формат (done_reason) и OpenAI-формат (choices[].finish_reason).
func TestR793_NonStreamBodyDetection(t *testing.T) {
	resetTruncationsR790()
	ResetTruncationNoticesR793()
	truncationNoticeEveryR793 = 0
	t.Cleanup(func() {
		truncationNoticeEveryR793 = time.Minute
		ResetTruncationNoticesR793()
	})

	bus, counter := newCountingBus(t)
	p := &Proxy{eventBus: bus}

	p.noteTruncationFromBodyR793([]byte(`{"model":"m","done":true,"done_reason":"length",`+
		`"prompt_eval_count":31,"eval_count":8}`), "m", "bk", "/api/chat", nil)
	waitEvents(t, counter, 1)

	p.noteTruncationFromBodyR793([]byte(`{"choices":[{"message":{"role":"assistant"},"finish_reason":"length"}],`+
		`"usage":{"prompt_tokens":42,"completion_tokens":9}}`), "m2", "bk", "/v1/chat/completions", nil)
	waitEvents(t, counter, 2)

	// Нормальный ответ (stop) не должен давать уведомление.
	p.noteTruncationFromBodyR793([]byte(`{"done":true,"done_reason":"stop","eval_count":17}`), "m3", "bk", "/api/chat", nil)
	p.noteTruncationFromBodyR793([]byte(`{"choices":[{"finish_reason":"stop"}]}`), "m4", "bk", "/v1/chat/completions", nil)
	time.Sleep(50 * time.Millisecond)

	counter.mu.Lock()
	events := append([]types.Event(nil), counter.events...)
	counter.mu.Unlock()
	if len(events) != 2 {
		t.Fatalf("событий = %d, ожидалось 2 (stop не повод для уведомления)", len(events))
	}
	if !strings.Contains(events[0].Message, "31") || !strings.Contains(events[0].Message, "8") {
		t.Errorf("числа Ollama-ответа потеряны: %s", events[0].Message)
	}
	if events[1].Model != "m2" {
		t.Errorf("модель OpenAI-ответа потеряна: %q", events[1].Model)
	}
}

// TestR793_SSELineDetection — строка /v1-стрима с finish_reason=length
// распознаётся (в том числе внутри префикса "data:").
func TestR793_SSELineDetection(t *testing.T) {
	reason, prompt, eval := truncationFromSSELineR793([]byte(`data: {"choices":[{"finish_reason":"length"}],"usage":{"prompt_tokens":123,"completion_tokens":45}}`))
	if reason != "length" {
		t.Fatalf("reason = %q, ожидалось length", reason)
	}
	if prompt != 123 || eval != 45 {
		t.Fatalf("числа = %d/%d, ожидалось 123/45", prompt, eval)
	}
	if r, _, _ := truncationFromSSELineR793([]byte(`data: [DONE]`)); r != "" {
		t.Fatalf("[DONE] распознан как причина %q", r)
	}
	if r, _, _ := truncationFromSSELineR793([]byte(`data: {"choices":[{"finish_reason":"stop"}]}`)); r != "stop" {
		t.Fatalf("stop-кадр разобран неверно: %q", r)
	}
}

// TestR793_NilProxyIsSafe — без прокси/шины учёт идёт, паники нет.
func TestR793_NilProxyIsSafe(t *testing.T) {
	resetTruncationsR790()
	var p *Proxy
	p.noteTruncationR793(TruncationEventR790{DoneReason: "length", Model: "m"})
	if got := TruncationFieldsR790()["total"].(int); got != 1 {
		t.Fatalf("truncations.total = %d, ожидалось 1", got)
	}
	empty := &Proxy{}
	empty.noteTruncationR793(TruncationEventR790{DoneReason: "length", Model: "m2"})
	empty.noteTruncationFromBodyR793(nil, "m2", "b", "/api/chat", nil)
}
