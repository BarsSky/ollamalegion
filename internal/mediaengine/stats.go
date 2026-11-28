package mediaengine

// stats.go — R-Media (2026-11-27): счётчики прогонов по движкам.
//
// ЗАЧЕМ. Счётчики пула у балансера отвечают «сколько запросов и сколько отказов»,
// но не отвечают «КАКОЙ движок медленный и по какому коду падает». Без этого
// выбор между ACE-Step и синтетикой, калибровка vramMb и разбор «почему сегодня
// всё падает» делаются по логам контейнера.
//
// ЧТО СЧИТАЕТСЯ: прогон (runs), прогоны с ошибкой (failed), суммарное и последнее
// время, код последней ошибки (CodeOf: cuda_oom/timedout/http_502/...). Отмена по
// контексту попадает в отдельный код canceled и НЕ смешивается с отказом движка.
//
// ГДЕ СЧИТАЕТСЯ: ровно в одном месте — Factory.Work, вокруг engine.Generate. Иначе
// пришлось бы оборачивать каждый движок, и «забыли обернуть» выглядело бы как
// «движок не падает».
import (
	"sync"
	"sync/atomic"
	"time"
)

// EngineRunStats — снимок счётчиков одного движка (JSON для /api/media/engines).
type EngineRunStats struct {
	Runs     int64  `json:"runs"`
	Failed   int64  `json:"failed"`
	TotalMs  int64  `json:"totalMs"`
	AvgMs    int64  `json:"avgMs"`
	LastMs   int64  `json:"lastMs,omitempty"`
	LastCode string `json:"lastErrorCode,omitempty"`
	LastAt   string `json:"lastAt,omitempty"`
}

// engineCounters — атомарные счётчики одного движка.
//
// Последний код/время — под мьютексом: два прогона одного движка завершаются
// параллельно, и «последний» обязан быть атомарной парой, а не полу-обновлённым
// состоянием.
type engineCounters struct {
	runs    atomic.Int64
	failed  atomic.Int64
	totalMs atomic.Int64
	lastMs  atomic.Int64

	mu       sync.Mutex
	lastCode string
	lastAt   time.Time
}

// countersFor — счётчики движка (ленивое создание: реестр может быть собран и
// без счётчиков — тесты и старые вызовы не обязаны их инициализировать).
func (r *Registry) countersFor(engineID string) *engineCounters {
	r.statsMu.Lock()
	defer r.statsMu.Unlock()
	if r.stats == nil {
		r.stats = make(map[string]*engineCounters)
	}
	c, ok := r.stats[engineID]
	if !ok {
		c = &engineCounters{}
		r.stats[engineID] = c
	}
	return c
}

// recordRun — учесть один прогон движка. Вызывается из Factory.Work.
func (r *Registry) recordRun(engineID string, took time.Duration, err error) {
	if r == nil || engineID == "" {
		return
	}
	c := r.countersFor(engineID)
	ms := took.Milliseconds()
	c.runs.Add(1)
	c.totalMs.Add(ms)
	c.lastMs.Store(ms)
	if err != nil {
		c.failed.Add(1)
	}
	code := CodeOf(err)
	c.mu.Lock()
	c.lastAt = time.Now()
	if code != "" {
		c.lastCode = code
	}
	c.mu.Unlock()
}

// RunStats — снимок счётчиков движка. Нули для движка без прогонов — это факт
// («ещё не запускали»), а не отсутствие данных, поэтому отдаём структуру всегда.
func (r *Registry) RunStats(engineID string) EngineRunStats {
	if r == nil || engineID == "" {
		return EngineRunStats{}
	}
	r.statsMu.Lock()
	c, ok := r.stats[engineID]
	r.statsMu.Unlock()
	if !ok {
		return EngineRunStats{}
	}
	runs := c.runs.Load()
	total := c.totalMs.Load()
	out := EngineRunStats{
		Runs:    runs,
		Failed:  c.failed.Load(),
		TotalMs: total,
		LastMs:  c.lastMs.Load(),
	}
	if runs > 0 {
		out.AvgMs = total / runs
	}
	c.mu.Lock()
	out.LastCode = c.lastCode
	if !c.lastAt.IsZero() {
		out.LastAt = c.lastAt.UTC().Format(time.RFC3339)
	}
	c.mu.Unlock()
	return out
}
