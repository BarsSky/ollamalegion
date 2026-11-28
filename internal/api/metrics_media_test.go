//go:build llama_stub

// metrics_media_test.go — R-Media (2026-11-27): счётчики медиа в общих
// эндпоинтах состояния кластера.
//
// ЗАЧЕМ. До этой правки медиа-числа были видны ТОЛЬКО в
// `GET /api/v1/media/backends` (её читает страница «Медиа»):
//   - внешний наблюдатель, собиравший `/api/v1/metrics`, не видел медиа вовсе и
//     не мог отличить «генераций не было» от «подсистемы нет»;
//   - Monitor опрашивает `/api/v1/cluster`, поэтому строка счётчиков на его
//     панели требовала бы ВТОРОГО запроса на каждом тике (5 с) — ровно тот
//     довод, по которому в ClusterState когда-то появился блок image.
//
// Тест держит контракт в двух местах: блок в метриках есть всегда (политика
// гейта глобальна), узел в кластере — только когда в кластере есть media_gen
// (иначе панель рисовала бы пустую строку на чисто текстовом стенде).
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// getClusterJSONMedia — GET /api/v1/cluster в виде карты (нужен доступ к
// необязательному узлу media, которого нет в types.ClusterState при отсутствии
// медиа-бэкендов).
func getClusterJSONMedia(t *testing.T, s *Server) map[string]interface{} {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/cluster", nil)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/cluster: ожидался 200, получен %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("некорректный JSON кластера: %v", err)
	}
	return out
}

func TestMetricsMediaSummary(t *testing.T) {
	s, cleanup := setupTestServerWithBackends(t, []types.Backend{{
		ID: "llm1", Host: "localhost", CppWorkerPort: 18092,
		Type: types.BackendTypeLlamaCpp, Status: types.StatusHealthy,
	}})
	defer cleanup()

	metrics := getMetricsJSONR78(t, s)
	media, ok := metrics["media"].(map[string]interface{})
	if !ok || media == nil {
		t.Fatalf("в метриках нет блока media: %T (внешний наблюдатель не увидит медиа)", metrics["media"])
	}

	// Политика гейта: без неё «rejected» выглядит необъяснимо (гейт включён?
	// с каким запасом? держит ли кто-то карту?).
	gate, ok := media["gate"].(map[string]interface{})
	if !ok || gate == nil {
		t.Fatalf("в блоке media нет политики гейта: %T", media["gate"])
	}
	for _, key := range []string{
		"gateDisabled", "headroomMb", "blockOnUnknownVramEstimate", "activeGpuLocks",
	} {
		if _, ok := gate[key]; !ok {
			t.Errorf("в политике гейта нет ключа %q", key)
		}
	}
	if h, _ := gate["headroomMb"].(float64); h <= 0 {
		t.Errorf("headroomMb = %v: панель покажет «запаса нет», хотя умолчание 1024", gate["headroomMb"])
	}

	// Счётчики: нули допустимы (генераций не было), но поля обязаны быть —
	// иначе UI не отличит «нет запросов» от «метрика не собрана».
	reqs, ok := media["requests"].(map[string]interface{})
	if !ok || reqs == nil {
		t.Fatalf("нет счётчиков requests: %T", media["requests"])
	}
	for _, key := range []string{"total", "ok", "failed", "rejected"} {
		if _, ok := reqs[key]; !ok {
			t.Errorf("в счётчиках media нет ключа %q", key)
		}
	}
}

func TestClusterMediaNode_WithMediaBackend(t *testing.T) {
	s, cleanup := setupTestServerWithBackends(t, []types.Backend{{
		ID: "media1", Host: "localhost", MediaPort: 18096,
		Type: types.BackendTypeMedia, Status: types.StatusHealthy,
	}})
	defer cleanup()

	cluster := getClusterJSONMedia(t, s)
	node, ok := cluster["media"].(map[string]interface{})
	if !ok || node == nil {
		t.Fatalf("в состоянии кластера нет узла media при живом media_gen: %T", cluster["media"])
	}
	if n, _ := node["backends"].(float64); n != 1 {
		t.Errorf("media.backends = %v, want 1", node["backends"])
	}
	if _, ok := node["requests"].(map[string]interface{}); !ok {
		t.Fatalf("в узле media нет счётчиков: %T", node["requests"])
	}
	// Политика гейта — в метриках, а не в состоянии кластера: Monitor рисует
	// строку счётчиков, а подробности гейта берёт из /api/v1/metrics.
	if _, ok := node["gate"]; ok {
		t.Error("узел media в кластере не должен дублировать политику гейта")
	}
}

func TestClusterMediaNode_AbsentWithoutMediaBackend(t *testing.T) {
	s, cleanup := setupTestServerWithBackends(t, []types.Backend{{
		ID: "llm1", Host: "localhost", CppWorkerPort: 18092,
		Type: types.BackendTypeLlamaCpp, Status: types.StatusHealthy,
	}})
	defer cleanup()

	cluster := getClusterJSONMedia(t, s)
	if _, ok := cluster["media"]; ok {
		t.Fatalf("без media_gen узла media быть не должно (Monitor нарисовал бы пустую строку): %v", cluster["media"])
	}
}
