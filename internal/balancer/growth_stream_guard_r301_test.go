// growth_stream_guard_r301_test.go — R301 (2026-10-29): стриминговый запрос,
// которому нужно больше окна, чем загружено, больше не уезжает в воркер.
//
// ЖИВОЙ ДЕФЕКТ (стенд 573a03a3, нативный POST /api/chat на :18080, gemma
// загружена 8192 на слот, клиент прислал options.num_ctx=16384):
//
//	HTTP 200 за 0.12 с
//	{"done":false}
//	{"bridge_code":2,"bridge_message":"... requested n_ctx=16384 exceeds model's
//	 effective n_ctx=8192 ..."}
//
// Ни одного числа, ни причины, ни терминального done:true. Эти проверки
// фиксируют три исхода вердикта и то, что обходного пути не осталось.
package balancer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// r301StreamBody — живое тело клиента: стриминг, окно «на всякий случай»
// больше загруженного, промпт крошечный.
const r301StreamBody = `{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":true,"options":{"num_ctx":16384,"num_predict":8}}`

// r301LongStreamBody — тот же стриминг, но промпт физически не влезает в 8192:
// окно нужно вырастить, а стриминговый путь этого не делает.
func r301LongStreamBody() string {
	long := strings.Repeat("подробности предыдущего шага ", 4000) // ~110k символов
	return `{"model":"m","messages":[{"role":"user","content":"` + long + `"}],"stream":true}`
}

// TestR902_ReloadPendingWaitsInsteadOfDefer — R902-fix: если перезагрузка
// этого окна уже идёт, запросу не нужно отвечать 503. Он ждёт single-flight
// reload и обслуживается. Проверяем обе поверхности и оба движка решений
// (legacy и unified): при capacity из фактических слотов это критично, иначе
// пришедший во время роста второй клиент получал context_growth_pending.
func TestR902_ReloadPendingWaitsInsteadOfDefer(t *testing.T) {
	for _, mode := range []string{"0", "1"} {
		t.Run("window_unified="+mode, func(t *testing.T) {
			t.Setenv("LB_WINDOW_UNIFIED", mode)
			for _, streaming := range []bool{true, false} {
				body := declaredLongBodyR493()
				if !streaming {
					body = strings.Replace(body, `"stream":true`, `"stream":false`, 1)
				}
				p := newGrowthGuardProxyR299()
				release, ok := p.nctxReload.BeginExternalReload("bk-1", "m")
				if !ok {
					t.Fatal("не удалось пометить перезагрузку идущей")
				}
				v := p.growthVerdictR301("rid-test", "bk-1", "m", []byte(body), "/api/chat", streaming)
				if !v.WaitReload || v.Defer || v.Grow {
					t.Errorf("streaming=%v: verdict=%+v, want WaitReload only (ждать идущую перезагрузку)", streaming, v)
				}
				if v.ReloadPending != true {
					t.Errorf("streaming=%v: ReloadPending=false в вердикте, хотя reload идёт", streaming)
				}
				release()
			}
		})
	}
}

// TestR301_StreamingServedWithLoadedWindow — окно растить НЕ нужно: промпт
// влезает, клиент просто попросил больше. Обслуживаем, приведя num_ctx к окну
// слота (та же логика, что у политики primary, R83).
func TestR301_StreamingServedWithLoadedWindow(t *testing.T) {
	// R385 (2026-11-01): рост окна на стриминге теперь РАЗРЕШЁН, если модели
	// ничто не мешает. Этот тест проверяет ПРЕЖНЮЮ семантику как fallback —
	// ровно тот путь, который остаётся при выключенном росте
	// (LB_NCTX_GROW_FOR_STREAM=0) или при физической невозможности.
	t.Setenv("LB_NCTX_GROW_FOR_STREAM", "0")
	p := newGrowthGuardProxyR299()

	v := p.growthVerdictR301("rid-test", "bk-1", "m", []byte(r301StreamBody), "/api/chat", true)
	if v.Defer {
		t.Fatalf("промпт влезает в окно: отказ недопустим (needed=%d loaded=%d)", v.Needed, v.Loaded)
	}
	if !v.Served {
		t.Fatal("ожидалось «обслужить с загруженным окном», а не пропуск запроса как есть")
	}
	if !strings.Contains(string(v.Body), `"num_ctx":8192`) {
		t.Fatalf("тело не приведено к окну слота: %s", string(v.Body))
	}
	if strings.Contains(string(v.Body), `"num_ctx":16384`) {
		t.Fatalf("в теле осталось запрошенное клиентом окно: %s", string(v.Body))
	}
}

