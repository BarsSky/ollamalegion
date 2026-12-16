package balancer

// r869_scenarios_test.go — сценарии R869 из живого разбора A10-126.
//
// КАЖДЫЙ СЦЕНАРИЙ — ФОРМА ЖИВОГО ДЕФЕКТА, а не выдуманная комбинация:
//
//	A10-126: модель загружена с окном 131072 и 43/64 слоями на GPU (VRAM занята
//	соседней моделью). Клиент просит большее окно. Балансер вместо того, чтобы
//	загрузить модель на СОСЕДНЕМ свободном узле (или дождаться роста), ставил
//	запрос в очередь к загруженному узлу и отвечал 503; повтор снова запускал
//	загрузку, хотя окно уже выросло.
//
// Здесь проверяется КОНТРАКТ, а не текущая реализация:
//
//  1. есть узел, который МОЖЕТ вместить нужное окно → туда и обслужить (200);
//  2. узел-владелец сам может вырасти → вырасти и обслужить (или дать
//     отложенный ответ с числами, но СЛЕДУЮЩИЙ запрос обязан обслужиться без
//     новой загрузки);
//  3. рост «сжался» (воркер принял загрузку, окно не выросло) → ограниченное
//     число попыток, дальше терминальный ответ с числами, а не бесконечный цикл;
//  4. обрыв клиента → отмена доходит до воркера;
//  5. сбой загрузки на выбранном узле → переезд, а не 503 без чисел.

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// growthAttempts — сколько раз балансер просил воркер поднять/перезагрузить модель.
func growthAttempts(w *r869Worker) int32 {
	_, loads, reloads, _ := w.counters()
	return loads + reloads
}

// TestR869_A10_GrowthGoesToFreeNode — узел с копией окно не вмещает, соседний
// свободный узел вмещает. Клиент обязан получить 200, а не 503 и не очередь.
func TestR869_A10_GrowthGoesToFreeNode(t *testing.T) {
	// Владелец: загружено 8192, физический потолок 8192 (VRAM занята), свободно 4 ГБ.
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "a10-owner", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 8192, TotalVRAMMB: 24000, UsedVRAMMB: 20000,
	})
	// Сосед: свободен, файл есть, потолок 131072, вся VRAM свободна.
	w2 := newR869Worker(t, r869WorkerOpts{
		ID: "a10-free", Model: "m1", Loaded: false, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 0,
		LoadDelay: 120 * time.Millisecond,
	})
	h := newR869Harness(t, []*r869Worker{w1, w2})
	h.waitSettled()

	resp := h.chat(r869ChatBody("m1", 32768, 40000), map[string]string{"X-Session-ID": "s-a10-free"}, 20*time.Second)
	_, l1, r1, _ := w1.counters()
	_, l2, r2, _ := w2.counters()
	t.Logf("status=%d body=%.260s", resp.status, resp.body)
	t.Logf("owner: loads=%d reloads=%d trace=%v", l1, r1, w1.trace())
	t.Logf("free : loads=%d reloads=%d trace=%v", l2, r2, w2.trace())

	if resp.status != http.StatusOK {
		t.Fatalf("status=%d, want 200: свободный узел, вмещающий окно, не использован (owner loads=%d, free loads=%d)",
			resp.status, l1, l2)
	}
	if l2 == 0 {
		t.Errorf("свободный узел не загрузил модель (free loads=0), запрос ушёл на владельца (owner loads=%d reloads=%d)", l1, r1)
	}
	if l1 > 0 || r1 > 0 {
		t.Errorf("владельца трогали (loads=%d reloads=%d), хотя окно он не вмещает: перезагрузка там бессмысленна", l1, r1)
	}
}

