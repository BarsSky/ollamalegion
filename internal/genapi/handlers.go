// Package genapi — HTTP-контракт генеративного воркера: задания, прогресс,
// отмена и артефакты. Один и тот же каркас обслуживает /api/media (музыка, 3D)
// и /api/train (дообучение): контракт отличается только префиксом и набором
// возможностей.
//
// ЗАЧЕМ ОБЩИЙ КАРКАС. Требование проекта к новым классам бэкендов — «явный
// признак запроса, своя поверхность, никакой эвристики по тексту»
// (docs/architecture/backend-type-isolation.ru.md). Два сервиса с одинаковой
// семантикой отмены и кодов ответов дешевле держать в одном месте: расхождение
// «у медиа 202, у тренера 200» ловится не тестами, а живым клиентом.
package genapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"

	"ollama-loadbalancer/internal/genjob"
	"ollama-loadbalancer/pkg/version"
)

// Work — полезная работа задания. Возвращает артефакты или ошибку; отмена
// приходит через ctx (job-cancel или остановка сервиса).
type Work func(ctx context.Context, p *genjob.Progress) ([]genjob.Artifact, error)

// Spec — что именно поставить в очередь: тип задания и фабрика работы.
type Spec struct {
	Kind string
	Work func(job *genjob.Job) Work
}

// Factory — разбор тела запроса в Spec. Ошибка означает 400 с текстом причины:
// «model не задан» должен доходить до клиента, а не тонуть в общем 500.
type Factory func(body map[string]any) (Spec, error)

// Refusal — отказ допуска ДО постановки задания (R-Train 2026-11-27).
//
// ЗАЧЕМ ХУК, А НЕ ПРОВЕРКА ВНУТРИ WORK. Гейт VRAM отвечает «хватит ли карты»
// мгновенно; ставить задание в очередь и валить его там значило бы показать
// клиенту 202, а через секунду — failed в карточке. Для 202-контракта это ложь:
// клиент уже считает, что работа принята.
//
// Status/Code/Message/Hint — форма ошибки; RetryAfter > 0 добавляет заголовок
// Retry-After; Fields попадают в объект error рядом с кодом (числа VRAM).
type Refusal struct {
	Status     int
	Code       string
	Message    string
	Hint       string
	RetryAfter int
	Fields     map[string]any
}

// Admit — допуск нового задания. nil означает «можно»; nil-функция означает
// «хоста не интересует» (медиа-воркер так и живёт: его гейт на стороне сервера).
type Admit func() *Refusal

// RefuseError — отказ, который возвращает Factory, а не Admit.
//
// ЗАЧЕМ. Гейт «модель не установлена» проверяется ПОСЛЕ выбора модели: пока
// неизвестно, какая модель запрошена, неизвестно и то, лежат ли её веса.
// Admit() такой информации не получает, а превращать «нет весов» в 400
// («bad_request») значит перекладывать на клиента то, что он не может
// исправить: тело запроса верное, на диске воркера файлов нет. Форма отказа
// та же, что у Refusal: код, текст, подсказка и поля.
type RefuseError struct {
	Refusal
}

// Error — текст ошибки (он же уходит клиенту в message).
func (e *RefuseError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

// Config — параметры поверхности. Prefix задаётся без хвостового слэша
// ("/api/media"), Kind попадает в карточку задания.
type Config struct {
	Prefix       string
	Kind         string
	Token        string
	Store        *genjob.Store
	Capabilities func() map[string]any
	Factory      Factory
	// JobView — необязательная форма карточки задания в ответе (R903).
	// Пусто = исторический формат genjob.Job (state/error строкой). Сервис
	// unimate отдаёт свой контракт (status/error объектом/artifacts.bytes),
	// не меняя формат media/trainer. Применяется ко всем ручкам заданий:
	// POST /jobs, GET /jobs, GET/DELETE /jobs/{id}.
	JobView func(genjob.Job) map[string]any
	// JobFilter — необязательный фильтр списка GET /jobs (R903): unimate
	// поддерживает ?status=... по отображаемому статусу. raw-состояние
	// genjob остаётся внутренним.
	JobFilter func(genjob.Job, url.Values) bool
	// JobListLimit — максимум заданий в GET /jobs (R903). 0 = без ограничения.
	JobListLimit int
	// QueueFullStatus — HTTP-код при переполненной очереди. 0 = 429 (media/train),
	// unimate по ТЗ использует 409.
	QueueFullStatus int
	// Admit — необязательный гейт допуска (VRAM тренера). nil = без гейта.
	Admit Admit
	// JobLog / JobProgress — R807: откуда брать срез файлов ПРОГОНА по id задания
	// (у тренера это <runs>/<job>/train.log и progress.jsonl).
	//
	// ЗАЧЕМ ХУК. Оператор видел только процент прогресса: loss/tok_s по шагам
	// лежали в progress.jsonl на томе, а лог — в train.log, и добраться до них
	// можно было лишь docker exec. Карточка задания без истории — это «сколько
	// осталось», но не «как идёт». nil = срез недоступен (медиа-воркер)。
	JobLog      func(id string) string
	JobProgress func(id string) string
}

type handler struct {
	cfg Config
}

// NewHandler собирает HTTP-обработчик поверхности.
//
// Проверка токена — до маршрутизации, кроме /health: healthcheck в Dockerfile
// не должен зависеть от секрета (иначе контейнер «нездоров» ровно тогда, когда
// оператор забыл токен, и это выглядит как поломка образа).
func NewHandler(cfg Config) http.Handler {
	if cfg.Prefix == "" {
		cfg.Prefix = "/api/media"
	}
	return &handler{cfg: cfg}
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/health" && !h.authorized(r) {
		writeError(w, http.StatusUnauthorized, "unauthorized", "нужен заголовок X-API-Token")
		return
	}
	h.route(w, r)
}