// TestR301_TransportServesStreamingInsteadOfWorkerError — тот же случай через
// настоящий вход транспорта: preflight обязан вернуть подменённое тело и НЕ
// пропустить запрос дальше с num_ctx больше загруженного.
func TestR301_TransportServesStreamingInsteadOfWorkerError(t *testing.T) {
	// R385: см. комментарий в TestR301_StreamingServedWithLoadedWindow — здесь
	// проверяется fallback при выключенном росте окна.
	t.Setenv("LB_NCTX_GROW_FOR_STREAM", "0")
	p := newGrowthGuardProxyR299()

	body, needsProxy, msg, status := p.preflightNCtxReloadIfNeeded(
		httptest.NewRequest(http.MethodPost, "/api/chat", nil).Context(),
		"bk-1", "m", []byte(r301StreamBody), "/api/chat")
	if !needsProxy || status != http.StatusOK || msg != "" {
		t.Fatalf("needsProxy=%v status=%d msg=%q: стриминг с влезающим промптом должен обслуживаться", needsProxy, status, msg)
	}
	if !strings.Contains(string(body), `"num_ctx":8192`) {
		t.Fatalf("preflight вернул тело без приведения к окну слота: %s", string(body))
	}
}

// TestR301_StreamingRefusedWithNumbersBeforeNetwork — промпт не влезает и окно
// клиент не заявил: отказ с числами ДО сети и ДО воркера (R664, шаг B), а не
// кадр ошибки воркера внутри 200 и не рост под нашу оценку промпта.
func TestR301_StreamingRefusedWithNumbersBeforeNetwork(t *testing.T) {
	// R385: отказ «расти некуда» остаётся ровно для случая, когда рост запрещён
	// или невозможен. Разрешённый рост проверяется в stream_growth_r385_test.go.
	t.Setenv("LB_NCTX_GROW_FOR_STREAM", "0")
	p := newGrowthGuardProxyR299()

	body, needsProxy, msg, status := p.preflightNCtxReloadIfNeeded(
		httptest.NewRequest(http.MethodPost, "/api/chat", nil).Context(),
		"bk-1", "m", []byte(r301LongStreamBody()), "/api/chat")
	if needsProxy {
		t.Fatal("нужно отказать: данные не влезают, окна клиент не заявил")
	}
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413: клиенту нужно «заяви окно», а не «повтори позже»", status)
	}
	if len(body) == 0 {
		t.Fatal("preflight вернул пустое тело: вызывающему нечего отдать клиенту")
	}
	out := parseBodyR664(t, []byte(msg))
	if got := out["error"]; got != contextWindowExhaustedCodeR664 {
		t.Fatalf("error = %v, want %q", got, contextWindowExhaustedCodeR664)
	}
	if toIntR447(out["loaded_window_tokens"]) != 8192 {
		t.Fatalf("loaded_window_tokens = %v, want 8192", out["loaded_window_tokens"])
	}
	if required := toIntR447(out["required_window_tokens"]); required <= 8192 {
		t.Fatalf("required_window_tokens = %d обязано быть больше загруженного окна 8192", required)
	}
}

