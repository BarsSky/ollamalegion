package hfpull

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ============================================================
// Поддельный хаб
// ============================================================

// fakeFile — файл поддельного хаба.
type fakeFile struct {
	body []byte
	// lfsSHA — sha256, который хаб объявит в lfs.oid. Пусто — объявить
	// настоящий sha256 тела; "-" — не объявлять LFS вовсе.
	lfsSHA string
	// status — если задан, resolve отвечает этим кодом вместо тела.
	status int
}

// fakeHub — минимальный HuggingFace для тестов: /api/models (поиск и
// карточка), дерево, resolve с Range.
type fakeHub struct {
	t      *testing.T
	mu     sync.Mutex
	server *httptest.Server

	repo   string
	files  map[string]fakeFile
	gated  bool
	token  string
	search []map[string]any

	pageSize int

	// emptyTree — дерево отвечает пустым списком (репозиторий без файлов).
	emptyTree bool

	treeHits   int
	fileHits   int
	rangeSeen  []string
	authHeader []string
	// afterBytes — сколько байт отдать, затем замереть (тест отмены).
	afterBytes int
	// treeURLs — адреса запросов дерева: тест держит размер страницы (хаб
	// отвечает 400 на limit=1000, а httptest принимает любой).
	treeURLs []string
}

func newFakeHub(t *testing.T, repo string) *fakeHub {
	t.Helper()
	h := &fakeHub{t: t, repo: repo, files: map[string]fakeFile{}}
	h.server = httptest.NewServer(http.HandlerFunc(h.handle))
	t.Cleanup(h.server.Close)
	return h
}

func (h *fakeHub) url() string { return h.server.URL }

func (h *fakeHub) client(cfg Config) *Client {
	if cfg.Endpoint == "" {
		cfg.Endpoint = h.server.URL
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = h.server.Client()
	}
	cfg.Token = h.token
	return NewClient(cfg)
}

// addFile кладёт файл в хаб (LFS с настоящим sha256).
func (h *fakeHub) addFile(path string, body []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.files[path] = fakeFile{body: body}
}

// addWrongSHA — LFS-файл с заведомо неверной sha256: так проверяется
// контроль целостности.
func (h *fakeHub) addWrongSHA(path string, body []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.files[path] = fakeFile{body: body, lfsSHA: strings.Repeat("0", 64)}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// treeEntries — записи дерева для текущего набора файлов.
func (h *fakeHub) treeEntries() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.emptyTree {
		return nil
	}
	paths := make([]string, 0, len(h.files))
	for p := range h.files {
		paths = append(paths, p)
	}
	// Дерево хаба отсортировано по пути — повторяем, чтобы тесты не зависели
	// от порядка map.
	for i := 0; i < len(paths); i++ {
		for j := i + 1; j < len(paths); j++ {
			if paths[j] < paths[i] {
				paths[i], paths[j] = paths[j], paths[i]
			}
		}
	}
	out := make([]map[string]any, 0, len(paths)+1)
	// Каталоги хаб тоже отдаёт: их пропуск проверяется отдельно.
	seenDirs := map[string]bool{}
	for _, p := range paths {
		if dir := pathDir(p); dir != "" && !seenDirs[dir] {
			seenDirs[dir] = true
			out = append(out, map[string]any{"type": "directory", "path": dir, "size": 0, "oid": "d"})
		}
		f := h.files[p]
		entry := map[string]any{"type": "file", "path": p, "size": len(f.body), "oid": "blob-" + p}
		if f.lfsSHA != "-" {
			sum := f.lfsSHA
			if sum == "" {
				sum = sha256Hex(f.body)
			}
			entry["lfs"] = map[string]any{"oid": sum, "size": len(f.body), "pointerSize": 134}
		}
		out = append(out, entry)
	}
	out = append(out, map[string]any{"type": "file", "path": ".gitattributes", "size": 12, "oid": "ga"})
	return out
}

func pathDir(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			return p[:i]
		}
	}
	return ""
}

