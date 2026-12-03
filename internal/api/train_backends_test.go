//go:build llama_stub

// train_backends_test.go — R853 (2026-12-04): тренажёр как бэкенд типа trainer.
//
// Проверяем четыре обязательных утверждения:
//  1. GET /api/v1/train/backends отдаёт список trainer-записей и выбранного по
//     умолчанию (первый ЗДОРОВЫЙ), а не первый по порядку;
//  2. ?backend=<id> действительно меняет цель прокси, id уходит в ответ
//     (X-Trainer-Backend), а сам параметр НЕ пересылается тренажёру;
//  3. опечатка в ?backend= не уводит задание молча на другой адрес: неизвестный
//     id — 404, чужой тип — 400;
//  4. реестр пуст — работает прежний TRAINER_URL (обратная совместимость), и
//     /api/v1/train/backends честно говорит source=env.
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

// fakeTrainer — минимальный «тренажёр»: проверяет токен, запрещает пересылку
// параметра выбора балансера (backend=) и отдаёт заданный ответ.
func fakeTrainer(t *testing.T, wantToken string, payload string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-API-Token"); got != wantToken {
			http.Error(w, "unauthorized: token="+got, http.StatusUnauthorized)
			return
		}
		if r.URL.Query().Get("backend") != "" {
			http.Error(w, "backend= не должен уходить тренажёру", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(payload))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// trainerBackendFor — бэкенд типа trainer, указывающий на тестовый сервер.
func trainerBackendFor(t *testing.T, id, workerURL, token string, status types.BackendStatus) types.Backend {
	t.Helper()
	u, err := url.Parse(workerURL)
	if err != nil {
		t.Fatalf("parse trainer url: %v", err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("порт тестового тренажёра: %v", err)
	}
	return types.Backend{
		ID: id, Name: id, Host: u.Hostname(),
		TrainerPort: port, Type: types.BackendTypeTrainer, Status: status,
		CppWorkerApiToken: token,
	}
}

func TestTrainBackends_ListPrefersHealthy(t *testing.T) {
	worker1 := fakeTrainer(t, "tok", `{}`)
	worker2 := fakeTrainer(t, "tok", `{}`)

	// Нездоровый идёт ПЕРВЫМ в срезе: если выбор «первый по порядку», тест
	// поймает это (и страница покажет один тренажёр, а задание уйдёт на другой).
	s, cleanup := setupTestServerWithBackends(t, []types.Backend{
		trainerBackendFor(t, "trainer-sick", worker1.URL, "tok", types.StatusUnhealthy),
		trainerBackendFor(t, "trainer-ok", worker2.URL, "tok", types.StatusHealthy),
	})
	defer cleanup()

	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/train/backends", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/train/backends: %d, %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Backends []struct {
			ID          string `json:"id"`
			TrainerPort int    `json:"trainerPort"`
		} `json:"backends"`
		Total    int    `json:"total"`
		Selected string `json:"selected"`
		Source   string `json:"source"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("ответ не JSON: %v (%s)", err, rec.Body.String())
	}
	if out.Total != 2 || len(out.Backends) != 2 {
		t.Fatalf("список тренажёров потерялся: %+v", out)
	}
	if out.Selected != "trainer-ok" {
		t.Fatalf("selected = %q, want trainer-ok (первый здоровый)", out.Selected)
	}
	if out.Source != "registry" {
		t.Fatalf("source = %q, want registry", out.Source)
	}
	if out.Backends[0].TrainerPort == 0 {
		t.Fatal("trainerPort не отдан — странице нечего показать")
	}
}

func TestTrainProxy_BackendQueryChoosesBackend(t *testing.T) {
	const payload = `{"engines":[],"activeEngine":"sft-qlora"}`
	workerA := fakeTrainer(t, "tok-a", payload)
	workerB := fakeTrainer(t, "tok-b", payload)

	s, cleanup := setupTestServerWithBackends(t, []types.Backend{
		trainerBackendFor(t, "trainer-a", workerA.URL, "tok-a", types.StatusHealthy),
		trainerBackendFor(t, "trainer-b", workerB.URL, "tok-b", types.StatusHealthy),
	})
	defer cleanup()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/train/capabilities?backend=trainer-b", nil)
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxied GET: %d, %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Trainer-Backend"); got != "trainer-b" {
		t.Fatalf("X-Trainer-Backend = %q, want trainer-b", got)
	}
	if rec.Body.String() != payload {
		t.Fatalf("тело изменено по пути: %s", rec.Body.String())
	}
}

func TestTrainProxy_RejectsUnknownAndForeignBackend(t *testing.T) {
	worker := fakeTrainer(t, "tok", `{}`)
	text := types.Backend{
		ID: "llm1", Host: "localhost", CppWorkerPort: 18092,
		Type: types.BackendTypeLlamaCpp, Status: types.StatusHealthy,
	}
	s, cleanup := setupTestServerWithBackends(t, []types.Backend{
		trainerBackendFor(t, "trainer-a", worker.URL, "tok", types.StatusHealthy),
		text,
	})
	defer cleanup()

	cases := map[string]int{
		"/api/v1/train/capabilities?backend=no-such": http.StatusNotFound,
		"/api/v1/train/capabilities?backend=llm1":    http.StatusBadRequest,
	}
	for path, want := range cases {
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want {
			t.Errorf("%s: код = %d, want %d (%s)", path, rec.Code, want, rec.Body.String())
		}
		if !json.Valid(rec.Body.Bytes()) {
			t.Errorf("%s: тело не JSON: %s", path, rec.Body.String())
		}
	}
}

func TestTrainProxy_EnvFallbackWhenRegistryEmpty(t *testing.T) {
	const payload = `{"engines":[]}`
	worker := fakeTrainer(t, "env-token", payload)
	t.Setenv("TRAINER_URL", worker.URL)
	t.Setenv("TRAINER_API_TOKEN", "env-token")

	s, cleanup := setupTestServerWithBackends(t, []types.Backend{{
		ID: "llm1", Host: "localhost", CppWorkerPort: 18092,
		Type: types.BackendTypeLlamaCpp, Status: types.StatusHealthy,
	}})
	defer cleanup()

	// Список обязан сказать, что работает по env-адресу, а не «тренажёров нет».
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/train/backends", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET backends: %d, %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Total  int    `json:"total"`
		Source string `json:"source"`
		EnvURL string `json:"envUrl"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("ответ не JSON: %v", err)
	}
	if out.Total != 0 || out.Source != "env" || out.EnvURL != worker.URL {
		t.Fatalf("env-fallback не показан: %+v", out)
	}

	// И сам прокси обязан идти на TRAINER_URL с его токеном.
	rec = httptest.NewRecorder()
	s.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/train/capabilities", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != payload {
		t.Fatalf("env-прокси: %d %s", rec.Code, rec.Body.String())
	}
}

func TestTrainBackends_RejectsNonGET(t *testing.T) {
	s, cleanup := setupTestServerWithBackends(t, nil)
	defer cleanup()
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/train/backends", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("код = %d, want 405", rec.Code)
	}
}
