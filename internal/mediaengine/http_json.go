package mediaengine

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

// httpEngine — адаптер внешнего движка по протоколу http_json.
//
// ПОЧЕМУ HTTP, А НЕ ВСТРОЕННЫЙ PYTHON. Движки (ACE-Step, Hunyuan3D) требуют
// torch, CUDA и 10–20 ГБ зависимостей — их образы собираются отдельно и
// болезненно (план §4.4). Воркер же остаётся статическим Go-бинарником ~30 МБ и
// говорит по HTTP: движок можно пересобрать, поднять на другой машине или
// заменить, не трогая ни воркер, ни контракт задания. Тот же принцип, что у
// sdworker с sd-server.
//
// ПРОТОКОЛ (docs/features/media-engines.ru.md §4): POST /generate отвечает
// потоком JSON-объектов (NDJSON) с событиями progress/done/error. Поток
// допускается и в один объект: json.Decoder читает последовательность
// значений, поэтому простому движку достаточно ответить одним JSON.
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

func (h *httpEngine) DefaultModel() (ModelSpec, bool) { return defaultModel(h.spec.Models) }

func (h *httpEngine) Model(id string) (ModelSpec, bool) { return findModel(h.spec.Models, id) }

// engineEvent — одно событие потока. Поля намеренно плоские: у progress, done и
// error они лежат в одном объекте, и разбор не должен зависеть от порядка.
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

// lifecycle — load/unload. 501 и 404 означают «движок не управляет жизненным
// циклом» (грузит модель лениво внутри себя) — это ErrLifecycleUnsupported, а не
// ошибка: воркер просто честно отвечает 501 на свою ручку.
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
		return fmt.Errorf("движок %q: %s ответил %d: %s", h.spec.ID, op, resp.StatusCode, strings.TrimSpace(string(snippet)))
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

	payload := map[string]any{
		"jobId":  req.JobID,
		"model":  req.Model,
		"format": req.Format,
		"steps":  req.Steps,
		"seed":   req.Seed,
		// outputDir — путь, по которому движок обязан положить файлы. Для
		// движка в другом контейнере это путь НА ЕГО стороне (outputDirEnv).
		"outputDir": h.engineOutputDir(req),
	}
	if req.Prompt != "" {
		payload["prompt"] = req.Prompt
	}
	if req.Lyrics != "" {
		payload["lyrics"] = req.Lyrics
	}
	if req.DurationSec > 0 {
		payload["durationSec"] = req.DurationSec
	}
	if req.Extra != nil {
		// Поля, которых воркер не знает, но движок может понять сам.
		payload["params"] = req.Extra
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
		// Код HTTP — машинный (http_503): им считаются отказы по кодам, а текст
		// остаётся прежним, чтобы карточка задания читалась как раньше.
		return nil, newEngineError(h.spec.ID,
			fmt.Sprintf("http_%d", resp.StatusCode),
			fmt.Sprintf("ответил %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet))))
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
			// Ответ без имени события допустим, если в нём есть артефакты:
			// так умеет простой движок, отвечающий одним JSON-объектом.
			if len(ev.Artifacts) > 0 {
				return h.collect(req, ev.Artifacts)
			}
		default:
			// Неизвестное событие — вперёд-совместимость: новый движок может
			// присылать метрики, которых этот воркер ещё не знает.
		}
	}
}

// engineOutputDir — каталог вывода в терминах движка.
func (h *httpEngine) engineOutputDir(req Request) string {
	if h.outputRoot == "" {
		return req.OutputDir
	}
	// path.Join, а не filepath.Join: движок живёт в Linux-контейнере, и
	// обратный слэш Windows в этом поле был бы ошибкой адресации.
	return path.Join(h.outputRoot, req.JobID)
}

// transportError — отличает «движок не ответил» от «отменили/вышли в таймаут»:
// для клиента это разные вещи (failed против canceled).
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
	return newEngineError(h.spec.ID, "transport",
		fmt.Sprintf("обмен с движком прерван: %v", err))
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

// collect превращает имена из ответа в артефакты ЗАДАНИЯ: файлы ищутся в
// каталоге задания, размер берётся с диска, а не из ответа движка. Иначе
// расхождение «движок сказал 88 КБ, файла нет» всплыло бы у клиента.
func (h *httpEngine) collect(req Request, arts []engineArtifact) ([]genjob.Artifact, error) {
	if len(arts) == 0 {
		return nil, newEngineError(h.spec.ID, "no_artifacts", "вернул done без артефактов")
	}
	out := make([]genjob.Artifact, 0, len(arts))
	for _, a := range arts {
		name := path.Base(filepath.ToSlash(a.Name))
		if name == "" || name == "." || name == "/" || name != filepath.Base(name) || strings.Contains(a.Name, "..") {
			return nil, newEngineError(h.spec.ID, "bad_artifact",
				fmt.Sprintf("вернул недопустимое имя артефакта %q", a.Name))
		}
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
// закрытое соединение (движок увидит разрыв клиента); /cancel нужен движкам,
// которые считают в отдельном процессе и умеют прервать его сами.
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
