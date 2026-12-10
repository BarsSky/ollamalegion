package balancer

// r869_openai_scenarios_test.go — те же формы A10-126, но по OpenAI-поверхности
// балансера (`/v1/chat/completions`).
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ ФАЙЛ. Это НЕ другой формат тела поверх той же логики: у
// OpenAI-поверхности свой обработчик (handleOpenAIChatCompletions), свой выбор
// бэкенда (selectLlamaCppBackendForModelWithNCtx), свой preflight
// (runInferencePreflight) и свой транспорт с переводом Ollama↔OpenAI. Правки,
// сделанные только для Ollama-пути, здесь не видны — именно так R293-размещение
// когда-то оказалось только в одном из трёх мест выбора.
//
// Клиенты Cline/Roo/openai-python приходят именно сюда, поэтому осмысленное
// поведение обязано совпадать: свободный узел, вмещающий окно, обслуживает
// запрос; рост доводится до факта; известный потолок — терминальный 413 с
// числами, а не бесконечные загрузки.

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestR869_OpenAI_FreeNodeServes — узел-владелец окно не вмещает, соседний
// свободный вмещает: клиент OpenAI обязан получить 200, а не 503.
func TestR869_OpenAI_FreeNodeServes(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "oai-owner", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 8192, TotalVRAMMB: 24000, UsedVRAMMB: 20000,
	})
	w2 := newR869Worker(t, r869WorkerOpts{
		ID: "oai-free", Model: "m1", Loaded: false, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 0,
		LoadDelay: 100 * time.Millisecond,
	})
	h := newR869Harness(t, []*r869Worker{w1, w2})
	h.waitSettled()

	resp := h.chatOpenAI(r869OpenAIBody("m1", 32768, 40000, true),
		map[string]string{"X-Session-ID": "s-oai-free"}, 20*time.Second)
	_, l1, r1, _ := w1.counters()
	_, l2, _, _ := w2.counters()
	t.Logf("status=%d body=%.260s", resp.status, resp.body)
	t.Logf("owner: loads=%d reloads=%d trace=%v", l1, r1, w1.trace())
	t.Logf("free : loads=%d trace=%v", l2, w2.trace())

	if resp.status != http.StatusOK {
		t.Fatalf("status=%d, want 200: свободный узел, вмещающий окно, не использован (%s)", resp.status, clipR869(resp.body, 240))
	}
	if l2 == 0 {
		t.Errorf("свободный узел не загрузил модель (free loads=0)")
	}
	if l1 > 0 || r1 > 0 {
		t.Errorf("владельца трогали (loads=%d reloads=%d), хотя окно он не вмещает", l1, r1)
	}
	// SSE-канал OpenAI должен остаться валидным для клиента: данные + [DONE].
	if !strings.Contains(resp.body, "data:") || !strings.Contains(resp.body, "[DONE]") {
		t.Errorf("ответ не похож на OpenAI SSE: %.240s", resp.body)
	}
}

// TestR869_OpenAI_GrowthOnLoadedNodeServesSecond — владелец сам вмещает окно:
// рост на месте, повтор обслуживается без новой загрузки.
func TestR869_OpenAI_GrowthOnLoadedNodeServesSecond(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "oai-grow", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
		LoadDelay: 150 * time.Millisecond,
	})
	h := newR869Harness(t, []*r869Worker{w1})
	h.waitSettled()

	body := r869OpenAIBody("m1", 32768, 40000, true)
	headers := map[string]string{"X-Session-ID": "s-oai-grow"}
	first := h.chatOpenAI(body, headers, 20*time.Second)
	t.Logf("first=%d growth=%d body=%.200s", first.status, growthAttempts(w1), first.body)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if loaded, _, perSeq := w1.state(); loaded && perSeq >= 32768 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	before := growthAttempts(w1)
	second := h.chatOpenAI(body, headers, 20*time.Second)
	after := growthAttempts(w1)
	_, _, perSeq := w1.state()
	t.Logf("second=%d per_seq=%d growth before=%d after=%d trace=%v", second.status, perSeq, before, after, w1.trace())

	if second.status != http.StatusOK {
		t.Fatalf("повтор после роста: status=%d, want 200 (окно %d)", second.status, perSeq)
	}
	if after != before {
		t.Errorf("второй запрос снова грузил модель (%d -> %d) при окне %d", before, after, perSeq)
	}
	if first.status != http.StatusOK && first.status != http.StatusServiceUnavailable {
		t.Errorf("первый ответ: status=%d, want 200 или 503 с числами", first.status)
	}
}

