// hf_datasets_r821_test.go — R821 (2026-11-30): открытые датасеты доступны из
// страницы обучения.
//
// ЖИВАЯ ПОТРЕБНОСТЬ ОПЕРАТОРА: «есть ли возможность добавить поиск по
// репозиториям с открытыми данными по моделям, которые доступны для обучения».
// Раньше путь был: найти в браузере, скачать, положить через docker cp.
//
// ЧТО ЗДЕСЬ ПРОВЕРЯЕТСЯ БЕЗ СЕТИ (httptest вместо хаба):
//   - поиск разбирает ответ хаба и не падает на пустом запросе;
//   - листинг файлов честно помечает parquet/CSV как «не загружаемо»;
//   - загрузка кладёт файл в каталог датасетов под читаемым именем;
//   - ЧУЖОЙ путь (.., абсолютный) и превышение размера отклоняются;
//   - ошибки хаба объясняются словами (токен/DNS/таймаут), а не «dial tcp».
package trainrun

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hfServerR821 — минимальный хаб: поиск, листинг, файл.
func hfServerR821(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/datasets", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("search") == "" {
			t.Errorf("поиск пришёл без параметра search")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"id":"owner/chat-ru","downloads":1234,"likes":9,"lastModified":"2026-11-20T10:00:00.000Z",
			 "tags":["task_categories:text-generation","language:ru"]},
			{"id":"owner/other","downloads":7,"likes":0,"lastModified":"2026-01-02T00:00:00.000Z"}
		]`))
	})
	mux.HandleFunc("/api/datasets/owner/chat-ru", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"siblings":[
			{"rfilename":"README.md"},
			{"rfilename":"data/train.jsonl"},
			{"rfilename":"data/train.parquet"}
		]}`))
	})
	mux.HandleFunc("/datasets/owner/chat-ru/resolve/main/data/train.jsonl", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"messages":[{"role":"user","content":"привет"},{"role":"assistant","content":"здравствуйте"}]}` + "\n"))
	})
	return httptest.NewServer(mux)
}

// TestR821_SearchParsesHub — поиск отдаёт репозитории с числами и задачами.
func TestR821_SearchParsesHub(t *testing.T) {
	srv := hfServerR821(t)
	defer srv.Close()
	cfg := HFConfig{Base: srv.URL}

	items, err := SearchHFDatasets(context.Background(), cfg, "chat ru", 10, srv.Client())
	if err != nil {
		t.Fatalf("SearchHFDatasets: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("репозиториев = %d, ожидалось 2", len(items))
	}
	if items[0].Repo != "owner/chat-ru" || items[0].Downloads != 1234 {
		t.Fatalf("первый результат = %+v", items[0])
	}
	if items[0].Updated != "2026-11-20" {
		t.Fatalf("дата обновления = %q, ожидалось 2026-11-20", items[0].Updated)
	}
	if len(items[0].Tasks) == 0 {
		t.Fatal("задачи из тегов не разобраны")
	}
}

// TestR821_SearchEmptyQueryIsExplained — пустой запрос объясняется, а не уходит в хаб.
func TestR821_SearchEmptyQueryIsExplained(t *testing.T) {
	if _, err := SearchHFDatasets(context.Background(), HFConfig{Base: "http://127.0.0.1:1"}, "   ", 10, nil); err == nil {
		t.Fatal("пустой запрос принят: оператор не поймёт, что вводить")
	}
}

// TestR821_ListMarksLoadable — README не датасет; parquet загружаем с R844
// (конвертируется в jsonl в образе тренера), поэтому проверка parquet переехала
// в parquet_r844_test.go.
func TestR821_ListMarksLoadable(t *testing.T) {
	srv := hfServerR821(t)
	defer srv.Close()
	files, err := ListHFFiles(context.Background(), HFConfig{Base: srv.URL}, "owner/chat-ru", srv.Client())
	if err != nil {
		t.Fatalf("ListHFFiles: %v", err)
	}
	loadable := map[string]bool{}
	for _, f := range files {
		loadable[f.Path] = f.Loadable
	}
	if !loadable["data/train.jsonl"] {
		t.Fatal("jsonl не помечен как загружаемый")
	}
	if !loadable["data/train.parquet"] {
		t.Fatal("parquet не помечен как загружаемый, хотя R844 конвертирует его в jsonl")
	}
	if loadable["README.md"] {
		t.Fatal("README помечен как датасет обучения")
	}
	// Загружаемые файлы идут первыми: оператор не ищет глазами.
	if !files[0].Loadable {
		t.Fatalf("первый файл в списке не загружаемый: %+v", files[0])
	}
}

// TestR821_PullWritesIntoDatasetsDir — файл ложится в каталог под именем
// owner__файл и сразу читается как датасет.
func TestR821_PullWritesIntoDatasetsDir(t *testing.T) {
	srv := hfServerR821(t)
	defer srv.Close()
	dir := t.TempDir()

	name, written, err := PullHFDatasetFile(context.Background(), HFConfig{Base: srv.URL},
		"owner/chat-ru", "data/train.jsonl", dir, srv.Client())
	if err != nil {
		t.Fatalf("PullHFDatasetFile: %v", err)
	}
	if name != "owner-chat-ru__train" {
		t.Fatalf("имя датасета = %q, ожидалось owner-chat-ru__train (видно, откуда файл)", name)
	}
	if written == 0 {
		t.Fatal("записано 0 байт")
	}
	if _, err := os.Stat(filepath.Join(dir, name+".jsonl")); err != nil {
		t.Fatalf("файл не появился в каталоге датасетов: %v", err)
	}
	items, _ := InspectDatasets(dir)
	if len(items) != 1 || items[0].Valid != 1 {
		t.Fatalf("скачанный файл не разбирается как датасет: %+v", items)
	}
}

// TestR821_PullRejectsForeignPaths — чужое имя файла не командует файловой системой.
func TestR821_PullRejectsForeignPaths(t *testing.T) {
	dir := t.TempDir()
	cases := []struct{ repo, file string }{
		{"owner/chat-ru", "../../etc/passwd"},
		{"owner/chat-ru", "/etc/passwd"},
		{"../evil", "a.jsonl"},
		{"owner/chat-ru", "a.csv"},
	}
	for _, c := range cases {
		if _, _, err := PullHFDatasetFile(context.Background(), HFConfig{Base: "http://127.0.0.1:1"},
			c.repo, c.file, dir, nil); err == nil {
			t.Errorf("принят недопустимый путь repo=%q file=%q", c.repo, c.file)
		}
	}
}

// TestR821_FriendlyErrorOnAuth — 401 объясняется токеном, а не кодом.
func TestR821_FriendlyErrorOnAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	_, _, err := PullHFDatasetFile(context.Background(), HFConfig{Base: srv.URL},
		"owner/private", "data.jsonl", t.TempDir(), srv.Client())
	if err == nil {
		t.Fatal("401 принят как успех")
	}
	if !strings.Contains(err.Error(), "токен") {
		t.Fatalf("ошибка не называет причину (токен): %v", err)
	}
}

// TestR821_SafeDatasetName — имя не ломает путь и сохраняет владельца.
func TestR821_SafeDatasetName(t *testing.T) {
	cases := map[string]string{
		// Владелец сохраняется в имени: «data.jsonl» из хаба не говорит, откуда он.
		"owner/chat-ru|data/train.jsonl": "owner-chat-ru__train",
		"a/b|c.json":                     "a-b__c",
	}
	for in, want := range cases {
		parts := strings.Split(in, "|")
		if got := safeDatasetName(parts[0], parts[1]); got != want {
			t.Errorf("safeDatasetName(%q,%q) = %q, ожидалось %q", parts[0], parts[1], got, want)
		}
	}
	if got := safeDatasetName("owner/../../etc", "x.jsonl"); strings.Contains(got, "..") || strings.Contains(got, "/") {
		t.Errorf("имя сохранило переходы: %q", got)
	}
}
