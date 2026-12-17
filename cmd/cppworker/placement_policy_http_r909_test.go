package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// TestR909PlacementPolicyRefusalIs422 — require_full_vram отказан memfit'ом:
// это 422 (запрос понят, но политика запрещает размещение), а не 500.
func TestR909PlacementPolicyRefusalIs422(t *testing.T) {
	err := errors.New("cannot load model qwen: Политика require_full_vram: нужно 12 GiB, доступно VRAM 8 GiB")
	rec := httptest.NewRecorder()
	if !writePlacementPolicyRefusalR909(rec, "load", err) {
		t.Fatal("placementPolicy refusal was not recognized")
	}
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "require_full_vram") {
		t.Fatalf("response lost the reason: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "placementPolicy") {
		t.Fatalf("response does not name placementPolicy: %s", rec.Body.String())
	}

	rec2 := httptest.NewRecorder()
	if writePlacementPolicyRefusalR909(rec2, "load", errors.New("CUDA error: out of memory")) {
		t.Fatal("unrelated load error was classified as placementPolicy refusal")
	}
	if rec2.Code != http.StatusOK {
		t.Fatalf("unrelated error wrote status %d, want recorder untouched", rec2.Code)
	}
}

// TestR909PlacementPolicyRefusalIsWired — проверка, что все три синхронных
// пути (legacy load, load-with-params, reload) используют единый маппинг.
func TestR909PlacementPolicyRefusalIsWired(t *testing.T) {
	for file, want := range map[string]int{
		"handlers_model.go":             2,
		"handlers_model_load_params.go": 1,
	} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(string(raw), "writePlacementPolicyRefusalR909("); got != want {
			t.Fatalf("%s: writePlacementPolicyRefusalR909 calls = %d, want %d", file, got, want)
		}
	}
}
