// media_stats_test.go — R-Media (2026-11-27): счётчики медиа-пула.
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ ТЕСТ. Счётчики — единственное, по чему оператор и внешний
// наблюдатель узнают, что медиа-путь работает: задание асинхронное, и «сколько
// отказов гейта» из карточки задания не видно. Живой дефект этой правки: в
// ветке 503 (не хватает VRAM) инкремента rejected не было — то есть самый
// частый на 8 ГБ отказ не попадал в метрики, а в ветке лока карты (429) был.
// Тест фиксирует ОБЕ ветки, а не только ту, что чинили.
package balancer

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// mediaRejectedCount — чтение только одного счётчика (атомарность внутри).
func mediaRejectedCount() int64 { return mediaStatsCounters().Rejected }

// closedPort — порт, на котором заведомо никто не слушает: воркер недоступен,
// и гейт получает «оценки нет / worker_unreachable» без ожидания.
func closedPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestMediaPoolMetricsFrom(t *testing.T) {
	// Нет media_gen — узла нет вовсе: иначе Monitor рисовал бы пустую строку в
	// чисто текстовом стенде.
	if got := mediaPoolMetricsFrom(nil); got != nil {
		t.Fatalf("nil counts: ожидался nil, получено %+v", got)
	}
	if got := mediaPoolMetricsFrom(map[types.BackendType]int{types.BackendTypeLlamaCpp: 2}); got != nil {
		t.Fatalf("только текст: ожидался nil, получено %+v", got)
	}

	got := mediaPoolMetricsFrom(map[types.BackendType]int{
		types.BackendTypeLlamaCpp: 1,
		types.BackendTypeMedia:    2,
	})
	if got == nil {
		t.Fatal("два media_gen: узел обязан быть")
	}
	if got.Backends != 2 {
		t.Fatalf("Backends = %d, want 2", got.Backends)
	}
	if got.Requests == nil {
		t.Fatal("Requests не должен быть nil: ноль — это тоже факт")
	}
}

func TestMediaMetricsSummary(t *testing.T) {
	var nilProxy *Proxy
	if got := nilProxy.MediaMetricsSummary(); got != nil {
		t.Fatalf("nil proxy: ожидался nil, получено %+v", got)
	}

	p := newProxyWithCleanup(t, &types.LoadBalancerConfig{})
	summary := p.MediaMetricsSummary()
	if summary == nil {
		t.Fatal("сводка обязана быть даже без настроенного гейта")
	}
	if _, ok := summary["requests"]; !ok {
		t.Fatal("в сводке нет ключа requests — внешний наблюдатель не увидит счётчиков")
	}
	gate, ok := summary["gate"].(*types.MediaGateState)
	if !ok || gate == nil {
		t.Fatalf("в сводке нет политики гейта: %+v", summary["gate"])
	}
	// Умолчание запаса — то же, что применяет сам гейт (1024 МБ), а не 0.
	if gate.HeadroomMB != 1024 {
		t.Fatalf("HeadroomMB = %d, want 1024 (умолчание гейта)", gate.HeadroomMB)
	}
}

func TestMediaRouterRoute_NoBackendCountsRejected(t *testing.T) {
	p := newProxyWithCleanup(t, &types.LoadBalancerConfig{})
	mr := NewMediaRouter(p)

	before := mediaRejectedCount()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/media/jobs", nil)
	if !mr.Route(rec, req) {
		t.Fatal("медиа-путь обязан обрабатываться роутером даже без бэкенда")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("код = %d, want 503", rec.Code)
	}
	if delta := mediaRejectedCount() - before; delta != 1 {
		t.Fatalf("rejected delta = %d, want 1", delta)
	}
}

// TestMediaGate_LockBusy429CountsRejected — вторая генерация на ту же карту:
// 429 media_gpu_busy и rejected +1.
func TestMediaGate_LockBusy429CountsRejected(t *testing.T) {
	cfg := &types.LoadBalancerConfig{}
	p := newProxyWithCleanup(t, cfg)
	port := closedPort(t)
	// Уникальный host: лок карты — глобальный (по процессу), соседние тесты
	// не должны делить с этим тестом ключ.
	if err := p.AddBackend(types.Backend{
		ID: "media-lock-test", Host: "10.99.0.1", Type: types.BackendTypeMedia,
		MediaPort: port, Status: types.StatusHealthy,
	}); err != nil {
		t.Fatalf("AddBackend: %v", err)
	}
	mr := NewMediaRouter(p)

	request := func() (*httptest.ResponseRecorder, bool) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/media/jobs", nil)
		req.Header.Set("X-API-Token", "t")
		return rec, mr.mediaGate(rec, req, "media-lock-test")
	}

	rec, ok := request()
	if !ok {
		t.Fatalf("первый запрос должен пройти гейт (мягкий режим, VRAM неизвестна): HTTP %d %s", rec.Code, rec.Body.String())
	}

	before := mediaRejectedCount()
	rec, ok = request()
	if ok {
		t.Fatal("второй запрос на ту же карту обязан упереться в лок")
	}
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("код = %d, want 429", rec.Code)
	}
	if delta := mediaRejectedCount() - before; delta != 1 {
		t.Fatalf("rejected delta = %d, want 1 (429 media_gpu_busy обязан считаться)", delta)
	}
}

// TestMediaGate_StrictVRAMRejectCountsRejected — 503 от строгого гейта:
// именно этой ветки не хватало в счётчике.
func TestMediaGate_StrictVRAMRejectCountsRejected(t *testing.T) {
	cfg := &types.LoadBalancerConfig{}
	cfg.Balancing.Media.BlockOnUnknownVRAMEstimate = true
	p := newProxyWithCleanup(t, cfg)
	port := closedPort(t)
	if err := p.AddBackend(types.Backend{
		ID: "media-vram-test", Host: "10.99.0.2", Type: types.BackendTypeMedia,
		MediaPort: port, Status: types.StatusHealthy,
	}); err != nil {
		t.Fatalf("AddBackend: %v", err)
	}
	mr := NewMediaRouter(p)

	before := mediaRejectedCount()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/media/jobs", nil)
	req.Header.Set("X-API-Token", "t")
	if mr.mediaGate(rec, req, "media-vram-test") {
		t.Fatal("строгий режим без оценки VRAM обязан отказать")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("код = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	if delta := mediaRejectedCount() - before; delta != 1 {
		t.Fatalf("rejected delta = %d, want 1 (503 от VRAM-гейта обязан считаться)", delta)
	}
}
