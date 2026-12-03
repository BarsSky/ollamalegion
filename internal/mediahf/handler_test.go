package mediahf

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ollama-loadbalancer/internal/hfpull"
	"ollama-loadbalancer/internal/mediaengine"
)

const testToken = "media-hf-token"

// ============================================================
// Поддельный хаб (search/tree/resolve)
// ============================================================

type fakeHub struct {
	t      *testing.T
	mu     sync.Mutex
	server *httptest.Server
	files  map[string][]byte
	// blockTree, если задан, держит ответ дерева до закрытия канала: так
	// проверяется «вторая загрузка того же источника» (409).
	blockTree chan struct{}
	hits      int
}

func newFakeHub(t *testing.T) *fakeHub {
	t.Helper()
	h := &fakeHub{t: t, files: map[string][]byte{}}
	h.server = httptest.NewServer(http.HandlerFunc(h.handle))
	t.Cleanup(h.server.Close)
	return h
}

func (h *fakeHub) addFile(path string, body string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.files[path] = []byte(body)
}

func (h *fakeHub) client() *hfpull.Client {
	return hfpull.NewClient(hfpull.Config{Endpoint: h.server.URL, HTTPClient: h.server.Client()})
}

func (h *fakeHub) handle(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.hits++
	block := h.blockTree
	files := map[string][]byte{}
	for p, b := range h.files {
		files[p] = b
	}
	h.mu.Unlock()

	switch {
	case r.URL.Path == "/api/models":
		writeJSON(w, http.StatusOK, []map[string]any{
			{"id": "ACE-Music/Ace-Step1.5", "downloads": 10, "likes": 1, "gated": false},
		})
		return
	case strings.Contains(r.URL.Path, "/tree/"):
		if block != nil {
			<-block
		}
		entries := make([]map[string]any, 0, len(files))
		for p, b := range files {
			sum := sha256.Sum256(b)
			entries = append(entries, map[string]any{
				"type": "file", "path": p, "size": len(b), "oid": "blob",
				"lfs": map[string]any{"oid": hex.EncodeToString(sum[:]), "size": len(b)},
			})
		}
		writeJSON(w, http.StatusOK, entries)
		return
	case strings.Contains(r.URL.Path, "/resolve/"):
		idx := strings.Index(r.URL.Path, "/resolve/")
		_, filePath, _ := strings.Cut(r.URL.Path[idx+len("/resolve/"):], "/")
		body, ok := files[filePath]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write(body)
		return
	}
	http.NotFound(w, r)
}

// ============================================================
// Стенд
// ============================================================

// stand — воркер как он есть: реестр движков + хранилище + поверхность.
type stand struct {
	hub    *fakeHub
	store  *hfpull.Store
	reg    *mediaengine.Registry
	hf     *Handler
	server *httptest.Server
	root   string
}

func newStand(t *testing.T) *stand {
	t.Helper()
	hub := newFakeHub(t)
	hub.addFile("config.json", `{"model":"ace"}`)
	hub.addFile("vae/model.safetensors", "vae-weights")

	cat := &mediaengine.Catalog{
		Version: 1,
		Engines: []mediaengine.EngineSpec{
			{
				ID:               "mock-audio",
				Kind:             mediaengine.KindAudio,
				Protocol:         mediaengine.ProtocolBuiltinMock,
				CancelGenerating: true,
				Models: []mediaengine.ModelSpec{
					{ID: "mock-tone", VRAMEstimateMB: 512, Formats: []string{"wav"}, Default: true},
				},
			},
			{
				ID:       "ace-step-1.5",
				Kind:     mediaengine.KindAudio,
				Protocol: mediaengine.ProtocolHTTPJSON,
				Endpoint: "http://127.0.0.1:1",
				Models: []mediaengine.ModelSpec{
					{
						ID:             "acestep-v15-turbo",
						VRAMEstimateMB: 6500,
						Formats:        []string{"wav"},
						Source: &mediaengine.ModelSource{
							Repo:  "ACE-Music/Ace-Step1.5",
							Files: []string{"config.json", "vae"},
						},
					},
				},
			},
		},
	}

	root := t.TempDir()
	store := &hfpull.Store{Root: root, Client: hub.client(), Concurrency: 1}
	reg, err := mediaengine.NewRegistry(cat, mediaengine.Options{
		ModelStatus: func(engineID string, m mediaengine.ModelSpec) mediaengine.InstallState {
			return InstallStateOf(store, engineID, m)
		},
	})
	if err != nil {
		t.Fatalf("реестр: %v", err)
	}
	hf := New(Config{
		Registry: reg,
		Store:    store,
		Token:    testToken,
		Limits:   Limits{MaxFileMB: 1024, MaxTotalMB: 2048, Concurrency: 1},
	})
	// Поверхность в воркере живёт под /api/media/hf; в тесте подставляем
	// префикс, чтобы запросы были короткими и читаемыми.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = "/api/media/hf" + r.URL.Path
		hf.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return &stand{hub: hub, store: store, reg: reg, hf: hf, server: srv, root: root}
}

