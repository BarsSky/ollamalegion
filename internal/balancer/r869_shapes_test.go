package balancer

// r869_shapes_test.go — R869: формы A10, которых не было в первом наборе.
//
//  1. parallel>1 — окно делится между слотами: клиентское число «на клиента»
//     должно превратиться в суммарное окно × слоты, иначе модель поднимается с
//     окном вдвое меньше нужного (R466/R504).
//  2. Копия с БОЛЬШИМ окном уже загружена на соседнем узле — запрос обязан уйти
//     туда, а не растить окно на узле с меньшим (R118.5).
//  3. Узел-владелец окно не вмещает, сосед вмещает и уже загружен меньшим —
//     размещение с ростом на соседе (R293 + R869).
//  4. /api/generate — третья поверхность Ollama (свой формат тела и ответа).

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestR869_Parallel2_GrowsTotalWindow — два слота: «32768 на клиента» значит
// 65536 суммарно, и после роста модель обязана отдавать 32768 на слот.
func TestR869_Parallel2_GrowsTotalWindow(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "par-owner2", Model: "m1", Loaded: true, PerSeq: 8192, Slots: 2,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
		LoadDelay: 120 * time.Millisecond,
	})
	h := newR869Harness(t, []*r869Worker{w1})
	h.waitSettled()

	body := r869ChatBody("m1", 32768, 40000)
	headers := map[string]string{"X-Session-ID": "s-par2"}
	first := h.chat(body, headers, 25*time.Second)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if loaded, _, perSeq := w1.state(); loaded && perSeq >= 32768 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	_, _, perSeq := w1.state()
	slots := w1.slotsNow()
	before := growthAttempts(w1)
	second := h.chat(body, headers, 25*time.Second)
	after := growthAttempts(w1)
	t.Logf("first=%d second=%d per_seq=%d slots=%d total=%d growth before=%d after=%d",
		first.status, second.status, perSeq, slots, perSeq*slots, before, after)
	t.Logf("trace=%v", w1.trace())

	if perSeq != 32768 {
		t.Fatalf("окно на слот = %d, want 32768 (клиент просил 32768 при 2 слотах)", perSeq)
	}
	if total := perSeq * slots; total != 65536 {
		t.Errorf("суммарное окно = %d, want 65536 (32768 × 2 слота)", total)
	}
	if second.status != http.StatusOK {
		t.Errorf("повтор при 2 слотах: status=%d, want 200", second.status)
	}
	if after != before {
		t.Errorf("повтор снова грузил модель (%d -> %d) при окне %d на слот", before, after, perSeq)
	}
}

// TestR869_BiggerCopyOnNeighbourChosen — та же модель уже загружена на соседе с
// окном 32768, у владельца 8192: запрос 32768 обязан уйти на соседа без роста.
func TestR869_BiggerCopyOnNeighbourChosen(t *testing.T) {
	small := newR869Worker(t, r869WorkerOpts{
		ID: "copy-small", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 8192, TotalVRAMMB: 24000, UsedVRAMMB: 20000,
	})
	big := newR869Worker(t, r869WorkerOpts{
		ID: "copy-big", Model: "m1", Loaded: true, PerSeq: 32768,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 8000,
	})
	h := newR869Harness(t, []*r869Worker{small, big})
	h.waitSettled()

	resp := h.chat(r869ChatBody("m1", 32768, 40000),
		map[string]string{"X-Session-ID": "s-copy-big"}, 20*time.Second)
	_, l1, r1, _ := small.counters()
	_, l2, r2, _ := big.counters()
	t.Logf("status=%d small(loads=%d reloads=%d) big(loads=%d reloads=%d)",
		resp.status, l1, r1, l2, r2)
	t.Logf("small trace=%v", small.trace())
	t.Logf("big trace=%v", big.trace())

	if resp.status != http.StatusOK {
		t.Fatalf("status=%d, want 200: копия с окном 32768 уже загружена", resp.status)
	}
	if l1 > 0 || r1 > 0 {
		t.Errorf("узкий узел трогали (loads=%d reloads=%d), хотя рядом готовая копия с нужным окном", l1, r1)
	}
	if chats, _, _, _ := big.counters(); chats == 0 {
		t.Errorf("запрос не дошёл до узла с окном 32768")
	}
}