// TestR869_A10_ReloadInPlaceWhenNodeCanGrow — владелец сам вмещает окно и
// свободен: грузить вторую копию незачем (R293). Запрос обслуживается либо сразу,
// либо после роста — но НЕ уходит на соседний узел.
func TestR869_A10_ReloadInPlaceWhenNodeCanGrow(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "grow-owner", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
		LoadDelay: 100 * time.Millisecond,
	})
	w2 := newR869Worker(t, r869WorkerOpts{
		ID: "grow-idle", Model: "m1", Loaded: false, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 0,
	})
	h := newR869Harness(t, []*r869Worker{w1, w2})
	h.waitSettled()

	body := r869ChatBody("m1", 32768, 40000)
	headers := map[string]string{"X-Session-ID": "s-a10-grow"}
	first := h.chat(body, headers, 20*time.Second)
	t.Logf("first=%d body=%.200s", first.status, first.body)

	// Если ответ отложенный — ждём фактического роста и повторяем.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, _, perSeq := w1.state(); perSeq >= 32768 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	_, _, perSeq := w1.state()
	second := h.chat(body, headers, 20*time.Second)

	_, l1, r1, _ := w1.counters()
	_, l2, _, _ := w2.counters()
	t.Logf("owner: per_seq=%d loads=%d reloads=%d trace=%v", perSeq, l1, r1, w1.trace())
	t.Logf("idle : loads=%d trace=%v", l2, w2.trace())
	t.Logf("second=%d body=%.200s", second.status, second.body)

	if l2 > 0 {
		t.Errorf("свободный узел получил копию (loads=%d), хотя владелец сам вмещает окно: лишняя VRAM", l2)
	}
	if second.status != http.StatusOK {
		t.Fatalf("повтор после роста: status=%d, want 200 (окно на владельце %d)", second.status, perSeq)
	}
	if first.status != http.StatusOK && first.status != http.StatusServiceUnavailable {
		t.Errorf("первый ответ: status=%d, want 200 (дождались) или 503 с числами", first.status)
	}
	if perSeq < 32768 {
		t.Errorf("окно на владельце %d, want >= 32768: запрос 32768 не может обслуживаться", perSeq)
	}
}

// TestR869_A10_ClampedGrowthIsBounded — воркер принимает загрузку, но окно не
// растёт (A10: 43/64 слоями, потолок памяти). Балансер не имеет права повторять
// загрузку бесконечно: серия повторов клиента должна упереться в терминальный
// ответ с числами.
func TestR869_A10_ClampedGrowthIsBounded(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "clamp-owner", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, LoadClamp: 12032, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
		LoadDelay: 50 * time.Millisecond,
	})
	h := newR869Harness(t, []*r869Worker{w1})
	h.waitSettled()

	body := r869ChatBody("m1", 32768, 40000)
	headers := map[string]string{"X-Session-ID": "s-a10-clamp"}
	var last r869Resp
	for i := 0; i < 3; i++ {
		last = h.chat(body, headers, 20*time.Second)
		_, _, perSeq := w1.state()
		t.Logf("attempt %d: status=%d per_seq=%d growth_attempts=%d body=%.160s",
			i+1, last.status, perSeq, growthAttempts(w1), last.body)
		time.Sleep(200 * time.Millisecond)
	}
	if growthAttempts(w1) > 2 {
		t.Errorf("перезагрузок %d при сжатом окне: клиент в цикле, каждая попытка снова грузит модель", growthAttempts(w1))
	}
	if last.status == http.StatusOK {
		if _, _, perSeq := w1.state(); perSeq < 32768 {
			t.Errorf("200 при окне %d < 32768: клиент получил ответ, который не влезает в окно", perSeq)
		}
		return
	}
	// Терминальный отказ обязан содержать числа, иначе оператор не поймёт причину.
	if !strings.Contains(last.body, "available_context_tokens") && !strings.Contains(last.body, "requiredTokens") &&
		!strings.Contains(last.body, "deferredReason") {
		t.Errorf("терминальный ответ без чисел: %.240s", last.body)
	}
}

// TestR869_A10_SecondRequestAfterGrowth — рост идёт (загрузка 300 мс), первый
// запрос получает отложенный ответ; после завершения роста ВТОРОЙ запрос обязан
// обслужиться без новой загрузки модели.
func TestR869_A10_SecondRequestAfterGrowth(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "retry-owner", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
		LoadDelay: 300 * time.Millisecond,
	})
	h := newR869Harness(t, []*r869Worker{w1})
	h.waitSettled()

	body := r869ChatBody("m1", 32768, 40000)
	headers := map[string]string{"X-Session-ID": "s-a10-retry"}
	first := h.chat(body, headers, 20*time.Second)
	t.Logf("first=%d growth_attempts=%d body=%.200s", first.status, growthAttempts(w1), first.body)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if loaded, _, perSeq := w1.state(); loaded && perSeq >= 32768 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	before := growthAttempts(w1)
	second := h.chat(body, headers, 20*time.Second)
	after := growthAttempts(w1)
	loaded, _, perSeq := w1.state()
	t.Logf("second=%d body=%.200s", second.status, second.body)
	t.Logf("owner: loaded=%v per_seq=%d growth before=%d after=%d trace=%v", loaded, perSeq, before, after, w1.trace())

	if second.status != http.StatusOK {
		t.Fatalf("второй запрос после роста: status=%d, want 200 (окно %d)", second.status, perSeq)
	}
	if after != before {
		t.Errorf("второй запрос снова грузил модель (%d -> %d) при окне %d: кэш окна не обновился", before, after, perSeq)
	}
}

