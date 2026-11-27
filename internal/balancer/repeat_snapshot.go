// repeat_snapshot.go — R792 (2026-11-27): повторы ходов в диагностике.
//
// ЗАЧЕМ. Жалоба владельца «модель отвечает пачками и зацикливается» на самом деле
// состояла из двух разных вещей: (1) ложный 409 на ходе с результатом инструмента
// (R785) и (2) клиент, который повторял ТОТ ЖЕ ход, пока не истекал его таймаут.
// Факт повтора R758 уже видит и пишет в лог строку «клиент ПОВТОРЯЕТ тот же
// запрос» с repeated=N, но это оставалось ТОЛЬКО в логе: в архиве диагностики
// счётчиков не было, и по сводке нельзя было отличить «модель зациклилась» от
// «клиент повторил ход 36 раз».
//
// ЧТО ДЕЛАЕМ. Отдаём срез трекера R758 в /api/v1/diag/summary секцией `repeats`:
// сколько ходов повторялось, сколько лишних генераций это дало и самые частые
// повторы (модель, путь, счётчик, окно времени, последний статус). Текста
// запроса здесь нет (R761) — только числа, модель и путь.
package balancer

import (
	"sort"
	"strconv"
	"time"
)

// repeatSnapshotMaxR792 — сколько самых частых повторов отдавать (остальные —
// только в счётчиках: диагностика нужна для ответа «что происходит», а не для
// переписывания журнала в JSON).
const repeatSnapshotMaxR792 = 10

// RepeatEntryR792 — один повторяющийся ход в срезе диагностики.
//
// Без sessionID: сессионный ключ — уже хеш, но и он не нужен оператору, чтобы
// понять «тот же ход повторялся N раз»; лишние идентификаторы в архив не кладём.
type RepeatEntryR792 struct {
	Count      int       `json:"count"`
	Model      string    `json:"model,omitempty"`
	BackendID  string    `json:"backend_id,omitempty"`
	Path       string    `json:"path,omitempty"`
	LastStatus int       `json:"last_status,omitempty"`
	FirstAt    time.Time `json:"first_at"`
	LastAt     time.Time `json:"last_at"`
	ElapsedSec int       `json:"elapsed_sec"`
}

// RepeatFieldsR792 — секция `repeats` для сводки диагностики и архива.
//
// Читает тот же трекер, что и лог R758, поэтому числа совпадают с логом: если в
// логе «repeated=36», здесь у этого хода count=36 и extra_requests=35.
func (p *Proxy) RepeatFieldsR792() map[string]interface{} {
	now := time.Now()
	tracked, repeated, extra := 0, 0, 0
	top := make([]RepeatEntryR792, 0, repeatSnapshotMaxR792)

	if p != nil {
		if v, ok := repeatTrackersR758.Load(p); ok {
			tr, _ := v.(*repeatTrackerR758)
			if tr != nil {
				tr.mu.Lock()
				for _, e := range tr.m {
					if e == nil {
						continue
					}
					if now.Sub(e.first) > repeatWindowR758 {
						// Протухшая запись: окно повторов уже истекло, в счётчики
						// не берём (иначе «зацикливание» жило бы в сводке вечно).
						continue
					}
					tracked++
					if e.count <= 1 {
						continue
					}
					repeated++
					extra += e.count - 1
					top = append(top, RepeatEntryR792{
						Count:      e.count,
						Model:      e.model,
						BackendID:  e.backendID,
						Path:       e.path,
						LastStatus: e.lastStatus,
						FirstAt:    e.first,
						LastAt:     e.last,
						ElapsedSec: int(e.last.Sub(e.first).Seconds()),
					})
				}
				tr.mu.Unlock()
			}
		}
	}

	// Порядок детерминированный: сначала самые частые, затем самые свежие.
	sort.Slice(top, func(i, j int) bool {
		if top[i].Count != top[j].Count {
			return top[i].Count > top[j].Count
		}
		return top[i].LastAt.After(top[j].LastAt)
	})
	if len(top) > repeatSnapshotMaxR792 {
		top = top[:repeatSnapshotMaxR792]
	}

	window := int(repeatWindowR758.Seconds())
	note := "повтор = тот же ход (сессия+модель+путь+тело) в окне наблюдения. " +
		"extra_requests — сколько ЛИШНИХ генераций сделал балансер из-за повторов; " +
		"это и есть «зацикливание» снаружи, когда клиент не дождался ответа и повторил ход"
	if repeated == 0 {
		note = "повторов за окно " + strconv.Itoa(window) +
			" с не зафиксировано: «похожие ответы» в этом случае — разные ходы, а не повтор одного тела"
	}
	return map[string]interface{}{
		"turns_tracked":  tracked,
		"repeated_turns": repeated,
		"extra_requests": extra,
		"window_sec":     window,
		"top":            top,
		"note":           note,
	}
}
