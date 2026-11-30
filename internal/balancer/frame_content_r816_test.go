// frame_content_r816_test.go — R816 (2026-11-30): сторож тишины не должен
// принимать prefill за зависший upstream.
//
// ЖИВОЙ ДЕФЕКТ (ASTRA-I9, 10:59–11:21, ×14 за час). Воркер присылал первый кадр
// сразу (131 байт: model/created_at, без содержания), дальше шёл prefill промпта
// на 65k токенов при 13/32 слоёв на GPU. Сторож считал поток «начатым» и рвал
// ЖИВУЮ генерацию через 300 с: в журнале балансера `prefill=false,
// bytes_forwarded=131`, у воркера `stream broken … tokens_sent=0`, у клиента —
// обрыв вместо медленного ответа.
//
// ПРАВИЛО R816: пока не пришёл СОДЕРЖАТЕЛЬНЫЙ кадр, тишина меряется порогом
// prefill (по умолчанию выключен); порог середины стрима — только после него.
package balancer

import (
	"testing"
	"time"
)

// TestR816FrameHasContent — какой кадр считается содержательным.
func TestR816FrameHasContent(t *testing.T) {
	cases := []struct {
		name string
		line string
		want bool
	}{
		{"первый кадр Ollama без текста", `{"model":"m","created_at":"2026-11-30T10:59:49Z","message":{"role":"assistant","content":""},"done":false}`, false},
		{"пустой content и пустой thinking", `{"message":{"role":"assistant","content":"","thinking":""},"done":false}`, false},
		{"текст пошёл", `{"message":{"role":"assistant","content":"Меню"},"done":false}`, true},
		{"рассуждение пошло", `{"message":{"role":"assistant","content":"","thinking":"Сначала"},"done":false}`, true},
		{"инструменты", `{"message":{"role":"assistant","tool_calls":[{"function":{"name":"x"}}]},"done":false}`, true},
		{"только метаданные done", `{"model":"m","done":true,"done_reason":"stop"}`, false},
		{"OpenAI delta без текста", `data: {"choices":[{"delta":{"role":"assistant"},"index":0}]}`, false},
		{"OpenAI delta с текстом", `data: {"choices":[{"delta":{"content":"При"},"index":0}]}`, true},
		{"пустая строка", ``, false},
	}
	for _, c := range cases {
		if got := frameHasContentR816([]byte(c.line)); got != c.want {
			t.Errorf("%s: frameHasContent(%q) = %v, ожидалось %v", c.name, c.line, got, c.want)
		}
	}
}

// TestR816PrefillSilenceIsNotAStall — тишина после метаданного кадра не рвёт
// стрим, даже если она дольше порога середины стрима.
//
// КОНТРФАКТУАЛЬНОСТЬ: на прежнем коде (sawData вместо sawContent) этот сторож
// срабатывал — именно так обрывались живые ответы на ASTRA-I9.
func TestR816PrefillSilenceIsNotAStall(t *testing.T) {
	// Порог prefill выключен (как в проде по умолчанию): prefill ждём сколько нужно.
	w := newStreamStallWatch(50*time.Millisecond, 0, nil)
	w.Touch() // пришёл ПЕРВЫЙ кадр — метаданные, без содержания

	if ev, fired := w.check(); fired {
		t.Fatalf("сторож сработал на prefill: %+v — это и был обрыв живого ответа", ev)
	}

	// Даже спустя время много больше порога середины стрима.
	w.mu.Lock()
	w.last = time.Now().Add(-time.Hour)
	w.mu.Unlock()
	if ev, fired := w.check(); fired {
		t.Fatalf("сторож сработал на часовой prefill: %+v", ev)
	}

	// Пошёл текст — теперь тишина действительно повод рвать.
	w.TouchContent()
	w.mu.Lock()
	w.last = time.Now().Add(-time.Hour)
	w.mu.Unlock()
	ev, fired := w.check()
	if !fired {
		t.Fatal("после начала генерации часовая тишина не считается зависанием")
	}
	if ev.prefill {
		t.Fatalf("срабатывание названо prefill, хотя текст уже шёл: %+v", ev)
	}
	if !ev.contentSeen {
		t.Fatalf("в событии не отмечено, что содержание уже приходило: %+v", ev)
	}
}

// TestR816PrefillLimitStillWorks — если оператор ВКЛЮЧИЛ порог prefill, он
// действует: «ждать вечно» включается осознанно, а не по умолчанию.
func TestR816PrefillLimitStillWorks(t *testing.T) {
	w := newStreamStallWatch(0, 20*time.Millisecond, nil)
	w.Touch() // метаданные без содержания
	w.mu.Lock()
	w.last = time.Now().Add(-time.Second)
	w.mu.Unlock()

	ev, fired := w.check()
	if !fired {
		t.Fatal("включённый порог prefill не сработал")
	}
	if !ev.prefill {
		t.Fatalf("событие не названо prefill: %+v", ev)
	}
	if ev.contentSeen {
		t.Fatalf("contentSeen=true там, где содержания не было: %+v", ev)
	}
}
