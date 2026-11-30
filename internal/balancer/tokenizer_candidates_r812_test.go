// tokenizer_candidates_r812_test.go — R812 (2026-11-30): «no_tokenizer» был не
// поломкой токенизатора, а неверным выбором узла.
//
// ЖИВОЙ ДЕФЕКТ (bundle 12:47). Балансер выбирал бэкенд по КЭШУ метрик
// (loadedPerSeqNCtx обновляется поллером раз в ~30 с), и на переезде сессии или
// в момент загрузки кэш опережал воркер. Один выбранный узел без реально
// загруженной модели отвечал `source=estimate` — балансер писал
// `reason=no_tokenizer`, хотя на другом узле в это же время `/api/tokenize`
// отвечал за 20–80 мс (`tokens=20989..57130, source=tokenizer`).
//
// ПРАВИЛО, которое проверяется здесь: точное число берётся с ПЕРВОГО узла, у
// которого токенизатор реально дал результат; причины отказов остальных узлов
// сохраняются для журнала, а «узел без модели» называется своим именем
// (model_not_loaded), а не «нет токенизатора».
package balancer

import (
	"strings"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// TestR812_FirstHealthyTokenizerWins — узел без модели не должен блокировать
// точный подсчёт на соседнем узле с той же моделью.
func TestR812_FirstHealthyTokenizerWins(t *testing.T) {
	candidates := []string{"A10-126", "cppworker-gpu"}
	attempts := 0
	n, ok, used, reasons := runTokenizeCandidatesR812(candidates,
		func(id string) string { return "http://" + id },
		func(addr string) (int, bool, string, bool) {
			attempts++
			if strings.Contains(addr, "A10-126") {
				// Кэш балансера считал, что модель тут загружена, — воркер говорит нет.
				return 0, false, "no_tokenizer", false
			}
			return 20989, true, "", true
		})
	if !ok || n != 20989 {
		t.Fatalf("ok=%v n=%d: точный подсчёт на втором узле не принят", ok, n)
	}
	if used != "cppworker-gpu" {
		t.Fatalf("used=%q, ожидался cppworker-gpu", used)
	}
	if len(reasons) != 1 || reasons[0] != "A10-126:model_not_loaded" {
		t.Fatalf("reasons=%v, ожидалось имя причины «узел без модели»", reasons)
	}
	if attempts != 2 {
		t.Fatalf("попыток=%d, ожидалось 2 (первый узел отвергнут, второй дал число)", attempts)
	}
}

// TestR812_TokenizerNoCountIsNotBackendFailure — модель загружена, но токенизатор
// не дал числа: это НЕ «узел без модели», и причина называется отдельно.
func TestR812_TokenizerNoCountIsNotBackendFailure(t *testing.T) {
	_, ok, _, reasons := runTokenizeCandidatesR812([]string{"A"},
		func(string) string { return "http://A" },
		func(string) (int, bool, string, bool) { return 0, false, "no_tokenizer", true })
	if ok {
		t.Fatal("source != tokenizer принят как факт")
	}
	if len(reasons) != 1 || reasons[0] != "A:no_tokenizer" {
		t.Fatalf("reasons=%v, ожидалось A:no_tokenizer (модель загружена)", reasons)
	}
}

// TestR812_NoCandidatesNoPanic — перебирать нечего: честный отказ без паники.
func TestR812_NoCandidatesNoPanic(t *testing.T) {
	if _, ok, used, reasons := runTokenizeCandidatesR812(nil, nil, nil); ok || used != "" || len(reasons) != 0 {
		t.Fatalf("пустой список кандидатов дал ok=%v used=%q reasons=%v", ok, used, reasons)
	}
}

// TestR812_TokenizerHostCacheRespectsTTL — проверенный узел запоминается и
// забывается по TTL (иначе после миграции кэш вёл бы к тому же неверному узлу).
func TestR812_TokenizerHostCacheRespectsTTL(t *testing.T) {
	defer func() { tokenizerHostTTLR812 = time.Minute }()
	tokenizerHostTTLR812 = 50 * time.Millisecond
	tokenizerHostCachePutR812("m", "A")
	if got := tokenizerHostCacheGetR812("m"); got != "A" {
		t.Fatalf("кэш узла-токенизатора = %q, ожидался A", got)
	}
	tokenizerHostCacheDropR812("m")
	if got := tokenizerHostCacheGetR812("m"); got != "" {
		t.Fatalf("после drop кэш = %q, ожидалась пустота", got)
	}
}

// TestR812_UnhealthyBackendNotInHotPath — нездоровый узел не должен попадать в
// перебор токенизатора.
//
// ЖИВОЙ ЗАМЕР (локальный стенд, 14:09:46): в состоянии балансера остался
// `cppworker-cyborg-bundled-agent` со status=unhealthy, и каждый запрос, которому
// нужен точный подсчёт, платил за него 1.5 с + 6 с повтора
// (`cppworker-cyborg-bundled-agent:timeout` в предупреждении). Мёртвый узел не
// источник факта: его отсутствие в кандидатах — это и есть быстрый путь.
func TestR812_UnhealthyBackendNotInHotPath(t *testing.T) {
	p := newGrowthGuardProxyR299()
	p.mu.Lock()
	// Фикстура r299 создаёт bk-1 без явного типа (нулевое значение): здесь нужен
	// именно текстовый бэкенд, иначе фильтр по типу уберёт и его.
	p.backends["bk-1"].Backend.Type = types.BackendTypeLlamaCpp
	p.backends["bk-dead"] = &BackendState{Backend: &types.Backend{
		ID: "bk-dead", Host: "192.168.13.34", Type: types.BackendTypeLlamaCpp, Status: types.StatusUnhealthy}}
	p.backends["bk-gone"] = &BackendState{Backend: &types.Backend{
		ID: "bk-gone", Host: "192.168.13.35", Type: types.BackendTypeLlamaCpp, Status: types.StatusOffline}}
	p.backends["bk-img"] = &BackendState{Backend: &types.Backend{
		ID: "bk-img", Host: "127.0.0.1", Type: types.BackendTypeImage, Status: types.StatusHealthy}}
	p.mu.Unlock()

	got := p.tokenizeCandidatesR812("m")
	for _, id := range got {
		if id == "bk-dead" || id == "bk-gone" {
			t.Fatalf("нездоровый узел %q попал в перебор токенизатора: %v", id, got)
		}
		if id == "bk-img" {
			t.Fatalf("image-узел %q попал в перебор токенизатора: %v", id, got)
		}
	}
	found := false
	for _, id := range got {
		if id == "bk-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("здоровый узел bk-1 потерян: %v", got)
	}
}