func (h *fakeHub) handle(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.authHeader = append(h.authHeader, r.Header.Get("Authorization"))
	h.mu.Unlock()

	switch {
	case r.URL.Path == "/api/models" && r.Method == http.MethodGet:
		h.mu.Lock()
		items := h.search
		h.mu.Unlock()
		writeJSON(w, items)
		return
	case strings.HasPrefix(r.URL.Path, "/api/models/") && strings.Contains(r.URL.Path, "/tree/"):
		h.serveTree(w, r)
		return
	case strings.HasPrefix(r.URL.Path, "/api/models/"):
		h.serveInfo(w, r)
		return
	case strings.Contains(r.URL.Path, "/resolve/"):
		h.serveFile(w, r)
		return
	}
	http.NotFound(w, r)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (h *fakeHub) serveInfo(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	gated := h.gated
	h.mu.Unlock()
	writeJSON(w, map[string]any{
		"id": h.repo, "author": strings.Split(h.repo, "/")[0], "downloads": 10, "likes": 3,
		"gated": gated, "lastModified": "2026-01-02T03:04:05Z",
	})
}

func (h *fakeHub) serveTree(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	gated := h.gated
	pageSize := h.pageSize
	h.treeHits++
	h.treeURLs = append(h.treeURLs, r.URL.String())
	h.mu.Unlock()

	if gated {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "Invalid credentials in Authorization header"})
		return
	}
	entries := h.treeEntries()
	if pageSize > 0 {
		cursor, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		if cursor >= len(entries) {
			entries = nil
		} else if cursor+pageSize < len(entries) {
			entries = entries[cursor : cursor+pageSize]
			next := fmt.Sprintf("%s/api/models/%s/tree/main?recursive=true&expand=true&limit=100&cursor=%d",
				h.server.URL, h.repo, cursor+pageSize)
			w.Header().Set("Link", `<`+next+`>; rel="next"`)
		} else {
			entries = entries[cursor:]
		}
	}
	writeJSON(w, entries)
}

func (h *fakeHub) serveFile(w http.ResponseWriter, r *http.Request) {
	idx := strings.Index(r.URL.Path, "/resolve/")
	rest := r.URL.Path[idx+len("/resolve/"):]
	_, filePath, _ := strings.Cut(rest, "/")

	h.mu.Lock()
	f, ok := h.files[filePath]
	afterBytes := h.afterBytes
	h.fileHits++
	rangeHeader := r.Header.Get("Range")
	if rangeHeader != "" {
		h.rangeSeen = append(h.rangeSeen, rangeHeader)
	}
	h.mu.Unlock()

	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if f.status != 0 {
		w.WriteHeader(f.status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "проверочный отказ"})
		return
	}

	start := int64(0)
	if strings.HasPrefix(rangeHeader, "bytes=") {
		spec := strings.TrimSuffix(strings.TrimPrefix(rangeHeader, "bytes="), "-")
		if n, err := strconv.ParseInt(spec, 10, 64); err == nil && n > 0 && n <= int64(len(f.body)) {
			start = n
		}
	}
	remaining := f.body[start:]
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(remaining)))
	if start > 0 {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(f.body)-1, len(f.body)))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.WriteHeader(http.StatusOK)
	}
	if afterBytes > 0 {
		// Отдать кусок и замереть: клиент будет отменён из теста.
		_, _ = w.Write(remaining[:min(afterBytes, len(remaining))])
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
		return
	}
	_, _ = w.Write(remaining)
}

// ============================================================
// Клиент: поиск и дерево
// ============================================================

func TestClientSearch_FieldsAndAuth(t *testing.T) {
	hub := newFakeHub(t, "org/model")
	hub.search = []map[string]any{
		{"id": "ACE-Music/Ace-Step1.5", "downloads": 108162, "likes": 997, "pipeline_tag": "text-to-audio", "gated": false},
		{"id": "locked/private-model", "downloads": 5, "likes": 0, "gated": "manual", "private": true},
	}
	hub.token = "hf_secret"
	client := hub.client(Config{Token: "hf_secret"})

	repos, err := client.Search(context.Background(), "ace", 5)
	if err != nil {
		t.Fatalf("поиск: %v", err)
	}
	if len(repos) != 2 {
		t.Fatalf("репозиториев %d, ожидалось 2", len(repos))
	}
	if repos[0].Author != "ACE-Music" || repos[0].Name != "Ace-Step1.5" {
		t.Errorf("author/name разобраны неверно: %+v", repos[0])
	}
	if repos[0].Downloads != 108162 || repos[0].PipelineTag != "text-to-audio" {
		t.Errorf("поля поиска не разобраны: %+v", repos[0])
	}
	// Строковая форма gated ("manual") обязана читаться как «закрыт»: именно
	// так хаб помечает репозитории, требующие принятия лицензии.
	if !repos[1].Gated {
		t.Errorf("gated=\"manual\" не распознан: %+v", repos[1])
	}
	hub.mu.Lock()
	auth := append([]string(nil), hub.authHeader...)
	hub.mu.Unlock()
	if len(auth) == 0 || auth[0] != "Bearer hf_secret" {
		t.Errorf("токен не ушёл в запрос: %v", auth)
	}

	if _, err := client.Search(context.Background(), "  ", 5); KindOf(err) != KindUsage {
		t.Errorf("пустой запрос: ожидалась KindUsage, получено %v", err)
	}
}

