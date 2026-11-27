package balancer

// media_stats.go — R-Media (2026-11-25): счётчики медиа-запросов.
//
// ЗАЧЕМ ОТДЕЛЬНО. У image-пула своя лента и свои коды; у медиа контракт другой
// (async job), поэтому смешивать их в одном агрегате значило бы показывать
// оператору среднее время по несравнимым вещам. Набор минимальный:
// всего/успех/ошибка/отказ гейта. Он же уходит в /api/v1/media/backends,
// который читает страница «Медиа».
import "sync/atomic"

var mediaCounters struct {
	total    int64
	ok       int64
	failed   int64
	rejected int64
}

// mediaCountTotal — запрос генерации дошёл до воркера (исход считается ниже).
func mediaCountTotal() { atomic.AddInt64(&mediaCounters.total, 1) }

// mediaCountOK — воркер ответил успешно.
func mediaCountOK() { atomic.AddInt64(&mediaCounters.ok, 1) }

// mediaCountFailed — транспортная ошибка при обращении к воркеру.
func mediaCountFailed() { atomic.AddInt64(&mediaCounters.failed, 1) }

// mediaCountRejected — отказ гейта (VRAM/лок/нет бэкенда), воркер не вызывался.
func mediaCountRejected() { atomic.AddInt64(&mediaCounters.rejected, 1) }

// MediaStatsSnapshot — снимок счётчиков (атомарное чтение, без блокировок).
func MediaStatsSnapshot() map[string]int64 {
	return map[string]int64{
		"total":    atomic.LoadInt64(&mediaCounters.total),
		"ok":       atomic.LoadInt64(&mediaCounters.ok),
		"failed":   atomic.LoadInt64(&mediaCounters.failed),
		"rejected": atomic.LoadInt64(&mediaCounters.rejected),
	}
}
