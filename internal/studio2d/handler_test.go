package studio2d

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newTestServer(t *testing.T, token string, opts Options) *httptest.Server {
	t.Helper()
	s := newTestStore(t, opts)
	srv := httptest.NewServer(NewHandler(s, token))
	t.Cleanup(srv.Close)
	return srv
}

func doStudio2D(t *testing.T, method, url, token string, body []byte) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("X-API-Token", token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	return resp
}

func TestHandlerProjectsAndAuth(t *testing.T) {
	srv := newTestServer(t, "secret", Options{})
	resp := doStudio2D(t, http.MethodGet, srv.URL+"/health", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/health=%d", resp.StatusCode)
	}
	resp.Body.Close()

	// R1046: WebUI проверяет доступность модуля через same-origin nginx-прокси.
	resp = doStudio2D(t, http.MethodGet, srv.URL+"/api/v1/studio2d/health", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/api/v1/studio2d/health=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doStudio2D(t, http.MethodGet, srv.URL+"/api/v1/studio2d/projects", "", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized=%d", resp.StatusCode)
	}
	resp.Body.Close()

	project := testProject("walk", 512, 64)
	resp = doStudio2D(t, http.MethodPost, srv.URL+"/api/v1/studio2d/projects", "secret", project)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create=%d", resp.StatusCode)
	}
	var created struct {
		Project Meta `json:"project"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	resp.Body.Close()
	id := created.Project.ID
	if id == "" {
		t.Fatal("create returned empty id")
	}

	resp = doStudio2D(t, http.MethodGet, srv.URL+"/api/v1/studio2d/projects", "secret", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list=%d", resp.StatusCode)
	}
	var listed struct {
		Projects []Meta `json:"projects"`
		Count    int    `json:"count"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	resp.Body.Close()
	if listed.Count != 1 || len(listed.Projects) != 1 || listed.Projects[0].Name != "walk" {
		t.Fatalf("list=%+v", listed)
	}

	resp = doStudio2D(t, http.MethodGet, srv.URL+"/api/v1/studio2d/projects/"+id, "secret", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get=%d", resp.StatusCode)
	}
	var got struct {
		Project Meta            `json:"project"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode get: %v", err)
	}
	resp.Body.Close()
	if !strings.Contains(string(got.Data), `"format":"studio2d-project"`) {
		t.Fatalf("get data lost: %s", got.Data)
	}

	resp = doStudio2D(t, http.MethodPut, srv.URL+"/api/v1/studio2d/projects/"+id, "secret", testProject("run", 256, 128))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doStudio2D(t, http.MethodDelete, srv.URL+"/api/v1/studio2d/projects/"+id, "secret", nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doStudio2D(t, http.MethodGet, srv.URL+"/api/v1/studio2d/projects/"+id, "secret", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("get deleted=%d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestHandlerRejectsInvalidAndOversized(t *testing.T) {
	srv := newTestServer(t, "", Options{MaxProjectBytes: 64})
	resp := doStudio2D(t, http.MethodPost, srv.URL+"/api/v1/studio2d/projects", "", []byte(`{"format":"studio2d-project","version":1,"sheet":{"dataUrl":"data:image/png;base64,AA==","width":1,"height":1}}`))
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doStudio2D(t, http.MethodPost, srv.URL+"/api/v1/studio2d/projects", "", []byte(`not json`))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid=%d", resp.StatusCode)
	}
	resp.Body.Close()
}
