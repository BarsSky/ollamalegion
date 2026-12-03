// registration_test.go — R853 (2026-12-04): саморегистрация тренажёра.
//
// ПОЧЕМУ ЭТО ВАЖНО. Протокол саморегистрации — единственное место, где
// появляется запись trainer в балансере. Если из payload выпадет trainerPort
// или backendType, балансер создаст запись с чужим типом/портом (в худшем
// случае нормализует её в ollama) — и страница «Обучение» будет показывать
// тренажёр, а запросы уйдут на 11434.
package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTrainerRegisterOnce_PayloadIsTrainerBackend(t *testing.T) {
	var got struct {
		ID          string   `json:"id"`
		Name        string   `json:"name"`
		Host        string   `json:"host"`
		TrainerPort int      `json:"trainerPort"`
		BackendType string   `json:"backendType"`
		Labels      []string `json:"labels"`
		Token       string   `json:"-"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/backends" {
			http.NotFound(w, r)
			return
		}
		got.Token = r.Header.Get("X-API-Token")
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("payload не JSON: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	done, err := trainerRegisterOnce(context.Background(), trainerRegisterConfig{
		BalancerURL:   srv.URL,
		Token:         "balancer-token",
		BackendID:     "trainer",
		AdvertiseHost: "trainer",
		Port:          18097,
	})
	if err != nil || !done {
		t.Fatalf("registerOnce = (%v, %v), want (true, nil)", done, err)
	}
	if got.BackendType != "trainer" {
		t.Fatalf("backendType = %q, want trainer", got.BackendType)
	}
	if got.TrainerPort != 18097 {
		t.Fatalf("trainerPort = %d, want 18097", got.TrainerPort)
	}
	if got.ID != "trainer" || got.Host != "trainer" {
		t.Fatalf("id/host = %q/%q, want trainer/trainer", got.ID, got.Host)
	}
	if got.Token != "balancer-token" {
		t.Fatalf("X-API-Token = %q — балансер не авторизует регистрацию", got.Token)
	}
	found := false
	for _, l := range got.Labels {
		if l == "auto-registered" {
			found = true
		}
	}
	if !found {
		t.Fatal("нет метки auto-registered — идемпотентная перерегистрация запрещена")
	}
}

func TestTrainerRegisterOnce_ConflictCountsAsDone(t *testing.T) {
	// 409 — «запись уже есть». Это не ошибка: health-check всё равно опросит
	// порт, а повторный POST каждые 5 секунд был бы шумом.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
	}))
	defer srv.Close()

	done, err := trainerRegisterOnce(context.Background(), trainerRegisterConfig{
		BalancerURL: srv.URL, BackendID: "trainer", AdvertiseHost: "trainer", Port: 18097,
	})
	if err != nil || !done {
		t.Fatalf("на 409 = (%v, %v), want (true, nil)", done, err)
	}
}

func TestTrainerRegisterOnce_ServerErrorIsRetryable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	done, err := trainerRegisterOnce(context.Background(), trainerRegisterConfig{
		BalancerURL: srv.URL, BackendID: "trainer", AdvertiseHost: "trainer", Port: 18097,
	})
	if done {
		t.Fatal("на 500 registerOnce сообщил «готово» — повторная попытка не состоится")
	}
	if err == nil {
		t.Fatal("на 500 нет ошибки — оператор не увидит причину в логе")
	}
}