func TestClientFiles_PagedWithLFS(t *testing.T) {
	hub := newFakeHub(t, "org/repo")
	hub.addFile("vae/model.safetensors", []byte("vae-bytes"))
	hub.addFile("dit/model.safetensors", []byte("dit-bytes-longer"))
	hub.pageSize = 2 // заставит клиента читать Link rel="next"
	client := hub.client(Config{})

	files, err := client.Files(context.Background(), "org/repo", "main")
	if err != nil {
		t.Fatalf("файлы: %v", err)
	}
	// Каталоги и .gitattributes в списке файлов: Files отдаёт всё, что хаб
	// назвал файлом, а служебные отсекает Resolve.
	paths := map[string]FileInfo{}
	for _, f := range files {
		paths[f.Path] = f
	}
	if _, ok := paths["vae"]; ok {
		t.Errorf("каталог попал в список файлов")
	}
	dit, ok := paths["dit/model.safetensors"]
	if !ok {
		t.Fatalf("нет файла dit/model.safetensors: %v", paths)
	}
	if dit.Size != int64(len("dit-bytes-longer")) {
		t.Errorf("размер %d, ожидался %d", dit.Size, len("dit-bytes-longer"))
	}
	if dit.SHA256 != sha256Hex([]byte("dit-bytes-longer")) || !dit.LFS {
		t.Errorf("LFS sha256 не разобран: %+v", dit)
	}
	if files[len(files)-1].Path < files[0].Path {
		t.Errorf("файлы не отсортированы")
	}
	hub.mu.Lock()
	hits := hub.treeHits
	urls := append([]string(nil), hub.treeURLs...)
	hub.mu.Unlock()
	if hits < 2 {
		t.Errorf("пагинация не прочитана: запросов дерева %d", hits)
	}
	// Размер страницы — 100, а не 1000: живой хаб на 1000 отвечает 400
	// «Invalid limit for index tree pagination» (R842, проверено запросом).
	if len(urls) == 0 || !strings.Contains(urls[0], "limit=100&") && !strings.HasSuffix(urls[0], "limit=100") {
		t.Errorf("страница дерева запрошена не с limit=100: %v", urls)
	}
}

func TestClientErrors_Typed(t *testing.T) {
	hub := newFakeHub(t, "org/repo")
	hub.addFile("a.bin", []byte("a"))
	hub.gated = true
	client := hub.client(Config{})

	_, err := client.Files(context.Background(), "org/repo", "main")
	if KindOf(err) != KindGated {
		t.Fatalf("gated: ожидалась KindGated, получено %v (kind=%q)", err, KindOf(err))
	}
	if HTTPStatus(err) != http.StatusForbidden {
		t.Errorf("HTTP-код gated: %d", HTTPStatus(err))
	}
	if !strings.Contains(err.Error(), "HF_TOKEN") {
		t.Errorf("подсказка про токен потерялась: %v", err)
	}

	// 404 на дереве — KindNotFound с кодом 404.
	hub2 := newFakeHub(t, "org/repo")
	hub2.emptyTree = true
	client2 := hub2.client(Config{})
	if _, err := client2.Files(context.Background(), "org/repo", "main"); KindOf(err) != KindNotFound {
		t.Errorf("пустой репозиторий: ожидалась KindNotFound, получено %v", err)
	}
	hub2.emptyTree = false

	// Файл, которого нет: 404 внутри resolve.
	hub.addFile("a.bin", []byte("a"))
	hub.gated = false
	client = hub.client(Config{})
	store := &Store{Root: t.TempDir(), Client: client, Concurrency: 1}
	if _, err := store.Pull(context.Background(), Source{Repo: "org/repo", Files: []string{"nope.bin"}}, nil); KindOf(err) != KindUsage {
		t.Errorf("шаблон без совпадений: ожидалась KindUsage, получено %v", err)
	}
}

