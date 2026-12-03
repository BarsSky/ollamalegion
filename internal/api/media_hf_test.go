//go:build llama_stub

// media_hf_test.go — R843: админ-прокси источников весов медиа-воркера
// (`/api/v1/media/hf/*`).
//
// ЧТО СТЕРЕЖЁТ. Поверхность воркера /api/media/hf/* под X-API-Token воркера, а
// страница «Медиа» ходит из браузера без токена (R222). Прокси обязан: (а)
// подставить токен сам, (б) пропустить только известные методы — иначе один
// обработчик стал бы прозрачным прокси во всю поверхность воркера, (в) не
// терять тело POST (тело запроса загрузки/удаления).
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// fakeMediaWorkerAny — «воркер», принимающий заданный путь и метод.
func fakeMediaWorkerAny(t *testing.T, wantPath, wantMethod, wantToken, payload string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != wantPath {
			http.NotFound(w, r)
			return
		}
		if r.Method != wantMethod {
			http.Error(w, "метод "+r.Method, http.StatusMethodNotAllowed)
			return
		}
		if got := r.Header.Get("X-API-Token"); got != wantToken {
			http.Error(w, "unauthorized: token="+got, http.StatusUnauthorized)
			return
		}
		body := make([]byte, 1024)
		n, _ := r.Body.Read(body)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(strings.Replace(payload, "__ECHO__", strings.TrimSpace(string(body[:n])), 1)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestMediaHf_StatusProxiesWithToken(t *testing.T) {
	const payload = `{"root":"/app/hf","endpoint":"https://huggingface.co","tokenSet":false,` +
		`"models":[{"engine":"ace-step-1.5","model":"acestep-v15-turbo","ref":"ace-step-1.5/acestep-v15-turbo",` +
		`"install":{"ready":false,"reason":"модель не установлена"}}],"pulls":[]}`
	worker := fakeMediaWorkerAny(t, "/api/media/hf/status", http.MethodGet, "worker-token", payload)

	s, cleanup := setupTestServerWithBackends(t, []types.Backend{mediaBackendFor(t, worker.URL)})
	defer cleanup()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/media/hf/status?backend=media-test", nil)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/media/hf/status: %d, body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Root   string `json:"root"`
		Models []struct {
			Ref     string `json:"ref"`
			Install struct {
				Ready  bool   `json:"ready"`
				Reason string `json:"reason"`
			} `json:"install"`
		} `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("ответ не JSON: %v (%s)", err, rec.Body.String())
	}
	if out.Root != "/app/hf" {
		t.Errorf("корень установки не дошёл: %q", out.Root)
	}
	if len(out.Models) != 1 || out.Models[0].Ref != "ace-step-1.5/acestep-v15-turbo" {
		t.Fatalf("модели не дошли: %s", rec.Body.String())
	}
	if out.Models[0].Install.Ready || out.Models[0].Install.Reason == "" {
		t.Errorf("состояние установки потеряло причину: %+v", out.Models[0].Install)
	}
}

func TestMediaHf_PullPostPassesBody(t *testing.T) {
	worker := fakeMediaWorkerAny(t, "/api/media/hf/pull", http.MethodPost, "worker-token",
		`{"pull":{"id":"hf-1","ref":"ace-step-1.5/acestep-v15-turbo","phase":"running"},"echo":"__ECHO__"}`)

	s, cleanup := setupTestServerWithBackends(t, []types.Backend{mediaBackendFor(t, worker.URL)})
	defer cleanup()

	body := `{"engine":"ace-step-1.5","model":"acestep-v15-turbo"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/media/hf/pull?backend=media-test", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/media/hf/pull: %d, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"id":"hf-1"`) {
		t.Errorf("ответ воркера не дошёл: %s", rec.Body.String())
	}
	// Тело POST обязано дойти без изменений: в нём выбор модели.
	if !strings.Contains(rec.Body.String(), "acestep-v15-turbo") {
		t.Errorf("тело запроса потерялось: %s", rec.Body.String())
	}
}

func TestMediaHf_MethodAndPathWhitelist(t *testing.T) {
	worker := fakeMediaWorkerAny(t, "/api/media/hf/status", http.MethodGet, "worker-token", `{}`)
	s, cleanup := setupTestServerWithBackends(t, []types.Backend{mediaBackendFor(t, worker.URL)})
	defer cleanup()

	cases := []struct {
		method string
		path   string
		want   int
	}{
		// GET на POST-метод и наоборот — 405, а не «проксирует как есть».
		{http.MethodGet, "/api/v1/media/hf/pull", http.StatusMethodNotAllowed},
		{http.MethodPost, "/api/v1/media/hf/status", http.StatusMethodNotAllowed},
		// Неизвестный путь поверхности — 404: прокси не должен быть прозрачным.
		{http.MethodGet, "/api/v1/media/hf/jobs", http.StatusNotFound},
		{http.MethodGet, "/api/v1/media/hf/", http.StatusNotFound},
	}
	for _, c := range cases {
		req := httptest.NewRequest(c.method, c.path+"?backend=media-test", nil)
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s %s: %d, ожидался %d (body=%s)", c.method, c.path, rec.Code, c.want, rec.Body.String())
		}
	}

	// Без известного бэкенда — не проксируем вовсе и говорим об этом.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/media/hf/status?backend=ghost", nil)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Errorf("неизвестный backend: 200 вместо отказа (%s)", rec.Body.String())
	}
}
