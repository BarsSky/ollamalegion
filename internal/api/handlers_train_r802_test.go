// handlers_train_r802_test.go — R802 (2026-11-29): страница «Обучение» в WebUI
// ходит в тренажёр через балансер.
//
// ЗАЧЕМ ТЕСТ. У тренажёра свой порт (18097) и обязательный X-API-Token; в
// браузере токена нет (R222). Прокси обязан: (1) переписать поверхность
// /api/v1/train/<X> → /api/train/<X>; (2) подставить СЕРВЕРНЫЙ токен, а не
// клиентский; (3) вернуть статус и тело воркера как есть; (4) внятно ответить
// 503, когда тренажёра нет — иначе страница показывала бы «HTTP 502» без
// причины.
package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestR802_TrainProxyForwardsPathBodyAndToken(t *testing.T) {
	var gotPath, gotMethod, gotToken, gotBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotMethod = r.Method
		gotToken = r.Header.Get("X-API-Token")
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"id":"job-1","state":"queued"}`)
	}))
	defer upstream.Close()

	t.Setenv("TRAINER_URL", upstream.URL)
	t.Setenv("TRAINER_API_TOKEN", "server-secret")

	s := &Server{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/train/jobs",
		strings.NewReader(`{"model":"food-1.5b-v4","steps":10}`))
	// Клиентский токен не должен доехать до воркера как его собственный (R65d).
	req.Header.Set("X-API-Token", "client-token")
	rec := httptest.NewRecorder()

	s.handleTrainProxy(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, ожидалось 202 (статус воркера как есть)", rec.Code)
	}
	if gotPath != "/api/train/jobs" {
		t.Fatalf("путь на воркере = %q, ожидалось /api/train/jobs", gotPath)
	}
	if gotMethod != http.MethodPost {
		t.Fatalf("метод = %q, ожидался POST", gotMethod)
	}
	if gotBody != `{"model":"food-1.5b-v4","steps":10}` {
		t.Fatalf("тело потеряно: %q", gotBody)
	}
	if gotToken != "server-secret" {
		t.Fatalf("токен на воркере = %q, ожидался серверный server-secret", gotToken)
	}
	if body := rec.Body.String(); body != `{"id":"job-1","state":"queued"}` {
		t.Fatalf("тело ответа = %q", body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "json") {
		t.Fatalf("Content-Type = %q, ожидался json", ct)
	}
}

func TestR802_TrainProxyUnavailableIsClearServiceUnavailable(t *testing.T) {
	// Порт, который точно никто не слушает: закрываем сервер сразу.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	t.Setenv("TRAINER_URL", deadURL)
	s := &Server{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/train/capabilities", nil)
	rec := httptest.NewRecorder()

	s.handleTrainProxy(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, ожидалось 503 (тренажёр не отвечает)", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "trainer_unavailable") {
		t.Fatalf("нет кода trainer_unavailable: %s", rec.Body.String())
	}
}

func TestR802_TrainProxyRejectsBadURL(t *testing.T) {
	t.Setenv("TRAINER_URL", "ftp://trainer:18097")
	s := &Server{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/train/jobs", nil)
	rec := httptest.NewRecorder()

	s.handleTrainProxy(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, ожидалось 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "trainer_misconfigured") {
		t.Fatalf("нет кода trainer_misconfigured: %s", rec.Body.String())
	}
}

// TestR802_TrainBaseURLDefault — без TRAINER_URL берётся DNS-имя сервиса из
// compose: страница обязана работать «из коробки», без правки .env.
func TestR802_TrainBaseURLDefault(t *testing.T) {
	t.Setenv("TRAINER_URL", "")
	got, ok := trainerBaseURL()
	if !ok {
		t.Fatal("trainerBaseURL вернул ok=false без TRAINER_URL")
	}
	if got != "http://trainer:18097" {
		t.Fatalf("default = %q, ожидалось http://trainer:18097", got)
	}
}
