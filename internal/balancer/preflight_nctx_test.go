// preflight_nctx_test.go — unit-тесты для preflight n_ctx check.
package balancer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// ============================================================
// EstimatePromptTokens
// ============================================================

func TestEstimatePromptTokens_Empty(t *testing.T) {
	if got := EstimatePromptTokens(""); got != 0 {
		t.Errorf("expected 0 for empty prompt, got %d", got)
	}
}

func TestEstimatePromptTokens_OneRune(t *testing.T) {
	// 1 rune → 1 token (минимум 1).
	if got := EstimatePromptTokens("a"); got != 1 {
		t.Errorf("expected 1 for single rune, got %d", got)
	}
}

func TestEstimatePromptTokens_HundredChars(t *testing.T) {
	// R66: 100 ASCII-букв → 50 токенов (2 символа/токен), а не 25.
	//
	// Прежнее ожидание (25) фиксировало эвристику «4 символа на токен»,
	// которая ЗАНИЖАЛА счёт на всех восьми измеренных словарях
	// (scripts/vocab_bpe_probe.js: реальная плотность латиницы 2.23-2.49
	// руны/токен). Для preflight занижение означает «prompt влезает», хотя
	// он не влезает — то есть пропуск запроса за границу n_ctx.
	prompt := strings.Repeat("a", 100)
	if got := EstimatePromptTokens(prompt); got != 50 {
		t.Errorf("expected 50 for 100 ascii chars, got %d", got)
	}
}

func TestEstimatePromptTokens_Cyrillic(t *testing.T) {
	// R66: 100 кириллических рун → 100 токенов (1 символ = 1 токен).
	//
	// Измерения: qwen2/llama-bpe/deepseek/command-r/gpt-neox дают 1.21-1.32
	// руны на токен для кириллицы, gpt-2 — ровно 1.0, и только gemma-4
	// доходит до 2.12. Оценка берёт худший измеренный случай, чтобы не
	// занижать (прежнее ожидание 25 занижало вчетверо).
	prompt := strings.Repeat("я", 100)
	got := EstimatePromptTokens(prompt)
	if got != 100 {
		t.Errorf("expected 100 for 100 cyrillic runes, got %d", got)
	}
	// Инвариант: оценка кириллицы не может быть меньше оценки латиницы той же
	// длины в рунах (кириллица упаковывается не плотнее).
	latin := EstimatePromptTokens(strings.Repeat("a", 100))
	if got < latin {
		t.Errorf("кириллица (%d) оценена ниже латиницы (%d) при равной длине в рунах", got, latin)
	}
}

// ============================================================
// ExtractRequestMeta
// ============================================================

func TestExtractRequestMeta_OllamaChat(t *testing.T) {
	body := []byte(`{
		"model": "gemma-4-E4B-it-Q4_K_M",
		"messages": [
			{"role":"system","content":"You are helpful"},
			{"role":"user","content":"hello world"}
		],
		"options":{"num_ctx":16384,"num_predict":512}
	}`)
	meta := ExtractRequestMeta(body, "/api/chat")
	if meta == nil {
		t.Fatal("expected meta, got nil")
	}
	if meta.ModelName != "gemma-4-E4B-it-Q4_K_M" {
		t.Errorf("wrong model: %s", meta.ModelName)
	}
	if meta.RequestedNCtxOverride != 16384 {
		t.Errorf("wrong num_ctx: %d", meta.RequestedNCtxOverride)
	}
	if meta.RequestedNPredict != 512 {
		t.Errorf("wrong num_predict: %d", meta.RequestedNPredict)
	}
	if meta.HasTools {
		t.Error("HasTools should be false")
	}
	if meta.EstimatedPromptTokens == 0 {
		t.Error("expected non-zero EstimatedPromptTokens")
	}
}