// TestR869_PlacementGrowthOnNeighbour — владелец окно не вмещает (потолок 8192),
// сосед вмещает и уже загружен с меньшим окном: рост должен произойти на соседе,
// а не на владельце.
func TestR869_PlacementGrowthOnNeighbour(t *testing.T) {
	owner := newR869Worker(t, r869WorkerOpts{
		ID: "grow-own", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 8192, TotalVRAMMB: 24000, UsedVRAMMB: 20000,
	})
	alt := newR869Worker(t, r869WorkerOpts{
		ID: "grow-alt", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
		ReloadDelay: 100 * time.Millisecond, LoadDelay: 100 * time.Millisecond,
	})
	h := newR869Harness(t, []*r869Worker{owner, alt})
	h.waitSettled()

	resp := h.chat(r869ChatBody("m1", 32768, 40000),
		map[string]string{"X-Session-ID": "s-grow-alt"}, 25*time.Second)
	_, ol, or, _ := owner.counters()
	_, al, ar, _ := alt.counters()
	t.Logf("status=%d owner(loads=%d reloads=%d) alt(loads=%d reloads=%d)", resp.status, ol, or, al, ar)
	t.Logf("owner trace=%v", owner.trace())
	t.Logf("alt trace=%v", alt.trace())

	if resp.status != http.StatusOK {
		t.Fatalf("status=%d, want 200: сосед вмещает окно и его можно поднять", resp.status)
	}
	if ol > 0 || or > 0 {
		t.Errorf("владельца трогали (loads=%d reloads=%d) при потолке 8192 — рост там невозможен", ol, or)
	}
	if al+ar == 0 {
		t.Errorf("сосед не поднимал окно (loads=%d reloads=%d), хотя запрос обслужен", al, ar)
	}
	if _, _, perSeq := alt.state(); perSeq < 32768 {
		t.Errorf("окно на соседе = %d, want >= 32768", perSeq)
	}
}

// TestR869_GenerateSurfaceServesAndGrows — /api/generate: свой формат тела
// (`prompt`) и ответа (`response`), та же логика окна.
func TestR869_GenerateSurfaceServesAndGrows(t *testing.T) {
	w1 := newR869Worker(t, r869WorkerOpts{
		ID: "gen-owner", Model: "m1", Loaded: true, PerSeq: 8192,
		GGUFMax: 131072, TotalVRAMMB: 24000, UsedVRAMMB: 4000,
		LoadDelay: 100 * time.Millisecond,
	})
	h := newR869Harness(t, []*r869Worker{w1})
	h.waitSettled()

	small := h.generate(r869GenerateBody("m1", 8192, 0, true), map[string]string{"X-Session-ID": "s-gen-1"}, 15*time.Second)
	t.Logf("small status=%d body=%.200s", small.status, small.body)
	if small.status != http.StatusOK {
		t.Fatalf("generate (маленькое окно): status=%d, want 200", small.status)
	}
	if !strings.Contains(small.body, "answer from gen-owner") {
		t.Errorf("ответ generate не содержит ответа воркера: %.200s", small.body)
	}

	big := r869GenerateBody("m1", 32768, 40000, true)
	headers := map[string]string{"X-Session-ID": "s-gen-2"}
	first := h.generate(big, headers, 25*time.Second)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if loaded, _, perSeq := w1.state(); loaded && perSeq >= 32768 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	before := growthAttempts(w1)
	second := h.generate(big, headers, 25*time.Second)
	after := growthAttempts(w1)
	_, _, perSeq := w1.state()
	t.Logf("first=%d second=%d per_seq=%d growth before=%d after=%d", first.status, second.status, perSeq, before, after)
	t.Logf("trace=%v", w1.trace())

	if second.status != http.StatusOK {
		t.Fatalf("generate после роста: status=%d, want 200 (окно %d)", second.status, perSeq)
	}
	if perSeq < 32768 {
		t.Errorf("окно после роста = %d, want >= 32768", perSeq)
	}
	if after != before {
		t.Errorf("второй generate снова грузил модель (%d -> %d)", before, after)
	}
}
