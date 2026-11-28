//go:build llama_stub

// media_engines_test.go — R-Media (2026-11-27): админ-поверхность диагностики
// движков (`GET /api/v1/media/engines`).
//
// ЗАЧЕМ. На воркере эта ручка отдаёт ЖИВУЮ пробу движков, но она под токеном
// воркера, а в браузере токена нет (R222). Страница «Медиа» видит только
// `capabilities`, где есть «объявлен и выключен», но нет «включён и не
// отвечает». Без проксирования оператор различал бы два разных состояния как
// одно — и искал причину сбоя в задании вместо недоступного сервиса.
//
// Тест держит три вещи: токен воркера подставляется сервером (не приходит из
// браузера), путь проксируется на воркер, тело ответа доходит без изменений.
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// fakeMediaWorker — минимальный «воркер»: проверяет токен и отдаёт заданный
// ответ на заданном пути.
func fakeMediaWorker(t *testing.T, wantPath, wantToken string, payload string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != wantPath {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("X-API-Token"); got != wantToken {
			http.Error(w, "unauthorized: token="+got, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(payload))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// mediaBackendFor — бэкенд media_gen, указывающий на тестовый «воркер».
func mediaBackendFor(t *testing.T, workerURL string) types.Backend {
	t.Helper()
	u, err := url.Parse(workerURL)
	if err != nil {
		t.Fatalf("parse worker url: %v", err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("порт тестового воркера: %v", err)
	}
	return types.Backend{
		ID: "media-test", Name: "media test", Host: u.Hostname(),
		MediaPort: port, Type: types.BackendTypeMedia, Status: types.StatusHealthy,
		CppWorkerApiToken: "worker-token",
	}
}

func TestMediaEngines_ProxiesToWorkerWithToken(t *testing.T) {
	const payload = `{"engines":[{"id":"ace-step-1.5","status":"ready","cancelGenerating":false,` +
		`"models":[{"id":"acestep-v15-turbo","formats":["wav","flac"]}]},` +
		`{"id":"ghost","status":"unreachable","healthError":"движок \"ghost\" недоступен"}],"total":2}`
	worker := fakeMediaWorker(t, "/api/media/engines", "worker-token", payload)

	s, cleanup := setupTestServerWithBackends(t, []types.Backend{mediaBackendFor(t, worker.URL)})
	defer cleanup()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/media/engines?backend=media-test", nil)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/media/engines: %d, body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Engines []struct {
			ID          string `json:"id"`
			Status      string `json:"status"`
			HealthError string `json:"healthError"`
		} `json:"engines"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("ответ не JSON: %v (%s)", err, rec.Body.String())
	}
	if out.Total != 2 || len(out.Engines) != 2 {
		t.Fatalf("движки потерялись по пути: %+v", out)
	}
	// Ключевое: «включён» и «не отвечает» различимы — это и есть смысл ручки.
	if out.Engines[0].Status != "ready" || out.Engines[1].Status != "unreachable" {
		t.Fatalf("статусы проб не дошли: %+v", out.Engines)
	}
	if out.Engines[1].HealthError == "" {
		t.Fatal("текст ошибки пробы потерян — оператору нечего читать")
	}
}

func TestMediaEngines_RequiresMediaBackend(t *testing.T) {
	// В кластере только текстовый воркер: честный 503, а не 404 «нет пути» и не
	// проваливание в текстовый flow.
	s, cleanup := setupTestServerWithBackends(t, []types.Backend{{
		ID: "llm1", Host: "localhost", CppWorkerPort: 18092,
		Type: types.BackendTypeLlamaCpp, Status: types.StatusHealthy,
	}})
	defer cleanup()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/media/engines", nil)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("код = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	if !json.Valid(rec.Body.Bytes()) {
		t.Fatalf("тело не JSON: %s", rec.Body.String())
	}
}

func TestMediaEngines_RejectsNonGET(t *testing.T) {
	worker := fakeMediaWorker(t, "/api/media/engines", "worker-token", `{"engines":[]}`)
	s, cleanup := setupTestServerWithBackends(t, []types.Backend{mediaBackendFor(t, worker.URL)})
	defer cleanup()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/media/engines", nil)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("код = %d, want 405", rec.Code)
	}
}
