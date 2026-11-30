// main_datasets_r820.go — R820/R821: ручки датасетов и железа у тренажёра.
//
// ПОЧЕМУ ОТДЕЛЬНЫЙ ФАЙЛ, А НЕ ВНУТРИ genapi. Эти ручки — про ДАННЫЕ и ЖЕЛЕЗО, а
// не про задания: контракт заданий (`/api/train/jobs`) принадлежит genapi и
// общий с медиа-поверхностью. Смешивать нельзя: изменение «как показать датасет»
// не должно трогать контракт постановки заданий.
//
// МОНТИРУЮТСЯ ПЕРЕД genapi-хендлером: точные пути (/api/train/datasets, …)
// забирают запрос себе, всё остальное уходит в общий хендлер (включая /health и
// проверку токена — здесь она повторена для новых ручек, потому что они живут
// ВНЕ genapi).
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"ollama-loadbalancer/internal/trainrun"
)

// datasetRoutesR820 — примонтировать ручки данных/железа к общему хендлеру.
func datasetRoutesR820(next http.Handler, token string, s trainrun.Settings) http.Handler {
	mux := http.NewServeMux()
	auth := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !trainerAuthorizedR820(r, token) {
				writeJSONR820(w, http.StatusUnauthorized, map[string]any{
					"error": map[string]string{
						"code":    "unauthorized",
						"message": "нужен заголовок X-API-Token",
					},
				})
				return
			}
			h(w, r)
		}
	}

	mux.HandleFunc("/api/train/datasets", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSONR820(w, http.StatusMethodNotAllowed, map[string]any{"error": "use GET"})
			return
		}
		// install=1 — положить примеры (идемпотентно: существующие файлы не
		// перезаписываются). Так «пример» не нужно копировать руками из docs.
		installed := []string{}
		if r.URL.Query().Get("install") == "1" {
			var err error
			installed, err = trainrun.InstallExamples(s.DatasetsDir)
			if err != nil {
				writeJSONR820(w, http.StatusInternalServerError, map[string]any{
					"error": map[string]string{"code": "install_failed", "message": err.Error()},
				})
				return
			}
		}
		items, err := trainrun.InspectDatasets(s.DatasetsDir)
		if err != nil {
			// Каталога нет — это факт, а не пустой список: страница покажет путь
			// и объяснит, как его примонтировать.
			writeJSONR820(w, http.StatusOK, map[string]any{
				"dir":       s.DatasetsDir,
				"exists":    false,
				"datasets":  []any{},
				"installed": installed,
				"note":      "каталог датасетов недоступен: " + err.Error(),
			})
			return
		}
		writeJSONR820(w, http.StatusOK, map[string]any{
			"dir":       s.DatasetsDir,
			"exists":    true,
			"datasets":  items,
			"installed": installed,
			"examples":  trainrun.ExampleDatasets(),
		})
	}))

	mux.HandleFunc("/api/train/datasets/search", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSONR820(w, http.StatusMethodNotAllowed, map[string]any{"error": "use GET"})
			return
		}
		q := r.URL.Query().Get("q")
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		items, err := trainrun.SearchHFDatasets(ctx, trainrun.HFConfigFromEnv(os.Getenv), q, 20, nil)
		if err != nil {
			writeJSONR820(w, http.StatusBadGateway, map[string]any{
				"error": map[string]string{"code": "hf_unavailable", "message": err.Error()},
			})
			return
		}
		writeJSONR820(w, http.StatusOK, map[string]any{"query": q, "datasets": items})
	}))

	mux.HandleFunc("/api/train/datasets/files", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSONR820(w, http.StatusMethodNotAllowed, map[string]any{"error": "use GET"})
			return
		}
		repo := r.URL.Query().Get("repo")
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		files, err := trainrun.ListHFFiles(ctx, trainrun.HFConfigFromEnv(os.Getenv), repo, nil)
		if err != nil {
			writeJSONR820(w, http.StatusBadGateway, map[string]any{
				"error": map[string]string{"code": "hf_unavailable", "message": err.Error()},
			})
			return
		}
		writeJSONR820(w, http.StatusOK, map[string]any{"repo": repo, "files": files})
	}))

	mux.HandleFunc("/api/train/datasets/pull", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONR820(w, http.StatusMethodNotAllowed, map[string]any{"error": "use POST"})
			return
		}
		var body struct {
			Repo string `json:"repo"`
			File string `json:"file"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
			writeJSONR820(w, http.StatusBadRequest, map[string]any{
				"error": map[string]string{"code": "bad_body", "message": "ожидался JSON {repo,file}"},
			})
			return
		}
		// Загрузка длинная: таймаут не ставим, отмену даёт клиент.
		name, written, err := trainrun.PullHFDatasetFile(
			r.Context(), trainrun.HFConfigFromEnv(os.Getenv), body.Repo, body.File, s.DatasetsDir, nil)
		if err != nil {
			writeJSONR820(w, http.StatusBadGateway, map[string]any{
				"error": map[string]string{"code": "pull_failed", "message": err.Error()},
			})
			return
		}
		writeJSONR820(w, http.StatusOK, map[string]any{
			"dataset": name, "bytes": written, "dir": s.DatasetsDir,
		})
	}))

	mux.HandleFunc("/api/train/hardware", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSONR820(w, http.StatusMethodNotAllowed, map[string]any{"error": "use GET"})
			return
		}
		writeJSONR820(w, http.StatusOK, hardwareSnapshotR820())
	}))

	mux.Handle("/", next)
	return mux
}

// trainerAuthorizedR820 — тот же контракт токена, что у genapi (X-API-Token или
// Bearer). Пустой токен = проверка выключена (как в genapi).
func trainerAuthorizedR820(r *http.Request, want string) bool {
	if want == "" {
		return true
	}
	got := r.Header.Get("X-API-Token")
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		if got == "" {
			got = strings.TrimPrefix(auth, "Bearer ")
		}
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// hardwareSnapshotR820 — ЧЕМ считает прогон, без ограничений по железу.
//
// Принцип: страница не должна запирать оператора в «одна карта, один размер».
// Железо бывает разным (слабая карта без CUDA, мощная, несколько, Vulkan/CPU), и
// задача этой ручки — показать ФАКТ, по которому оператор сам выберет seq/базу.
// Поэтому здесь нет ни одного «нельзя»: только «что есть».
func hardwareSnapshotR820() map[string]any {
	out := map[string]any{
		"cpus": runtime.NumCPU(),
		"arch": runtime.GOARCH,
		"ram":  ramTotalsR820(),
	}
	// Ускоритель: имена и объём — из nvidia-smi, если он есть в образе.
	kind := "cpu"
	gpus := []string{}
	if names, err := exec.Command("nvidia-smi", "--query-gpu=name,memory.total,memory.free",
		"--format=csv,noheader,nounits").Output(); err == nil {
		kind = "cuda"
		for _, line := range strings.Split(strings.TrimSpace(string(names)), "\n") {
			line = strings.TrimSpace(line)
			if line != "" {
				gpus = append(gpus, line)
			}
		}
	} else if _, statErr := os.Stat("/dev/kfd"); statErr == nil {
		kind = "rocm"
		gpus = append(gpus, "ROCm device (/dev/kfd присутствует)")
	}
	out["accelerator"] = kind
	out["gpus"] = gpus
	// Подсказки о том, как это меняет план, а не запреты.
	switch kind {
	case "cuda":
		out["note"] = "CUDA: полный путь (bitsandbytes 4-bit). seq и базу выбирайте по свободной VRAM: " +
			"она показана в разделе гейта — но это совет, а не запрет"
	case "rocm":
		out["note"] = "ROCm: torch ставится с TORCH_INDEX_URL=…/rocm, bitsandbytes может отсутствовать — " +
			"тогда 4-bit заменится на bf16 и потребует больше памяти"
	default:
		out["note"] = "ускоритель не найден: прогон возможен на CPU (медленно) — " +
			"уменьшайте базу и seq, ограничение задаёте вы, а не страница"
	}
	out["vulkan_note"] = "инференс на Vulkan (llama.cpp -DGGML_VULKAN=ON) — путь для машин без CUDA: " +
		"обучение через PyTorch/Vulkan пока не поддерживается, но готовые GGUF-модели так работают; " +
		"подробности в docs/operations/trainer.ru.md (§ Vulkan и слабое железо)"
	return out
}

// ramTotalsR820 — общая/доступная память из /proc/meminfo (Linux-контейнер).
func ramTotalsR820() map[string]int64 {
	out := map[string]int64{"totalMb": 0, "availableMb": 0}
	body, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(body), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		kb := int64(0)
		for _, ch := range fields[1] {
			if ch < '0' || ch > '9' {
				break
			}
			kb = kb*10 + int64(ch-'0')
		}
		switch fields[0] {
		case "MemTotal:":
			out["totalMb"] = kb / 1024
		case "MemAvailable:":
			out["availableMb"] = kb / 1024
		}
	}
	return out
}

// writeJSONR820 — ответ JSON с кодировкой UTF-8 (имена датасетов — не ASCII).
func writeJSONR820(w http.ResponseWriter, status int, body map[string]any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