func TestHubErrorMapping(t *testing.T) {
	client := NewClient(Config{Endpoint: "https://huggingface.co", Token: ""})
	cases := []struct {
		status int
		kind   Kind
	}{
		{http.StatusUnauthorized, KindGated},
		{http.StatusForbidden, KindGated},
		{http.StatusNotFound, KindNotFound},
		{http.StatusTooManyRequests, KindRateLimited},
		{http.StatusInternalServerError, KindServer},
		{http.StatusBadGateway, KindServer},
	}
	for _, c := range cases {
		err := client.statusError("загрузка", "org/repo", "f.bin", c.status, []byte(`{"error":"деталь"}`))
		if err.Kind != c.kind {
			t.Errorf("статус %d: kind %q, ожидался %q", c.status, err.Kind, c.kind)
		}
		if err.Status != c.status {
			t.Errorf("статус %d: поле Status %d", c.status, err.Status)
		}
		if !strings.Contains(err.Error(), "деталь") {
			t.Errorf("статус %d: деталь хаба потерялась: %v", c.status, err)
		}
	}
	// Тот же 401, но с токеном — это уже «токен не принят», а не «примите
	// лицензию»: советы оператору не должны путаться.
	withToken := NewClient(Config{Endpoint: "https://huggingface.co", Token: "t"})
	if err := withToken.statusError("загрузка", "org/repo", "f.bin", http.StatusUnauthorized, nil); err.Kind != KindAuth {
		t.Errorf("401 с токеном: ожидалась KindAuth, получено %q", err.Kind)
	}
}

// ============================================================
// Шаблоны и выбор файлов
// ============================================================

func TestSourceNormalized_Rejects(t *testing.T) {
	cases := []struct {
		name string
		src  Source
		kind Kind
	}{
		{"пустой repo", Source{}, KindUsage},
		{"repo без owner", Source{Repo: "model"}, KindUsage},
		{"repo с тремя сегментами", Source{Repo: "a/b/c"}, KindUsage},
		{"абсолютный шаблон", Source{Repo: "a/b", Files: []string{"/etc/passwd"}}, KindPath},
		{"выход из корня", Source{Repo: "a/b", Files: []string{"../x"}}, KindPath},
		{"ревизия с сегментом", Source{Repo: "a/b", Revision: "feature/x"}, KindUsage},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := c.src.Normalized()
			if KindOf(err) != c.kind {
				t.Fatalf("ожидалась %q, получено %v (kind=%q)", c.kind, err, KindOf(err))
			}
		})
	}

	norm, err := (Source{Repo: " ACE-Music/Ace-Step1.5 ", Files: []string{"vae/", "./config.json", "vae"}}).Normalized()
	if err != nil {
		t.Fatalf("нормализация: %v", err)
	}
	if norm.Revision != DefaultRevision {
		t.Errorf("ревизия по умолчанию: %q", norm.Revision)
	}
	if len(norm.Files) != 2 || norm.Files[0] != "vae" || norm.Files[1] != "config.json" {
		t.Errorf("шаблоны нормализованы неверно: %v", norm.Files)
	}
}

func TestMatchPath_Table(t *testing.T) {
	cases := []struct {
		pattern string
		path    string
		want    bool
	}{
		{"vae", "vae/config.json", true},
		{"vae", "vae", true},
		{"vae", "vaex/config.json", false},
		{"vae/**", "vae/diffusion_pytorch_model.safetensors", true},
		{"vae/*", "vae/a/b.bin", false},
		{"vae/**/*.safetensors", "vae/a/b.safetensors", true},
		{"**/*.safetensors", "a/b/c.safetensors", true},
		{"*.safetensors", "vae/model.safetensors", true},
		{"*.safetensors", "vae/model.ckpt", false},
		{"config.json", "config.json", true},
		{"config.json", "sub/config.json", false},
		{"acestep-v15-*/**", "acestep-v15-turbo/model.safetensors", true},
		{"acestep-v15-*/**", "acestep-v14-turbo/model.safetensors", false},
	}
	for _, c := range cases {
		if got := MatchPath(c.pattern, c.path); got != c.want {
			t.Errorf("MatchPath(%q, %q) = %v, ожидалось %v", c.pattern, c.path, got, c.want)
		}
	}
}

