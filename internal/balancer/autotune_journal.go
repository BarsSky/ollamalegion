// autotune_journal.go — R762: журнал решений AutoTune в диагностике.
//
// ЗАЧЕМ. Владелец проекта: «Авто тюн как и говорил применять в простое, но к нему
// пока много вопросов по его корректности … надо повести статистику … Журнал
// рекомендации в диагностике, чтобы сразу все было удобно анализировать вместе».
//
// ПРОБЛЕМА, которую это закрывает. AutoTune принимал решения (n_ctx, тип KV-кэша,
// число слоёв), писал строку в лог — и всё. Лог ротируется, контейнер
// перезапускается, а вопрос «почему вчера окно поднималось, а сегодня
// опускается» требует ЧИСЕЛ, которых уже нет. До этой правки нельзя было
// посчитать ни одного показателя качества рекомендаций: сколько планов построено,
// сколько отклонено предохранителями, сколько раз направление менялось
// (пинг-понг окна), насколько план расходится с фактической загрузкой.
//
// ЧТО ЗДЕСЬ. Кольцо последних решений (по умолчанию 128) + агрегаты. Каждая
// запись — машинные числа, а не текст: модель, режим, вид события (plan/skip/
// apply), код причины, текущие и предложенные значения, гипотеза о результате.
// ТЕКСТА КЛИЕНТА ЗДЕСЬ НЕТ И БЫТЬ НЕ МОЖЕТ: журнал попадает в /api/v1/diag/summary
// и в ZIP диагностики (R761), поэтому в нём только имена моделей и числа.
//
// ЧЕГО ЗДЕСЬ НЕТ (осознанно): самого применения. Журнал только фиксирует, что
// произошло; политика (рекомендовать или применять) остаётся в autotune_apply_mode.
package balancer

import (
	"sync"
	"time"
)

// AutoTuneJournalLimitR762 — сколько записей хранится в памяти.
//
// 128 выбрано так, чтобы журнал занимал единицы килобайт и при этом покрывал
// «последний час жизни стенда»: решения AutoTune редкие (не чаще одного на ход), а
// диагноз нужен по свежему окну, а не по трём суткам.
const AutoTuneJournalLimitR762 = 128

// Виды событий журнала. Строки короткие и машинные: по ним считаются агрегаты.
const (
	AutoTuneEventPlanR762        = "plan"         // план построен (рекомендация)
	AutoTuneEventSkipR762        = "skip"         // рекомендация подавлена правилом
	AutoTuneEventApplyR762       = "apply"        // план применён (только при LB_AUTOTUNE_APPLY=auto)
	AutoTuneEventApplyFailedR762 = "apply_failed" // применение не удалось
	AutoTuneEventNeutralR762     = "neutral"      // анализ сделан, менять нечего
)

// Коды причин (машинные). Именно они, а не текст сообщения, дают статистику.
const (
	AutoTuneReasonCtxOverAllocR762 = "ctx_over_allocation"
	AutoTuneReasonKVMismatchR762   = "kv_cache_mismatch"
	AutoTuneReasonLayersR762       = "gpu_layers_mismatch"
	AutoTuneReasonCtxUnknownR762   = "ctx_unknown_r416c"
	AutoTuneReasonCtxDowngradeR762 = "ctx_downgrade_suppressed_r69"
	AutoTuneReasonLayersAutoR762   = "layers_auto_not_a_goal_r229"
	AutoTuneReasonLayersFullR762   = "layers_already_full_r416b"
	AutoTuneReasonKvGuardR762      = "kv_guard_rejected"
	AutoTuneReasonNoDataR762       = "no_model_data"
	AutoTuneReasonApplyModeR762    = "apply_mode_recommend_only"
	AutoTuneReasonNoChangeR762     = "no_change_needed"
)

// AutoTuneJournalEntryR762 — одно решение AutoTune.
//
// Порядок полей — по требованию govet fieldalignment: указатели и строки вперёд.
type AutoTuneJournalEntryR762 struct {
	At        time.Time `json:"at"`
	Model     string    `json:"model"`
	BackendID string    `json:"backend_id,omitempty"`
	Event     string    `json:"event"`
	Reason    string    `json:"reason,omitempty"`
	// Mode — действующая политика на момент решения (LB_AUTOTUNE_APPLY).
	Mode string `json:"mode,omitempty"`
	// Detail — короткая машинная подробность (например, какой предохранитель
	// сработал). Текста клиента здесь нет по построению.
	Detail string `json:"detail,omitempty"`

	// Единицы слоёв: n_layers у cppworker — это llama.cpp n_layer (ВИЗИТЫ), а не
	// блоки с весами; kv_slots публикуется отдельно (R760). Без этих двух чисел
	// «gpu_layers=24 при n_layers=48» невозможно отличить от «24 из 49 визитов».
	NLayers int `json:"n_layers,omitempty"`
	KVSlots int `json:"kv_slots,omitempty"`

	CurrentNCtx       int `json:"current_n_ctx,omitempty"`
	ProposedNCtx      int `json:"proposed_n_ctx,omitempty"`
	CurrentGPULayers  int `json:"current_gpu_layers,omitempty"`
	ProposedGPULayers int `json:"proposed_gpu_layers,omitempty"`

	CurrentKVType  string `json:"current_kv_type,omitempty"`
	ProposedKVType string `json:"proposed_kv_type,omitempty"`
}