// TestR869_A10_UnhealthyBackendNotChosen — узел помечен offline: ни выбора, ни
// загрузки на нём быть не должно, даже если он «вмещает окно».
func TestR869_A10_UnhealthyBackendNotChosen(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "off-owner", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
		LoadDelay: 80 * time.Millisecond,
	})
	w2 := newR869Worker(t, r869WorkerOpts{
		ID: "off-dead", Model: "m1", Loaded: false, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 0,
	})
	h := newR869Harness(t, []*r869Worker{w1, w2}, func(cfg *types.LoadBalancerConfig) {
		for i := range cfg.Backends {
			if cfg.Backends[i].ID == "off-dead" {
				cfg.Backends[i].Status = types.StatusOffline
			}
		}
	})
	h.waitSettled()

	body := r869ChatBody("m1", 32768, 40000)
	headers := map[string]string{"X-Session-ID": "s-off-1"}
	first := h.chat(body, headers, 20*time.Second)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, _, perSeq := w1.state(); perSeq >= 32768 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	second := h.chat(body, headers, 20*time.Second)
	_, l2, r2, _ := w2.counters()
	t.Logf("first=%d second=%d offline: loads=%d reloads=%d trace=%v", first.status, second.status, l2, r2, w2.trace())
	if l2 > 0 || r2 > 0 {
		t.Errorf("offline-узел получил операции: loads=%d reloads=%d", l2, r2)
	}
	if second.status != http.StatusOK {
		t.Errorf("повтор при offline-соседе: status=%d, want 200 (окно выросло на живом узле)", second.status)
	}
}

