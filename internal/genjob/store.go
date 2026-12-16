// Package genjob — общее хранилище и раннер заданий для генеративных воркеров
// (медиа и тренер). Один механизм на два сервиса: очередь, прогресс, отмена,
// артефакты и срок жизни завершённых заданий.
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ ПАКЕТ. У sdworker очередь и состояния живут внутри
// internal/sdbackend и завязаны на движок. Медиа-воркеру и тренеру нужен тот же
// каркас, но без движка: у тренера прогон идёт часами, у медиа — секундами, а
// HTTP-контракт у них один. Копировать очередь дважды — гарантированное
// расхождение в семантике отмены и в кодах ответов.
package genjob

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

// State — состояние задания. Значения — часть HTTP-контракта: клиенты и WebUI
// различают их по строке, поэтому переименование = смена API.
type State string

const (
	StateQueued    State = "queued"
	StateRunning   State = "running"
	StateCompleted State = "completed"
	StateFailed    State = "failed"
	StateCanceled  State = "canceled"
)

var (
	// ErrNotFound — задания с таким id нет (или оно уже вычищено по TTL).
	ErrNotFound = errors.New("job not found")
	// ErrQueueFull — активных заданий уже столько же, сколько разрешено.
	ErrQueueFull = errors.New("queue is full")
	// ErrFinished — задание уже завершено, отменять нечего.
	ErrFinished = errors.New("job is already finished")
)

// Artifact — результат задания. Path не публикуется в JSON: снаружи артефакт
// забирают по URL, а не по пути на хосте (путь утёк бы в клиентские логи).
type Artifact struct {
	Name   string `json:"name"`
	Format string `json:"format"`
	Size   int64  `json:"size"`
	Path   string `json:"-"`
}