func TestExtractRequestMeta_OllamaGenerate(t *testing.T) {
	body := []byte(`{
		"model":"gemma-4",
		"prompt":"Explain quantum physics",
		"system":"You are a physicist",
		"options":{"num_ctx":8192}
	}`)
	meta := ExtractRequestMeta(body, "/api/generate")
	if meta == nil {
		t.Fatal("expected meta, got nil")
	}
	if meta.ModelName != "gemma-4" {
		t.Errorf("wrong model: %s", meta.ModelName)
	}
	if meta.RequestedNCtxOverride != 8192 {
		t.Errorf("wrong num_ctx: %d", meta.RequestedNCtxOverride)
	}
	if meta.EstimatedPromptTokens == 0 {
		t.Error("expected non-zero EstimatedPromptTokens")
	}
}

func TestExtractRequestMeta_OpenAIChat_WithTools(t *testing.T) {
	body := []byte(`{
		"model":"gpt-oss-120b",
		"messages":[{"role":"user","content":"hi"}],
		"tools":[{"type":"function","function":{"name":"search"}}],
		"max_tokens":2048
	}`)
	meta := ExtractRequestMeta(body, "/v1/chat/completions")
	if meta == nil {
		t.Fatal("expected meta, got nil")
	}
	if meta.ModelName != "gpt-oss-120b" {
		t.Errorf("wrong model: %s", meta.ModelName)
	}
	if !meta.HasTools {
		t.Error("HasTools should be true")
	}
	if meta.RequestedNPredict != 2048 {
		t.Errorf("wrong max_tokens: %d", meta.RequestedNPredict)
	}
}

func TestExtractRequestMeta_UnknownPath(t *testing.T) {
	body := []byte(`{"foo":"bar"}`)
	if meta := ExtractRequestMeta(body, "/api/tags"); meta != nil {
		t.Errorf("expected nil for unknown path, got %+v", meta)
	}
}

func TestExtractRequestMeta_InvalidJSON(t *testing.T) {
	body := []byte(`not json`)
	if meta := ExtractRequestMeta(body, "/api/chat"); meta != nil {
		t.Errorf("expected nil for invalid JSON, got %+v", meta)
	}
}

func TestExtractRequestMeta_EmptyBody(t *testing.T) {
	if meta := ExtractRequestMeta(nil, "/api/chat"); meta != nil {
		t.Errorf("expected nil for empty body, got %+v", meta)
	}
}

// ============================================================
// DecidePreflight
// ============================================================

func TestDecidePreflight_NoOp_CurrentNCtxCovers(t *testing.T) {
	meta := &RequestMeta{
		EstimatedPromptTokens: 1000,
		RequestedNPredict:     512,
	}
	state := &NCtxBackendState{
		BackendID:   "cppworker-1",
		CurrentNCtx: 8192, // 1000 + 512 + 100 (10% slack) + 1 = 1613 < 8192
		MaxVRAMNCtx: 32768,
	}
	cfg := DefaultNCtxReloadConfig()
	res := DecidePreflight(meta, state, cfg)
	if res.Decision != PreflightNoOp {
		t.Errorf("expected PreflightNoOp, got %v", res.Decision)
	}
}

// TestDecidePreflight_NoOp_ParamsMismatchButCtxCovers — Round 53.2
// (2026-08-24) regression test. До R53.2: если клиент прислал options.kv_cache_type="q4_0",
// а модель загружена с "f16" → reload, даже если n_ctx покрывает. R53.2:
// флаговые различия ИГНОРИРУЮТСЯ, решение только по n_ctx.
//
// Сценарий: модель загружена с CurrentNCtx=8192, kv_cache_type="f16".
// Клиент присылает запрос с n_ctx=4096 (fits), но с requested kv_cache_type="q4_0"
// (mismatch). Post-R53.2: PreflightNoOp — reload НЕ нужен.
// Pre-R53.2: PreflightReload — избыточный reload модели.
func TestDecidePreflight_NoOp_ParamsMismatchButCtxCovers(t *testing.T) {
	meta := &RequestMeta{
		EstimatedPromptTokens:  1000,
		RequestedNPredict:      512,
		RequestedNCtxOverride:  0,                  // не указан
		RequestedKvCacheType:   "q4_0",             // MISMATCH с current f16
		RequestedFlashAttnType: 1,                  // MISMATCH с current -1
		RequestedUseMmap:       testBoolPtr(false), // MISMATCH с current true
	}
	state := &NCtxBackendState{
		BackendID:            "cppworker-1",
		CurrentNCtx:          8192, // 1000 + 512 + 100 + 1 = 1613 < 8192, fits
		MaxVRAMNCtx:          32768,
		CurrentKvCacheType:   "f16",
		CurrentFlashAttnType: -1,
		CurrentUseMmap:       true,
	}
	cfg := DefaultNCtxReloadConfig()
	res := DecidePreflight(meta, state, cfg)
	if res.Decision != PreflightNoOp {
		t.Errorf("Round 53.2: expected PreflightNoOp (ctx covers, params mismatch IGNORED), got %v — R53.2 regression",
			res.Decision)
	}
}