// TestR869_A10_ConcurrentClientsSingleGrowth — три клиента одновременно просят
// 32768. Рост должен быть ОДИН: параллельные загрузки одной модели воркер
// отменяют друг друга («model load aborted by user»), и все три клиента
// остаются ни с чем.
func TestR869_A10_ConcurrentClientsSingleGrowth(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "par-owner", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
		LoadDelay: 250 * time.Millisecond,
	})
	h := newR869Harness(t, []*r869Worker{w1})
	h.waitSettled()

	body := r869ChatBody("m1", 32768, 40000)
	type out struct {
		i    int
		resp r869Resp
	}
	results := make(chan out, 3)
	for i := 0; i < 3; i++ {
		go func(i int) {
			results <- out{i, h.chat(body, map[string]string{"X-Session-ID": "s-par"}, 20*time.Second)}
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
	t.Logf("owner: growth_attempts=%d per_seq=%d trace=%v", growth, perSeq, w1.trace())

	if growth != 1 {
		t.Errorf("загрузок %d на трёх одновременных клиентов: рост не один (dedup не работает)", growth)
	}
	// R869: ожидание роста — ОДНА функция для обеих поверхностей
	// (serveAfterGrowthWaitR869), поэтому все три клиента обслуживаются, как на
	// OpenAI-пути. Раньше третий получал 503 «окно не вырастет» при росте за 300 мс.
	if okCount != 3 {
		t.Errorf("обслужено %d из 3 клиентов (окно %d): ожидание роста не сработало", okCount, perSeq)
	}
}

// TestR902_ConcurrentGrowthWithModelSlotsCapacity — тот же сценарий R869, но
// capacity берётся из фактических слотов модели. При одном слоте (у Qwen3.8/
// модели с parallel=1) балансер пропускает одного клиента; остальные обязаны
// дождаться single-flight роста, а не получить 503 context_growth_pending.
// Проверяем оба типа бэкенда: один слот и два слота.
func TestR902_ConcurrentGrowthWithModelSlotsCapacity(t *testing.T) {
	t.Setenv("LB_CAPACITY_FROM_MODEL_SLOTS", "true")
	for _, slots := range []int{1, 2} {
		t.Run(fmt.Sprintf("slots=%d", slots), func(t *testing.T) {
			w1 := newR869Worker(t, r869WorkerOpts{
				ID: "par-owner", Model: "m1", Loaded: true, PerSeq: 8192,
				Slots: slots, GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
				LoadDelay: 250 * time.Millisecond,
			})
			h := newR869Harness(t, []*r869Worker{w1})
			h.waitSettled()

			body := r869ChatBody("m1", 32768, 40000)
			type result struct {
				i          int
				statusCode int
			}
			results := make(chan result, 3)
			for i := 0; i < 3; i++ {
				go func(i int) {
					resp := h.chat(body, map[string]string{"X-Session-ID": "s-par-r902"}, 20*time.Second)
					results <- result{i, resp.status}
				}(i)
			}
			okCount := 0
			for i := 0; i < 3; i++ {
				r := <-results
				t.Logf("client %d: status=%d", r.i, r.statusCode)
				if r.statusCode == http.StatusOK {
					okCount++
				}
			}
			if growth := growthAttempts(w1); growth != 1 {
				t.Errorf("загрузок = %d, want 1: single-flight рост должен быть один", growth)
			}
			if okCount != 3 {
				t.Errorf("обслужено %d из 3 клиентов при slots=%d (capacity из модели): ожидание роста сломано", okCount, slots)
			}
		})
	}
}

// TestR869_A10_GarbageUpstreamStream — воркер отдаёт мусор вместо NDJSON.
// Клиент обязан получить терминальный ответ (ошибку или кадр done), а не
// молчание до своего таймаута.
func TestR869_A10_GarbageUpstreamStream(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "garbage-owner", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
	})
	w1.setChatMode("garbage")
	h := newR869Harness(t, []*r869Worker{w1})
	h.waitSettled()

	start := time.Now()
	resp := h.chat(r869ChatBody("m1", 8192, 0), map[string]string{"X-Session-ID": "s-garbage"}, 10*time.Second)
	elapsed := time.Since(start)
	t.Logf("status=%d elapsed=%s body=%.200s", resp.status, elapsed.Round(time.Millisecond), resp.body)

	if resp.status == 0 {
		t.Fatalf("клиент не получил ответа вовсе (таймаут): мусор upstream не превращён в ошибку")
	}
	if elapsed > 5*time.Second {
		t.Errorf("ответ занял %s: клиент ждал вместо терминального отказа", elapsed.Round(time.Millisecond))
	}
	if resp.status == http.StatusOK {
		terminal := false
		for _, l := range resp.lines {
			if strings.Contains(l, `"done":true`) || strings.Contains(l, `"error"`) {
				terminal = true
				break
			}
		}
		if !terminal {
			t.Errorf("200 без терминального кадра: %.200s", resp.body)
		}
	}
}

// TestR869_A10_LoadFailureFailsOver — свободный узел не смог загрузить модель
// (500). Балансер обязан либо обслужить на владельце (рост), либо ответить
// отказом С ЧИСЛАМИ, но не молчать и не оставлять клиента без ответа.
func TestR869_A10_LoadFailureFailsOver(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "fail-owner", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
		LoadDelay: 80 * time.Millisecond,
	})
	w2 := newR869Worker(t, r869WorkerOpts{
		ID: "fail-free", Model: "m1", Loaded: false, PerSeq: 8192,
		GGUFMax: 8192, TotalVRAMMB: 24000, UsedVRAMMB: 0,
	})
	w2.failNextLoads(10)
	h := newR869Harness(t, []*r869Worker{w1, w2})
	h.waitSettled()

	start := time.Now()
	resp := h.chat(r869ChatBody("m1", 32768, 40000), map[string]string{"X-Session-ID": "s-fail-1"}, 20*time.Second)
	_, l1, _, _ := w1.counters()
	_, l2, _, _ := w2.counters()
	t.Logf("status=%d elapsed=%s owner(loads=%d) free(loads=%d)", resp.status, time.Since(start).Round(time.Millisecond), l1, l2)
	t.Logf("trace owner=%v free=%v", w1.trace(), w2.trace())
	t.Logf("body=%.260s", resp.body)

	if resp.status == 0 {
		t.Fatalf("клиент не получил ответа: сбой загрузки не обработан")
	}
	if resp.status != http.StatusOK && resp.status != http.StatusServiceUnavailable &&
		resp.status != http.StatusRequestEntityTooLarge {
		t.Errorf("status=%d: сбой загрузки должен давать 200/503/413 с причиной", resp.status)
	}
	if resp.status != http.StatusOK && resp.body == "" {
		t.Errorf("отказ без тела: оператор не увидит причину")
	}
}

