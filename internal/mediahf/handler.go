// Package mediahf — поверхность загрузки весов медиа-воркера (/api/media/hf/*).
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ ПАКЕТ. У воркера уже есть контракт заданий (genapi) и
// служебная поверхность движков (mediaengine.Admin). Загрузка весов — третья
// по смыслу вещь: она не генерирует и не грузит модель в VRAM, а наполняет том,
// с которого движок читает. Смешать её с заданиями значило бы обещать
// /api/media/jobs ручку, которая к заданиям отношения не имеет.
//
// ЧТО ЗДЕСЬ ЕСТЬ:
//
//	GET  /api/media/hf/status    — модели каталога с состоянием установки
//	GET  /api/media/hf/search    — поиск репозиториев на хабе
//	GET  /api/media/hf/files     — файлы репозитория (размеры, LFS sha256)
//	POST /api/media/hf/pull      — скачать источник (202, асинхронно)
//	GET  /api/media/hf/pulls     — активные и недавние загрузки
//	GET  /api/media/hf/progress  — прогресс одной загрузки
//	POST /api/media/hf/cancel    — отменить загрузку (частичный файл остаётся)
//	POST /api/media/hf/cleanup   — удалить установку с диска
//
// ГРАНИЦА. Пакет не решает, какие модели существуют (это каталог и
// mediaengine.Registry) и как качать (это hfpull). Он связывает их и отвечает
// за HTTP-форму, авторизацию и учёт активных загрузок.
package mediahf

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ollama-loadbalancer/internal/hfpull"
	"ollama-loadbalancer/internal/mediaengine"
)

// Limits — лимиты загрузки, которые видит оператор (и которые реально
// применяются в hfpull.Store).
type Limits struct {
	MaxFileMB   int64 `json:"maxFileMb"`
	MaxTotalMB  int64 `json:"maxTotalMb"`
	Concurrency int   `json:"concurrency"`
}

// Config — параметры поверхности.
type Config struct {
	Registry *mediaengine.Registry
	Store    *hfpull.Store
	Token    string
	Limits   Limits
	// Now — источник времени (тесты).
	Now func() time.Time
	// Logf — журнал (nil — молча).
	Logf func(format string, args ...any)
}

// Handler — обработчик /api/media/hf/*.
type Handler struct {
	reg    *mediaengine.Registry
	store  *hfpull.Store
	token  string
	limits Limits
	now    func() time.Time
	logf   func(format string, args ...any)

	mu      sync.Mutex
	pulls   map[string]*pullState
	order   []*pullState
	seq     uint64
	history int
}

// historyLen — сколько завершённых загрузок помнить. Прогресс завершённой
// загрузки нужен, чтобы клиент увидел «готово» и причину отказа; хранить
// сотни записей в памяти воркера незачем.
const historyLen = 20

// pullState — одна загрузка. Прогресс приходит из нескольких горутин
// (файлы качаются параллельно), поэтому поля под мьютексом.
type pullState struct {
	mu sync.Mutex

	ID       string
	Ref      string
	Repo     string
	Revision string
	Label    string

	Phase      string // running|done|failed|canceled
	Progress   hfpull.Progress
	Install    *hfpull.Install
	Err        *errorView
	StartedAt  time.Time
	FinishedAt time.Time

	cancel context.CancelFunc
}

// errorView — форма ошибки в JSON. Три поля, а не одно: оператору нужно
// действие (hint), а не только текст исключения.
type errorView struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

// New — обработчик поверхности. Store обязателен: поверхность без хранилища
// могла бы только врать про состояние моделей.
func New(cfg Config) *Handler {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	logf := cfg.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Handler{
		reg:     cfg.Registry,
		store:   cfg.Store,
		token:   cfg.Token,
		limits:  cfg.Limits,
		now:     now,
		logf:    logf,
		pulls:   map[string]*pullState{},
		history: historyLen,
	}
}