type apiResp struct {
	status int
	body   map[string]any
	raw    string
}

func (s *stand) call(t *testing.T, method, path, token, body string) apiResp {
	t.Helper()
	var rdr *strings.Reader
	if body == "" {
		rdr = strings.NewReader("")
	} else {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, s.server.URL+path, rdr)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if token != "" {
		req.Header.Set("X-API-Token", token)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("чтение ответа: %v", err)
	}
	out := apiResp{status: resp.StatusCode, raw: string(raw)}
	_ = json.Unmarshal(raw, &out.body)
	return out
}

// pullView ищет загрузку по id в ответе /pulls.
func (s *stand) pullByID(t *testing.T, id string) map[string]any {
	t.Helper()
	resp := s.call(t, http.MethodGet, "/status", testToken, "")
	if resp.status != http.StatusOK {
		t.Fatalf("status: %d %s", resp.status, resp.raw)
	}
	pulls, _ := resp.body["pulls"].([]any)
	for _, item := range pulls {
		p, _ := item.(map[string]any)
		if p["id"] == id {
			return p
		}
	}
	t.Fatalf("загрузка %s не найдена в %s", id, resp.raw)
	return nil
}

// waitPhase ждёт терминальной фазы загрузки.
func (s *stand) waitPhase(t *testing.T, id string, want ...string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		last = s.pullByID(t, id)
		phase, _ := last["phase"].(string)
		for _, w := range want {
			if phase == w {
				return last
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("загрузка %s не дошла до %v: %+v", id, want, last)
	return nil
}

// startPull запускает загрузку и возвращает её id.
func (s *stand) startPull(t *testing.T, body string) string {
	t.Helper()
	resp := s.call(t, http.MethodPost, "/pull", testToken, body)
	if resp.status != http.StatusAccepted {
		t.Fatalf("pull: %d %s", resp.status, resp.raw)
	}
	pull, _ := resp.body["pull"].(map[string]any)
	id, _ := pull["id"].(string)
	if id == "" {
		t.Fatalf("в ответе нет id загрузки: %s", resp.raw)
	}
	return id
}

// ============================================================
// Тесты
// ============================================================

func TestAuth(t *testing.T) {
	s := newStand(t)
	if resp := s.call(t, http.MethodGet, "/status", "", ""); resp.status != http.StatusUnauthorized {
		t.Fatalf("без токена: %d, ожидался 401", resp.status)
	}
	if resp := s.call(t, http.MethodGet, "/status", "чужой", ""); resp.status != http.StatusUnauthorized {
		t.Fatalf("чужой токен: %d, ожидался 401", resp.status)
	}
	if resp := s.call(t, http.MethodGet, "/status", testToken, ""); resp.status != http.StatusOK {
		t.Fatalf("с токеном: %d %s", resp.status, resp.raw)
	}
}

func TestStatus_ListsModelsWithInstallState(t *testing.T) {
	s := newStand(t)
	resp := s.call(t, http.MethodGet, "/status", testToken, "")
	if resp.status != http.StatusOK {
		t.Fatalf("status: %d %s", resp.status, resp.raw)
	}
	if resp.body["root"] == "" || resp.body["root"] == nil {
		t.Errorf("в статусе нет корня установки: %s", resp.raw)
	}
	models, _ := resp.body["models"].([]any)
	if len(models) != 2 {
		t.Fatalf("моделей %d, ожидалось 2: %s", len(models), resp.raw)
	}
	byRef := map[string]map[string]any{}
	for _, item := range models {
		m, _ := item.(map[string]any)
		ref, _ := m["ref"].(string)
		byRef[ref] = m
	}

	mock, ok := byRef["mock-audio/mock-tone"]
	if !ok {
		t.Fatalf("нет модели синтетики: %v", byRef)
	}
	if _, has := mock["source"]; has {
		t.Errorf("у синтетики появился источник весов: %v", mock["source"])
	}
	mockInstall, _ := mock["install"].(map[string]any)
	if mockInstall["ready"] != true {
		t.Errorf("модель без источника не готова: %v", mockInstall)
	}

	ace, ok := byRef["ace-step-1.5/acestep-v15-turbo"]
	if !ok {
		t.Fatalf("нет модели ACE-Step: %v", byRef)
	}
	src, _ := ace["source"].(map[string]any)
	if src["repo"] != "ACE-Music/Ace-Step1.5" || src["revision"] != "main" {
		t.Errorf("источник в статусе неверен: %v", src)
	}
	install, _ := ace["install"].(map[string]any)
	if install["ready"] != false {
		t.Errorf("неустановленная модель объявлена готовой: %v", install)
	}
	if reason, _ := install["reason"].(string); reason == "" {
		t.Errorf("нет причины «не готово»: %v", install)
	}
	if dir, _ := install["dir"].(string); !strings.HasPrefix(dir, s.root) {
		t.Errorf("каталог установки вне корня: %q", dir)
	}
}

// TestPullByRef_DownloadsAndGetsReady — основной путь: POST /pull по модели из
// каталога скачивает источник, статус становится ready, гейт запускает.
func TestPullByRef_DownloadsAndGetsReady(t *testing.T) {
	s := newStand(t)

	// До загрузки реестр отказывает: весов нет. Модель задана явно — иначе
	// Resolve честно выберет синтетику (она первая в каталоге) и гейт не
	// спросится вовсе.
	before := map[string]any{"format": "wav", "prompt": "lo-fi", "model": "ace-step-1.5/acestep-v15-turbo"}
	if _, err := s.reg.Factory()(before); err == nil {
		t.Fatalf("гейт пропустил запуск без весов")
	}

	id := s.startPull(t, `{"engine":"ace-step-1.5","model":"acestep-v15-turbo"}`)
	done := s.waitPhase(t, id, "done")
	if done["ref"] != "ace-step-1.5/acestep-v15-turbo" {
		t.Errorf("ref загрузки: %v", done["ref"])
	}
	progress, _ := done["progress"].(map[string]any)
	if progress["percent"] != float64(100) {
		t.Errorf("процент завершённой загрузки: %v", progress["percent"])
	}
	install, _ := done["install"].(map[string]any)
	if install["ready"] != true {
		t.Errorf("после загрузки не ready: %v", install)
	}

	// Файлы на диске в раскладке <root>/<owner>/<name>/<rev>/...
	file := filepath.Join(s.root, "ACE-Music", "Ace-Step1.5", "main", "vae", "model.safetensors")
	if blob, err := os.ReadFile(file); err != nil || string(blob) != "vae-weights" {
		t.Fatalf("файл не установлен: %v (%q)", err, string(blob))
	}

	// Статус и гейт видят установку без перезапуска.
	status := s.call(t, http.MethodGet, "/status", testToken, "")
	models, _ := status.body["models"].([]any)
	found := false
	for _, item := range models {
		m, _ := item.(map[string]any)
		if m["ref"] != "ace-step-1.5/acestep-v15-turbo" {
			continue
		}
		inst, _ := m["install"].(map[string]any)
		found = inst["ready"] == true
	}
	if !found {
		t.Errorf("статус не видит установленную модель: %s", status.raw)
	}
	if _, err := s.reg.Factory()(map[string]any{"format": "wav", "prompt": "lo-fi",
		"model": "ace-step-1.5/acestep-v15-turbo"}); err != nil {
		t.Errorf("гейт не пустил модель после установки: %v", err)
	}
}

func TestPull_InputErrors(t *testing.T) {
	s := newStand(t)

	resp := s.call(t, http.MethodPost, "/pull", testToken, `{"engine":"ace-step-1.5","model":"nope"}`)
	if resp.status != http.StatusBadRequest {
		t.Fatalf("неизвестная модель: %d %s", resp.status, resp.raw)
	}
	if code := errCode(resp.body); code != "model_not_found" {
		t.Errorf("код ошибки %q", code)
	}

	// Модель синтетики: источников у неё нет — это не «скачай что-нибудь».
	resp = s.call(t, http.MethodPost, "/pull", testToken, `{"engine":"mock-audio","model":"mock-tone"}`)
	if resp.status != http.StatusBadRequest || errCode(resp.body) != "no_source" {
		t.Fatalf("модель без источника: %d %s", resp.status, resp.raw)
	}

	resp = s.call(t, http.MethodPost, "/pull", testToken, `{}`)
	if resp.status != http.StatusBadRequest || errCode(resp.body) != "source_required" {
		t.Fatalf("пустой запрос: %d %s", resp.status, resp.raw)
	}

	// Небезопасный шаблон отвергается ДО сети (path traversal).
	resp = s.call(t, http.MethodPost, "/pull", testToken, `{"repo":"a/b","files":["../x"]}`)
	if resp.status != http.StatusBadRequest {
		t.Fatalf("шаблон с ..: %d %s", resp.status, resp.raw)
	}
	if !strings.Contains(resp.raw, "path") {
		t.Errorf("ошибка пути не названа: %s", resp.raw)
	}

	resp = s.call(t, http.MethodPost, "/pull", testToken, `{"repo":`)
	if resp.status != http.StatusBadRequest || errCode(resp.body) != "bad_json" {
		t.Fatalf("битый JSON: %d %s", resp.status, resp.raw)
	}
}

func TestPull_DuplicateRunningConflict(t *testing.T) {
	s := newStand(t)
	block := make(chan struct{})
	s.hub.mu.Lock()
	s.hub.blockTree = block
	s.hub.mu.Unlock()

	id := s.startPull(t, `{"engine":"ace-step-1.5","model":"acestep-v15-turbo"}`)
	// Вторая загрузка того же источника — 409: два загрузчика в один каталог
	// писали бы одни и те же .part-файлы.
	resp := s.call(t, http.MethodPost, "/pull", testToken, `{"engine":"ace-step-1.5","model":"acestep-v15-turbo"}`)
	if resp.status != http.StatusConflict {
		t.Fatalf("повторная загрузка: %d %s", resp.status, resp.raw)
	}
	if code := errCode(resp.body); code != "already_running" {
		t.Errorf("код конфликта %q", code)
	}

	// Отмена освобождает источник.
	cancel := s.call(t, http.MethodPost, "/cancel", testToken, `{"id":"`+id+`"}`)
	if cancel.status != http.StatusOK {
		t.Fatalf("отмена: %d %s", cancel.status, cancel.raw)
	}
	close(block)
	s.waitPhase(t, id, "canceled")
}

func TestCancel_PhaseAndNotFound(t *testing.T) {
	s := newStand(t)
	block := make(chan struct{})
	s.hub.mu.Lock()
	s.hub.blockTree = block
	s.hub.mu.Unlock()

	id := s.startPull(t, `{"engine":"ace-step-1.5","model":"acestep-v15-turbo"}`)
	if resp := s.call(t, http.MethodPost, "/cancel", testToken, `{"id":"`+id+`"}`); resp.status != http.StatusOK {
		t.Fatalf("отмена: %d %s", resp.status, resp.raw)
	}
	close(block)
	state := s.waitPhase(t, id, "canceled")
	if state["error"] == nil {
		t.Errorf("отмена без причины: %+v", state)
	}

	// Отмена уже завершённой — 409 и честный текст.
	if resp := s.call(t, http.MethodPost, "/cancel", testToken, `{"id":"`+id+`"}`); resp.status != http.StatusConflict {
		t.Errorf("повторная отмена: %d %s", resp.status, resp.raw)
	}
	if resp := s.call(t, http.MethodPost, "/cancel", testToken, `{"id":"hf-нет"}`); resp.status != http.StatusNotFound {
		t.Errorf("неизвестная загрузка: %d", resp.status)
	}
}

func TestCleanup_RemovesInstallAndRefusesWhileRunning(t *testing.T) {
	s := newStand(t)
	id := s.startPull(t, `{"engine":"ace-step-1.5","model":"acestep-v15-turbo"}`)
	s.waitPhase(t, id, "done")

	dir := filepath.Join(s.root, "ACE-Music", "Ace-Step1.5", "main")
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("установка отсутствует: %v", err)
	}
	resp := s.call(t, http.MethodPost, "/cleanup", testToken, `{"engine":"ace-step-1.5","model":"acestep-v15-turbo"}`)
	if resp.status != http.StatusOK {
		t.Fatalf("cleanup: %d %s", resp.status, resp.raw)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("каталог установки остался: %v", err)
	}

	// Пока идёт загрузка, удалять нельзя: загрузчик писал бы в удалённое дерево.
	block := make(chan struct{})
	s.hub.mu.Lock()
	s.hub.blockTree = block
	s.hub.mu.Unlock()
	running := s.startPull(t, `{"engine":"ace-step-1.5","model":"acestep-v15-turbo"}`)
	resp = s.call(t, http.MethodPost, "/cleanup", testToken, `{"engine":"ace-step-1.5","model":"acestep-v15-turbo"}`)
	if resp.status != http.StatusConflict {
		t.Errorf("cleanup во время загрузки: %d %s", resp.status, resp.raw)
	}
	s.call(t, http.MethodPost, "/cancel", testToken, `{"id":"`+running+`"}`)
	close(block)
	s.waitPhase(t, running, "canceled")
}

func TestFilesAndSearch(t *testing.T) {
	s := newStand(t)

	if resp := s.call(t, http.MethodGet, "/files", testToken, ""); resp.status != http.StatusBadRequest {
		t.Errorf("files без repo: %d %s", resp.status, resp.raw)
	}
	resp := s.call(t, http.MethodGet, "/files?repo=ACE-Music/Ace-Step1.5", testToken, "")
	if resp.status != http.StatusOK {
		t.Fatalf("files: %d %s", resp.status, resp.raw)
	}
	files, _ := resp.body["files"].([]any)
	if len(files) != 2 {
		t.Errorf("файлов %d, ожидалось 2: %s", len(files), resp.raw)
	}
	first, _ := files[0].(map[string]any)
	if first["sha256"] == "" || first["sha256"] == nil {
		t.Errorf("у LFS-файла нет sha256: %v", first)
	}

	resp = s.call(t, http.MethodGet, "/search?q=ace", testToken, "")
	if resp.status != http.StatusOK {
		t.Fatalf("search: %d %s", resp.status, resp.raw)
	}
	repos, _ := resp.body["repos"].([]any)
	if len(repos) != 1 {
		t.Errorf("репозиториев %d: %s", len(repos), resp.raw)
	}
	// Пустой запрос — 400 (класс usage), а не «весь хаб».
	if resp := s.call(t, http.MethodGet, "/search", testToken, ""); resp.status != http.StatusBadRequest {
		t.Errorf("пустой поиск: %d %s", resp.status, resp.raw)
	}

	if resp := s.call(t, http.MethodGet, "/progress?id=нет", testToken, ""); resp.status != http.StatusNotFound {
		t.Errorf("неизвестный прогресс: %d", resp.status)
	}
	if resp := s.call(t, http.MethodGet, "/nope", testToken, ""); resp.status != http.StatusNotFound {
		t.Errorf("неизвестный путь: %d", resp.status)
	}
	if resp := s.call(t, http.MethodPost, "/status", testToken, "{}"); resp.status != http.StatusMethodNotAllowed {
		t.Errorf("POST /status: %d", resp.status)
	}
}

func TestProgressByRef(t *testing.T) {
	s := newStand(t)
	id := s.startPull(t, `{"engine":"ace-step-1.5","model":"acestep-v15-turbo"}`)
	s.waitPhase(t, id, "done")

	resp := s.call(t, http.MethodGet, "/progress?ref=ace-step-1.5/acestep-v15-turbo", testToken, "")
	if resp.status != http.StatusOK {
		t.Fatalf("прогресс по ref: %d %s", resp.status, resp.raw)
	}
	pull, _ := resp.body["pull"].(map[string]any)
	if pull["id"] != id {
		t.Errorf("прогресс по ref вернул другую загрузку: %v", pull["id"])
	}
}

func TestHistoryTrim(t *testing.T) {
	s := newStand(t)
	for i := 0; i < 3; i++ {
		id := s.startPull(t, `{"engine":"ace-step-1.5","model":"acestep-v15-turbo"}`)
		s.waitPhase(t, id, "done")
	}
	resp := s.call(t, http.MethodGet, "/pulls", testToken, "")
	pulls, _ := resp.body["pulls"].([]any)
	if len(pulls) != 3 {
		t.Fatalf("загрузок в истории %d, ожидалось 3: %s", len(pulls), resp.raw)
	}
	// Свежие первыми.
	first, _ := pulls[0].(map[string]any)
	last, _ := pulls[len(pulls)-1].(map[string]any)
	if fmt.Sprint(first["startedAt"]) < fmt.Sprint(last["startedAt"]) {
		t.Errorf("порядок истории неверен: %v vs %v", first["startedAt"], last["startedAt"])
	}
}

func TestInstallStateOf_NilSourceIsReady(t *testing.T) {
	st := InstallStateOf(nil, "mock", mediaengine.ModelSpec{ID: "x"})
	if !st.Ready {
		t.Errorf("модель без источника должна быть готова: %+v", st)
	}
	st = InstallStateOf(nil, "e", mediaengine.ModelSpec{ID: "y", Source: &mediaengine.ModelSource{Repo: "a/b"}})
	if st.Ready || st.Reason == "" {
		t.Errorf("модель с источником без хранилища: %+v", st)
	}
}

// errCode — код из {"error":{"code":...}}.
func errCode(body map[string]any) string {
	errObj, _ := body["error"].(map[string]any)
	code, _ := errObj["code"].(string)
	return code
}