// TestR869_A10_OllamaNonStreamServes — не-стриминговый Ollama-запрос
// (`/api/chat` с `stream:false`) идёт ДРУГИМ транспортом
// (proxyRequestLlamaCppNonStream) и обязан вернуть валидный JSON-ответ.
func TestR869_A10_OllamaNonStreamServes(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "ns-ollama", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
	})
	h := newR869Harness(t, []*r869Worker{w1})
	h.waitSettled()

	start := time.Now()
	resp := h.chat(r869ChatBodyStream("m1", 8192, 0, false),
		map[string]string{"X-Session-ID": "s-ns-ollama"}, 15*time.Second)
	t.Logf("status=%d elapsed=%s body=%.220s trace=%v",
		resp.status, time.Since(start).Round(time.Millisecond), resp.body, w1.trace())
	if resp.status != http.StatusOK {
		t.Fatalf("status=%d, want 200 (не-стриминговый Ollama)", resp.status)
	}
	if !strings.Contains(resp.body, `"done":true`) || !strings.Contains(resp.body, "answer from ns-ollama") {
		t.Errorf("ответ не похож на Ollama chat completion: %.220s", resp.body)
	}
}

// TestR869_A10_OllamaNonStreamGrowth — не-стриминговый запрос с окном больше
// загруженного: рост на месте, повтор обслуживается без новой загрузки.
func TestR869_A10_OllamaNonStreamGrowth(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "ns-grow", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
		LoadDelay: 150 * time.Millisecond,
	})
	h := newR869Harness(t, []*r869Worker{w1})
	h.waitSettled()

	body := r869ChatBodyStream("m1", 32768, 40000, false)
	headers := map[string]string{"X-Session-ID": "s-ns-grow"}
	first := h.chat(body, headers, 25*time.Second)
	_, _, perSeq := w1.state()
	t.Logf("first=%d per_seq=%d growth=%d body=%.200s", first.status, perSeq, growthAttempts(w1), first.body)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if loaded, _, per := w1.state(); loaded && per >= 32768 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	before := growthAttempts(w1)
	second := h.chat(body, headers, 25*time.Second)
	after := growthAttempts(w1)
	_, _, perSeq = w1.state()
	t.Logf("second=%d per_seq=%d growth before=%d after=%d trace=%v", second.status, perSeq, before, after, w1.trace())

	if second.status != http.StatusOK {
		t.Fatalf("повтор после роста: status=%d, want 200 (окно %d)", second.status, perSeq)
	}
	if after != before {
		t.Errorf("второй запрос снова грузил модель (%d -> %d) при окне %d", before, after, perSeq)
	}
	if first.status != http.StatusOK && first.status != http.StatusServiceUnavailable &&
		first.status != http.StatusRequestEntityTooLarge {
		t.Errorf("первый ответ: status=%d, want 200/503/413 с числами", first.status)
	}
}

// TestR869_A10_ClientCancelReleasesBackend — клиент оборвал запрос: балансер
// обязан отменить upstream, иначе воркер считает токены в пустоту и держит слот.
func TestR869_A10_ClientCancelReleasesBackend(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "cancel-owner", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
	})
	w1.setChatMode("hang")
	h := newR869Harness(t, []*r869Worker{w1})
	h.waitSettled()

	_ = h.chat(r869ChatBody("m1", 8192, 0), nil, 700*time.Millisecond)
	time.Sleep(2 * time.Second)
	if n := w1.cancellations(); n == 0 {
		t.Errorf("после обрыва клиента upstream не отменён (cancel=0): генерация продолжается в пустоту")
	}
	w1.setChatMode("")
	resp := h.chat(r869ChatBody("m1", 8192, 0), map[string]string{"X-Session-ID": "s-cancel-2"}, 10*time.Second)
	if resp.status != http.StatusOK {
		t.Errorf("запрос после отмены: status=%d, want 200 (слот не освободился)", resp.status)
	}
}
