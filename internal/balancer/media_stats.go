package balancer

// media_stats.go — R-Media (2026-11-25): счётчики медиа-запросов.
//
// ЗАЧЕМ ОТДЕЛЬНО. У image-пула своя лента и свои коды; у медиа контракт другой
// (async job), поэтому смешивать их в одном агрегате значило бы показывать
// оператору среднее время по несравнимым вещам. Набор минимальный:
// всего/успех/ошибка/отказ гейта. Он же уходит в /api/v1/media/backends,
// который читает страница «Медиа»; /api/v1/metrics и /api/v1/cluster берут
// снимок отсюда же (media_metrics.go в pkg/types).
import (
	"sync/atomic"
	"time"

	"ollama-loadbalancer/pkg/types"
)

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

// mediaStatsCounters — тот же снимок типизированно: для состояния кластера и
// метрик, где ключ опечаткой не поймать (см. pkg/types/media_metrics.go).
func mediaStatsCounters() *types.MediaRequestCounters {
	return &types.MediaRequestCounters{
		Total:    atomic.LoadInt64(&mediaCounters.total),
		OK:       atomic.LoadInt64(&mediaCounters.ok),
		Failed:   atomic.LoadInt64(&mediaCounters.failed),
		Rejected: atomic.LoadInt64(&mediaCounters.rejected),
	}
}

// mediaGateState — действующая политика гейта для отчёта: без неё «rejected»
// выглядит необъяснимо (оператор не видит, что гейт включён и с каким запасом).
func (p *Proxy) mediaGateState() *types.MediaGateState {
	if p == nil || p.config == nil {
		return nil
	}
	settings := p.config.Balancing.Media
	headroom := settings.VramHeadroomMB
	if headroom <= 0 {
		// То же умолчание, что применяет сам гейт (types.DecideMediaVRAM):
		// показывать 0 значило бы «запаса нет», а он есть.
		headroom = 1024
	}
	return &types.MediaGateState{
		GateDisabled:               settings.GateDisabled,
		HeadroomMB:                 headroom,
		BlockOnUnknownVramEstimate: settings.BlockOnUnknownVRAMEstimate,
		ActiveGpuLocks:             mediaActiveLocks(),
	}
}

// mediaActiveLocks — сколько ключей карт удерживает лок гейта ПРЯМО СЕЙЧАС.
func mediaActiveLocks() int {
	now := time.Now()
	mediaLocks.mu.Lock()
	defer mediaLocks.mu.Unlock()
	n := 0
	for _, exp := range mediaLocks.expires {
		if now.Before(exp) {
			n++
		}
	}
	return n
}

// mediaPoolMetricsFrom — агрегат для состояния кластера.
//
// ВИДИМОСТЬ. nil возвращается только когда в кластере НЕТ ни одного media_gen
// (по счётчику типов ДО фильтрации): иначе Monitor рисовал бы пустую строку в
// чисто текстовом стенде. Если бэкенды есть, узел отдаётся даже с нулевыми
// счётчиками — «воркер поднят, генераций не было» это тоже факт, и он снимает
// вопрос «а счётчики вообще работают?».
//
// ПОЧЕМУ btypeCounts, А НЕ state.Backends. state.Backends уже отфильтрован по
// эффективному типу: на смешанном стенде с доминирующим текстом медиа-бэкенды
// из списка выпадают, и панель исчезла бы вместе с ними, хотя запросы шли.
func mediaPoolMetricsFrom(btypeCounts map[types.BackendType]int) *types.MediaPoolMetrics {
	n := 0
	if btypeCounts != nil {
		n = btypeCounts[types.BackendTypeMedia]
	}
	if n <= 0 {
		return nil
	}
	return &types.MediaPoolMetrics{
		Backends: n,
		Requests: mediaStatsCounters(),
	}
}

// MediaMetricsSummary — блок `media` для GET /api/v1/metrics.
//
// ЗАЧЕМ ЭКСПОРТ. `internal/api` собирает /api/v1/metrics своим ответом
// (handlers_metrics.go) и раньше медиа-счётчиков в нём не было вовсе: внешний
// потребитель метрик и страница «Медиа» видели только /api/v1/media/backends,
// то есть медиа выпадали из общей картины кластера. Nil — медиа-подсистемы в
// этом процессе нет; nil-safe для прокси без конфигурации.
func (p *Proxy) MediaMetricsSummary() map[string]interface{} {
	if p == nil {
		return nil
	}
	out := map[string]interface{}{"requests": mediaStatsCounters()}
	if gate := p.mediaGateState(); gate != nil {
		out["gate"] = gate
	}
	return out
}