// Direction — направление изменения плана по окну: up/down/same/empty.
//
// Нужно для главного показателя качества: сколько раз направление менялось
// (пинг-понг). Живой случай R69/R425 — окно 65536 → 38385 → 65536 → …, и каждый
// такой ход стоил клиенту 503 на время reload.
func (e AutoTuneJournalEntryR762) Direction() string {
	switch {
	case e.CurrentNCtx <= 0 || e.ProposedNCtx <= 0:
		return "empty"
	case e.ProposedNCtx > e.CurrentNCtx:
		return "up"
	case e.ProposedNCtx < e.CurrentNCtx:
		return "down"
	default:
		return "same"
	}
}

var (
	autoTuneJournalMuR762 sync.Mutex
	autoTuneJournalR762   []AutoTuneJournalEntryR762
)

// RecordAutoTuneJournalR762 — добавить запись в кольцо.
//
// nil-safe и без блокировок на вызывающем: журнал — диагностика, он не имеет права
// влиять на решение. Переполнение вытесняет самую старую запись (а не отказывает в
// записи: «журнал полон» — не причина терять свежее решение).
func RecordAutoTuneJournalR762(e AutoTuneJournalEntryR762) {
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	autoTuneJournalMuR762.Lock()
	autoTuneJournalR762 = append(autoTuneJournalR762, e)
	if len(autoTuneJournalR762) > AutoTuneJournalLimitR762 {
		autoTuneJournalR762 = autoTuneJournalR762[len(autoTuneJournalR762)-AutoTuneJournalLimitR762:]
	}
	autoTuneJournalMuR762.Unlock()
}

// RecentAutoTuneJournalR762 — последние записи, свежие первыми.
func RecentAutoTuneJournalR762(limit int) []AutoTuneJournalEntryR762 {
	autoTuneJournalMuR762.Lock()
	defer autoTuneJournalMuR762.Unlock()
	if limit <= 0 || limit > len(autoTuneJournalR762) {
		limit = len(autoTuneJournalR762)
	}
	out := make([]AutoTuneJournalEntryR762, 0, limit)
	for i := len(autoTuneJournalR762) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, autoTuneJournalR762[i])
	}
	return out
}

// ResetAutoTuneJournalR762 — очистить кольцо (нужно тестам и ручной диагностике).
func ResetAutoTuneJournalR762() {
	autoTuneJournalMuR762.Lock()
	autoTuneJournalR762 = nil
	autoTuneJournalMuR762.Unlock()
}

// AutoTuneJournalStatsR762 — агрегаты по журналу: то, ради чего он и нужен.
//
// Считается по МАШИННЫМ кодам, а не по тексту сообщений: иначе изменение
// формулировки ломало бы статистику незаметно.
type AutoTuneJournalStatsR762 struct {
	Total    int            `json:"total"`
	ByEvent  map[string]int `json:"by_event"`
	ByReason map[string]int `json:"by_reason"`
	ByModel  map[string]int `json:"by_model"`
	// DirectionFlips — сколько раз направление изменения окна менялось между
	// соседними решениями по одной модели. Это и есть метрика «пинг-понга».
	DirectionFlips map[string]int `json:"direction_flips"`
	// EventsApplied — сколько планов реально применено (по журналу).
	EventsApplied int `json:"events_applied"`
	// LastSeenAt — когда было последнее решение (пусто — журнал пуст).
	LastSeenAt string `json:"last_seen_at,omitempty"`
}

// AutoTuneJournalStats — снимок агрегатов.
func AutoTuneJournalStats() AutoTuneJournalStatsR762 {
	autoTuneJournalMuR762.Lock()
	entries := make([]AutoTuneJournalEntryR762, len(autoTuneJournalR762))
	copy(entries, autoTuneJournalR762)
	autoTuneJournalMuR762.Unlock()

	stats := AutoTuneJournalStatsR762{
		Total:          len(entries),
		ByEvent:        map[string]int{},
		ByReason:       map[string]int{},
		ByModel:        map[string]int{},
		DirectionFlips: map[string]int{},
	}
	lastDir := map[string]string{}
	for _, e := range entries {
		stats.ByEvent[e.Event]++
		stats.ByModel[e.Model]++
		if e.Reason != "" {
			stats.ByReason[e.Reason]++
		}
		if e.Event == AutoTuneEventApplyR762 {
			stats.EventsApplied++
		}
		dir := e.Direction()
		if dir != "same" && dir != "empty" {
			if prev, ok := lastDir[e.Model]; ok && prev != dir {
				stats.DirectionFlips[e.Model]++
			}
			lastDir[e.Model] = dir
		}
	}
	if n := len(entries); n > 0 {
		stats.LastSeenAt = entries[n-1].At.UTC().Format(time.RFC3339)
	}
	return stats
}

// AutoTuneJournalFieldsR762 — готовый блок для /api/v1/diag/summary и архива.
//
// Одна функция на два потребителя (их же читает WebUI): сводка и журнал не могут
// разойтись, потому что собираются вместе.
func AutoTuneJournalFieldsR762(limit int) map[string]interface{} {
	return map[string]interface{}{
		"mode":    autoTuneApplyModeR444(),
		"stats":   AutoTuneJournalStats(),
		"entries": RecentAutoTuneJournalR762(limit),
		"limit":   AutoTuneJournalLimitR762,
		"note": "журнал решений AutoTune (R762): plan — план построен, skip — правило подавило " +
			"рекомендацию (reason), apply — план применён. Текста клиента здесь нет; " +
			"единицы слоёв: n_layers — llama.cpp n_layer (визиты), kv_slots — слоты кэша",
	}
}
