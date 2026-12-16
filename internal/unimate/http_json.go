package unimate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"ollama-loadbalancer/internal/genjob"
)

// httpEngine — адаптер внешнего unimate-engine по протоколу http_json.
// Воркер остаётся лёгким Go-бинарником; torch/bpy/веса живут в образе
// движка. Адрес, токен и путь вывода берутся из каталога (endpoint,
// tokenEnv, outputDirEnv).
type httpEngine struct {
	spec       EngineSpec
	client     *http.Client
	token      string
	outputRoot string
}

func newHTTPEngine(spec EngineSpec, opts Options) *httpEngine {
	e := &httpEngine{spec: spec, client: opts.HTTPClient}
	if spec.TokenEnv != "" {
		e.token = strings.TrimSpace(os.Getenv(spec.TokenEnv))
	}
	if spec.OutputDirEnv != "" {
		e.outputRoot = strings.TrimRight(strings.TrimSpace(os.Getenv(spec.OutputDirEnv)), "/")
	}
	return e
}

func (h *httpEngine) ID() string             { return h.spec.ID }
func (h *httpEngine) Kind() string           { return h.spec.Kind }
func (h *httpEngine) Protocol() string       { return h.spec.Protocol }
func (h *httpEngine) Spec() EngineSpec       { return h.spec }
func (h *httpEngine) Models() []ModelSpec    { return h.spec.Models }
func (h *httpEngine) CancelGenerating() bool { return h.spec.CancelGenerating }

func (h *httpEngine) DefaultModel() (ModelSpec, bool)   { return defaultModel(h.spec.Models) }
func (h *httpEngine) Model(id string) (ModelSpec, bool) { return findModel(h.spec.Models, id) }

// engineEvent — событие потока прогресса/готовности/ошибки.
type engineEvent struct {
	Event     string            `json:"event"`
	Percent   int               `json:"percent"`
	Stage     string            `json:"stage"`
	Artifacts []engineArtifact  `json:"artifacts"`
	Code      string            `json:"code"`
	Message   string            `json:"message"`
	Error     *engineErrorEvent `json:"error"`
}

type engineArtifact struct {
	Name   string `json:"name"`
	Format string `json:"format"`
	Bytes  int64  `json:"bytes"`
}

type engineErrorEvent struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (h *httpEngine) Health(ctx context.Context) error {
	healthPath := h.spec.HealthPath
	if healthPath == "" {
		healthPath = "/health"
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.spec.Endpoint+healthPath, nil)
	if err != nil {
		return err
	}
	h.authorize(req)
	resp, err := h.client.Do(req)
	if err != nil {
		return fmt.Errorf("движок %q недоступен: %w", h.spec.ID, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("движок %q ответил %d на %s", h.spec.ID, resp.StatusCode, healthPath)
	}
	return nil
}

func (h *httpEngine) Load(ctx context.Context, model string) error {
	return h.lifecycle(ctx, "load", model)
}

func (h *httpEngine) Unload(ctx context.Context, model string) error {
	return h.lifecycle(ctx, "unload", model)
}

// lifecycle — 501/404 означают «движок не управляет жизненным циклом»:
// это ErrLifecycleUnsupported, воркер ответит 501 lifecycle_unsupported.
func (h *httpEngine) lifecycle(ctx context.Context, op, model string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	body, _ := json.Marshal(map[string]any{"model": model})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.spec.Endpoint+"/"+op, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	h.authorize(req)
	resp, err := h.client.Do(req)
	if err != nil {
		return fmt.Errorf("движок %q: %s: %w", h.spec.ID, op, err)
	}
	defer resp.Body.Close()
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	switch {
	case resp.StatusCode == http.StatusNotImplemented, resp.StatusCode == http.StatusNotFound:
		return ErrLifecycleUnsupported
	case resp.StatusCode/100 != 2:
		code, msg := parseEngineErrorBody(snippet, h.spec.ID, resp.StatusCode)
		return newEngineError(h.spec.ID, code, fmt.Sprintf("%s ответил %d: %s", op, resp.StatusCode, msg))
	}
	return nil
}

// Preprocess — расширение протокола http_json для UniMate (R903):
// POST /preprocess с ригом и опциями rig_preprocess. Ответ 2xx означает, что
// файлы (cond.npy, <name>.glb, preview.png, summary.json) лежат в AssetDir.
// Ошибка из тела {"error":{"code","message"}} сохраняется как EngineError.
func (h *httpEngine) Preprocess(ctx context.Context, req PreprocessRequest) error {
	runCtx := ctx
	if h.spec.TimeoutSec > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, time.Duration(h.spec.TimeoutSec)*time.Second)
		defer cancel()
	}
	payload := map[string]any{
		"assetDir":  req.AssetDir,
		"assetName": req.AssetName,
		"noReview":  req.NoReview,
	}
	if req.JobID != "" {
		payload["jobId"] = req.JobID
	}
	if req.InputPath != "" {
		payload["inputPath"] = req.InputPath
	}
	if req.Annotation != nil {
		payload["annotation"] = req.Annotation
	}
	if req.FaceR != "" {
		payload["faceR"] = req.FaceR
	}
	if req.FaceL != "" {
		payload["faceL"] = req.FaceL
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("движок %q: тело preprocess: %w", h.spec.ID, err)
	}
	httpReq, err := http.NewRequestWithContext(runCtx, http.MethodPost, h.spec.Endpoint+"/preprocess", bytes.NewReader(body))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	if req.JobID != "" {
		httpReq.Header.Set("X-Job-Id", req.JobID)
	}
	h.authorize(httpReq)
	resp, err := h.client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			h.notifyCancel(req.JobID)
			return ctx.Err()
		}
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return newEngineError(h.spec.ID, "timeout",
				fmt.Sprintf("preprocess дольше %d c (timeoutSec каталога)", h.spec.TimeoutSec))
		}
		return newEngineError(h.spec.ID, "transport", fmt.Sprintf("preprocess: обмен с движком прерван: %v", err))
	}
	defer resp.Body.Close()
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		code, msg := parseEngineErrorBody(snippet, h.spec.ID, resp.StatusCode)
		return newEngineError(h.spec.ID, code, fmt.Sprintf("preprocess ответил %d: %s", resp.StatusCode, msg))
	}
	return nil
}