// InstallStateOf — состояние весов модели для гейта запуска (mediaengine.
// Options.ModelStatus). Модель без источника считается готовой: каталог про её
// веса ничего не знает, и отказывать «на всякий случай» значило бы ломать
// движки, которые носят веса в образе.
func InstallStateOf(store *hfpull.Store, engineID string, m mediaengine.ModelSpec) mediaengine.InstallState {
	if m.Source == nil {
		return mediaengine.InstallState{Ready: true}
	}
	if store == nil {
		return mediaengine.InstallState{Ready: false, Reason: "каталог загрузок не настроен"}
	}
	st, err := store.State(m.Source.HFSource(mediaengine.ModelRef(engineID, m.ID)))
	if err != nil {
		return mediaengine.InstallState{Ready: false, Reason: err.Error()}
	}
	out := mediaengine.InstallState{
		Ready:          st.Ready,
		Reason:         st.Reason,
		Missing:        st.Missing,
		Uncovered:      st.Uncovered,
		Dir:            st.Dir,
		TotalBytes:     st.TotalBytes,
		InstalledBytes: st.InstalledBytes,
	}
	for _, p := range st.Partials {
		out.Partials = append(out.Partials, fmt.Sprintf("%s: %d Б", p.Path, p.Bytes))
	}
	return out
}

// ServeHTTP — маршрутизация поверхности.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.authorized(r) {
		writeError(w, http.StatusUnauthorized, "unauthorized", "нужен заголовок X-API-Token", "")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/media/hf"), "/")
	switch {
	case rest == "status":
		h.requireGET(w, r, h.status)
	case rest == "search":
		h.requireGET(w, r, h.search)
	case rest == "files":
		h.requireGET(w, r, h.files)
	case rest == "pull":
		h.requirePOST(w, r, h.pull)
	case rest == "pulls":
		h.requireGET(w, r, h.pullsList)
	case rest == "progress":
		h.requireGET(w, r, h.progress)
	case rest == "cancel":
		h.requirePOST(w, r, h.cancelPull)
	case rest == "cleanup":
		h.requirePOST(w, r, h.cleanup)
	default:
		writeError(w, http.StatusNotFound, "not_found",
			"нужен /api/media/hf/{status|search|files|pull|pulls|progress|cancel|cleanup}", "")
	}
}

func (h *Handler) requireGET(w http.ResponseWriter, r *http.Request, fn func(http.ResponseWriter, *http.Request)) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "ожидался GET", "")
		return
	}
	fn(w, r)
}

func (h *Handler) requirePOST(w http.ResponseWriter, r *http.Request, fn func(http.ResponseWriter, *http.Request)) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "ожидался POST", "")
		return
	}
	fn(w, r)
}

func (h *Handler) authorized(r *http.Request) bool {
	if h.token == "" {
		return true
	}
	got := r.Header.Get("X-API-Token")
	if got == "" {
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
			got = strings.TrimPrefix(auth, "Bearer ")
		}
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(h.token)) == 1
}

// ============================================================
// Представления моделей и статус
// ============================================================

// sourceView — источник весов в ответе.
type sourceView struct {
	Repo     string   `json:"repo"`
	Revision string   `json:"revision"`
	Files    []string `json:"files,omitempty"`
	Key      string   `json:"key"`
}

// installView — состояние установки в ответе.
type installView struct {
	Ready          bool                 `json:"ready"`
	Reason         string               `json:"reason,omitempty"`
	Dir            string               `json:"dir,omitempty"`
	Missing        []string             `json:"missing,omitempty"`
	Uncovered      []string             `json:"uncovered,omitempty"`
	Partials       []hfpull.PartialFile `json:"partials,omitempty"`
	TotalBytes     int64                `json:"totalBytes,omitempty"`
	InstalledBytes int64                `json:"installedBytes,omitempty"`
	InstalledAt    string               `json:"installedAt,omitempty"`
}