// Job — задание. Копии наружу отдаются через Get/List: конкурентная правка
// полей «живого» задания не должна менять то, что уже отдали в JSON.
type Job struct {
	ID        string         `json:"id"`
	Kind      string         `json:"kind"`
	Model     string         `json:"model"`
	State     State          `json:"state"`
	Stage     string         `json:"stage"`
	Progress  int            `json:"progress"`
	Params    map[string]any `json:"params,omitempty"`
	Artifacts []Artifact     `json:"artifacts,omitempty"`
	Error     string         `json:"error,omitempty"`
	// ErrorCode — машинный код ошибки (например cuda_oom), если работа вернула
	// ошибку, реализующую интерфейс Code() string. Поле необязательное:
	// существующие потребители (media/trainer) его не видят в JSON при пустом
	// значении, поэтому контракт не ломается.
	ErrorCode  string     `json:"errorCode,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

func (j *Job) clone() Job {
	out := *j
	if j.Params != nil {
		out.Params = make(map[string]any, len(j.Params))
		for k, v := range j.Params {
			out.Params[k] = v
		}
	}
	if j.Artifacts != nil {
		out.Artifacts = append([]Artifact(nil), j.Artifacts...)
	}
	return out
}

// Store — очередь заданий. limit считает АКТИВНЫЕ задания (queued + running),
// а не все: завершённые нужны для истории и не должны блокировать приём.
type Store struct {
	mu      sync.RWMutex
	jobs    map[string]*Job
	order   []string
	cancels map[string]context.CancelFunc
	limit   int
	// persistPath — файл истории (R805). Пусто = история только в памяти
	// (прежнее поведение; медиа-воркеру она не нужна — задания живут секундами).
	//
	// ЗАЧЕМ. Живая жалоба R803: после перезапуска тренера вчерашнее задание в
	// WebUI отдавало 404 — история пропадала вместе с процессом, хотя адаптер и
	// run.json лежали на томе. Оператор видел пустую страницу «Обучение» и не мог
	// ни посмотреть, что было, ни забрать артефакт.
	persistPath string
}

// NewStore — хранилище на limit активных заданий (<=0 — 32 по умолчанию).
func NewStore(limit int) *Store {
	if limit <= 0 {
		limit = 32
	}
	return &Store{
		jobs:    make(map[string]*Job),
		cancels: make(map[string]context.CancelFunc),
		limit:   limit,
	}
}

func newID() string {
	var b [6]byte
	// crypto/rand.Read не возвращает ошибку в актуальных версиях Go (паникует
	// только при недоступном источнике), но сигнатуру не меняем: ошибку
	// проигнорировать безопасно — id останется случайным настолько, насколько
	// смог источник.
	_, _ = rand.Read(b[:])
	return "job-" + hex.EncodeToString(b[:])
}

// Create — поставить задание в очередь. Возвращает копию: правка результата не
// должна менять состояние хранилища.
func (s *Store) Create(kind, model string, params map[string]any) (Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	active := 0
	for _, j := range s.jobs {
		if j.State == StateQueued || j.State == StateRunning {
			active++
		}
	}
	if active >= s.limit {
		return Job{}, ErrQueueFull
	}

	j := &Job{
		ID:        newID(),
		Kind:      kind,
		Model:     model,
		State:     StateQueued,
		Stage:     "queued",
		Params:    params,
		CreatedAt: time.Now(),
	}
	s.jobs[j.ID] = j
	s.order = append(s.order, j.ID)
	// R805: история переживает перезапуск воркера.
	s.persistLocked()
	return j.clone(), nil
}

// Get — копия задания по id.
func (s *Store) Get(id string) (Job, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	j, ok := s.jobs[id]
	if !ok {
		return Job{}, false
	}
	return j.clone(), true
}

// List — копии всех заданий, свежие первыми.
func (s *Store) List() []Job {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Job, 0, len(s.order))
	for i := len(s.order) - 1; i >= 0; i-- {
		if j, ok := s.jobs[s.order[i]]; ok {
			out = append(out, j.clone())
		}
	}
	return out
}

// Stats — счётчики истории заданий (R806).
//
// ЗАЧЕМ. Оператор видел прогресс текущего прогона, но не видел, сколько их было
// и чем кончались: «сколько прогонов, сколько отказано» — вопрос, который в
// WebUI оставался без ответа. Считаем по загруженной истории (включая ту, что
// восстановлена с диска), поэтому счётчики переживают перезапуск вместе с ней.
func (s *Store) Stats() map[string]int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := map[string]int{
		"total": len(s.jobs), "queued": 0, "running": 0,
		"completed": 0, "failed": 0, "canceled": 0,
	}
	for _, j := range s.jobs {
		switch j.State {
		case StateQueued:
			out["queued"]++
		case StateRunning:
			out["running"]++
		case StateCompleted:
			out["completed"]++
		case StateFailed:
			out["failed"]++
		case StateCanceled:
			out["canceled"]++
		}
	}
	return out
}

// Active — сколько заданий сейчас в очереди или выполняется.
func (s *Store) Active() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, j := range s.jobs {
		if j.State == StateQueued || j.State == StateRunning {
			n++
		}
	}
	return n
}

// Run — выполнить задание. Вызывается горутиной после Create; блокируется до
// конца работы. Отмена приходит либо через Cancel (job-cancel), либо через
// родительский ctx (остановка сервиса).
func (s *Store) Run(ctx context.Context, id string, work func(context.Context, *Progress) ([]Artifact, error)) {
	s.mu.Lock()
	j, ok := s.jobs[id]
	if !ok || j.State != StateQueued {
		// Пока задание ждало горутину, его успели отменить — это не ошибка.
		s.mu.Unlock()
		return
	}
	jobCtx, cancel := context.WithCancel(ctx)
	s.cancels[id] = cancel
	started := time.Now()
	j.State = StateRunning
	j.Stage = "running"
	j.StartedAt = &started
	s.persistLocked()
	s.mu.Unlock()

	defer func() {
		cancel()
		s.mu.Lock()
		delete(s.cancels, id)
		s.mu.Unlock()
	}()

	arts, err := work(jobCtx, &Progress{store: s, id: id})

	s.mu.Lock()
	defer s.mu.Unlock()
	finished := time.Now()
	cur, ok := s.jobs[id]
	if !ok {
		return
	}
	cur.FinishedAt = &finished
	switch {
	case errors.Is(err, context.Canceled) || jobCtx.Err() != nil:
		cur.State = StateCanceled
		cur.Stage = "canceled"
	case err != nil:
		cur.State = StateFailed
		cur.Stage = "failed"
		cur.Error = err.Error()
		// Ошибки движков/валидаторов могут нести машинный код (Code() string):
		// карточка задания unimate отдаёт его в error.code. Для остальных
		// сервисов поле остаётся пустым (omitempty).
		var coded interface{ Code() string }
		if errors.As(err, &coded) && coded.Code() != "" {
			cur.ErrorCode = coded.Code()
		}
	default:
		cur.State = StateCompleted
		cur.Stage = "completed"
		cur.Progress = 100
		cur.Artifacts = arts
	}
	s.persistLocked()
}

// Cancel — отменить задание. В очереди отмена мгновенная, в работе — просьба:
// задание перейдёт в canceled, когда work вернётся (мгновенно прервать чужой
// расчёт нельзя, это ограничение движка, а не очереди).
func (s *Store) Cancel(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return ErrNotFound
	}
	switch j.State {
	case StateQueued:
		finished := time.Now()
		j.State = StateCanceled
		j.Stage = "canceled"
		j.FinishedAt = &finished
		s.persistLocked()
		return nil
	case StateRunning:
		if cancel := s.cancels[id]; cancel != nil {
			j.Stage = "canceling"
			cancel()
			return nil
		}
		return ErrFinished
	default:
		return ErrFinished
	}
}

// Purge — удалить завершённые задания, закончившиеся раньше before. Возвращает
// число удалённых: кольцо истории не должно расти бесконечно (у тренера прогон
// живёт часами и оставляет после себя запись навсегда, если не чистить).
func (s *Store) Purge(before time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := 0
	kept := s.order[:0]
	for _, id := range s.order {
		j, ok := s.jobs[id]
		if !ok {
			continue
		}
		finished := j.State == StateCompleted || j.State == StateFailed || j.State == StateCanceled
		stamp := j.CreatedAt
		if j.FinishedAt != nil {
			stamp = *j.FinishedAt
		}
		if finished && stamp.Before(before) {
			delete(s.jobs, id)
			removed++
			continue
		}
		kept = append(kept, id)
	}
	s.order = kept
	if removed > 0 {
		s.persistLocked()
	}
	return removed
}

// Progress — единственный способ задания сообщить о ходе. Методы безопасны для
// конкурентного вызова: движок может звать их из своей горутины.
type Progress struct {
	store *Store
	id    string
}

// ID — id задания (нужен, чтобы назвать файл артефакта).
func (p *Progress) ID() string { return p.id }

// Set — процент (0..100) и человекочитаемая стадия.
func (p *Progress) Set(percent int, stage string) {
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	p.store.mu.Lock()
	defer p.store.mu.Unlock()
	j, ok := p.store.jobs[p.id]
	if !ok || j.State != StateRunning {
		return
	}
	j.Progress = percent
	if stage != "" {
		j.Stage = stage
	}
}
