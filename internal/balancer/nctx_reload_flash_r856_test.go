//go:build llama_stub

// nctx_reload_flash_r856_test.go — R856 (2026-12-04): три живых дефекта,
// найденных по зависанию Cline на стенде 8 ГиБ.
//
//  1. Reload терял flashAttn: первичная загрузка шла с профилем
//     (`flashAttn: true` → 1), а n_ctx-reload собирал тело без этого поля —
//     cppworker брал CPPWORKER_FLASH_ATTN_TYPE=-1 и видел «параметры
//     изменились»: `changed: ["flashAttnType 1→-1"]`, полная выгрузка и
//     загрузка 5.38 ГиБ (66.5 с) без выигрыша по окну.
//
//  2. Бюджет ожидания загрузки считался по оценке воркера (58 с → 180 с), а
//     холодное чтение 5.38 ГиБ с Windows bind-mount заняло 209.7 с: балансер
//     объявил «async load failed» за 29 с до готовности.
//
//  3. Воркер ограничил окно (CPPWORKER_MAX_N_CTX=32768), а балансер каждый ход
//     снова планировал рост до 65356. Потолок надо запомнить и не превышать.
package balancer

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// TestR856_AsyncReloadLoadBody_KeepsFlashAttn — тело async-перезагрузки несёт
// фактический flashAttn/mmap, а без хинта поля не появляются (прежнее
// поведение старых стендов).
func TestR856_AsyncReloadLoadBody_KeepsFlashAttn(t *testing.T) {
	fa := 1
	um := false
	body := asyncReloadLoadBody("m", 32768, ReloadHints{
		FlashAttn: &fa,
		UseMmap:   &um,
	})
	if got := body["flashAttn"]; got != 1 {
		t.Errorf("flashAttn = %v, want 1: без него cppworker видит 1→-1 и выгружает модель", got)
	}
	if got := body["useMmap"]; got != false {
		t.Errorf("useMmap = %v, want false (фактическое значение)", got)
	}

	bare := asyncReloadLoadBody("m", 32768, ReloadHints{})
	if _, present := bare["flashAttn"]; present {
		t.Errorf("flashAttn появился без хинта: %v (старые стенды должны работать как раньше)", bare["flashAttn"])
	}
	if bare["useMmap"] != true {
		t.Errorf("useMmap = %v, want true (исторический fallback)", bare["useMmap"])
	}
}

// TestR856_ApplyReloadHintsToPayload_KeepsFlashAttn — путь DoReload (reload с
// ожиданием) тоже обязан не терять flashAttn после адаптивной стратегии.
func TestR856_ApplyReloadHintsToPayload_KeepsFlashAttn(t *testing.T) {
	fa := 1
	um := true
	payload := map[string]interface{}{
		"name":        "m",
		"contextSize": 32768,
		"force":       true,
		"flashAttn":   -1, // исторический дефолт, который стратегия могла оставить
		"useMmap":     true,
	}
	applyReloadHintsToPayload(payload, ReloadHints{FlashAttn: &fa, UseMmap: &um})
	if payload["flashAttn"] != 1 {
		t.Errorf("flashAttn = %v, want 1 (фактический)", payload["flashAttn"])
	}
	if payload["useMmap"] != true {
		t.Errorf("useMmap = %v, want true", payload["useMmap"])
	}
}

// TestR856_ReloadHintsFor_FlashAttnFromProfileAndLoaded — источник хинта:
// профиль модели, иначе фактическое значение загруженной модели.
func TestR856_ReloadHintsFor_FlashAttnFromProfileAndLoaded(t *testing.T) {
	p := admissionTestProxy(t, 4)
	fa := true
	um := false
	p.ReplaceModelProfiles(map[string]types.LlamaCppModelProfile{
		"qwen": {
			ContextLength: 32768,
			FlashAttn:     &fa,
			UseMmap:       &um,
		},
	})
	hints := p.reloadHintsFor("llama_adm", "qwen-9b.Q4_K_M")
	if hints.FlashAttn == nil || *hints.FlashAttn != 1 {
		t.Errorf("FlashAttn = %v, want 1 из профиля", hints.FlashAttn)
	}
	if hints.UseMmap == nil || *hints.UseMmap != false {
		t.Errorf("UseMmap = %v, want false из профиля", hints.UseMmap)
	}

	// Профиля нет — берём фактический flashAttn загруженной модели (-1/1).
	p2 := admissionTestProxy(t, 4)
	p2.ReplaceModelProfiles(nil)
	p2.metricsMgr.mu.Lock()
	p2.metricsMgr.llamaMetrics["llama_adm"] = &types.LlamaCppMetrics{
		LoadedModels: []types.LlamaCppModel{{
			Name: "m", State: "loaded", ContextLength: 32768, FlashAttnType: 1,
		}},
	}
	p2.metricsMgr.mu.Unlock()
	h2 := p2.reloadHintsFor("llama_adm", "m")
	if h2.FlashAttn == nil || *h2.FlashAttn != 1 {
		t.Errorf("FlashAttn = %v, want 1 из загруженной модели", h2.FlashAttn)
	}
}