// modelView — модель каталога со состоянием весов.
type modelView struct {
	Engine  string      `json:"engine"`
	Model   string      `json:"model"`
	Ref     string      `json:"ref"`
	Kind    string      `json:"kind"`
	Enabled bool        `json:"enabled"`
	Source  *sourceView `json:"source,omitempty"`
	Install installView `json:"install"`
}

// installViewOf — состояние с диска (без сети). Модель без источника (веса в
// образе движка или руками) считается готовой с явной причиной: пустой
// install без ready читался бы как «сломанная модель».
func (h *Handler) installViewOf(engineID string, m mediaengine.ModelSpec) installView {
	if m.Source == nil {
		return installView{Ready: true, Reason: "источник весов в каталоге не заявлен"}
	}
	st, err := h.store.State(m.Source.HFSource(mediaengine.ModelRef(engineID, m.ID)))
	if err != nil {
		return installView{Ready: false, Reason: err.Error()}
	}
	out := installView{
		Ready:          st.Ready,
		Reason:         st.Reason,
		Dir:            st.Dir,
		Missing:        st.Missing,
		Uncovered:      st.Uncovered,
		Partials:       st.Partials,
		TotalBytes:     st.TotalBytes,
		InstalledBytes: st.InstalledBytes,
	}
	if !st.InstalledAt.IsZero() {
		out.InstalledAt = st.InstalledAt.UTC().Format(time.RFC3339)
	}
	return out
}

// sourceViewOf — источник модели в ответе (nil, если источника нет).
func sourceViewOf(m mediaengine.ModelSpec) *sourceView {
	if m.Source == nil {
		return nil
	}
	rev := m.Source.Revision
	if rev == "" {
		rev = hfpull.DefaultRevision
	}
	return &sourceView{Repo: m.Source.Repo, Revision: rev, Files: m.Source.Files, Key: m.Source.Key()}
}

// status — все модели каталога (включая выключенные движки) с состоянием
// установки. Модели без источника отдаются тоже: иначе оператор не поймёт,
// что «веса в образе» — это не «воркер забыл про модель».
func (h *Handler) status(w http.ResponseWriter, _ *http.Request) {
	models := make([]modelView, 0, 8)
	for _, e := range h.reg.Engines() {
		for _, m := range e.Models() {
			models = append(models, modelView{
				Engine: e.ID(), Model: m.ID, Ref: mediaengine.ModelRef(e.ID(), m.ID),
				Kind: e.Kind(), Enabled: true,
				Source:  sourceViewOf(m),
				Install: h.installViewOf(e.ID(), m),
			})
		}
	}
	for _, spec := range h.reg.Disabled() {
		for _, m := range spec.Models {
			models = append(models, modelView{
				Engine: spec.ID, Model: m.ID, Ref: mediaengine.ModelRef(spec.ID, m.ID),
				Kind: spec.Kind, Enabled: false,
				Source:  sourceViewOf(m),
				Install: h.installViewOf(spec.ID, m),
			})
		}
	}
	sort.Slice(models, func(i, j int) bool { return models[i].Ref < models[j].Ref })

	client := h.store.Client
	if client == nil {
		client = hfpull.NewClientFromEnv(nil)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"root":     h.store.Root,
		"endpoint": client.Endpoint(),
		"tokenSet": client.HasToken(),
		"limits":   h.limits,
		"models":   models,
		"pulls":    h.snapshotPulls(),
	})
}

// ============================================================
// Хаб: поиск и файлы
// ============================================================

// search — поиск репозиториев. Прокси, а не «клиент ходит на хаб сам»: токен
// задан в окружении воркера и наружу не выдаётся.
func (h *Handler) search(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := 20
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		if n, err := parsePositiveInt(v); err == nil {
			limit = n
		}
	}
	repos, err := h.client().Search(r.Context(), q, limit)
	if err != nil {
		h.writePullError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"repos": repos})
}

