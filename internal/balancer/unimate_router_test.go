package balancer

// unimate_router_test.go — R903: маршрутизация и VRAM-гейт анимации.
//
// Проверяются обязательные утверждения:
//   - явные пути /api|v1/unimate/* дают тип unimate;
//   - текстовые и соседние (media/train/image) пути НЕ классифицируются как unimate;
//   - normalizeBackendType не превращает unimate в ollama;
//   - порт — UnimatePort/18100, а не OllamaPort;
//   - unimate не попадает в типы по умолчанию для текста;
//   - диспетчер для unimate отдаёт UnimateRouter, в т.ч. в смешанном списке;
//   - VRAM-гейт отказывает 503 с числами и пропускает, когда VRAM достаточно.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

func TestDetermineRequestBackendType_UnimateEndpoints(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{}}
	paths := []string{
		"/v1/unimate/jobs", "/v1/unimate/jobs/job-abc", "/v1/unimate/assets",
		"/v1/unimate/artifacts/job-abc/out.glb", "/v1/unimate/capabilities",
		"/api/unimate/jobs", "/api/unimate/assets", "/api/unimate/engines",
	}
	for _, path := range paths {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		if got := p.determineRequestBackendType(req); got != types.BackendTypeUnimate {
			t.Errorf("path %s: got %q, want unimate", path, got)
		}
	}
}

func TestDetermineRequestBackendType_UnimatePathsDoNotCatchText(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{}}
	cases := map[string]types.BackendType{
		"/v1/chat/completions":   types.BackendTypeLlamaCpp,
		"/v1/images/generations": types.BackendTypeImage,
		"/v1/media/jobs":         types.BackendTypeMedia,
		"/v1/train/jobs":         types.BackendTypeTrainer,
	}
	for path, want := range cases {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		if got := p.determineRequestBackendType(req); got != want {
			t.Errorf("path %s: got %q, want %q", path, got, want)
		}
	}
	// /api/generate — текстовый путь, не unimate.
	req := httptest.NewRequest(http.MethodPost, "/api/generate", strings.NewReader(`{}`))
	if got := p.determineRequestBackendType(req); got == types.BackendTypeUnimate {
		t.Fatalf("/api/generate классифицирован как unimate")
	}
}

func TestNormalizeBackendType_UnimateKept(t *testing.T) {
	if got := normalizeBackendType(types.BackendTypeUnimate); got != types.BackendTypeUnimate {
		t.Fatalf("normalizeBackendType(unimate) = %q, want unimate", got)
	}
}

func TestGetBackendPort_Unimate(t *testing.T) {
	p := &Proxy{}
	withPort := &types.Backend{ID: "u1", Type: types.BackendTypeUnimate, UnimatePort: 19100}
	if got := p.getBackendPort(withPort); got != 19100 {
		t.Errorf("getBackendPort(unimate с UnimatePort) = %d, want 19100", got)
	}
	noPort := &types.Backend{ID: "u2", Type: types.BackendTypeUnimate}
	if got := p.getBackendPort(noPort); got != types.DefaultUnimateWorkerPort {
		t.Errorf("getBackendPort(unimate без порта) = %d, want %d", got, types.DefaultUnimateWorkerPort)
	}
	if got := (&types.Backend{}).EffectiveUnimatePort(); got != 18100 {
		t.Errorf("EffectiveUnimatePort() = %d, want 18100", got)
	}
}

func TestDefaultAllowedTypes_ExcludeUnimate(t *testing.T) {
	p := &Proxy{config: &types.LoadBalancerConfig{}}
	for _, bt := range p.getDefaultAllowedTypes() {
		if bt == types.BackendTypeUnimate {
			t.Fatalf("unimate попал в типы по умолчанию — текст может уйти в генератор анимаций")
		}
	}
}

func TestBuildRoutersForDispatch_Unimate(t *testing.T) {
	p := &Proxy{}
	p.unimateRouter = NewUnimateRouter(p)
	routers := p.buildRoutersForDispatch(types.BackendTypeUnimate)
	if len(routers) != 1 || routers[0].BackendType() != types.BackendTypeUnimate {
		t.Fatalf("routers для unimate = %v", routers)
	}
	found := false
	for _, r := range p.buildRoutersForDispatch("") {
		if r == nil {
			continue
		}
		if _, ok := r.(*UnimateRouter); ok {
			found = true
		}
	}
	if !found {
		t.Fatal("в смешанном списке роутеров нет UnimateRouter")
	}
}

func TestUnimateRouter_SelectsOnlyUnimate(t *testing.T) {
	p := newProxyWithCleanup(t, &types.LoadBalancerConfig{})
	// Only unimate backend healthy; text backend must never be selected.
	if err := p.AddBackend(types.Backend{ID: "u1", Host: "unimate", Type: types.BackendTypeUnimate,
		UnimatePort: 18100, Status: types.StatusHealthy}); err != nil {
		t.Fatal(err)
	}
	if err := p.AddBackend(types.Backend{ID: "t1", Host: "llm", Type: types.BackendTypeLlamaCpp,
		Status: types.StatusHealthy}); err != nil {
		t.Fatal(err)
	}
	ur := NewUnimateRouter(p)
	if got := ur.selectUnimateBackend(); got != "u1" {
		t.Fatalf("selectUnimateBackend = %q, want u1", got)
	}
}