func TestResolve_SelectionSkipsMetaAndReportsUnmatched(t *testing.T) {
	hub := newFakeHub(t, "org/repo")
	hub.addFile("config.json", []byte("{}"))
	hub.addFile("vae/diffusion_pytorch_model.safetensors", []byte("vae"))
	hub.addFile("unet/diffusion_pytorch_model.safetensors", []byte("unet"))
	client := hub.client(Config{})

	files, err := client.Resolve(context.Background(), Source{Repo: "org/repo", Files: []string{"vae", "*.json"}})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	got := make([]string, 0, len(files))
	for _, f := range files {
		got = append(got, f.Path)
	}
	want := []string{"config.json", "vae/diffusion_pytorch_model.safetensors"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("выбрано %v, ожидалось %v", got, want)
	}

	_, err = client.Resolve(context.Background(), Source{Repo: "org/repo", Files: []string{"vae", "nope/*"}})
	if KindOf(err) != KindUsage {
		t.Fatalf("несработавший шаблон: ожидалась KindUsage, получено %v", err)
	}
	if !strings.Contains(err.Error(), "nope/*") {
		t.Errorf("ошибка не назвала шаблон: %v", err)
	}
}

// ============================================================
// Установка
// ============================================================

func TestStorePull_WritesManifestAndSkipsSecond(t *testing.T) {
	hub := newFakeHub(t, "org/repo")
	hub.addFile("config.json", []byte(`{"model":"x"}`))
	hub.addFile("vae/model.safetensors", []byte("vae-weights"))
	root := t.TempDir()
	store := &Store{Root: root, Client: hub.client(Config{}), Concurrency: 2}

	var last Progress
	inst, err := store.Pull(context.Background(), Source{Repo: "org/repo", Files: []string{"config.json", "vae"}}, func(p Progress) { last = p })
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	if !inst.Ready {
		t.Fatalf("после загрузки не готово: %+v", inst)
	}
	if inst.TotalBytes != int64(len(`{"model":"x"}`)+len("vae-weights")) {
		t.Errorf("объём источника %d", inst.TotalBytes)
	}
	// Раскладка <root>/<owner>/<name>/<rev>/<путь>.
	wantFile := filepath.Join(root, "org", "repo", "main", "vae", "model.safetensors")
	if body, err := os.ReadFile(wantFile); err != nil || string(body) != "vae-weights" {
		t.Fatalf("файл не на месте: %v (%q)", err, string(body))
	}
	// Манифест описывает файлы, включая sha256 LFS.
	raw, err := os.ReadFile(filepath.Join(root, "org", "repo", "main", manifestName))
	if err != nil {
		t.Fatalf("манифест не записан: %v", err)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("манифест не читается: %v", err)
	}
	if len(m.Files) != 2 || m.Files[1].SHA256 != sha256Hex([]byte("vae-weights")) {
		t.Errorf("манифест неверен: %+v", m.Files)
	}
	if last.Phase != PhaseDone || last.Percent != 100 {
		t.Errorf("финальный прогресс: %+v", last)
	}
	// Счётчик файлов обязан сойтись с процентом: живой стенд показал
	// «percent=100 files=0/2» — два числа об одном и том же противоречили друг
	// другу в одном ответе.
	if last.FilesDone != last.FilesTotal || last.FilesTotal != 2 {
		t.Errorf("готово файлов %d из %d, ожидалось 2 из 2", last.FilesDone, last.FilesTotal)
	}

	// Второй Pull не перекачивает файлы.
	hub.mu.Lock()
	before := hub.fileHits
	hub.mu.Unlock()
	if _, err := store.Pull(context.Background(), Source{Repo: "org/repo", Files: []string{"config.json", "vae"}}, nil); err != nil {
		t.Fatalf("повторный pull: %v", err)
	}
	hub.mu.Lock()
	after := hub.fileHits
	hub.mu.Unlock()
	if after != before {
		t.Errorf("повторный pull скачал файлы заново: %d -> %d", before, after)
	}
}

