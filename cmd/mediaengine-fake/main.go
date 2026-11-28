// cmd/mediaengine-fake — эталонный движок медиа-генерации для проверок.
//
// ЗАЧЕМ ОН В РЕПОЗИТОРИИ. Настоящие движки (ACE-Step, Hunyuan3D) требуют GPU и
// 10–20 ГБ зависимостей; сквозной путь «воркер → движок по HTTP → артефакт»
// иначе не проверить ни на ноутбуке, ни в CI. Этот бинарник реализует ТОТ ЖЕ
// протокол (docs/features/media-engines.ru.md §4) и пишет настоящие WAV/GLB, но
// вместо диффузии считает задержку. Он же — рабочий образец для питоновского
// адаптера: что обязан уметь движок, видно в одном файле.
//
// ЧТО УМЕЕТ:
//
//	GET  /health              → {"status":"ok"}
//	GET  /capabilities        → модели и лимиты
//	POST /generate            → NDJSON: progress…, done | error
//	POST /cancel              → {"status":"ok"}
//	POST /load, /unload       → 200 (или 501 при -no-lifecycle)
//	POST /mode                → инъекция отказов для smoke: {"failNext":true,"delayMs":200,"steps":50}
//
// ЗАПУСК:
//
//	mediaengine-fake -port 18098 -token secret
//	mediaengine-fake -port 18098 -fail-code cuda_oom -fail-message "out of memory"
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/internal/genartifact"
	"ollama-loadbalancer/internal/genjob"
	"ollama-loadbalancer/internal/workersrv"
)

// state — изменяемое «настроение» движка: задержка, шаги и разовая инъекция
// отказа. Нужно, чтобы один процесс мог проверить и успех, и отказ, и отмену.
type state struct {
	mu       sync.Mutex
	delay    time.Duration
	steps    int
	failNext bool
	failCode string
	failMsg  string
}

func (s *state) snapshot() (time.Duration, int, bool, string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fail := s.failNext
	s.failNext = false
	return s.delay, s.steps, fail, s.failCode, s.failMsg
}

