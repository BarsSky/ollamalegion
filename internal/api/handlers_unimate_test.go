//go:build llama_stub

// handlers_unimate_test.go — R903: прокси-поверхность /api/v1/unimate/*.
//
// Проверяются те же свойства, что у media/train: путь переписывается на
// /api/unimate/*, серверный токен подставляется (клиентский не доезжает),
// multipart и Range проходят потоком, ?backend= выбирает запись, нет
// unimate-бэкенда — внятный 503, а не проваливание в текст.
package api

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func unimateBackendFor(t *testing.T, id string, workerURL string, healthy bool) types.Backend {
	t.Helper()
	u, err := url.Parse(workerURL)
	if err != nil {
		t.Fatalf("parse worker url: %v", err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("порт тестового воркера: %v", err)
	}
	status := types.StatusUnhealthy
	if healthy {
		status = types.StatusHealthy
	}
	return types.Backend{
		ID: id, Name: id, Host: u.Hostname(), UnimatePort: port,
		Type: types.BackendTypeUnimate, Status: status,
	}
}

func TestUnimateProxy_ForwardsPathBodyTokenAndQuery(t *testing.T) {
	t.Setenv("UNIMATE_API_TOKEN", "server-secret")
	var gotPath, gotToken, gotQuery, gotBody string
	var gotMethod string
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod, gotToken = r.URL.Path, r.Method, r.Header.Get("X-API-Token")
		gotQuery = r.URL.RawQuery
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Location", "/api/unimate/jobs/job-1")
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"id":"job-1","status":"queued"}`)
	}))
	defer worker.Close()
	backend := unimateBackendFor(t, "u1", worker.URL, true)
	s, cleanup := setupTestServerWithBackends(t, []types.Backend{backend})
	defer cleanup()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/unimate/jobs?backend=u1&x=1",
		strings.NewReader(`{"assetId":"a1","prompt":"An object walks."}`))
	req.Header.Set("Content-Type", "application/json")
	// Клиентский токен не должен доехать до воркера как его собственный (R65d).
	req.Header.Set("X-API-Token", "client-token")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status=%d, want 202 (статус воркера как есть): %s", rec.Code, rec.Body.String())
	}
	if gotPath != "/api/unimate/jobs" || gotMethod != http.MethodPost {
		t.Fatalf("на воркер ушло %s %s", gotMethod, gotPath)
	}
	if gotQuery != "x=1" {
		t.Fatalf("query=%q, backend= не должен уезжать воркеру", gotQuery)
	}
	if gotToken != "server-secret" {
		t.Fatalf("X-API-Token=%q, want server-secret", gotToken)
	}
	if gotBody != `{"assetId":"a1","prompt":"An object walks."}` {
		t.Fatalf("тело изменено: %q", gotBody)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "json") {
		t.Fatalf("Content-Type=%q", ct)
	}
	if rec.Header().Get("X-Unimate-Backend") != "u1" {
		t.Fatalf("X-Unimate-Backend=%q", rec.Header().Get("X-Unimate-Backend"))
	}
	if rec.Header().Get("Location") != "/api/unimate/jobs/job-1" {
		t.Fatalf("Location не проброшен: %q", rec.Header().Get("Location"))
	}
}

func TestUnimateProxy_UploadMultipartAndArtifactRange(t *testing.T) {
	var wantBody []byte
	var gotBody []byte
	var gotRange, gotContentType string
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/unimate/assets":
			gotContentType = r.Header.Get("Content-Type")
			gotBody, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"humanoid-3f2a","status":"uploaded"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/unimate/artifacts/job-1/out.glb":
			gotRange = r.Header.Get("Range")
			w.Header().Set("Content-Type", "model/gltf-binary")
			w.Header().Set("Content-Range", "bytes 0-3/100")
			w.Header().Set("Accept-Ranges", "bytes")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "glTF")
		default:
			http.NotFound(w, r)
		}
	}))
	defer worker.Close()
	s, cleanup := setupTestServerWithBackends(t, []types.Backend{unimateBackendFor(t, "u1", worker.URL, true)})
	defer cleanup()

	// multipart-загрузка рига.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "humanoid.glb")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("glTF-a-test-rig"))
	_ = mw.Close()
	wantBody = append([]byte(nil), body.Bytes()...)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/unimate/assets", bytes.NewReader(wantBody))
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload status=%d: %s", rec.Code, rec.Body.String())
	}
	if !strings.HasPrefix(gotContentType, "multipart/form-data") {
		t.Fatalf("Content-Type воркера=%q", gotContentType)
	}
	if !bytes.Equal(gotBody, wantBody) {
		t.Fatalf("multipart-тело изменилось по пути: got %d bytes, want %d", len(gotBody), len(wantBody))
	}

	// Range-скачивание артефакта.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/unimate/artifacts/job-1/out.glb", nil)
	req.Header.Set("Range", "bytes=0-3")
	rec = httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("artifact status=%d: %s", rec.Code, rec.Body.String())
	}
	if gotRange != "bytes=0-3" {
		t.Fatalf("Range не проброшен: %q", gotRange)
	}
	if rec.Body.String() != "glTF" {
		t.Fatalf("тело Range=%q", rec.Body.String())
	}
	if rec.Header().Get("Content-Range") != "bytes 0-3/100" || rec.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("Range-заголовки потеряны: %v", rec.Header())
	}
}

func TestUnimateProxy_BackendSelectionAndErrors(t *testing.T) {
	mk := func(id string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"served_by":"`+id+`"}`)
		}))
	}
	w1, w2 := mk("u1"), mk("u2") // w1 намеренно unhealthy, w2 здоров
	defer w1.Close()
	defer w2.Close()
	b1 := unimateBackendFor(t, "u1", w1.URL, false)
	b2 := unimateBackendFor(t, "u2", w2.URL, true)
	text := types.Backend{ID: "llm1", Host: "localhost", CppWorkerPort: 18092,
		Type: types.BackendTypeLlamaCpp, Status: types.StatusHealthy}
	s, cleanup := setupTestServerWithBackends(t, []types.Backend{b1, b2, text})
	defer cleanup()

	// Без ?backend= — первый здоровый (u2), а не первый по порядку (u1).
	get := func(path string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	code, body := get("/api/v1/unimate/capabilities")
	if code != http.StatusOK || !strings.Contains(body, `"u2"`) {
		t.Fatalf("без backend: %d %s, ожидался u2", code, body)
	}
	code, body = get("/api/v1/unimate/capabilities?backend=u1")
	if code != http.StatusOK || !strings.Contains(body, `"u1"`) {
		t.Fatalf("?backend=u1: %d %s", code, body)
	}
	code, body = get("/api/v1/unimate/capabilities?backend=nope")
	if code != http.StatusNotFound || !strings.Contains(body, "unimate_backend_not_found") {
		t.Fatalf("неизвестный backend: %d %s", code, body)
	}
	code, body = get("/api/v1/unimate/capabilities?backend=llm1")
	if code != http.StatusBadRequest || !strings.Contains(body, "unimate_backend_invalid") {
		t.Fatalf("чужой тип backend: %d %s", code, body)
	}
	// Неизвестный путь/метод — 404, а не прозрачный прокси.
	code, _ = get("/api/v1/unimate/nope")
	if code != http.StatusNotFound {
		t.Fatalf("неизвестный путь: %d, want 404", code)
	}
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/unimate/capabilities", nil)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE capabilities: %d, want 404", rec.Code)
	}
}

