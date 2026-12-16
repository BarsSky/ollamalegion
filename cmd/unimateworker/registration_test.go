// registration_test.go — R903: саморегистрация unimateworker.
package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestUnimateRegisterOnce_Payload(t *testing.T) {
	var got struct {
		ID          string   `json:"id"`
		Name        string   `json:"name"`
		Host        string   `json:"host"`
		UnimatePort int      `json:"unimatePort"`
		BackendType string   `json:"backendType"`
		APIStyle    string   `json:"apiStyle"`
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

	done, err := registerOnce(context.Background(), registerConfig{
		BalancerURL: srv.URL, Token: "balancer-secret",
		BackendID: "unimate-gpu", AdvertiseHost: "unimateworker", Port: 18100,
	})
	if err != nil || !done {
		t.Fatalf("registerOnce = (%v, %v), want (true, nil)", done, err)
	}
	if got.BackendType != "unimate" {
		t.Fatalf("backendType = %q, want unimate", got.BackendType)
	}
	if got.UnimatePort != 18100 {
		t.Fatalf("unimatePort = %d, want 18100", got.UnimatePort)
	}
	if got.ID != "unimate-gpu" || got.Host != "unimateworker" || got.Name != "unimateworker" {
		t.Fatalf("id/host/name = %q/%q/%q", got.ID, got.Host, got.Name)
	}
	if got.APIStyle != "openai-compatible" {
		t.Fatalf("apiStyle = %q", got.APIStyle)
	}
	if got.Token != "balancer-secret" {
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

func TestUnimateRegisterOnce_ConflictCountsAsDone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
	}))
	defer srv.Close()
	done, err := registerOnce(context.Background(), registerConfig{
		BalancerURL: srv.URL, BackendID: "u", AdvertiseHost: "u", Port: 18100,
	})
	if err != nil || !done {
		t.Fatalf("на 409 = (%v, %v), want (true, nil)", done, err)
	}
}

func TestUnimateRegisterOnce_ServerErrorRetryable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	done, err := registerOnce(context.Background(), registerConfig{
		BalancerURL: srv.URL, BackendID: "u", AdvertiseHost: "u", Port: 18100,
	})
	if done || err == nil {
		t.Fatalf("на 500 = (%v, %v), want (false, error)", done, err)
	}
}

func TestResolveCatalogPath_ExplicitMissingIsReturnedAsIs(t *testing.T) {
	// Явный несуществующий путь возвращается как есть — LoadRegistry на нём
	// упадёт, а не подменит каталог встроенной синтетикой (ловушка §8).
	got := resolveCatalogPath("/definitely/not/here/unimate-catalog.json")
	if got != "/definitely/not/here/unimate-catalog.json" {
		t.Fatalf("resolveCatalogPath(explicit) = %q", got)
	}
}