// TestDecidePreflight_Reload_NCtxTooSmall_IgnoresParams — Round 53.2 sanity check.
// Если n_ctx не хватает, reload срабатывает независимо от того, совпадают ли
// флаги (потому что target n_ctx вычисляется из required, не из params).
func TestDecidePreflight_Reload_NCtxTooSmall_IgnoresParams(t *testing.T) {
	meta := &RequestMeta{
		// R83-политика (2026-10-01): рост окна инициирует КЛИЕНТ, а не оценка
		// промпта. Раньше здесь хватало EstimatedPromptTokens=100000.
		RequestedNCtxOverride:  100000,
		EstimatedPromptTokens:  100000,
		RequestedNPredict:      4096,
		RequestedKvCacheType:   "f16", // matches current
		RequestedFlashAttnType: -1,    // matches current
	}
	state := &NCtxBackendState{
		BackendID:            "cppworker-1",
		CurrentNCtx:          8192, // 100000 + 4096 + 10000 (slack) + 1 > 8192
		MaxVRAMNCtx:          65536,
		ModelMaxContext:      262144,
		CurrentKvCacheType:   "f16",
		CurrentFlashAttnType: -1,
	}
	cfg := DefaultNCtxReloadConfig()
	res := DecidePreflight(meta, state, cfg)
	if res.Decision != PreflightReload {
		t.Errorf("expected PreflightReload (n_ctx too small), got %v", res.Decision)
	}
}

// testBoolPtr — local helper для optional *bool в RequestMeta.RequestedUseMmap.
// Конфликтует с boolPtr из profiles_persistence_test.go, поэтому префикс test.
func testBoolPtr(b bool) *bool { return &b }

func TestDecidePreflight_Reload_FitsInVRAM(t *testing.T) {
	meta := &RequestMeta{
		// R83-политика (2026-10-01): окно задаёт клиент; оценка промпта больше
		// не влияет на решение о перезагрузке.
		RequestedNCtxOverride: 50000,
		EstimatedPromptTokens: 50000, // ~200KB символов
		RequestedNPredict:     512,
	}
	state := &NCtxBackendState{
		BackendID:       "cppworker-1",
		CurrentNCtx:     8192,
		MaxVRAMNCtx:     65536,
		ModelMaxContext: 262144,
	}
	cfg := DefaultNCtxReloadConfig()
	res := DecidePreflight(meta, state, cfg)
	if res.Decision != PreflightReload {
		t.Fatalf("expected PreflightReload, got %v (reason: %s)", res.Decision, res.RejectBody)
	}
	// TargetNCtx — окно КЛИЕНТА (а не раздутая оценка промпта).
	if res.TargetNCtx != 50000 {
		t.Errorf("expected target = 50000 (окно клиента), got %d", res.TargetNCtx)
	}
}