// files — файлы репозитория (для выбора набора в UI и для отладки шаблонов).
func (h *Handler) files(w http.ResponseWriter, r *http.Request) {
	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	revision := strings.TrimSpace(r.URL.Query().Get("revision"))
	if repo == "" {
		writeError(w, http.StatusBadRequest, "repo_required", "нужен параметр repo=owner/name", "")
		return
	}
	files, err := h.client().Files(r.Context(), repo, revision)
	if err != nil {
		h.writePullError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"repo":     repo,
		"revision": defaultRevision(revision),
		"files":    files,
		"total":    len(files),
	})
}

// ============================================================
// Загрузка
// ============================================================

// pullRequest — тело POST /pull.
//
// Две формы намеренно: «модель из каталога» (обычный путь: оператор не обязан
// знать, из какого репозитория веса) и «репозиторий явно» (подбор модели, когда
// каталога ещё нет). Форма определяется наличием engine/model.
type pullRequest struct {
	Engine   string   `json:"engine"`
	Model    string   `json:"model"`
	Ref      string   `json:"ref"`
	Repo     string   `json:"repo"`
	Revision string   `json:"revision"`
	Files    []string `json:"files"`
}

// pull — запуск загрузки. Ответ 202 сразу: качать 10 ГБ синхронно — это
// таймаут клиента и «зависший» UI.
func (h *Handler) pull(w http.ResponseWriter, r *http.Request) {
	var req pullRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err.Error(), "")
		return
	}
	src, label, err := h.resolveSource(req)
	if err != nil {
		h.writePullError(w, err)
		return
	}
	ref := src.Key()
	if label != "" {
		ref = label
	}

	h.mu.Lock()
	for _, p := range h.order {
		if p.Phase == phaseRunning && p.Ref == ref {
			h.mu.Unlock()
			writeError(w, http.StatusConflict, "already_running",
				"загрузка "+ref+" уже идёт", "дождитесь завершения или отмените её")
			return
		}
	}
	state := &pullState{
		ID:        fmt.Sprintf("hf-%d-%d", h.now().UnixMilli(), atomic.AddUint64(&h.seq, 1)),
		Ref:       ref,
		Repo:      src.Repo,
		Revision:  defaultRevision(src.Revision),
		Label:     label,
		Phase:     phaseRunning,
		StartedAt: h.now().UTC(),
		// Начальный снимок прогресса: ответ 202 уходит ДО первого emit из
		// загрузчика, и нулевой объект выглядел бы как «ничего не происходит».
		Progress: hfpull.Progress{
			Repo:     src.Repo,
			Revision: defaultRevision(src.Revision),
			Label:    label,
			Phase:    hfpull.PhaseResolving,
		},
	}
	h.pulls[state.ID] = state
	h.order = append(h.order, state)
	h.trimHistoryLocked()
	h.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	state.mu.Lock()
	state.cancel = cancel
	state.mu.Unlock()

	h.logf("медиа-HF: загрузка %s (%s@%s) -> %s", state.ID, src.Repo, state.Revision, h.store.Root)
	go h.runPull(ctx, state, src)
	writeJSON(w, http.StatusAccepted, map[string]any{"pull": state.view()})
}

// runPull выполняет загрузку и записывает итог в состояние.
func (h *Handler) runPull(ctx context.Context, state *pullState, src hfpull.Source) {
	inst, err := h.store.Pull(ctx, src, func(p hfpull.Progress) {
		state.mu.Lock()
		if state.Phase == phaseRunning {
			state.Progress = p
		}
		state.mu.Unlock()
	})
	state.mu.Lock()
	defer state.mu.Unlock()
	state.FinishedAt = h.now().UTC()
	if err != nil {
		if hfpull.KindOf(err) == hfpull.KindCanceled {
			state.Phase = phaseCanceled
		} else {
			state.Phase = phaseFailed
		}
		state.Err = &errorView{Code: string(hfpull.KindOf(err)), Message: err.Error(), Hint: hfpull.HintOf(err)}
		state.Install = &inst
		if state.Phase == phaseFailed {
			h.logf("медиа-HF: %s завершилась ошибкой: %v", state.ID, err)
		}
		return
	}
	state.Phase = phaseDone
	state.Install = &inst
	state.Progress.Percent = 100
	state.Progress.Phase = hfpull.PhaseDone
	h.logf("медиа-HF: %s готово (%d файлов)", state.ID, len(inst.Files))
}