func (h *handler) authorized(r *http.Request) bool {
	if h.cfg.Token == "" {
		// Пустой токен — осознанный dev-режим: контейнер поднят на loopback,
		// наружу не публикуется. Молчать об этом нельзя, поэтому пишем в лог
		// при старте (делает вызывающая сторона), а не на каждый запрос.
		return true
	}
	got := r.Header.Get("X-API-Token")
	if got == "" {
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
			got = strings.TrimPrefix(auth, "Bearer ")
		}
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(h.cfg.Token)) == 1
}

func (h *handler) route(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case p == "/health":
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "active": h.cfg.Store.Active()})
	case p == "/api/version":
		h.handleVersion(w)
	case p == h.cfg.Prefix+"/capabilities":
		h.handleCapabilities(w)
	case p == h.cfg.Prefix+"/jobs":
		h.handleJobs(w, r)
	case strings.HasPrefix(p, h.cfg.Prefix+"/jobs/"):
		h.handleJobByID(w, r, strings.TrimPrefix(p, h.cfg.Prefix+"/jobs/"))
	case strings.HasPrefix(p, h.cfg.Prefix+"/artifacts/"):
		h.handleArtifact(w, r, strings.TrimPrefix(p, h.cfg.Prefix+"/artifacts/"))
	default:
		writeError(w, http.StatusNotFound, "not_found", "неизвестный путь")
	}
}

func (h *handler) handleVersion(w http.ResponseWriter) {
	fields := version.Get().Fields()
	if _, ok := fields["service"]; !ok {
		if svc := version.Get().Service; svc != "" {
			fields["service"] = svc
		}
	}
	writeJSON(w, http.StatusOK, fields)
}

func (h *handler) handleCapabilities(w http.ResponseWriter) {
	caps := h.cfg.Capabilities()
	if caps == nil {
		caps = map[string]any{}
	}
	if _, ok := caps["surface"]; !ok {
		caps["surface"] = h.cfg.Prefix
	}
	if _, ok := caps["kind"]; !ok {
		caps["kind"] = h.cfg.Kind
	}
	writeJSON(w, http.StatusOK, caps)
}

func (h *handler) handleJobs(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		jobs := h.cfg.Store.List()
		if h.cfg.JobFilter != nil {
			filtered := jobs[:0]
			for _, job := range jobs {
				if h.cfg.JobFilter(job, r.URL.Query()) {
					filtered = append(filtered, job)
				}
			}
			jobs = filtered
		}
		if h.cfg.JobListLimit > 0 && len(jobs) > h.cfg.JobListLimit {
			jobs = jobs[:h.cfg.JobListLimit]
		}
		// R806: счётчики истории рядом с заданиями — их показывает страница
		// «Обучение»; отдельного /metrics у воркера нет (тренер не бэкенд
		// инференса, агрегировать нечего). Счётчики — по всей истории, даже
		// если список отфильтрован/ограничен (иначе «всего» врало бы).
		view := make([]any, 0, len(jobs))
		for _, job := range jobs {
			view = append(view, h.presentJob(job))
		}
		writeJSON(w, http.StatusOK, map[string]any{"jobs": view, "count": len(view), "stats": h.cfg.Store.Stats()})
	case http.MethodPost:
		h.createJob(w, r)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET или POST")
	}
}