func TestDecidePreflight_Reload_VRAMLimit_TriggersPartialOffload(t *testing.T) {
	// ВАЖНО (2026-06-24): при required > max_vram_n_ctx*safety мы БОЛЬШЕ НЕ
	// reject, а trigger reload — cppworker применит AutoTuneNCtx для partial
	// offload (уменьшит gpu_layers, вытеснит часть весов в RAM, освободит VRAM
	// для KV-cache большего размера).
	meta := &RequestMeta{
		// R83-политика (2026-10-01): клиент явно просит 60000 на клиента.
		RequestedNCtxOverride: 60000,
		EstimatedPromptTokens: 60000,
		RequestedNPredict:     512,
	}
	state := &NCtxBackendState{
		BackendID:       "cppworker-1",
		CurrentNCtx:     8192,
		MaxVRAMNCtx:     32768,
		ModelMaxContext: 262144,
	}
	cfg := DefaultNCtxReloadConfig()
	res := DecidePreflight(meta, state, cfg)
	if res.Decision != PreflightReload {
		t.Fatalf("expected PreflightReload (partial offload), got %v (reason: %s)", res.Decision, res.RejectBody)
	}
	// Перезагрузка идёт под окно КЛИЕНТА: cppworker сам решит раскладку
	// (partial offload) и, если не поместится, скажет об этом честно.
	if res.TargetNCtx != 60000 {
		t.Errorf("expected target = 60000 (окно клиента), got %d", res.TargetNCtx)
	}
}

// TestDecidePreflight_LongPrompt_SlackIsBounded — R83-fix (2026-09-30):
// на длинном продолжении сессии запас НЕ растёт линейно.
//
// Проверяем на реальном кейсе жалобы: история ~100k токенов, запрос помещается
// в окно 131072, но 10% запаса (10k) раздували required до 112k… — а на 120k
// промпте до 132k, то есть выше окна, и клиент получал 413, хотя история
// влезала. Теперь required = prompt + n_predict + 1 + min(10%, 2048).
func TestDecidePreflight_LongPrompt_SlackIsBounded(t *testing.T) {
	const prompt = 120000
	const nPredict = 2048
	meta := &RequestMeta{EstimatedPromptTokens: prompt, RequestedNPredict: nPredict}
	state := &NCtxBackendState{
		BackendID:       "cppworker-long",
		CurrentNCtx:     131072,
		MaxVRAMNCtx:     131072,
		ModelMaxContext: 262144,
	}
	res := DecidePreflight(meta, state, DefaultNCtxReloadConfig())

	// Главное: при окне 131072 запрос обслуживается без reload и без отказа.
	if res.Decision != PreflightNoOp {
		t.Fatalf("история %d токенов должна помещаться в окно 131072 без reload, "+
			"получено %v (reason: %s)", prompt, res.Decision, res.RejectBody)
	}
	// И запас не превышает объявленной границы.
	wantMaxRequired := prompt + nPredict + 1 + maxReserveSlackTokens
	if wantMaxRequired > state.CurrentNCtx {
		t.Fatalf("тест сломан: %d > окна %d", wantMaxRequired, state.CurrentNCtx)
	}
}

func TestDecidePreflight_Reject_ModelMaxLimit(t *testing.T) {
	// R83-политика (2026-10-01): отказ только когда запрошенное КЛИЕНТОМ окно
	// не влезает в физический потолок модели.
	meta := &RequestMeta{
		RequestedNCtxOverride: 300000, // больше GGUF-потолка 262144
		EstimatedPromptTokens: 300000,
		RequestedNPredict:     512,
	}
	state := &NCtxBackendState{
		BackendID:       "cppworker-1",
		CurrentNCtx:     32768,
		MaxVRAMNCtx:     524288, // искусственно большой VRAM
		ModelMaxContext: 262144, // gemma-4 max
	}
	cfg := DefaultNCtxReloadConfig()
	res := DecidePreflight(meta, state, cfg)
	if res.Decision != PreflightReject {
		t.Fatalf("expected PreflightReject, got %v", res.Decision)
	}
	// Текст — для человека: что не поместится и что делать.
	if !strings.Contains(res.RejectBody, "не поместится") {
		t.Errorf("expected human-readable reason about не поместится, got: %s", res.RejectBody)
	}
	if !strings.Contains(res.RejectBody, "262144") {
		t.Errorf("в отказе нет потолка модели: %s", res.RejectBody)
	}
}