func TestUnimateProxy_Forwards409Conflict(t *testing.T) {
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/unimate/jobs" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":{"code":"asset_not_preprocessed","message":"разметьте риг"}}`)
	}))
	defer worker.Close()
	s, cleanup := setupTestServerWithBackends(t, []types.Backend{unimateBackendFor(t, "u1", worker.URL, true)})
	defer cleanup()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/unimate/jobs", strings.NewReader(`{"assetId":"a","prompt":"x"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d, want 409 (статус воркера как есть): %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "asset_not_preprocessed") {
		t.Fatalf("тело конфликта потеряно: %s", rec.Body.String())
	}
}

func TestUnimateProxy_NoBackendIs503(t *testing.T) {
	s, cleanup := setupTestServerWithBackends(t, []types.Backend{{
		ID: "llm1", Host: "localhost", CppWorkerPort: 18092,
		Type: types.BackendTypeLlamaCpp, Status: types.StatusHealthy,
	}})
	defer cleanup()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/unimate/capabilities", nil)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d, want 503: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "unimate_backend_unavailable") {
		t.Fatalf("нет кода unimate_backend_unavailable: %s", rec.Body.String())
	}
}

func TestUnimateBackends_ListAndSelected(t *testing.T) {
	mk := func() *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	}
	w1, w2 := mk(), mk()
	defer w1.Close()
	defer w2.Close()
	s, cleanup := setupTestServerWithBackends(t, []types.Backend{
		unimateBackendFor(t, "u-bad", w1.URL, false),
		unimateBackendFor(t, "u-good", w2.URL, true),
	})
	defer cleanup()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/unimate/backends", nil)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("backends: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Backends []unimateBackend `json:"backends"`
		Selected string           `json:"selected"`
		Total    int              `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("JSON: %v", err)
	}
	if out.Total != 2 || len(out.Backends) != 2 || out.Selected != "u-good" {
		t.Fatalf("backends=%+v selected=%q", out.Backends, out.Selected)
	}
	if out.Backends[0].UnimatePort == 0 {
		t.Fatal("unimatePort потерян в списке")
	}
}