// TestR301_RefusalBodyKeepsR299Format — тело отказа «подождите» то же, что у
// остальных «отложено» (R291/R299): новый формат не выдумываем, иначе клиент не
// сможет обработать отказ одним правилом.
//
// R664 (шаг B): «отложено» осталось там, где у запроса ЕСТЬ заявка, но путь её
// выполнить не может (рост на стриминге выключен). Случай «заявки нет вовсе» —
// окончательный 413 (см. TestR301_StreamingRefusedWithNumbersBeforeNetwork).
func TestR301_RefusalBodyKeepsR299Format(t *testing.T) {
	t.Setenv("LB_NCTX_GROW_FOR_STREAM", "0")
	p := newGrowthGuardProxyR299()
	body := []byte(strings.Replace(r301LongStreamBody(), `"stream":true`,
		`"stream":true,"options":{"num_ctx":131072}`, 1))

	v := p.growthVerdictR301("rid-test", "bk-1", "m", body, "/api/chat", true)
	if !v.Defer {
		t.Fatalf("ожидался отказ «подождите» (заявка есть, путь её не выполняет): %+v", v)
	}
	rec := httptest.NewRecorder()
	writePreflightDeferredR299(rec, p, "bk-1", "m", body, "/api/chat",
		growthDeferMessageR301("m", v), 30)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	out := rec.Body.String()
	for _, want := range []string{
		`"deferredReason":"context_growth_pending"`,
		`"requiredTokens"`,
		`"loadedWindowTokens":8192`,
		`"activeStreams"`,
		`"reloadPending"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("в теле отказа нет %s: %s", want, out)
		}
	}
}

// TestR301_NonStreamingPathUnchanged — не-стриминговый путь по-прежнему даёт
// preflight'у попробовать вырасти, когда никто не мешает (R299 не сломан).
func TestR301_NonStreamingPathUnchanged(t *testing.T) {
	p := newGrowthGuardProxyR299()

	body := []byte(strings.Replace(r301StreamBody, `"stream":true`, `"stream":false`, 1))
	// R664: заявка клиента при влезающих данных обслуживается сразу (тело к окну
	// слота), окно растёт в фоне — ожидания/отказа нет.
	if v := p.growthVerdictR301("rid-test", "bk-1", "m", body, "/api/chat", false); v.Grow || v.Defer || !v.Served {
		t.Fatalf("R664: ожидалось «обслужить сразу + рост в фоне», получено %+v", v)
	}

	stop := beginClientStreamR271(p, "bk-1", "m")
	defer stop()
	v := p.growthVerdictR301("rid-test", "bk-1", "m", body, "/api/chat", false)
	// R664: обслуживаем сразу, рост — в фоне; активный стрим не повод отказать.
	if v.Defer || v.Grow {
		t.Fatalf("R664: ожидалось «обслужить сразу + рост в фоне», получено %+v", v)
	}
}

// TestR301_BackendWithLoadedModel — проверка ДО очереди не имеет sticky-бэкенда,
// поэтому окно берётся у того, где модель реально загружена (только чтение), и
// при нескольких копиях — у копии с САМЫМ ШИРОКИМ окном.
//
// Живой факт (стенд 146307dd): отказ посчитался по устаревшей меньшей копии и
// назвал loaded=32768, хотя живая копия держала 8192/4096. Отказ не должен
// зависеть от того, какая копия случайно попалась первой.
func TestR301_BackendWithLoadedModel(t *testing.T) {
	p := newGrowthGuardProxyR299()
	if got := p.backendWithLoadedModelR301("m"); got != "bk-1" {
		t.Fatalf("backendWithLoadedModelR301 = %q, want bk-1", got)
	}
	if got := p.backendWithLoadedModelR301("не-загружена"); got != "" {
		t.Fatalf("для незагруженной модели ожидалось пусто, получили %q", got)
	}

	// Вторая копия с более широким окном: выбирается она.
	p.mu.Lock()
	p.backends["bk-wide"] = &BackendState{Backend: &types.Backend{ID: "bk-wide", Host: "127.0.0.1", Status: types.StatusHealthy}}
	p.mu.Unlock()
	p.metricsMgr.mu.Lock()
	p.metricsMgr.llamaMetrics["bk-wide"] = &types.LlamaCppMetrics{
		LoadedModels: []types.LlamaCppModel{{Name: "m", ContextLength: 65536, State: "loaded"}},
	}
	p.metricsMgr.mu.Unlock()
	if got := p.backendWithLoadedModelR301("m"); got != "bk-wide" {
		t.Fatalf("backendWithLoadedModelR301 = %q, want bk-wide (самое широкое окно)", got)
	}
}

// TestR301_StewardNoStreamingBypass — сторож: обход не должен вернуться.
//
// Проверяет ровно то, что было дефектом:
//   - в preflightNCtxReloadIfNeeded стриминговый вердикт считается ДО выхода
//     «координатор выключен», то есть его не обходит ни один путь;
//   - на поверхности :18080 проверка стоит ДО admission-очереди.
func TestR301_StewardNoStreamingBypass(t *testing.T) {
	// R631: слой перезагрузки окна разложен на пять файлов — читаем весь слой
	// (см. nctx_reload_sources_r631_test.go), иначе сторож краснел бы на переносе.
	text := readNCtxReloadSourcesR631(t)
	// Область поиска — сама функция: в файле есть другие «p.nctxReload == nil»
	// (preflightNCtxReloadIfNeededSync и др.), и глобальный Index показал бы не ту.
	fn := strings.Index(text, "func (p *Proxy) preflightNCtxReloadIfNeeded(")
	if fn < 0 {
		t.Fatal("не найдена функция preflightNCtxReloadIfNeeded: разбор сторожевого теста устарел")
	}
	fnBody := text[fn:]
	verdictAt := strings.Index(fnBody, "growthVerdictR301(RequestIDFromContext(ctx), backendID, modelName, bodyBuf, requestPath, true)")
	if verdictAt < 0 {
		t.Fatal("в preflightNCtxReloadIfNeeded нет стримингового вердикта R301 — обход вернулся")
	}
	nilCoordAt := strings.Index(fnBody, "if p.nctxReload == nil {")
	if nilCoordAt < 0 {
		t.Fatal("не найден выход «координатор выключен»: разбор сторожевого теста устарел")
	}
	if verdictAt > nilCoordAt {
		t.Fatal("стриминговый вердикт стоит ПОСЛЕ выхода при выключенном координаторе: часть путей снова обходит guard")
	}

	proxySrc, err := os.ReadFile("proxy.go")
	if err != nil {
		t.Fatalf("read proxy.go: %v", err)
	}
	if !bytes.Contains(proxySrc, []byte("servehttp-before-admission")) {
		t.Fatal("нет проверки ДО admission-очереди на поверхности :18080")
	}
	// R480: вызов ожидания слота переименован (waitForInferenceBackendWithMoveR480),
	// а сам guard обязан по-прежнему стоять ДО него.
	admissionAt := strings.Index(string(proxySrc), "waitForInferenceBackendWithMoveR480(")
	if admissionAt < 0 {
		admissionAt = strings.Index(string(proxySrc), "waitForInferenceBackend(")
	}
	if admissionAt < 0 {
		t.Fatal("не найден вызов unified-очереди в proxy.go: разбор сторожевого теста устарел")
	}
	if strings.Index(string(proxySrc), "servehttp-before-admission") > admissionAt {
		t.Fatal("проверка стоит ПОСЛЕ ожидания слота: клиент снова простоит в очереди впустую")
	}
}

// TestR301_UpstreamBodyCarriesLoadedWindow — сквозная проверка: подменённое
// вердиктом тело обязано ДОЙТИ до воркера.
//
// ЖИВОЙ ДЕФЕКТ (стенд fcef935c, первая сборка R301): вердикт отработал и был
// залогирован (served_with_loaded_window=true, required=16384, loaded=8192), а
// воркер всё равно получил num_ctx=16384 и ответил кодом 2. Причина — ВТОРОЙ
// источник тела в транспорте: нативный путь отправляет translatedBody
// (исходные байты), а preflight правил bodyBuf. Тест смотрит на то, что
// реально ушло на upstream, поэтому ловит именно это.
func TestR301_UpstreamBodyCarriesLoadedWindow(t *testing.T) {
	// R385: сценарий «обслужили загруженным окном» — это fallback; при
	// разрешённом росте окно поднимается перезагрузкой (stream_growth_r385_test.go).
	t.Setenv("LB_NCTX_GROW_FOR_STREAM", "0")
	var mu sync.Mutex
	var upstreamBody []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/chat") {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			upstreamBody = b
			mu.Unlock()
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			_, _ = fmt.Fprint(w, `{"model":"gemma","done":false,"message":{"role":"assistant","content":"привет"}}`+"\n")
			_, _ = fmt.Fprint(w, `{"model":"gemma","done":true,"done_reason":"stop","message":{"role":"assistant","content":""}}`+"\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"count":1,"models":[{"name":"gemma","state":"loaded","context_size":8192}]}`)
	}))
	defer upstream.Close()

	p, _, _ := makeTestLlamaProxy(t, upstream.URL)
	// Загруженное окно — из кэша метрик (там же, где его видит живой стенд).
	p.metricsMgr.mu.Lock()
	p.metricsMgr.llamaMetrics["llama_test"] = &types.LlamaCppMetrics{
		LoadedModels: []types.LlamaCppModel{{Name: "gemma", ContextLength: 8192, State: "loaded"}},
	}
	p.metricsMgr.mu.Unlock()
	if p.nctxReload != nil {
		p.nctxReload.SetLastKnownNCtx("llama_test", 8192)
	}

	body := []byte(`{"model":"gemma","stream":true,"messages":[{"role":"user","content":"hi"}],"options":{"num_ctx":16384,"num_predict":8}}`)
	req := httptest.NewRequest(http.MethodPost, "/api/chat", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	// Маршрутизатор (:18080 ServeHTTP) кладёт имя модели в контекст — без него
	// транспорт не знает, чьё окно проверять (ровно этот путь и тестируем).
	req = req.WithContext(context.WithValue(req.Context(), modelContextKey, "gemma"))
	rec := httptest.NewRecorder()

	if err := p.proxyRequestLlamaCpp(rec, req, "llama_test", body); err != nil {
		t.Fatalf("proxyRequestLlamaCpp вернул ошибку: %v", err)
	}

	mu.Lock()
	got := string(upstreamBody)
	mu.Unlock()
	if got == "" {
		t.Fatal("воркер вообще не получил запрос")
	}
	if strings.Contains(got, `"num_ctx":16384`) {
		t.Fatalf("в воркер ушло запрошенное клиентом окно, а не загруженное: %s", got)
	}
	if !strings.Contains(got, `"num_ctx":8192`) {
		t.Fatalf("в теле для воркера нет окна слота: %s", got)
	}

	out := rec.Body.String()
	if strings.Contains(out, "bridge_code") {
		t.Fatalf("клиенту ушёл кадр ошибки воркера: %s", out)
	}
	if !strings.Contains(out, `"done":true`) {
		t.Fatalf("нет терминального done:true — клиент увидит обрыв: %s", out)
	}
}
