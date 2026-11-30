// main_datasets_r820_test.go — R820/R821 (2026-11-30): ручки данных и железа у
// тренера монтируются ПЕРЕД контрактом заданий и требуют тот же токен.
//
// ПОЧЕМУ ЭТО ВАЖНО. Ручки живут вне genapi, значит проверку токена надо повторить
// здесь: без неё `/api/train/datasets/pull` стало бы способом скачать произвольный
// файл из сети руками контейнера без авторизации.
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ollama-loadbalancer/internal/trainrun"
)

// datasetsServerR820 — тестовый сервер с примонтированными ручками данных.
func datasetsServerR820(t *testing.T, dir, token string) *httptest.Server {
	t.Helper()
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Заглушка genapi: сюда должны уходить все прочие пути.
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("genapi"))
	})
	settings := trainrun.Settings{DatasetsDir: dir}
	return httptest.NewServer(datasetRoutesR820(next, token, settings))
}

// TestR820_DatasetRoutesRequireToken — без токена данные не отдаются.
func TestR820_DatasetRoutesRequireToken(t *testing.T) {
	srv := datasetsServerR820(t, t.TempDir(), "secret")
	defer srv.Close()

	for _, path := range []string{"/api/train/datasets", "/api/train/hardware", "/api/train/datasets/search?q=x"} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s без токена: статус %d, ожидался 401", path, resp.StatusCode)
		}
	}
}

// TestR820_OtherPathsFallThroughToGenapi — контракт заданий не перехвачен.
func TestR820_OtherPathsFallThroughToGenapi(t *testing.T) {
	srv := datasetsServerR820(t, t.TempDir(), "")
	defer srv.Close()

	resp, err := srv.Client().Get(srv.URL + "/api/train/jobs")
	if err != nil {
		t.Fatalf("GET /api/train/jobs: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusTeapot {
		t.Fatalf("статус = %d, ожидался 418 (запрос должен уйти в genapi)", resp.StatusCode)
	}
}

// TestR820_DatasetsEndpointShowsMetadata — список датасетов с числами и примерами.
func TestR820_DatasetsEndpointShowsMetadata(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "chat.jsonl"),
		[]byte(`{"messages":[{"role":"user","content":"привет"},{"role":"assistant","content":"здравствуйте"}]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := datasetsServerR820(t, dir, "")
	defer srv.Close()

	resp, err := srv.Client().Get(srv.URL + "/api/train/datasets")
	if err != nil {
		t.Fatalf("GET datasets: %v", err)
	}
	defer resp.Body.Close()
	var body struct {
		Dir      string                    `json:"dir"`
		Exists   bool                      `json:"exists"`
		Datasets []trainrun.DatasetInfo    `json:"datasets"`
		Examples []trainrun.DatasetExample `json:"examples"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("ответ не JSON: %v", err)
	}
	if !body.Exists || body.Dir != dir {
		t.Fatalf("dir=%q exists=%v", body.Dir, body.Exists)
	}
	if len(body.Datasets) != 1 || body.Datasets[0].Valid != 1 {
		t.Fatalf("датасеты: %+v", body.Datasets)
	}
	if len(body.Examples) == 0 {
		t.Fatal("странице нечем показать «примеры по целям»")
	}
}

// TestR820_InstallExamplesThroughHTTP — кнопка «Установить примеры» работает через
// ту же ручку (?install=1) и сообщает, что реально установлено.
func TestR820_InstallExamplesThroughHTTP(t *testing.T) {
	dir := t.TempDir()
	srv := datasetsServerR820(t, dir, "")
	defer srv.Close()

	resp, err := srv.Client().Get(srv.URL + "/api/train/datasets?install=1")
	if err != nil {
		t.Fatalf("GET install: %v", err)
	}
	defer resp.Body.Close()
	var body struct {
		Installed []string               `json:"installed"`
		Datasets  []trainrun.DatasetInfo `json:"datasets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("ответ не JSON: %v", err)
	}
	if len(body.Installed) == 0 {
		t.Fatal("ни один пример не установлен")
	}
	if len(body.Datasets) < len(body.Installed) {
		t.Fatalf("установлено %d, в списке %d", len(body.Installed), len(body.Datasets))
	}
}

// TestR820_HardwareReportsFactsWithoutLimits — железо описывается фактами; в ответе
// нет ни одного «нельзя», потому что ограничения задаёт оператор.
func TestR820_HardwareReportsFactsWithoutLimits(t *testing.T) {
	srv := datasetsServerR820(t, t.TempDir(), "")
	defer srv.Close()

	resp, err := srv.Client().Get(srv.URL + "/api/train/hardware")
	if err != nil {
		t.Fatalf("GET hardware: %v", err)
	}
	defer resp.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("ответ не JSON: %v", err)
	}
	for _, key := range []string{"cpus", "arch", "accelerator", "gpus", "ram"} {
		if _, ok := body[key]; !ok {
			t.Errorf("в ответе нет поля %q", key)
		}
	}
	acc, _ := body["accelerator"].(string)
	if acc == "" {
		t.Fatal("ускоритель не назван")
	}
	// Ключевой инвариант: страница не получает «запрет». Ни одно поле не должно
	// называться allowed/blocked — иначе UI снова начнёт запирать оператора.
	for key := range body {
		low := strings.ToLower(key)
		if strings.Contains(low, "allowed") || strings.Contains(low, "blocked") {
			t.Fatalf("в ответе появилось ограничение %q: страница должна показывать факты, а не запреты", key)
		}
	}
	if note, _ := body["vulkan_note"].(string); note == "" {
		t.Fatal("нет пояснения про Vulkan: это требование на будущее железо без CUDA")
	}
}

// TestR820_UnauthorizedPullIsRejected — POST-загрузка без токена не проходит.
func TestR820_UnauthorizedPullIsRejected(t *testing.T) {
	srv := datasetsServerR820(t, t.TempDir(), "secret")
	defer srv.Close()

	resp, err := srv.Client().Post(srv.URL+"/api/train/datasets/pull", "application/json",
		strings.NewReader(`{"repo":"a/b","file":"c.jsonl"}`))
	if err != nil {
		t.Fatalf("POST pull: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("статус = %d, ожидался 401", resp.StatusCode)
	}
}