func TestStorePull_ResumesPartialFile(t *testing.T) {
	body := []byte("0123456789abcdef")
	hub := newFakeHub(t, "org/repo")
	hub.addFile("big.bin", body)
	root := t.TempDir()
	dir := filepath.Join(root, "org", "repo", "main")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Первые 4 байта уже на диске — как после оборванной загрузки.
	if err := os.WriteFile(filepath.Join(dir, "big.bin.part"), body[:4], 0o644); err != nil {
		t.Fatal(err)
	}
	store := &Store{Root: root, Client: hub.client(Config{}), Concurrency: 1}

	inst, err := store.Pull(context.Background(), Source{Repo: "org/repo"}, nil)
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	if !inst.Ready {
		t.Fatalf("не готово: %+v", inst)
	}
	got, err := os.ReadFile(filepath.Join(dir, "big.bin"))
	if err != nil {
		t.Fatalf("файл: %v", err)
	}
	if string(got) != string(body) {
		t.Errorf("содержимое после докачки: %q", got)
	}
	hub.mu.Lock()
	ranges := append([]string(nil), hub.rangeSeen...)
	hub.mu.Unlock()
	if len(ranges) != 1 || ranges[0] != "bytes=4-" {
		t.Errorf("Range-запрос не отправлен: %v", ranges)
	}
	if _, err := os.Stat(filepath.Join(dir, "big.bin.part")); !os.IsNotExist(err) {
		t.Errorf(".part остался после успешной докачки")
	}
	// sha256 считается по всему файлу, включая докачанный префикс: если бы
	// префикс не вошёл в хеш, проверка упала бы — она и есть доказательство.
}

func TestStorePull_SHA256MismatchRemovesPart(t *testing.T) {
	hub := newFakeHub(t, "org/repo")
	hub.addWrongSHA("weights.safetensors", []byte("payload"))
	root := t.TempDir()
	store := &Store{Root: root, Client: hub.client(Config{}), Concurrency: 1}

	inst, err := store.Pull(context.Background(), Source{Repo: "org/repo"}, nil)
	if KindOf(err) != KindIntegrity {
		t.Fatalf("ожидалась KindIntegrity, получено %v", err)
	}
	if HTTPStatus(err) != http.StatusInternalServerError {
		t.Errorf("HTTP-код целостности: %d", HTTPStatus(err))
	}
	if inst.Ready {
		t.Errorf("повреждённая загрузка объявлена готовой")
	}
	dir := filepath.Join(root, "org", "repo", "main")
	if _, err := os.Stat(filepath.Join(dir, "weights.safetensors.part")); !os.IsNotExist(err) {
		t.Errorf("повреждённый .part не удалён (следующая докачка продолжила бы мусор)")
	}
	if _, err := os.Stat(filepath.Join(dir, manifestName)); !os.IsNotExist(err) {
		t.Errorf("манифест записан при неудаче")
	}
}

func TestStorePull_LimitBeforeDownload(t *testing.T) {
	hub := newFakeHub(t, "org/repo")
	hub.addFile("big.bin", make([]byte, 64))
	root := t.TempDir()
	store := &Store{Root: root, Client: hub.client(Config{}), MaxFileBytes: 16, Concurrency: 1}

	_, err := store.Pull(context.Background(), Source{Repo: "org/repo"}, nil)
	if KindOf(err) != KindLimit {
		t.Fatalf("ожидалась KindLimit, получено %v", err)
	}
	if !strings.Contains(err.Error(), "лимит") {
		t.Errorf("текст лимита невнятный: %v", err)
	}
	// Ни одного запроса файла: лимит проверяется до загрузки.
	hub.mu.Lock()
	hits := hub.fileHits
	hub.mu.Unlock()
	if hits != 0 {
		t.Errorf("лимит проверен после начала загрузки (запросов %d)", hits)
	}

	store.MaxFileBytes = 0
	store.MaxTotalBytes = 32
	if _, err := store.Pull(context.Background(), Source{Repo: "org/repo"}, nil); KindOf(err) != KindLimit {
		t.Errorf("общий лимит не сработал: %v", err)
	}
}