func TestDecidePreflight_Reject_ConfigMax(t *testing.T) {
	meta := &RequestMeta{
		RequestedNCtxOverride: 100000,
		EstimatedPromptTokens: 100000,
		RequestedNPredict:     512,
	}
	state := &NCtxBackendState{
		BackendID:   "cppworker-1",
		CurrentNCtx: 32768,
		MaxVRAMNCtx: 524288,
	}
	cfg := NCtxReloadConfig{
		AutoReloadNCtx:    true,
		AutoReloadMaxNCtx: 65536,
	}
	res := DecidePreflight(meta, state, cfg)
	if res.Decision != PreflightReject {
		t.Fatalf("expected PreflightReject, got %v", res.Decision)
	}
	if !strings.Contains(res.RejectBody, "auto_reload_max_n_ctx") {
		t.Errorf("expected reason about auto_reload_max_n_ctx, got: %s", res.RejectBody)
	}
}

func TestDecidePreflight_NilInputs(t *testing.T) {
	cfg := DefaultNCtxReloadConfig()
	if res := DecidePreflight(nil, nil, cfg); res.Decision != PreflightNoOp {
		t.Errorf("nil inputs → expected NoOp, got %v", res.Decision)
	}
}

func TestDecidePreflight_DefaultNPredictWhenZero(t *testing.T) {
	meta := &RequestMeta{
		EstimatedPromptTokens: 8000,
		RequestedNPredict:     0, // default 2048
	}
	state := &NCtxBackendState{
		BackendID:   "cppworker-1",
		CurrentNCtx: 4096,
		MaxVRAMNCtx: 32768,
	}
	cfg := DefaultNCtxReloadConfig()
	res := DecidePreflight(meta, state, cfg)
	// R664 (2026-11-20) ШАГ B: клиент не указал ни окна, ни n_predict, а промпт в
	// загруженное окно 4096 не влезает → отказ 413 с числами. Раньше здесь (R253)
	// окно выводилось из оценки промпта и модель перезагружалась — то есть рост под
	// число, которого клиент не просил (оценка по символам завышает в 2–3 раза,
	// R466). Минимум к заявке считается по тем же границам, что закрепляли
	// R451/R502: промпт + 512 (общий с воркером минимум ответа) + 64 slack.
	wantRequired := 8000 + agentOutputReserveMinTokens + 64
	if res.Decision != PreflightReject || res.RejectStatus != http.StatusRequestEntityTooLarge {
		t.Fatalf("ожидался отказ 413 с числами (%d > загруженных 4096), получено %v (status=%d)",
			wantRequired, res.Decision, res.RejectStatus)
	}
	out := assertWindowExhaustedR664(t, []byte(res.RejectBody), 8000)
	if got := toIntR447(out["required_window_tokens"]); got < wantRequired || got > wantRequired+255 {
		t.Fatalf("required_window_tokens = %d, ожидалось %d..%d (8000 + минимальный вывод %d + 64)",
			got, wantRequired, wantRequired+255, agentOutputReserveMinTokens)
	}
	// Прежний таргет (с дефолтным бюджетом клиента) доступен в режиме client —
	// это осознанный откат шага B целиком, а не половина правила.
	t.Setenv("LB_AGENT_WINDOW_BUDGET", "client")
	if legacy := DecidePreflight(meta, state, cfg); legacy.TargetNCtx != 12160 {
		t.Errorf("режим client: TargetNCtx=%d, ожидалось 12160 (8000 + 4096 + 64)", legacy.TargetNCtx)
	}
}

// ============================================================
// RoundUpPow2 (exported alias)
// ============================================================