func (h *httpEngine) Generate(ctx context.Context, req Request, onProgress func(percent int, stage string)) ([]genjob.Artifact, error) {
	runCtx := ctx
	if h.spec.TimeoutSec > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, time.Duration(h.spec.TimeoutSec)*time.Second)
		defer cancel()
	}
	params := map[string]any{}
	for k, v := range req.Params {
		params[k] = v
	}
	params["numRepetitions"] = req.NumRepetitions
	params["seed"] = req.Seed
	params["cfgScale"] = req.CFGScale
	params["format"] = req.Format
	payload := map[string]any{
		"jobId":          req.JobID,
		"model":          req.Model,
		"assetId":        req.AssetID,
		"assetDir":       req.AssetDir,
		"assetName":      req.AssetName,
		"prompt":         req.Prompt,
		"outputDir":      h.engineOutputDir(req),
		"format":         req.Format,
		"seed":           req.Seed,
		"cfgScale":       req.CFGScale,
		"numRepetitions": req.NumRepetitions,
		"params":         params,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("движок %q: тело запроса: %w", h.spec.ID, err)
	}
	httpReq, err := http.NewRequestWithContext(runCtx, http.MethodPost, h.spec.Endpoint+"/generate", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/x-ndjson, application/json")
	if req.JobID != "" {
		httpReq.Header.Set("X-Job-Id", req.JobID)
	}
	h.authorize(httpReq)
	resp, err := h.client.Do(httpReq)
	if err != nil {
		return nil, h.transportError(ctx, runCtx, req.JobID, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		code, msg := parseEngineErrorBody(snippet, h.spec.ID, resp.StatusCode)
		return nil, newEngineError(h.spec.ID, code, fmt.Sprintf("ответил %d: %s", resp.StatusCode, msg))
	}

	dec := json.NewDecoder(resp.Body)
	for {
		var ev engineEvent
		if err := dec.Decode(&ev); err != nil {
			if errors.Is(err, io.EOF) {
				return nil, newEngineError(h.spec.ID, "no_done", "закрыл поток без события done")
			}
			return nil, h.transportError(ctx, runCtx, req.JobID, err)
		}
		switch ev.Event {
		case "progress":
			onProgress(ev.Percent, ev.Stage)
		case "done":
			return h.collect(req, ev.Artifacts)
		case "error":
			return nil, h.eventError(ev)
		case "":
			// Одиночный JSON-объект без имени события допустим, если в нём есть
			// артефакты (движку на FastAPI не нужно уметь NDJSON).
			if len(ev.Artifacts) > 0 {
				return h.collect(req, ev.Artifacts)
			}
		default:
			// Новые события — вперёд-совместимость (игнорируем).
		}
	}
}

func (h *httpEngine) engineOutputDir(req Request) string {
	if h.outputRoot == "" {
		return req.OutputDir
	}
	// path.Join, не filepath.Join: движок обычно в Linux-контейнере.
	return path.Join(h.outputRoot, req.JobID)
}

func (h *httpEngine) transportError(ctx, runCtx context.Context, jobID string, err error) error {
	if ctx.Err() != nil {
		h.notifyCancel(jobID)
		return ctx.Err()
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return newEngineError(h.spec.ID, "timeout",
			fmt.Sprintf("прогон дольше %d c (timeoutSec каталога)", h.spec.TimeoutSec))
	}
	if runCtx.Err() != nil {
		h.notifyCancel(jobID)
		return runCtx.Err()
	}
	return newEngineError(h.spec.ID, "transport", fmt.Sprintf("обмен с движком прерван: %v", err))
}

func (h *httpEngine) eventError(ev engineEvent) error {
	code, message := ev.Code, ev.Message
	if ev.Error != nil {
		if ev.Error.Code != "" {
			code = ev.Error.Code
		}
		if ev.Error.Message != "" {
			message = ev.Error.Message
		}
	}
	if code == "" && message == "" {
		message = "движок вернул ошибку без описания"
	}
	return newEngineError(h.spec.ID, code, message)
}

// collect превращает имена из ответа в артефакты задания: файлы ищутся в
// каталоге задания, размер берётся с диска. Имя не может содержать путь.
func (h *httpEngine) collect(req Request, arts []engineArtifact) ([]genjob.Artifact, error) {
	if len(arts) == 0 {
		return nil, newEngineError(h.spec.ID, "no_artifacts", "вернул done без артефактов")
	}
	out := make([]genjob.Artifact, 0, len(arts))
	seen := map[string]bool{}
	for _, a := range arts {
		if strings.Contains(a.Name, "..") || strings.ContainsAny(a.Name, "/\\") {
			return nil, newEngineError(h.spec.ID, "bad_artifact", fmt.Sprintf("вернул недопустимое имя артефакта %q", a.Name))
		}
		name := filepath.Base(a.Name)
		if name == "" || name == "." || name != a.Name {
			return nil, newEngineError(h.spec.ID, "bad_artifact", fmt.Sprintf("вернул недопустимое имя артефакта %q", a.Name))
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		full := filepath.Join(req.OutputDir, name)
		st, err := os.Stat(full)
		if err != nil {
			return nil, newEngineError(h.spec.ID, "no_artifact",
				fmt.Sprintf("не создал артефакт %q в каталоге задания: %v", name, err))
		}
		format := a.Format
		if format == "" {
			format = strings.TrimPrefix(filepath.Ext(name), ".")
		}
		out = append(out, genjob.Artifact{Name: name, Format: format, Size: st.Size(), Path: full})
	}
	return out, nil
}

// notifyCancel — вежливая просьба остановить прогон. Настоящая отмена — это
// закрытое соединение; /cancel нужен движкам, считающим в отдельном процессе.
func (h *httpEngine) notifyCancel(jobID string) {
	if jobID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	body, _ := json.Marshal(map[string]any{"jobId": jobID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.spec.Endpoint+"/cancel", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	h.authorize(req)
	resp, err := h.client.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
}

func (h *httpEngine) authorize(req *http.Request) {
	if h.token != "" {
		req.Header.Set("X-API-Token", h.token)
	}
}

// parseEngineErrorBody — вытащить code/message из тела ошибки движка; если
// тело не JSON, вернуть HTTP-код и обрезанный текст.
func parseEngineErrorBody(body []byte, engineID string, status int) (code, message string) {
	trimmed := strings.TrimSpace(string(body))
	if trimmed != "" {
		var env struct {
			Code    string            `json:"code"`
			Message string            `json:"message"`
			Error   *engineErrorEvent `json:"error"`
		}
		if json.Unmarshal([]byte(trimmed), &env) == nil {
			if env.Error != nil {
				if env.Error.Code != "" {
					code = env.Error.Code
				}
				if env.Error.Message != "" {
					message = env.Error.Message
				}
			}
			if code == "" {
				code = env.Code
			}
			if message == "" {
				message = env.Message
			}
		}
	}
	if code == "" {
		code = fmt.Sprintf("http_%d", status)
	}
	if message == "" {
		message = trimmed
		if len(message) > 512 {
			message = message[:512] + "…"
		}
		if message == "" {
			message = fmt.Sprintf("HTTP %d", status)
		}
	}
	return code, message
}