// phase — состояние загрузки.
const (
	phaseRunning  = "running"
	phaseDone     = "done"
	phaseFailed   = "failed"
	phaseCanceled = "canceled"
)

// resolveSource — из тела запроса в источник hfpull.
func (h *Handler) resolveSource(req pullRequest) (hfpull.Source, string, error) {
	ref := strings.TrimSpace(req.Ref)
	if ref == "" && req.Engine != "" && req.Model != "" {
		ref = mediaengine.ModelRef(req.Engine, req.Model)
	}
	if ref == "" && req.Model != "" {
		ref = req.Model
	}

	if ref != "" {
		engineID, m, ok := h.findModel(ref)
		if !ok {
			// «engine/model» от неизвестного движка — ошибка ввода, а не
			// повод скачивать вслепую.
			return hfpull.Source{}, "", &badRequest{
				code: "model_not_found",
				msg:  fmt.Sprintf("модель %q не объявлена в каталоге движков", ref),
				hint: "передайте repo/revision/files или исправьте engine/model",
			}
		}
		if m.Source == nil {
			return hfpull.Source{}, "", &badRequest{
				code: "no_source",
				msg:  fmt.Sprintf("у модели %s нет источника весов в каталоге", mediaengine.ModelRef(engineID, m.ID)),
				hint: "веса этой модели приходят с образом движка или ставятся вручную",
			}
		}
		src := m.Source.HFSource(mediaengine.ModelRef(engineID, m.ID))
		return src, mediaengine.ModelRef(engineID, m.ID), nil
	}

	if strings.TrimSpace(req.Repo) == "" {
		return hfpull.Source{}, "", &badRequest{
			code: "source_required",
			msg:  "не задан источник",
			hint: "укажите engine+model (из каталога) или repo (+revision/files)",
		}
	}
	src := hfpull.Source{Repo: strings.TrimSpace(req.Repo), Revision: strings.TrimSpace(req.Revision), Files: req.Files}
	norm, err := src.Normalized()
	if err != nil {
		return hfpull.Source{}, "", err
	}
	return norm, "", nil
}

// findModel ищет модель в каталоге, включая ВЫКЛЮЧЕННЫЕ движки: их веса можно
// скачать заранее, чтобы включение движка не начиналось с 10 ГБ загрузки.
func (h *Handler) findModel(ref string) (string, mediaengine.ModelSpec, bool) {
	if e, m, ok := h.reg.FindModel(ref); ok {
		return e.ID(), m, true
	}
	if engineID, modelID, found := strings.Cut(ref, "/"); found {
		for _, spec := range h.reg.Disabled() {
			if spec.ID != engineID {
				continue
			}
			for _, m := range spec.Models {
				if m.ID == modelID {
					return spec.ID, m, true
				}
			}
		}
		return "", mediaengine.ModelSpec{}, false
	}
	for _, spec := range h.reg.Disabled() {
		for _, m := range spec.Models {
			if m.ID == ref {
				return spec.ID, m, true
			}
		}
	}
	return "", mediaengine.ModelSpec{}, false
}

// ============================================================
// Список загрузок, прогресс, отмена, удаление
// ============================================================

// pullsList — активные и недавние загрузки.
func (h *Handler) pullsList(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"pulls": h.snapshotPulls()})
}

