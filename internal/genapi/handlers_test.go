package genapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ollama-loadbalancer/internal/genjob"
)

const testToken = "test-token"

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	store := genjob.NewStore(4)
	h := NewHandler(Config{
		Prefix: "/api/media",
		Kind:   "media",
		Token:  testToken,
		Store:  store,
		Capabilities: func() map[string]any {
			return map[string]any{"engines": []string{"mock"}}
		},
		Factory: MediaFactory(t.TempDir(), 2, time.Millisecond),
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func do(t *testing.T, method, url, token string, body string) *http.Response {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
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

func decode(t *testing.T, resp *http.Response, out any) {
	t.Helper()
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatalf("декодирование ответа: %v", err)
	}
}

// waitCompleted — опрос задания до терминального состояния с дедлайном.
func waitCompleted(t *testing.T, base, id string) genjob.Job {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var job genjob.Job
	for time.Now().Before(deadline) {
		resp := do(t, http.MethodGet, base+"/api/media/jobs/"+id, testToken, "")
		decode(t, resp, &job)
		if job.State == genjob.StateCompleted {
			return job
		}
		if job.State == genjob.StateFailed {
			t.Fatalf("задание упало: %s", job.Error)
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("задание не завершилось: %+v", job)
	return job
}

func TestHealthWithoutToken(t *testing.T) {
	srv := newTestServer(t)
	resp := do(t, http.MethodGet, srv.URL+"/health", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/health без токена: %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestAuthRequired(t *testing.T) {
	srv := newTestServer(t)
	resp := do(t, http.MethodGet, srv.URL+"/api/media/capabilities", "", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("без токена ожидался 401, получено %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = do(t, http.MethodGet, srv.URL+"/api/media/capabilities", testToken, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("с токеном ожидался 200, получено %d", resp.StatusCode)
	}
	var caps map[string]any
	decode(t, resp, &caps)
	if caps["surface"] != "/api/media" {
		t.Fatalf("caps.surface = %v", caps["surface"])
	}
}

func TestCreateRunAndFetchArtifact(t *testing.T) {
	srv := newTestServer(t)
	resp := do(t, http.MethodPost, srv.URL+"/api/media/jobs", testToken, `{"model":"mock-audio","format":"wav"}`)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("создание задания: %d", resp.StatusCode)
	}
	var job genjob.Job
	decode(t, resp, &job)
	if job.ID == "" || job.State != genjob.StateQueued {
		t.Fatalf("странная карточка задания: %+v", job)
	}

	job = waitCompleted(t, srv.URL, job.ID)
	if len(job.Artifacts) != 1 || job.Artifacts[0].Format != "wav" {
		t.Fatalf("артефакты: %+v", job.Artifacts)
	}

	resp = do(t, http.MethodGet, srv.URL+"/api/media/artifacts/"+job.ID+"/output.wav", testToken, "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("артефакт: %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("чтение артефакта: %v", err)
	}
	if len(body) < 44 || string(body[0:4]) != "RIFF" {
		t.Fatalf("артефакт не WAV: %d байт, начало %q", len(body), string(body[:min(4, len(body))]))
	}
}

func TestCreateGLB(t *testing.T) {
	srv := newTestServer(t)
	resp := do(t, http.MethodPost, srv.URL+"/api/media/jobs", testToken, `{"model":"mock-3d","format":"glb"}`)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("создание: %d", resp.StatusCode)
	}
	var job genjob.Job
	decode(t, resp, &job)
	job = waitCompleted(t, srv.URL, job.ID)

	resp = do(t, http.MethodGet, srv.URL+"/api/media/artifacts/"+job.ID+"/output.glb", testToken, "")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if len(body) < 12 || string(body[0:4]) != "glTF" {
		t.Fatalf("артефакт не GLB: %q", string(body[:min(4, len(body))]))
	}
}

func TestBadFormatAndUnknownJob(t *testing.T) {
	srv := newTestServer(t)
	resp := do(t, http.MethodPost, srv.URL+"/api/media/jobs", testToken, `{"format":"mp4"}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("неизвестный формат: %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = do(t, http.MethodGet, srv.URL+"/api/media/jobs/job-missing", testToken, "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("несуществующее задание: %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestCancelRunningJob(t *testing.T) {
	store := genjob.NewStore(2)
	h := NewHandler(Config{
		Prefix:  "/api/media",
		Kind:    "media",
		Token:   testToken,
		Store:   store,
		Factory: MediaFactory(t.TempDir(), 200, 5*time.Millisecond),
	})
	srv := httptest.NewServer(h)
	defer srv.Close()

	resp := do(t, http.MethodPost, srv.URL+"/api/media/jobs", testToken, `{"format":"wav"}`)
	var job genjob.Job
	decode(t, resp, &job)

	// Дать заданию стартовать, затем отменить.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if j, _ := store.Get(job.ID); j.State == genjob.StateRunning {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	resp = do(t, http.MethodDelete, srv.URL+"/api/media/jobs/"+job.ID, testToken, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("отмена: %d", resp.StatusCode)
	}
	resp.Body.Close()

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if j, _ := store.Get(job.ID); j.State == genjob.StateCanceled {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	j, _ := store.Get(job.ID)
	t.Fatalf("задание не отменилось: %+v", j)
}

func TestArtifactNameTraversal(t *testing.T) {
	srv := newTestServer(t)
	resp := do(t, http.MethodGet, srv.URL+"/api/media/artifacts/job-x/..%2Fetc%2Fpasswd", testToken, "")
	if resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusNotFound {
		t.Fatalf("обход пути должен отклоняться, получено %d", resp.StatusCode)
	}
	resp.Body.Close()
}