// TestR856_NoteReloadActual_CappedAndCleared — воркер применил меньше
// запрошенного → потолок запомнен; реально вырос → снят.
func TestR856_NoteReloadActual_CappedAndCleared(t *testing.T) {
	p := &Proxy{}
	p.noteReloadActualNCtxR856("b1", "m", 65356, 32768)
	if ceiling, ok := p.nctxCappedFor("b1", "m"); !ok || ceiling != 32768 {
		t.Fatalf("nctxCappedFor = (%d, %v), want (32768, true)", ceiling, ok)
	}

	p.noteReloadActualNCtxR856("b1", "m", 32768, 65536)
	if ceiling, ok := p.nctxCappedFor("b1", "m"); ok {
		t.Fatalf("потолок не снят после реального роста: %d", ceiling)
	}
}

// TestR856_BackgroundGrowth_SkipsAtCeiling — после того как воркер применил
// потолок, заявка на рост до 65356 не должна даже планироваться: цель
// урезается до 32768 и совпадает с загруженным окном.
func TestR856_BackgroundGrowth_SkipsAtCeiling(t *testing.T) {
	var loads int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/models/load" {
			atomic.AddInt32(&loads, 1)
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"status":"loading"}`))
	}))
	defer srv.Close()

	p := newProxyWithCleanup(t, &types.LoadBalancerConfig{
		Backends: []types.Backend{{
			ID: "b1", Type: types.BackendTypeLlamaCpp,
			Host: hostOfR856(t, srv.URL), CppWorkerPort: portOfR856(t, srv.URL),
		}},
	})
	p.cacheLoadedContextLength("b1", "m", 32768)
	p.recordNCtxCapped("b1", "m", 65356, 32768)

	got := p.triggerBackgroundGrowthR664(queuedGrowthR664{
		backendID: "b1", model: "m", target: 65356, streaming: true, since: time.Now(),
	})
	if got != growthNotNeededR664 {
		t.Fatalf("triggerBackgroundGrowthR664 = %v, want growthNotNeededR664", got)
	}
	if n := atomic.LoadInt32(&loads); n != 0 {
		t.Fatalf("перезагрузка отправлена %d раз(а), а цель уже покрыта загруженным окном", n)
	}
}

// TestR856_LoadPollMaxWait_UsesModelBudget — бюджет ожидания не меньше
// бюджета по размеру модели, но не выше операторского capWait.
func TestR856_LoadPollMaxWait_UsesModelBudget(t *testing.T) {
	cases := []struct {
		name      string
		estimated time.Duration
		budget    time.Duration
		capWait   time.Duration
		want      time.Duration
	}{
		{"оценка больше", 10 * time.Minute, 2 * time.Minute, 30 * time.Minute, 10 * time.Minute},
		{"бюджет модели больше", 3 * time.Minute, 15 * time.Minute, 30 * time.Minute, 15 * time.Minute},
		{"capWait сильнее", 3 * time.Minute, 40 * time.Minute, 30 * time.Minute, 30 * time.Minute},
		{"без бюджета", 3 * time.Minute, 0, 30 * time.Minute, 3 * time.Minute},
		{"минимум секунда", 0, 0, 30 * time.Minute, time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := loadPollMaxWaitR856(tc.estimated, tc.budget, tc.capWait); got != tc.want {
				t.Errorf("loadPollMaxWaitR856(%v, %v, %v) = %v, want %v",
					tc.estimated, tc.budget, tc.capWait, got, tc.want)
			}
		})
	}
}

// hostOfR856/portOfR856 — разбор httptest URL.
func hostOfR856(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return u.Hostname()
}

func portOfR856(t *testing.T, raw string) int {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("port %q: %v", raw, err)
	}
	return port
}