func (h *handler) createJob(w http.ResponseWriter, r *http.Request) {
	body := make(map[string]any)
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "тело должно быть JSON-объектом: "+err.Error())
		return
	}
	spec, err := h.cfg.Factory(body)
	if err != nil {
		// Отказ гейта (например «весов нет на диске») несёт свой HTTP-код:
		// 400 здесь означал бы «исправьте запрос», а исправлять надо диск.
		var refused *RefuseError
		if errors.As(err, &refused) {
			writeRefusal(w, refused.Refusal)
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	// Гейт допуска — ПОСЛЕ разбора тела (400 на опечатку в модели важнее 503:
	// иначе оператор правит «нехватку VRAM» там, где дело в имени модели) и ДО
	// создания задания (иначе 202 соврёт о приёме работы).
	if h.cfg.Admit != nil {
		if refusal := h.cfg.Admit(); refusal != nil {
			writeRefusal(w, *refusal)
			return
		}
	}
	model, _ := body["model"].(string)
	job, err := h.cfg.Store.Create(spec.Kind, model, body)
	if err != nil {
		if errors.Is(err, genjob.ErrQueueFull) {
			status := h.cfg.QueueFullStatus
			if status == 0 {
				status = http.StatusTooManyRequests
			}
			writeError(w, status, "queue_full", "очередь заполнена, повторите позже")
			return
		}
		writeError(w, http.StatusInternalServerError, "create_failed", err.Error())
		return
	}
	work := spec.Work(&job)
	go h.cfg.Store.Run(context.Background(), job.ID, work)

	w.Header().Set("Location", fmt.Sprintf("%s/jobs/%s", h.cfg.Prefix, job.ID))
	writeJSON(w, http.StatusAccepted, h.presentJob(job))
}

func (h *handler) handleJobByID(w http.ResponseWriter, r *http.Request, id string) {
	id = strings.Trim(id, "/")
	// R807: срезы файлов прогона — /jobs/{id}/log и /jobs/{id}/progress.
	// Разбираются ДО проверки «id без слэшей»: у среза слэш — часть поверхности.
	if len(id) > 4 && (strings.HasSuffix(id, "/log") || strings.HasSuffix(id, "/progress")) {
		if cut, ok := strings.CutSuffix(id, "/log"); ok {
			h.handleJobSlice(w, r, cut, h.cfg.JobLog)
			return
		}
		if cut, ok := strings.CutSuffix(id, "/progress"); ok {
			h.handleJobSlice(w, r, cut, h.cfg.JobProgress)
			return
		}
	}
	if id == "" || strings.Contains(id, "/") {
		writeError(w, http.StatusNotFound, "not_found", "нужен /jobs/{id}")
		return
	}
	switch r.Method {
	case http.MethodGet:
		job, ok := h.cfg.Store.Get(id)
		if !ok {
			writeError(w, http.StatusNotFound, "job_not_found", "задание не найдено")
			return
		}
		writeJSON(w, http.StatusOK, h.presentJob(job))
	case http.MethodDelete:
		if err := h.cfg.Store.Cancel(id); err != nil {
			switch {
			case errors.Is(err, genjob.ErrNotFound):
				writeError(w, http.StatusNotFound, "job_not_found", "задание не найдено")
			case errors.Is(err, genjob.ErrFinished):
				writeError(w, http.StatusConflict, "job_finished", "задание уже завершено")
			default:
				writeError(w, http.StatusInternalServerError, "cancel_failed", err.Error())
			}
			return
		}
		job, _ := h.cfg.Store.Get(id)
		writeJSON(w, http.StatusOK, h.presentJob(job))
	default:
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET или DELETE")
	}
}

// handleArtifact отдаёт файл по имени из карточки задания. Путь берётся ИЗ
// КАРТОЧКИ, а не из URL: иначе клиент смог бы попросить любой файл на диске.
func (h *handler) handleArtifact(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.SplitN(strings.Trim(rest, "/"), "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		writeError(w, http.StatusNotFound, "not_found", "нужен /artifacts/{job}/{name}")
		return
	}
	name := path.Base(parts[1])
	if name != parts[1] {
		writeError(w, http.StatusBadRequest, "bad_artifact_name", "имя артефакта не должно содержать путь")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET")
		return
	}
	job, ok := h.cfg.Store.Get(parts[0])
	if !ok {
		writeError(w, http.StatusNotFound, "job_not_found", "задание не найдено")
		return
	}
	for _, art := range job.Artifacts {
		if art.Name != name {
			continue
		}
		if art.Path == "" {
			break
		}
		if _, err := os.Stat(art.Path); err != nil {
			writeError(w, http.StatusGone, "artifact_missing", "файл артефакта не найден")
			return
		}
		// ServeFile умеет Range и Content-Type по расширению — для WAV/GLB
		// этого достаточно, отдельный стриминг не нужен.
		http.ServeFile(w, r, art.Path)
		return
	}
	writeError(w, http.StatusNotFound, "artifact_not_found", "артефакт не найден в задании")
}

// presentJob — карточка задания в форме сервиса. Один хелпер на все ручки:
// иначе POST вернул бы один формат, а GET через секунду — другой.
func (h *handler) presentJob(job genjob.Job) any {
	if h.cfg.JobView != nil {
		return h.cfg.JobView(job)
	}
	return job
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{"code": code, "message": msg},
	})
}

// writeRefusal отдаёт отказ гейта: код, текст, подсказку и поля. Одна функция
// на оба входа (Admit и Factory), чтобы форма ответа не разошлась между
// «карта занята» и «весов нет».
func writeRefusal(w http.ResponseWriter, refusal Refusal) {
	status := refusal.Status
	if status == 0 {
		status = http.StatusServiceUnavailable
	}
	if refusal.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(refusal.RetryAfter))
	}
	payload := map[string]any{}
	for k, v := range refusal.Fields {
		payload[k] = v
	}
	payload["code"] = refusal.Code
	payload["message"] = refusal.Message
	if refusal.Hint != "" {
		payload["hint"] = refusal.Hint
	}
	writeJSON(w, status, map[string]any{"error": payload})
}