// progress — прогресс одной загрузки по id (или последней для ref).
func (h *Handler) progress(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		id = strings.TrimSpace(r.URL.Query().Get("pullId"))
	}
	ref := strings.TrimSpace(r.URL.Query().Get("ref"))

	h.mu.Lock()
	var state *pullState
	if id != "" {
		state = h.pulls[id]
	} else if ref != "" {
		for i := len(h.order) - 1; i >= 0; i-- {
			if h.order[i].Ref == ref {
				state = h.order[i]
				break
			}
		}
	}
	h.mu.Unlock()

	if state == nil {
		writeError(w, http.StatusNotFound, "pull_not_found", "загрузка не найдена", "проверьте id (GET /api/media/hf/pulls)")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pull": state.view()})
}

// cancelPull — отмена загрузки. Частичный .part остаётся: следующая попытка
// докачает его, а не начнёт 10 ГБ заново.
func (h *Handler) cancelPull(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID   string `json:"id"`
		Pull string `json:"pullId"`
		Ref  string `json:"ref"`
	}
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err.Error(), "")
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = strings.TrimSpace(req.Pull)
	}

	h.mu.Lock()
	var state *pullState
	if id != "" {
		state = h.pulls[id]
	} else if ref := strings.TrimSpace(req.Ref); ref != "" {
		for i := len(h.order) - 1; i >= 0; i-- {
			if h.order[i].Ref == ref && h.order[i].Phase == phaseRunning {
				state = h.order[i]
				break
			}
		}
	}
	h.mu.Unlock()

	if state == nil {
		writeError(w, http.StatusNotFound, "pull_not_found", "загрузка не найдена", "")
		return
	}
	state.mu.Lock()
	phase := state.Phase
	cancel := state.cancel
	state.mu.Unlock()
	if phase != phaseRunning {
		writeError(w, http.StatusConflict, "not_running",
			"загрузка уже завершена ("+phase+")", "")
		return
	}
	if cancel != nil {
		cancel()
	}
	writeJSON(w, http.StatusOK, map[string]any{"pull": state.view()})
}

// cleanup — удаление установленных весов с диска.
func (h *Handler) cleanup(w http.ResponseWriter, r *http.Request) {
	var req pullRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err.Error(), "")
		return
	}
	src, label, err := h.resolveSource(req)
	if err != nil {
		h.writePullError(w, err)
		return
	}
	ref := src.Key()
	if label != "" {
		ref = label
	}
	// Пока идёт загрузка в тот же каталог, удаление устроило бы гонку:
	// загрузчик писал бы файлы в уже удалённое дерево.
	h.mu.Lock()
	running := false
	for _, p := range h.order {
		if p.Phase == phaseRunning && p.Ref == ref {
			running = true
			break
		}
	}
	h.mu.Unlock()
	if running {
		writeError(w, http.StatusConflict, "already_running", "загрузка "+ref+" идёт: сначала отмените её", "")
		return
	}

	dir, err := h.store.Remove(src)
	if err != nil {
		h.writePullError(w, err)
		return
	}
	h.logf("медиа-HF: установка %s удалена (%s)", ref, dir)
	writeJSON(w, http.StatusOK, map[string]any{"removed": dir, "ref": ref})
}

// ============================================================
// Снимки состояния
// ============================================================

// pullView — загрузка в JSON.
type pullView struct {
	ID         string          `json:"id"`
	Ref        string          `json:"ref"`
	Repo       string          `json:"repo"`
	Revision   string          `json:"revision"`
	Label      string          `json:"label,omitempty"`
	Phase      string          `json:"phase"`
	StartedAt  string          `json:"startedAt"`
	FinishedAt string          `json:"finishedAt,omitempty"`
	Progress   hfpull.Progress `json:"progress"`
	Install    *hfpull.Install `json:"install,omitempty"`
	Error      *errorView      `json:"error,omitempty"`
}