func TestStorePull_PathTraversalRefused(t *testing.T) {
	hub := newFakeHub(t, "org/repo")
	hub.addFile("../escape.bin", []byte("evil"))
	root := t.TempDir()
	store := &Store{Root: root, Client: hub.client(Config{}), Concurrency: 1}

	_, err := store.Pull(context.Background(), Source{Repo: "org/repo"}, nil)
	if KindOf(err) != KindPath {
		t.Fatalf("ожидалась KindPath, получено %v", err)
	}
	// Ничего не записано ни внутри, ни снаружи корня.
	escaped := filepath.Join(root, "org", "escape.bin")
	if _, statErr := os.Stat(escaped); !os.IsNotExist(statErr) {
		t.Errorf("файл записан вне каталога установки: %s", escaped)
	}
}

func TestStoreState_MissingAndPartials(t *testing.T) {
	hub := newFakeHub(t, "org/repo")
	hub.addFile("a.bin", []byte("aaa"))
	hub.addFile("b.bin", []byte("bbb"))
	root := t.TempDir()
	store := &Store{Root: root, Client: hub.client(Config{}), Concurrency: 1}

	// До установки: не готово, причина названа.
	inst, err := store.State(Source{Repo: "org/repo"})
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	if inst.Ready || inst.Reason == "" {
		t.Fatalf("неустановленная модель: ready=%v reason=%q", inst.Ready, inst.Reason)
	}
	if !strings.Contains(inst.Reason, "не установлена") {
		t.Errorf("причина невнятная: %q", inst.Reason)
	}

	if _, err := store.Pull(context.Background(), Source{Repo: "org/repo"}, nil); err != nil {
		t.Fatalf("pull: %v", err)
	}
	dir := filepath.Join(root, "org", "repo", "main")
	if err := os.Remove(filepath.Join(dir, "b.bin")); err != nil {
		t.Fatal(err)
	}
	// Обрезанный файл тоже считается пропавшим: размер — часть контракта.
	if err := os.WriteFile(filepath.Join(dir, "a.bin"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	inst, err = store.State(Source{Repo: "org/repo"})
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	if inst.Ready {
		t.Fatalf("битая установка объявлена готовой: %+v", inst)
	}
	if len(inst.Missing) != 2 {
		t.Errorf("пропавших файлов %d, ожидалось 2 (%v)", len(inst.Missing), inst.Missing)
	}

	// Манифеста нет, но есть .part — причина обязана сказать про незавершённую
	// загрузку, а не «модель не установлена».
	other := filepath.Join(root, "org", "repo2", "main")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "x.bin.part"), []byte("xx"), 0o644); err != nil {
		t.Fatal(err)
	}
	inst, err = store.State(Source{Repo: "org/repo2"})
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	if inst.Ready || len(inst.Partials) != 1 || !strings.Contains(inst.Reason, "не завершена") {
		t.Errorf("незавершённая загрузка описана неверно: %+v", inst)
	}
}

// TestStoreState_ManifestMustCoverSource — установка ПОДМНОЖЕСТВОМ не должна
// выглядеть готовой: иначе гейт пустит задание, у которого в движке нет весов.
func TestStoreState_ManifestMustCoverSource(t *testing.T) {
	hub := newFakeHub(t, "org/repo")
	hub.addFile("config.json", []byte("{}"))
	hub.addFile("vae/model.safetensors", []byte("vae"))
	root := t.TempDir()
	store := &Store{Root: root, Client: hub.client(Config{}), Concurrency: 1}

	// Скачали только config.json (вручную, не тот набор, что в источнике).
	if _, err := store.Pull(context.Background(), Source{Repo: "org/repo", Files: []string{"config.json"}}, nil); err != nil {
		t.Fatalf("pull: %v", err)
	}
	full := Source{Repo: "org/repo", Files: []string{"config.json", "vae"}}
	inst, err := store.State(full)
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	if inst.Ready {
		t.Fatalf("подмножество объявлено готовой моделью: %+v", inst)
	}
	if len(inst.Uncovered) != 1 || inst.Uncovered[0] != "vae" {
		t.Errorf("непокрытый шаблон не назван: %+v", inst.Uncovered)
	}
	if !strings.Contains(inst.Reason, "не покрывает источник") {
		t.Errorf("причина невнятная: %q", inst.Reason)
	}

	// Догрузили остальное — стало готово.
	if _, err := store.Pull(context.Background(), full, nil); err != nil {
		t.Fatalf("догрузка: %v", err)
	}
	inst, err = store.State(full)
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	if !inst.Ready || len(inst.Uncovered) != 0 {
		t.Errorf("полный набор не стал готовым: %+v", inst)
	}
}