func seedUnimateEstimate(backendID string, mb int) {
	unimateEstimates.mu.Lock()
	unimateEstimates.byID[backendID] = unimateEstimateEntry{mb: mb, source: "worker_capabilities", at: time.Now()}
	unimateEstimates.mu.Unlock()
}

func TestUnimateGate_InsufficientVRAMIs503WithNumbers(t *testing.T) {
	p := newProxyWithCleanup(t, &types.LoadBalancerConfig{})
	if err := p.AddBackend(types.Backend{
		ID: "unimate-pool", Host: "unimateworker", Type: types.BackendTypeUnimate,
		UnimatePort: 18100, Status: types.StatusHealthy,
	}); err != nil {
		t.Fatal(err)
	}
	if err := p.AddBackend(types.Backend{
		ID: "unimate-text", Host: "cppworker-unimate", Type: types.BackendTypeLlamaCpp,
		CppWorkerPort: 18092, Status: types.StatusHealthy,
	}); err != nil {
		t.Fatal(err)
	}
	p.SetBackendMetrics("unimate-text", gpuMetricsWith(7000, "GPU-unimate-single"))
	seedUnimateEstimate("unimate-pool", 8000)
	ur := NewUnimateRouter(p)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/unimate/jobs", nil)
	req.Header.Set("X-API-Token", "t")
	if ur.unimateGate(rec, req, "unimate-pool") {
		t.Fatalf("гейт пропустил задание при 7000 свободных и оценке 8000: %s", rec.Body.String())
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("код=%d, want 503: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "insufficient_vram") || !strings.Contains(body, `"free_mb":7000`) {
		t.Fatalf("в отказе нет кода/чисел: %s", body)
	}
}

func TestUnimateGate_AllowsWhenEnough(t *testing.T) {
	p := newProxyWithCleanup(t, &types.LoadBalancerConfig{})
	if err := p.AddBackend(types.Backend{
		ID: "unimate-pool-ok", Host: "unimateworker2", Type: types.BackendTypeUnimate,
		UnimatePort: 18100, Status: types.StatusHealthy,
	}); err != nil {
		t.Fatal(err)
	}
	if err := p.AddBackend(types.Backend{
		ID: "unimate-text2", Host: "cppworker-unimate2", Type: types.BackendTypeLlamaCpp,
		CppWorkerPort: 18092, Status: types.StatusHealthy,
	}); err != nil {
		t.Fatal(err)
	}
	p.SetBackendMetrics("unimate-text2", gpuMetricsWith(20000, "GPU-unimate-single2"))
	seedUnimateEstimate("unimate-pool-ok", 8000)
	ur := NewUnimateRouter(p)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/unimate/jobs", nil)
	req.Header.Set("X-API-Token", "t")
	if !ur.unimateGate(rec, req, "unimate-pool-ok") {
		t.Fatalf("гейт отказал при 20000 свободных и оценке 8000: %d %s", rec.Code, rec.Body.String())
	}
}

func TestUnimateGate_BusyGPUIs409(t *testing.T) {
	p := newProxyWithCleanup(t, &types.LoadBalancerConfig{})
	if err := p.AddBackend(types.Backend{
		ID: "unimate-pool-busy", Host: "unimateworker-busy", Type: types.BackendTypeUnimate,
		UnimatePort: 18100, Status: types.StatusHealthy,
	}); err != nil {
		t.Fatal(err)
	}
	if err := p.AddBackend(types.Backend{
		ID: "unimate-text-busy", Host: "cppworker-unimate-busy", Type: types.BackendTypeLlamaCpp,
		CppWorkerPort: 18092, Status: types.StatusHealthy,
	}); err != nil {
		t.Fatal(err)
	}
	p.SetBackendMetrics("unimate-text-busy", gpuMetricsWith(20000, "GPU-unimate-busy"))
	seedUnimateEstimate("unimate-pool-busy", 1000)
	ur := NewUnimateRouter(p)
	backend := p.GetBackend("unimate-pool-busy")
	if !tryAcquireUnimateGPU(unimateGPUKey(backend), time.Hour) {
		t.Fatal("не удалось занять лок карты для проверки")
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/unimate/jobs", nil)
	req.Header.Set("X-API-Token", "t")
	if ur.unimateGate(rec, req, "unimate-pool-busy") {
		t.Fatalf("гейт пропустил второе задание на занятой карте: %s", rec.Body.String())
	}
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "unimate_gpu_busy") {
		t.Fatalf("код=%d тело=%s, ожидался 409 unimate_gpu_busy", rec.Code, rec.Body.String())
	}
}

func TestTryAcquireUnimateGPU(t *testing.T) {
	if !tryAcquireUnimateGPU("", 0) {
		t.Fatal("пустой ключ должен пропускать")
	}
	key := "unimate-test-host#gpu0"
	if !tryAcquireUnimateGPU(key, 0) {
		t.Fatal("первый захват должен удаться")
	}
	if tryAcquireUnimateGPU(key, 0) {
		t.Fatal("второй захват того же ключа обязан упереться в лок")
	}
}
