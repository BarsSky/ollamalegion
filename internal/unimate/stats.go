package unimate

// stats.go — счётчики прогонов по движкам (runs/failed/avgMs/lastErrorCode).
// Повторяет mediaengine/stats.go: единственное место учёта — Factory.Work,
// иначе «забыли обернуть» выглядело бы как «движок не падает».

import (
	"sync"
	"sync/atomic"
	"time"
)

// EngineRunStats — снимок счётчиков одного движка (JSON для /engines).
type EngineRunStats struct {
	Runs     int64  `json:"runs"`
	Failed   int64  `json:"failed"`
	TotalMs  int64  `json:"totalMs"`
	AvgMs    int64  `json:"avgMs"`
	LastMs   int64  `json:"lastMs,omitempty"`
	LastCode string `json:"lastErrorCode,omitempty"`
	LastAt   string `json:"lastAt,omitempty"`
}

type engineCounters struct {
	runs    atomic.Int64
	failed  atomic.Int64
	totalMs atomic.Int64
	lastMs  atomic.Int64

	mu       sync.Mutex
	lastCode string
	lastAt   time.Time
}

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

// RunStats — снимок счётчиков движка. Нули — факт «ещё не запускали».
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

// StatsTotal — суммарные счётчики по всем движкам (для логов/диагностики).
func (r *Registry) StatsTotal() EngineRunStats {
	var out EngineRunStats
	for _, e := range r.engines {
		s := r.RunStats(e.ID())
		out.Runs += s.Runs
		out.Failed += s.Failed
		out.TotalMs += s.TotalMs
	}
	if out.Runs > 0 {
		out.AvgMs = out.TotalMs / out.Runs
	}
	return out
}
