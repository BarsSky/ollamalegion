package genapi

// admit_test.go — R-Train (2026-11-27): гейт допуска перед постановкой задания.
//
// ЗАЧЕМ ТЕСТ. Хук стоит МЕЖДУ 400 (опечатка в теле) и 202 (работа принята).
// Перестановка любого из трёх шагов ломает контракт молча: 400 на неизвестную
// модель превратится в 503 «нехватка VRAM», а 202 начнёт выдаваться за задание,
// которое заведомо не запустится. Тест фиксирует порядок.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ollama-loadbalancer/internal/genjob"
)

// errTestUnknownModel — «опечатка в модели» из фабрики: 400, как у настоящего
// registry.Factory (MediaFactory синтетики поле model игнорирует, поэтому для
// порядка проверок нужна фабрика, которая его проверяет).
var errTestUnknownModel = errors.New("модель \"нет-такой\" неизвестна")

func newAdmitServer(t *testing.T, admit Admit) *httptest.Server {
	return newAdmitServerWithFactory(t, admit, nil)
}

func newAdmitServerWithFactory(t *testing.T, admit Admit, factory Factory) *httptest.Server {
	t.Helper()
	if factory == nil {
		factory = MediaFactory(t.TempDir(), 1, time.Millisecond)
	}
	h := NewHandler(Config{
		Prefix: "/api/media",
		Kind:   "media",
		Token:  testToken,
		Store:  genjob.NewStore(1),
		Capabilities: func() map[string]any {
			return map[string]any{"surface": "/api/media"}
		},
		Factory: factory,
		Admit:   admit,
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func TestAdmitRefusesBeforeCreate(t *testing.T) {
	srv := newAdmitServer(t, func() *Refusal {
		return &Refusal{
			Status:     http.StatusServiceUnavailable,
			Code:       "insufficient_vram",
			Message:    "прогону не хватит VRAM",
			Hint:       "остановите текстовый воркер",
			RetryAfter: 60,
			Fields:     map[string]any{"required_mb": 6000, "free_mb": 1000},
		}
	})

	resp := do(t, http.MethodPost, srv.URL+"/api/media/jobs", testToken, `{"format":"wav"}`)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("код = %d, want 503", resp.StatusCode)
	}
	if ra := resp.Header.Get("Retry-After"); ra != "60" {
		t.Errorf("Retry-After = %q, want 60", ra)
	}
	var out struct {
		Error map[string]any `json:"error"`
	}
	decode(t, resp, &out)
	for key, want := range map[string]any{
		"code": "insufficient_vram", "required_mb": float64(6000), "free_mb": float64(1000),
	} {
		if got := out.Error[key]; got != want {
			t.Errorf("error.%s = %v, want %v", key, got, want)
		}
	}
	if out.Error["hint"] == nil {
		t.Error("в отказе нет hint: оператор не узнает следующий шаг")
	}

	// Задание НЕ создано: 202-контракт не должен соврать о приёме работы.
	jobsResp := do(t, http.MethodGet, srv.URL+"/api/media/jobs", testToken, "")
	var list struct {
		Count int `json:"count"`
	}
	decode(t, jobsResp, &list)
	if list.Count != 0 {
		t.Fatalf("после отказа в очереди %d заданий, ожидалось 0", list.Count)
	}
}

// BadRequest важнее отказа гейта: клиент с опечаткой в модели должен получить
// 400 со списком моделей, а не «нехватку VRAM» (иначе он пойдёт выгружать
// текстовый воркер вместо того, чтобы исправить имя).
func TestBadRequestWinsOverAdmit(t *testing.T) {
	called := false
	strictFactory := func(body map[string]any) (Spec, error) {
		if m, _ := body["model"].(string); m == "нет-такой" {
			return Spec{}, errTestUnknownModel
		}
		return MediaFactory(t.TempDir(), 1, time.Millisecond)(body)
	}
	srv := newAdmitServerWithFactory(t, func() *Refusal {
		called = true
		return &Refusal{Status: http.StatusServiceUnavailable, Code: "insufficient_vram"}
	}, strictFactory)

	resp := do(t, http.MethodPost, srv.URL+"/api/media/jobs", testToken, `{"model":"нет-такой","format":"wav"}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("код = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
	if called {
		t.Fatal("гейт вызван до разбора тела: 400 на модель превратился бы в 503")
	}
}

func TestNilAdmitAccepts(t *testing.T) {
	srv := newAdmitServer(t, nil)
	resp := do(t, http.MethodPost, srv.URL+"/api/media/jobs", testToken, `{"format":"wav"}`)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("код = %d, want 202", resp.StatusCode)
	}
	resp.Body.Close()
}
