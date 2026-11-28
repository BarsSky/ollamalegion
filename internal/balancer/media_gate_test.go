package balancer

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// seedMediaEstimate — положить оценку VRAM в кэш гейта на 30 с.
//
// Живой вызов capabilities здесь не нужен и вреден: тест проверяет РЕШЕНИЕ по
// числам, а не сеть. Кэш — тот же путь, которым гейт пользуется в работе.
func seedMediaEstimate(backendID string, mb int) {
	mediaEstimates.mu.Lock()
	mediaEstimates.byID[backendID] = mediaEstimateEntry{mb: mb, source: "worker_capabilities", at: time.Now()}
	mediaEstimates.mu.Unlock()
}

// gpuMetricsWith — метрики бэкенда с свободной VRAM и (опционально) UUID карт.
func gpuMetricsWith(free uint64, uuids ...string) *types.BackendMetrics {
	return &types.BackendMetrics{
		Timestamp: time.Now(),
		GPU:       types.GPUMetrics{MemoryFree: free, UUIDs: uuids, MemoryTotal: 8192},
	}
}

// TestMediaGate_PoolFreeVRAMFallback — живой дефект 2026-11-28.
//
// Стенд контейнерный: cppworker-gpu, imageworker и mediaworker — РАЗНЫЕ host, а
// карта одна. Гейт искал свободную VRAM по host медиа-бэкенда и не находил
// соседа → «неизвестно» → мягкий гейт пропускал прогон при оценке 8000 МБ и
// 7 ГБ свободных (живая проверка дала 202 вместо 503). Fallback одного
// устройства берёт свободную VRAM метрик, если в кластере ровно один GPU UUID.
func TestMediaGate_PoolFreeVRAMFallback(t *testing.T) {
	cfg := &types.LoadBalancerConfig{}
	p := newProxyWithCleanup(t, cfg)
	if err := p.AddBackend(types.Backend{
		ID: "media-pool", Host: "mediaworker", Type: types.BackendTypeMedia,
		MediaPort: 18096, Status: types.StatusHealthy,
	}); err != nil {
		t.Fatalf("AddBackend(media): %v", err)
	}
	if err := p.AddBackend(types.Backend{
		ID: "text-node", Host: "cppworker-gpu", Type: types.BackendTypeLlamaCpp,
		CppWorkerPort: 18092, Status: types.StatusHealthy,
	}); err != nil {
		t.Fatalf("AddBackend(text): %v", err)
	}
	// Карта одна: свободно 7000 МБ. Оценка медиа-модели — 8000 МБ.
	p.SetBackendMetrics("text-node", gpuMetricsWith(7000, "GPU-single"))
	seedMediaEstimate("media-pool", 8000)
	mr := NewMediaRouter(p)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/media/jobs", nil)
	req.Header.Set("X-API-Token", "t")
	if mr.mediaGate(rec, req, "media-pool") {
		t.Fatalf("гейт пропустил прогон при 7000 свободных и оценке 8000: %s", rec.Body.String())
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("код = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "insufficient_vram") || !strings.Contains(body, `"free_mb":7000`) {
		t.Fatalf("в отказе нет чисел/кода из реальных метрик: %s", body)
	}
}

// TestMediaGate_PoolFreeVRAMAllowsWhenEnough — обратный случай: тот же fallback
// обязан ПРОПУСКАТЬ, иначе гейт стал бы запретом на всё.
func TestMediaGate_PoolFreeVRAMAllowsWhenEnough(t *testing.T) {
	cfg := &types.LoadBalancerConfig{}
	p := newProxyWithCleanup(t, cfg)
	if err := p.AddBackend(types.Backend{
		ID: "media-pool-ok", Host: "mediaworker2", Type: types.BackendTypeMedia,
		MediaPort: 18096, Status: types.StatusHealthy,
	}); err != nil {
		t.Fatalf("AddBackend(media): %v", err)
	}
	if err := p.AddBackend(types.Backend{
		ID: "text-node2", Host: "cppworker-gpu2", Type: types.BackendTypeLlamaCpp,
		CppWorkerPort: 18092, Status: types.StatusHealthy,
	}); err != nil {
		t.Fatalf("AddBackend(text): %v", err)
	}
	p.SetBackendMetrics("text-node2", gpuMetricsWith(20000, "GPU-single"))
	seedMediaEstimate("media-pool-ok", 8000)
	mr := NewMediaRouter(p)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/media/jobs", nil)
	req.Header.Set("X-API-Token", "t")
	if !mr.mediaGate(rec, req, "media-pool-ok") {
		t.Fatalf("гейт отказал при 20000 свободных и оценке 8000: HTTP %d %s", rec.Code, rec.Body.String())
	}
}

// TestMediaGate_PoolFreeVRAMMultiGPUIsUnknown — на машине с ДВУМЯ картами
// fallback не имеет права угадывать, какую карту получит воркер: гейт остаётся
// мягким (разрешает), а не отказывает по чужой карте.
func TestMediaGate_PoolFreeVRAMMultiGPUIsUnknown(t *testing.T) {
	cfg := &types.LoadBalancerConfig{}
	p := newProxyWithCleanup(t, cfg)
	if err := p.AddBackend(types.Backend{
		ID: "media-multi", Host: "mediaworker3", Type: types.BackendTypeMedia,
		MediaPort: 18096, Status: types.StatusHealthy,
	}); err != nil {
		t.Fatalf("AddBackend(media): %v", err)
	}
	if err := p.AddBackend(types.Backend{
		ID: "text-multi", Host: "cppworker-multi", Type: types.BackendTypeLlamaCpp,
		CppWorkerPort: 18092, Status: types.StatusHealthy,
	}); err != nil {
		t.Fatalf("AddBackend(text): %v", err)
	}
	p.SetBackendMetrics("text-multi", gpuMetricsWith(1000, "GPU-a", "GPU-b"))
	seedMediaEstimate("media-multi", 8000)
	mr := NewMediaRouter(p)

	if res := p.imageResources(); res != nil {
		if free, src := res.poolFreeVRAM(); free != 0 || src != "" {
			t.Fatalf("две карты: poolFreeVRAM = %d/%q, want 0/пусто", free, src)
		}
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/media/jobs", nil)
	req.Header.Set("X-API-Token", "t")
	if !mr.mediaGate(rec, req, "media-multi") {
		t.Fatalf("две карты: гейт обязан остаться мягким, получен отказ %d: %s", rec.Code, rec.Body.String())
	}
}

func TestMediaGPUKey(t *testing.T) {
	if got := mediaGPUKey(nil); got != "" {
		t.Fatalf("nil backend: %q", got)
	}
	noIdx := &types.Backend{Host: "h1"}
	if got := mediaGPUKey(noIdx); got != "h1" {
		t.Fatalf("без gpuIndex ожидался хост, получено %q", got)
	}
	idx := 1
	withIdx := &types.Backend{Host: "h1", GPUIndex: types.GPUIndexPtr(idx)}
	if got := mediaGPUKey(withIdx); got != "h1#gpu1" {
		t.Fatalf("ключ карты = %q, want h1#gpu1", got)
	}
}

func TestTryAcquireMediaGPU(t *testing.T) {
	if !tryAcquireMediaGPU("", 0) {
		t.Fatal("пустой ключ должен пропускать (лок не нужен)")
	}
	if !tryAcquireMediaGPU("host-a#gpu0", 0) {
		t.Fatal("первый захват должен удаться")
	}
	if tryAcquireMediaGPU("host-a#gpu0", 0) {
		t.Fatal("второй захват того же ключа обязан упереться в лок")
	}
	if !tryAcquireMediaGPU("host-a#gpu1", 0) {
		t.Fatal("другая карта того же хоста должна быть свободна")
	}
}
