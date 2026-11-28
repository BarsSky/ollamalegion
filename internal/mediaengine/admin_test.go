package mediaengine

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// adminRequest — запрос к служебной поверхности движков.
func adminRequest(t *testing.T, admin *Admin, method, path, token, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	if token != "" {
		r.Header.Set("X-API-Token", token)
	}
	w := httptest.NewRecorder()
	admin.ServeHTTP(w, r)
	out := map[string]any{}
	if w.Body.Len() > 0 {
		_ = json.Unmarshal(w.Body.Bytes(), &out)
	}
	return w, out
}

func TestAdminAuth(t *testing.T) {
	reg := mustRegistry(t, t.TempDir())
	admin := NewAdmin(reg, "secret")

	w, _ := adminRequest(t, admin, http.MethodGet, "/api/media/engines", "", "")
	if w.Code != http.StatusUnauthorized {
		t.Errorf("без токена HTTP %d, ожидалось 401", w.Code)
	}
	w, _ = adminRequest(t, admin, http.MethodGet, "/api/media/engines", "wrong", "")
	if w.Code != http.StatusUnauthorized {
		t.Errorf("с неверным токеном HTTP %d, ожидалось 401", w.Code)
	}
	w, _ = adminRequest(t, admin, http.MethodGet, "/api/media/engines", "secret", "")
	if w.Code != http.StatusOK {
		t.Errorf("с токеном HTTP %d, ожидалось 200 (%s)", w.Code, w.Body.String())
	}

	// Пустой токен — dev-режим: контейнер на loopback, проверка не мешает.
	open := NewAdmin(reg, "")
	w, _ = adminRequest(t, open, http.MethodGet, "/api/media/engines", "", "")
	if w.Code != http.StatusOK {
		t.Errorf("dev-режим без токена: HTTP %d, ожидалось 200", w.Code)
	}
}

// TestAdminListShowsHealth — список движков говорит правду о живости. У
// встроенной синтетики проба всегда успешна; у недоступного внешнего движка —
// unreachable с текстом причины (иначе «движок не отвечает» выясняется только
// по failed-заданиям).
func TestAdminListShowsHealth(t *testing.T) {
	body := `{"version":1,"engines":[
		{"id":"local","kind":"audio","protocol":"builtin_mock","models":[{"id":"m","vramMb":100,"formats":["wav"]}]},
		{"id":"dead","kind":"mesh","protocol":"http_json","endpoint":"http://127.0.0.1:1",
		 "models":[{"id":"n","vramMb":100,"formats":["glb"]}]},
		{"id":"off","kind":"mesh","protocol":"http_json","endpoint":"http://127.0.0.1:2","enabled":false,
		 "models":[{"id":"o","vramMb":100,"formats":["glb"]}]}]}`
	cat, err := ParseCatalog([]byte(body))
	if err != nil {
		t.Fatalf("каталог: %v", err)
	}
	reg, err := NewRegistry(cat, Options{ArtifactsDir: t.TempDir()})
	if err != nil {
		t.Fatalf("реестр: %v", err)
	}
	admin := NewAdmin(reg, "")

	w, out := adminRequest(t, admin, http.MethodGet, "/api/media/engines", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
	}
	engines, ok := out["engines"].([]any)
	if !ok || len(engines) != 3 {
		t.Fatalf("движков в ответе %v, ожидалось 3 (2 включённых + 1 выключенный)", out["engines"])
	}
	statuses := map[string]string{}
	for _, item := range engines {
		m := item.(map[string]any)
		statuses[m["id"].(string)] = m["status"].(string)
	}
	if statuses["local"] != "ready" {
		t.Errorf("синтетика: статус %q, ожидалось ready", statuses["local"])
	}
	if statuses["dead"] != "unreachable" {
		t.Errorf("недоступный движок: статус %q, ожидалось unreachable", statuses["dead"])
	}
	if statuses["off"] != "disabled" {
		t.Errorf("выключенный движок: статус %q, ожидалось disabled", statuses["off"])
	}
}

func TestAdminLifecycle(t *testing.T) {
	reg := mustRegistry(t, t.TempDir())
	admin := NewAdmin(reg, "")

	// Синтетика не управляет загрузкой: 501 с объяснением, а не «200 ok».
	w, out := adminRequest(t, admin, http.MethodPost, "/api/media/engines/mock-audio/load", "", "")
	if w.Code != http.StatusNotImplemented {
		t.Errorf("load синтетики: HTTP %d, ожидалось 501 (%s)", w.Code, w.Body.String())
	}
	if code := errCode(out); code != "lifecycle_unsupported" {
		t.Errorf("код ошибки %q, ожидалось lifecycle_unsupported", code)
	}

	// Неизвестный движок — 404, а не 501: это разные проблемы.
	w, out = adminRequest(t, admin, http.MethodPost, "/api/media/engines/nope/unload", "", "")
	if w.Code != http.StatusNotFound {
		t.Errorf("неизвестный движок: HTTP %d, ожидалось 404", w.Code)
	}
	if code := errCode(out); code != "engine_not_found" {
		t.Errorf("код ошибки %q, ожидалось engine_not_found", code)
	}

	// Метод не тот.
	w, _ = adminRequest(t, admin, http.MethodGet, "/api/media/engines/mock-audio/load", "", "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET на load: HTTP %d, ожидалось 405", w.Code)
	}
}

// TestAdminLoadOnHTTPEngine — внешний движок, который умеет load: воркер
// передаёт модель (по умолчанию — модель движка) и возвращает ok.
func TestAdminLoadOnHTTPEngine(t *testing.T) {
	var gotModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/load" {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotModel, _ = body["model"].(string)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	body := `{"version":1,"engines":[
		{"id":"ace","kind":"audio","protocol":"http_json","endpoint":"` + srv.URL + `",
		 "models":[{"id":"turbo","vramMb":100,"formats":["wav"],"default":true}]}]}`
	cat, err := ParseCatalog([]byte(body))
	if err != nil {
		t.Fatalf("каталог: %v", err)
	}
	reg, err := NewRegistry(cat, Options{ArtifactsDir: t.TempDir()})
	if err != nil {
		t.Fatalf("реестр: %v", err)
	}
	admin := NewAdmin(reg, "")

	w, out := adminRequest(t, admin, http.MethodPost, "/api/media/engines/ace/load", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("load: HTTP %d (%s)", w.Code, w.Body.String())
	}
	if gotModel != "turbo" {
		t.Errorf("в движок ушла модель %q, ожидалась turbo (по умолчанию)", gotModel)
	}
	if out["status"] != "ok" {
		t.Errorf("ответ %v", out)
	}
}

func errCode(out map[string]any) string {
	errObj, ok := out["error"].(map[string]any)
	if !ok {
		return ""
	}
	code, _ := errObj["code"].(string)
	return code
}