// TestR869_OpenAI_ClampIsTerminal — воркер принял загрузку, но окно не выросло:
// отказ обязан быть терминальным и с числами, без повторных загрузок.
func TestR869_OpenAI_ClampIsTerminal(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "oai-clamp", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, LoadClamp: 12032, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
		LoadDelay: 50 * time.Millisecond,
	})
	h := newR869Harness(t, []*r869Worker{w1})
	h.waitSettled()

	body := r869OpenAIBody("m1", 32768, 40000, true)
	headers := map[string]string{"X-Session-ID": "s-oai-clamp"}
	var last r869Resp
	for i := 0; i < 3; i++ {
		last = h.chatOpenAI(body, headers, 20*time.Second)
		_, _, perSeq := w1.state()
		t.Logf("attempt %d: status=%d per_seq=%d growth=%d lines=%d body=%.160s",
			i+1, last.status, perSeq, growthAttempts(w1), len(last.lines), last.body)
		// Клиент не имеет права получить «200 и пустоту»: пустой ответ для агента
		// неотличим от «модель ничего не сказала», и он повторяет ход.
		if last.status == 0 {
			t.Fatalf("attempt %d: ответа нет вовсе (таймаут клиента)", i+1)
		}
		if last.status == http.StatusOK && len(last.lines) == 0 {
			t.Fatalf("attempt %d: 200 с пустым телом — клиент не увидит ни ответа, ни причины", i+1)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if growthAttempts(w1) > 2 {
		t.Errorf("загрузок %d при неизменном окне: клиент в цикле", growthAttempts(w1))
	}
	if last.status == http.StatusOK {
		return
	}
	if last.status != http.StatusRequestEntityTooLarge && last.status != http.StatusServiceUnavailable {
		t.Errorf("терминальный отказ: status=%d, want 413/503 с числами", last.status)
	}
	// Отказ обязан называть числа: без них оператор не отличит «окно не влезает»
	// от «балансер сломался». Поля разные у 413 и у 503 от воркера (effective_ceiling,
	// current_n_ctx, max_vram_n_ctx) — принимаем любой машинный формат.
	if !strings.Contains(last.body, "available_context_tokens") && !strings.Contains(last.body, "requiredTokens") &&
		!strings.Contains(last.body, "deferredReason") && !strings.Contains(last.body, "effective_ceiling") &&
		!strings.Contains(last.body, "loaded_n_ctx") {
		t.Errorf("терминальный ответ без чисел: %.240s", last.body)
	}
}

// TestR869_OpenAI_ConcurrentClientsSingleGrowth — три клиента одновременно:
// рост один, обслужены все (или хотя бы один, без зависаний).
func TestR869_OpenAI_ConcurrentClientsSingleGrowth(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "oai-par", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
		LoadDelay: 250 * time.Millisecond,
	})
	h := newR869Harness(t, []*r869Worker{w1})
	h.waitSettled()

	body := r869OpenAIBody("m1", 32768, 40000, true)
	type out struct {
		i    int
		resp r869Resp
	}
	results := make(chan out, 3)
	for i := 0; i < 3; i++ {
		go func(i int) {
			results <- out{i, h.chatOpenAI(body, map[string]string{"X-Session-ID": "s-oai-par"}, 20*time.Second)}
		}(i)
	}
	okCount := 0
	for i := 0; i < 3; i++ {
		r := <-results
		t.Logf("client %d: status=%d body=%.140s", r.i, r.resp.status, r.resp.body)
		if r.resp.status == http.StatusOK {
			okCount++
		}
	}
	growth := growthAttempts(w1)
	_, _, perSeq := w1.state()
	t.Logf("owner: growth=%d per_seq=%d trace=%v", growth, perSeq, w1.trace())
	if growth > 2 {
		t.Errorf("загрузок %d на трёх одновременных клиентов: рост не один", growth)
	}
	// R869: рост занимает доли секунды — ждать его дешевле, чем отдавать 503
	// двум клиентам из трёх (агент на 503 повторяет ход и снова попадает в окно
	// перезагрузки).
	if okCount != 3 {
		t.Errorf("обслужено %d из 3 клиентов (окно %d): ожидание идущей перезагрузки не сработало", okCount, perSeq)
	}
}

