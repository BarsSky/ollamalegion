package genapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"ollama-loadbalancer/internal/genjob"
)

// newRefusingServer — поверхность, чей Factory отказывает так, как это делает
// гейт «весов нет на диске».
func newRefusingServer(t *testing.T) *httptest.Server {
	t.Helper()
	h := NewHandler(Config{
		Prefix: "/api/media",
		Kind:   "media",
		Token:  testToken,
		Store:  genjob.NewStore(2),
		Capabilities: func() map[string]any {
			return map[string]any{}
		},
		Factory: func(body map[string]any) (Spec, error) {
			return Spec{}, &RefuseError{Refusal{
				Status:  http.StatusServiceUnavailable,
				Code:    "model_not_installed",
				Message: "весов модели нет на диске",
				Hint:    "скачайте модель",
				Fields:  map[string]any{"missing": []string{"vae/model.safetensors"}},
			}}
		},
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// TestCreateJob_FactoryRefusalKeepsStatus — отказ Factory обязан дойти до
// клиента своим кодом и своей формой, а не превратиться в 400 «bad_request»:
// запрос верный, чинить надо диск воркера.
func TestCreateJob_FactoryRefusalKeepsStatus(t *testing.T) {
	srv := newRefusingServer(t)
	resp := do(t, http.MethodPost, srv.URL+"/api/media/jobs", testToken, `{"format":"mesh","prompt":"куб"}`)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("код ответа %d, ожидался 503", resp.StatusCode)
	}
	var payload struct {
		Error struct {
			Code    string   `json:"code"`
			Message string   `json:"message"`
			Hint    string   `json:"hint"`
			Missing []string `json:"missing"`
		} `json:"error"`
	}
	decode(t, resp, &payload)
	if payload.Error.Code != "model_not_installed" {
		t.Errorf("код отказа %q", payload.Error.Code)
	}
	if payload.Error.Message == "" || payload.Error.Hint == "" {
		t.Errorf("текст/подсказка отказа потерялись: %+v", payload.Error)
	}
	if len(payload.Error.Missing) != 1 || payload.Error.Missing[0] != "vae/model.safetensors" {
		t.Errorf("поля отказа потерялись: %+v", payload.Error.Missing)
	}
}

// TestRefusalNotMistakenForBadRequest — обычная ошибка Factory по-прежнему 400:
// расширение не должно менять контракт «опечатка в модели — это 400».
func TestRefusalNotMistakenForBadRequest(t *testing.T) {
	h := NewHandler(Config{
		Prefix: "/api/media",
		Kind:   "media",
		Token:  testToken,
		Store:  genjob.NewStore(2),
		Capabilities: func() map[string]any {
			return map[string]any{}
		},
		Factory: func(body map[string]any) (Spec, error) {
			return Spec{}, errTestBadModel
		},
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	resp := do(t, http.MethodPost, srv.URL+"/api/media/jobs", testToken, `{"format":"mesh"}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("код ответа %d, ожидался 400", resp.StatusCode)
	}
	var payload map[string]struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	decode(t, resp, &payload)
	if payload["error"].Code != "bad_request" {
		t.Errorf("код ошибки %q", payload["error"].Code)
	}
	if payload["error"].Message != errTestBadModel.Error() {
		t.Errorf("текст ошибки %q", payload["error"].Message)
	}
}

// errTestBadModel — обычная ошибка разбора тела.
var errTestBadModel = jsonError("модель не задана")

// jsonError — минимальная ошибка с текстом (без fmt, чтобы не тянуть лишнее).
type jsonError string

func (e jsonError) Error() string { return string(e) }