// view — снимок загрузки.
func (p *pullState) view() pullView {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := pullView{
		ID:        p.ID,
		Ref:       p.Ref,
		Repo:      p.Repo,
		Revision:  p.Revision,
		Label:     p.Label,
		Phase:     p.Phase,
		Progress:  p.Progress,
		Install:   p.Install,
		Error:     p.Err,
		StartedAt: p.StartedAt.UTC().Format(time.RFC3339),
	}
	if !p.FinishedAt.IsZero() {
		out.FinishedAt = p.FinishedAt.UTC().Format(time.RFC3339)
	}
	return out
}

// snapshotPulls — активные сначала (по времени старта), затем недавние.
func (h *Handler) snapshotPulls() []pullView {
	h.mu.Lock()
	order := append([]*pullState(nil), h.order...)
	h.mu.Unlock()

	out := make([]pullView, 0, len(order))
	// h.order хранит и активные, и завершённые; активные — наверх, чтобы UI
	// показывал «что идёт сейчас», не сортируя сам.
	var running, finished []pullView
	for _, p := range order {
		v := p.view()
		if v.Phase == phaseRunning {
			running = append(running, v)
			continue
		}
		finished = append(finished, v)
	}
	// Завершённые — свежие первыми.
	for i, j := 0, len(finished)-1; i < j; i, j = i+1, j-1 {
		finished[i], finished[j] = finished[j], finished[i]
	}
	out = append(out, running...)
	out = append(out, finished...)
	return out
}

// trimHistoryLocked оставляет не больше historyLen завершённых загрузок.
func (h *Handler) trimHistoryLocked() {
	finished := 0
	for _, p := range h.order {
		if p.Phase != phaseRunning {
			finished++
		}
	}
	for finished > h.history {
		for i, p := range h.order {
			if p.Phase != phaseRunning {
				delete(h.pulls, p.ID)
				h.order = append(h.order[:i], h.order[i+1:]...)
				finished--
				break
			}
		}
	}
}

// client — клиент хаба (nil-safe).
func (h *Handler) client() *hfpull.Client {
	if h.store != nil && h.store.Client != nil {
		return h.store.Client
	}
	return hfpull.NewClientFromEnv(nil)
}

// ============================================================
// Ошибки и мелочи
// ============================================================

// badRequest — ошибка ввода, которую видно клиенту как 400.
type badRequest struct {
	code string
	msg  string
	hint string
}

func (e *badRequest) Error() string { return e.msg }

// writePullError отдаёт ошибку загрузки: код класса (gated/not_found/…),
// текст для человека и подсказку с действием.
func (h *Handler) writePullError(w http.ResponseWriter, err error) {
	var bad *badRequest
	if errors.As(err, &bad) {
		writeError(w, http.StatusBadRequest, bad.code, bad.msg, bad.hint)
		return
	}
	kind := hfpull.KindOf(err)
	if kind == "" {
		writeError(w, http.StatusInternalServerError, "internal", err.Error(), "")
		return
	}
	writeError(w, hfpull.HTTPStatus(err), string(kind), err.Error(), hfpull.HintOf(err))
}

// writeJSON — ответ JSON (общая форма поверхности).
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message, hint string) {
	payload := map[string]any{"code": code, "message": message}
	if hint != "" {
		payload["hint"] = hint
	}
	writeJSON(w, status, map[string]any{"error": payload})
}

// decodeBody читает JSON-тело с потолком (тело этой поверхности — это имена,
// а не веса).
func decodeBody(r *http.Request, out any) error {
	if r.Body == nil {
		return fmt.Errorf("пустое тело: нужен JSON-объект")
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("тело должно быть JSON-объектом: %w", err)
	}
	return nil
}

func defaultRevision(rev string) string {
	if strings.TrimSpace(rev) == "" {
		return hfpull.DefaultRevision
	}
	return strings.TrimSpace(rev)
}

func parsePositiveInt(v string) (int, error) {
	var n int
	if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &n); err != nil {
		return 0, err
	}
	if n <= 0 {
		return 0, fmt.Errorf("ожидалось положительное число")
	}
	return n, nil
}