// TestR869_OpenAI_CompletionsServed — третий OpenAI-эндпоинт (`/v1/completions`,
// legacy text completion): свой обработчик (handleOpenAICompletion) и другой
// формат ответа (`text`, а не `message`). Проверяем оба режима: JSON и SSE.
func TestR869_OpenAI_CompletionsServed(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "oai-cmpl", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
	})
	h := newR869Harness(t, []*r869Worker{w1})
	h.waitSettled()

	nonStream := `{"model":"m1","prompt":"hello","num_ctx":8192,"max_tokens":32,"stream":false}`
	resp := h.postOpenAI("/v1/completions", nonStream, map[string]string{"X-Session-ID": "s-cmpl-1"}, 15*time.Second)
	t.Logf("non-stream: status=%d body=%.220s", resp.status, resp.body)
	if resp.status != http.StatusOK {
		t.Fatalf("completions non-stream: status=%d, want 200", resp.status)
	}
	if !strings.Contains(resp.body, "text_completion") || !strings.Contains(resp.body, `"text":"answer from oai-cmpl"`) {
		t.Errorf("ответ не похож на text_completion: %.220s", resp.body)
	}

	streamBody := `{"model":"m1","prompt":"hello","num_ctx":8192,"max_tokens":32,"stream":true}`
	resp = h.postOpenAI("/v1/completions", streamBody, map[string]string{"X-Session-ID": "s-cmpl-2"}, 15*time.Second)
	t.Logf("stream: status=%d lines=%d body=%.220s", resp.status, len(resp.lines), resp.body)
	if resp.status != http.StatusOK {
		t.Fatalf("completions stream: status=%d, want 200", resp.status)
	}
	if len(resp.lines) == 0 || !strings.Contains(resp.body, "[DONE]") {
		t.Errorf("SSE-поток пуст или без терминатора: %.220s", resp.body)
	}
}

// TestR869_OpenAI_RequestDuringReloadWaits — запрос пришёл, когда перезагрузка
// окна УЖЕ идёт. Handler-уровень (contextGrowthBlocker) раньше отвечал 503
// «окно не вырастет» и отправлял клиента повторять; теперь он ждёт и обслуживает
// тот же запрос (R869, growthBlockedOrServedR869).
func TestR869_OpenAI_RequestDuringReloadWaits(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "oai-during", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
		// Перезагрузка долгая намеренно: второй запрос обязан прийти ВНУТРИ неё.
		// OpenAI-поверхность растит окно через синхронный /api/models/reload.
		ReloadDelay: 700 * time.Millisecond,
	})
	h := newR869Harness(t, []*r869Worker{w1})
	h.waitSettled()

	body := r869OpenAIBody("m1", 32768, 40000, true)
	type out struct{ resp r869Resp }
	firstCh := make(chan out, 1)
	go func() {
		firstCh <- out{h.chatOpenAI(body, map[string]string{"X-Session-ID": "s-during-1"}, 25*time.Second)}
	}()

	// Дождаться, что перезагрузка реально началась (заявка видна), и только
	// затем слать второй запрос — иначе тест проверял бы гонку старта.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if h.px.nctxReload.IsReloadPending(w1.id, "m1") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !h.px.nctxReload.IsReloadPending(w1.id, "m1") {
		t.Fatal("перезагрузка не началась за 5 с — сценарий не воспроизведён")
	}

	second := h.chatOpenAI(body, map[string]string{"X-Session-ID": "s-during-2"}, 25*time.Second)
	first := <-firstCh
	growth := growthAttempts(w1)
	_, _, perSeq := w1.state()
	t.Logf("first=%d second=%d growth=%d per_seq=%d", first.resp.status, second.status, growth, perSeq)
	t.Logf("second body=%.200s", second.body)
	t.Logf("trace=%v", w1.trace())

	if second.status != http.StatusOK {
		t.Fatalf("запрос во время перезагрузки: status=%d, want 200 (нужно дождаться роста, а не отказывать)", second.status)
	}
	if perSeq < 32768 {
		t.Errorf("окно %d < 32768: запрос не мог быть обслужен", perSeq)
	}
	if growth > 2 {
		t.Errorf("загрузок %d на два запроса: рост не один", growth)
	}
}

// TestR869_OpenAI_NonStreamServes — не-стриминговый OpenAI-запрос (stream=false)
// идёт другим транспортом (proxyRequestLlamaCppNonStream) и обязан вернуть
// валидный JSON-ответ, а не 503/пустоту.
func TestR869_OpenAI_NonStreamServes(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "oai-nostream", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
	})
	h := newR869Harness(t, []*r869Worker{w1})
	h.waitSettled()

	start := time.Now()
	resp := h.chatOpenAI(r869OpenAIBody("m1", 8192, 0, false),
		map[string]string{"X-Session-ID": "s-oai-nonstream"}, 15*time.Second)
	t.Logf("status=%d elapsed=%s body=%.220s", resp.status, time.Since(start).Round(time.Millisecond), resp.body)
	t.Logf("worker trace=%v", w1.trace())
	if resp.status != http.StatusOK {
		t.Fatalf("status=%d, want 200 (не-стриминговый OpenAI)", resp.status)
	}
	if !strings.Contains(resp.body, "chat.completion") || !strings.Contains(resp.body, "choices") {
		t.Errorf("ответ не похож на chat.completion: %.220s", resp.body)
	}
}

// clipR869 — обрезать тело для лога.
func clipR869(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