func TestStoreRemove_CleansParents(t *testing.T) {
	hub := newFakeHub(t, "org/repo")
	hub.addFile("a.bin", []byte("aaa"))
	root := t.TempDir()
	store := &Store{Root: root, Client: hub.client(Config{}), Concurrency: 1}
	if _, err := store.Pull(context.Background(), Source{Repo: "org/repo"}, nil); err != nil {
		t.Fatalf("pull: %v", err)
	}
	dir, err := store.Remove(Source{Repo: "org/repo"})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("каталог установки остался: %s", dir)
	}
	// Пустые owner/name тоже убираются: иначе том зарастает пустыми каталогами.
	if _, err := os.Stat(filepath.Join(root, "org")); !os.IsNotExist(err) {
		t.Errorf("пустой каталог owner остался")
	}
}

func TestStorePull_CancelKeepsPart(t *testing.T) {
	hub := newFakeHub(t, "org/repo")
	hub.addFile("big.bin", make([]byte, 4096))
	hub.afterBytes = 16
	root := t.TempDir()
	store := &Store{Root: root, Client: hub.client(Config{}), Concurrency: 1}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	started := time.Now()
	_, err := store.Pull(ctx, Source{Repo: "org/repo"}, nil)
	if KindOf(err) != KindCanceled {
		t.Fatalf("ожидалась KindCanceled, получено %v", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("отмена не сработала быстро: %v", elapsed)
	}
	part := filepath.Join(root, "org", "repo", "main", "big.bin.part")
	if st, statErr := os.Stat(part); statErr != nil {
		t.Errorf(".part потерян: отменённая загрузка должна докачиваться (%v)", statErr)
	} else if st.Size() == 0 {
		t.Errorf(".part пуст — докачка начнётся с нуля")
	}
	if _, err := os.Stat(filepath.Join(root, "org", "repo", "main", manifestName)); !os.IsNotExist(err) {
		t.Errorf("манифест записан после отмены")
	}
}

func TestStoreDir_RejectsEmptyRoot(t *testing.T) {
	store := &Store{}
	if _, err := store.Dir(Source{Repo: "a/b"}); KindOf(err) != KindUsage {
		t.Fatalf("пустой корень: ожидалась KindUsage, получено %v", err)
	}
}

func TestSafeJoin(t *testing.T) {
	dir := t.TempDir()
	ok := []string{"a.bin", "sub/a.bin", "sub/deep/x.safetensors"}
	for _, rel := range ok {
		if _, err := safeJoin(dir, rel); err != nil {
			t.Errorf("safeJoin(%q) неожиданно отказал: %v", rel, err)
		}
	}
	bad := []string{"../x", "a/../../x", "/etc/passwd", "C:/x", "..", ".", ""}
	for _, rel := range bad {
		if _, err := safeJoin(dir, rel); KindOf(err) != KindPath {
			t.Errorf("safeJoin(%q): ожидалась KindPath, получено %v", rel, err)
		}
	}
}

func TestNextPageURL(t *testing.T) {
	cases := []struct {
		current, link, want string
	}{
		{"https://hub/api/models/a/b/tree/main?x=1", "", ""},
		{"https://hub/api/models/a/b/tree/main?x=1", `<https://hub/api/models/a/b/tree/main?cursor=2>; rel="next"`, "https://hub/api/models/a/b/tree/main?cursor=2"},
		{"https://hub/api/models/a/b/tree/main?x=1", `</api/models/a/b/tree/main?cursor=2>; rel="next"`, "https://hub/api/models/a/b/tree/main?cursor=2"},
		{"https://hub/api/models/a/b/tree/main?x=1", `<https://hub/x>; rel="prev"`, ""},
	}
	for _, c := range cases {
		if got := nextPageURL(c.current, c.link); got != c.want {
			t.Errorf("nextPageURL(%q) = %q, ожидалось %q", c.link, got, c.want)
		}
	}
}