func main() {
	port := flag.Int("port", workersrv.EnvInt("FAKE_ENGINE_PORT", 18098), "HTTP port")
	token := flag.String("token", workersrv.EnvStr("FAKE_ENGINE_TOKEN", ""), "X-API-Token (пусто — без авторизации)")
	delayMs := flag.Int("delay-ms", workersrv.EnvInt("FAKE_ENGINE_DELAY_MS", 50), "Задержка шага, мс")
	steps := flag.Int("steps", workersrv.EnvInt("FAKE_ENGINE_STEPS", 4), "Шагов по умолчанию")
	failCode := flag.String("fail-code", workersrv.EnvStr("FAKE_ENGINE_FAIL_CODE", ""), "Код ошибки для инъекции (-fail-next)")
	noLifecycle := flag.Bool("no-lifecycle", false, "Отвечать 501 на /load и /unload")
	flag.Parse()

	st := &state{delay: time.Duration(*delayMs) * time.Millisecond, steps: *steps, failCode: *failCode}

	mux := http.NewServeMux()
	auth := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if *token != "" && r.Header.Get("X-API-Token") != *token {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			h(w, r)
		}
	}

	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "service": "mediaengine-fake"})
	})
	mux.HandleFunc("/capabilities", auth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"engines": []map[string]any{{
				"name": "fake", "status": "ready",
				"formats": []string{"wav", "glb"},
			}},
			"cancelGenerating": true,
		})
	}))
	mux.HandleFunc("/generate", auth(func(w http.ResponseWriter, r *http.Request) {
		handleGenerate(w, r, st)
	}))
	mux.HandleFunc("/cancel", auth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "note": "отмена просьбы: считается, только пока клиент подключён"})
	}))
	lifecycle := func(w http.ResponseWriter, r *http.Request) {
		if *noLifecycle {
			writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "lifecycle unsupported"})
			return
		}
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body)
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "model": body.Model})
	}
	mux.HandleFunc("/load", auth(lifecycle))
	mux.HandleFunc("/unload", auth(lifecycle))
	mux.HandleFunc("/mode", auth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			FailNext *bool  `json:"failNext"`
			FailCode string `json:"failCode"`
			FailMsg  string `json:"failMessage"`
			DelayMs  *int   `json:"delayMs"`
			Steps    *int   `json:"steps"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad json"})
			return
		}
		st.mu.Lock()
		if req.FailNext != nil {
			// true — инъекция на одно задание; false — снять заранее.
			st.failNext = *req.FailNext
		}
		if req.FailCode != "" {
			st.failCode = req.FailCode
		}
		if req.FailMsg != "" {
			st.failMsg = req.FailMsg
		}
		if req.DelayMs != nil {
			st.delay = time.Duration(*req.DelayMs) * time.Millisecond
		}
		if req.Steps != nil {
			st.steps = *req.Steps
		}
		st.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	}))

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", *port),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	workersrv.Serve(srv, false)
}

// generateRequest — тело задания от воркера (см. mediaengine.httpEngine).
type generateRequest struct {
	JobID     string         `json:"jobId"`
	Model     string         `json:"model"`
	Format    string         `json:"format"`
	Prompt    string         `json:"prompt"`
	Lyrics    string         `json:"lyrics"`
	Steps     int            `json:"steps"`
	Seed      int64          `json:"seed"`
	OutputDir string         `json:"outputDir"`
	Params    map[string]any `json:"params"`
}

func handleGenerate(w http.ResponseWriter, r *http.Request, st *state) {
	var req generateRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad json: " + err.Error()})
		return
	}
	if req.OutputDir == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "outputDir обязателен"})
		return
	}
	delay, defSteps, fail, failCode, failMsg := st.snapshot()
	steps := req.Steps
	if steps <= 0 {
		steps = defSteps
	}
	if steps <= 0 {
		steps = 4
	}

	w.Header().Set("Content-Type", "application/x-ndjson")
	flusher, _ := w.(http.Flusher)
	emit := func(v any) bool {
		body, err := json.Marshal(v)
		if err != nil {
			return false
		}
		if _, err := w.Write(append(body, '\n')); err != nil {
			return false
		}
		if flusher != nil {
			flusher.Flush()
		}
		return true
	}

	for i := 1; i <= steps; i++ {
		select {
		case <-r.Context().Done():
			// Клиент ушёл (отмена задания): молча выходим. Файл не пишем —
			// воркер и не должен считать отменённое задание готовым.
			return
		case <-time.After(delay):
		}
		if !emit(map[string]any{"event": "progress", "percent": i * 100 / steps, "stage": "rendering"}) {
			return
		}
	}

	if fail {
		code := failCode
		if code == "" {
			code = "engine_failed"
		}
		message := failMsg
		if message == "" {
			message = "инъекция отказа (-fail-next)"
		}
		emit(map[string]any{"event": "error", "code": code, "message": message})
		return
	}

	if err := os.MkdirAll(req.OutputDir, 0o755); err != nil {
		emit(map[string]any{"event": "error", "code": "output_dir", "message": err.Error()})
		return
	}
	var (
		artifact genjob.Artifact
		err      error
	)
	switch strings.ToLower(req.Format) {
	case "", "wav", "audio":
		artifact, err = genartifact.WriteWAV(req.OutputDir, "output.wav")
	case "glb", "mesh", "3d":
		artifact, err = genartifact.WriteGLB(req.OutputDir, "output.glb")
	default:
		emit(map[string]any{"event": "error", "code": "bad_format",
			"message": "фейковый движок пишет wav|glb, запрошен " + req.Format})
		return
	}
	if err != nil {
		emit(map[string]any{"event": "error", "code": "artifact_write", "message": err.Error()})
		return
	}
	emit(map[string]any{"event": "done", "artifacts": []any{
		map[string]any{"name": artifact.Name, "format": artifact.Format, "bytes": artifact.Size},
	}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}