func TestRoundUpPow2_Preflight(t *testing.T) {
	cases := []struct {
		in, want int
	}{
		{0, 512},
		{-5, 512},
		{1, 512},
		{512, 512},
		{513, 1024},
		{1024, 1024},
		{1025, 2048},
		{4096, 4096},
		{4097, 8192},
		{32768, 32768},
		{65535, 65536},
		{100000, 131072},
	}
	for _, tc := range cases {
		if got := RoundUpPow2(tc.in); got != tc.want {
			t.Errorf("RoundUpPow2(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

// ============================================================
// RunPreflight с mock NCtxReloadHTTPClient
// ============================================================

type mockReloadClient struct {
	calls    atomic.Int32
	respCode int
	respBody string
}

func (m *mockReloadClient) PostReload(ctx context.Context, endpoint string, payload []byte) (*http.Response, error) {
	m.calls.Add(1)
	w := httptest.NewRecorder()
	w.Code = m.respCode
	if m.respBody == "" {
		w.Body.WriteString(`{"context_size": 65536, "status": "reloaded"}`)
	} else {
		w.Body.WriteString(m.respBody)
	}
	return w.Result(), nil
}

func TestRunPreflight_NoOp_ShortPrompt(t *testing.T) {
	coord := NewNCtxReloadCoordinator(DefaultNCtxReloadConfig())
	mock := &mockReloadClient{respCode: 200}
	meta := &RequestMeta{EstimatedPromptTokens: 100, RequestedNPredict: 100}
	state := &NCtxBackendState{BackendID: "b1", CurrentNCtx: 4096, MaxVRAMNCtx: 32768}
	res, err := coord.RunPreflight(context.Background(), "b1", "http://backend",
		meta, state, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Decision != PreflightNoOp {
		t.Errorf("expected NoOp, got %v", res.Decision)
	}
	if mock.calls.Load() != 0 {
		t.Errorf("reload should not be called, got %d calls", mock.calls.Load())
	}
}

func TestRunPreflight_Reload_Success(t *testing.T) {
	coord := NewNCtxReloadCoordinator(DefaultNCtxReloadConfig())
	mock := &mockReloadClient{respCode: 200}
	meta := &RequestMeta{
		ModelName:             "gemma-4",
		RequestedNCtxOverride: 50000, // R83-политика: рост окна инициирует клиент
		EstimatedPromptTokens: 50000,
		RequestedNPredict:     512,
		HasTools:              true,
	}
	state := &NCtxBackendState{
		BackendID:       "b1",
		CurrentNCtx:     8192,
		MaxVRAMNCtx:     65536,
		ModelMaxContext: 262144,
	}
	res, err := coord.RunPreflight(context.Background(), "b1", "http://backend",
		meta, state, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Decision != PreflightReload {
		t.Errorf("expected Reload, got %v", res.Decision)
	}
	if mock.calls.Load() != 1 {
		t.Errorf("expected 1 reload call, got %d", mock.calls.Load())
	}
	// lastKnownNCtx должен обновиться ФАКТОМ из ответа воркера (R771), а не
	// планом: mock возвращает context_size=65536 при запросе 50000. R857
	// запрещает подменять факт планом — иначе урезанное воркером окно
	// (CPPWORKER_MAX_N_CTX) записывалось бы как запрошенное.
	if got := coord.LastKnownNCtxForModel("b1", "gemma-4"); got != 65536 {
		t.Errorf("expected lastKnownNCtx=65536 (факт из ответа), got %d", got)
	}
}

func TestRunPreflight_Reject_VRAMExceeded(t *testing.T) {
	coord := NewNCtxReloadCoordinator(DefaultNCtxReloadConfig())
	mock := &mockReloadClient{respCode: 200}
	// R83-политика (2026-10-01): отказ — когда запрошенное клиентом окно выше
	// физического потолка бэкенда.
	meta := &RequestMeta{
		ModelName:             "gemma-4",
		RequestedNCtxOverride: 100000,
		EstimatedPromptTokens: 100000,
		RequestedNPredict:     2048,
	}
	state := &NCtxBackendState{
		BackendID:          "b1",
		CurrentNCtx:        8192,
		MaxVRAMNCtx:        32768,
		ModelMaxContext:    65536,
		PhysicalMaxContext: 65536, // 100000 на клиента не влезает
	}
	res, err := coord.RunPreflight(context.Background(), "b1", "http://backend",
		meta, state, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Decision != PreflightReject {
		t.Errorf("expected PreflightReject (окно клиента выше потолка бэкенда), got %v", res.Decision)
	}
	if mock.calls.Load() != 0 {
		t.Errorf("reload не должен вызываться при отказе, got %d calls", mock.calls.Load())
	}
}

func TestRunPreflight_KillSwitch(t *testing.T) {
	cfg := DefaultNCtxReloadConfig()
	cfg.AutoReloadNCtx = false // kill switch
	coord := NewNCtxReloadCoordinator(cfg)
	mock := &mockReloadClient{respCode: 200}
	meta := &RequestMeta{
		ModelName:             "gemma-4",
		RequestedNCtxOverride: 50000, // R83-политика: решение о росте — за клиентом
		EstimatedPromptTokens: 50000,
		RequestedNPredict:     512,
	}
	state := &NCtxBackendState{
		BackendID:       "b1",
		CurrentNCtx:     8192,
		MaxVRAMNCtx:     65536,
		ModelMaxContext: 262144,
	}
	res, err := coord.RunPreflight(context.Background(), "b1", "http://backend",
		meta, state, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Decision != PreflightReject {
		t.Errorf("expected Reject when kill-switch off, got %v", res.Decision)
	}
	if !strings.Contains(res.RejectBody, "auto_reload_n_ctx is disabled") {
		t.Errorf("expected reason about disabled flag, got: %s", res.RejectBody)
	}
}

// ============================================================
// AutoReloadAllowToolsEnabled
// ============================================================

func TestAutoReloadAllowToolsEnabled_BothFlags(t *testing.T) {
	cfg := NCtxReloadConfig{AutoReloadNCtx: true, AutoReloadAllowTools: true}
	if !cfg.AutoReloadAllowToolsEnabled() {
		t.Error("expected true when both flags on")
	}
}

func TestAutoReloadAllowToolsEnabled_KillSwitch(t *testing.T) {
	cfg := NCtxReloadConfig{AutoReloadNCtx: false, AutoReloadAllowTools: true}
	if cfg.AutoReloadAllowToolsEnabled() {
		t.Error("expected false when global kill-switch off")
	}
}

func TestAutoReloadAllowToolsEnabled_LocalOff(t *testing.T) {
	cfg := NCtxReloadConfig{AutoReloadNCtx: true, AutoReloadAllowTools: false}
	if cfg.AutoReloadAllowToolsEnabled() {
		t.Error("expected false when local flag off")
	}
}

// ============================================================
// Real-world scenario: Cline → prompt 55111 + n_predict 512, current 32K, max_vram 32K
// ============================================================

func TestPreflight_RealClineScenario(t *testing.T) {
	// Cline scenario: клиент просит окно 55111 на клиента, загружено 32768.
	// R83-политика (2026-10-01): перезагружаем под окно КЛИЕНТА; оценка промпта
	// (и любой «запас») в таргет больше не попадают.
	meta := &RequestMeta{
		ModelName:             "gemma-4-E4B-it-Q4_K_M",
		RequestedNCtxOverride: 55111,
		EstimatedPromptTokens: 55111,
		RequestedNPredict:     512,
		HasTools:              true,
	}
	state := &NCtxBackendState{
		BackendID:       "cppworker-gpu",
		CurrentNCtx:     32768,
		MaxVRAMNCtx:     32719,
		ModelMaxContext: 262144,
	}
	cfg := DefaultNCtxReloadConfig()
	res := DecidePreflight(meta, state, cfg)
	if res.Decision != PreflightReload {
		t.Fatalf("expected PreflightReload (partial offload), got %v (target=%d, reason: %s)",
			res.Decision, res.TargetNCtx, res.RejectBody)
	}
	if res.TargetNCtx != 55111 {
		t.Errorf("expected target = 55111 (окно клиента), got %d", res.TargetNCtx)
	}
}

func TestPreflight_RealClineScenario_VRAMIncreased(t *testing.T) {
	// Тот же сценарий, но пользователь поднял VRAM (например, 80GB A100).
	meta := &RequestMeta{
		ModelName:             "gemma-4-E4B-it-Q4_K_M",
		RequestedNCtxOverride: 55111,
		EstimatedPromptTokens: 55111,
		RequestedNPredict:     512,
	}
	state := &NCtxBackendState{
		BackendID:       "cppworker-a100",
		CurrentNCtx:     32768,
		MaxVRAMNCtx:     200000, // 200K ctx помещается
		ModelMaxContext: 262144,
	}
	cfg := DefaultNCtxReloadConfig()
	res := DecidePreflight(meta, state, cfg)
	if res.Decision != PreflightReload {
		t.Fatalf("expected Reload, got %v", res.Decision)
	}
	if res.TargetNCtx != 55111 {
		t.Errorf("expected target = 55111 (окно клиента), got %d", res.TargetNCtx)
	}
}
