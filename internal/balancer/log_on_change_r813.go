// log_on_change_r813.go — R813 (2026-11-30): журнал должен отвечать на вопрос,
// а не повторять одно и то же.
//
// ЖИВОЙ ФАКТ (прод-стенд, архив 2026-11-30T12:47, кольцо 2000 строк). Из кольца
// вытеснено ровно то, ради чего архив открывают, — «кто кого отменил», «почему
// встали в очередь». Занято было четырьмя повторяющимися строками:
//
//	llamaCppMetricsPoller: updated llama.cpp metrics   ×1086 … ×2544 (на бэкенд)
//	model load: candidates ordered by VRAM fit         ×2884
//	R493: свободный узел выбран под загрузку модели    ×215
//	R802: тренажёр недоступен (WARN)                   ×1120
//
// Ни одна из них не сообщала события: это было «состояние не изменилось».
// Отдельная причина у строки про порядок кандидатов: страж «порядок изменился?»
// сравнивал отсортированный список с ВХОДНЫМ списком того же вызова, а вход
// приходит из map (порядок случайный) — поэтому «изменение» находилось почти
// всегда, и страж шума сам был источником шума (R813).
//
// ПРАВИЛО. Событие печатается один раз на ПЕРЕХОД состояния. Повтор того же
// состояния — Debug: при LB_LOG_LEVEL=info (значение стенда) в кольцо он не
// попадает, но остаётся доступен при диагностическом подъёме уровня.
package balancer

import (
	"sort"
	"strconv"
	"strings"
	"sync"

	"ollama-loadbalancer/pkg/types"
)

// changeLogMaxKeysR813 — предел памяти помощника. Ключи — модель или бэкенд,
// их число ограничено кластером (десятки), но модель можно назвать как угодно
// много раз через API, поэтому предел нужен.
const changeLogMaxKeysR813 = 512

// changeLogR813 хранит последний отпечаток по ключу.
var changeLogR813 = struct {
	mu   sync.Mutex
	last map[string]string
}{last: make(map[string]string)}

// changedR813 — true, если отпечаток для ключа отличается от прошлого раза
// (и запоминает новый). Первый вызов по ключу всегда true: первое событие
// обязано быть в журнале, иначе «ничего не происходило» будет неотличимо от
// «журнал не работает».
func changedR813(key, fingerprint string) bool {
	if key == "" {
		return true
	}
	changeLogR813.mu.Lock()
	defer changeLogR813.mu.Unlock()
	if prev, ok := changeLogR813.last[key]; ok && prev == fingerprint {
		return false
	}
	if len(changeLogR813.last) >= changeLogMaxKeysR813 {
		// Переполнение — не повод терять актуальное состояние: чистим карту, а
		// следующий вызов каждого ключа снова напечатает Info один раз.
		changeLogR813.last = make(map[string]string)
	}
	changeLogR813.last[key] = fingerprint
	return true
}

// resetChangeLogR813 — только для тестов.
func resetChangeLogR813() {
	changeLogR813.mu.Lock()
	defer changeLogR813.mu.Unlock()
	changeLogR813.last = make(map[string]string)
}

// modelsFingerprintR813 — компактный отпечаток состояния моделей бэкенда: имя,
// состояние, окно, число слотов. Именно эти поля меняются, когда «на бэкенде
// что-то произошло» (загрузилось, начало грузиться, сменило окно, выгрузилось).
//
// Порядок сортируется: кольцо логов не должно зависеть от порядка в JSON
// воркера, иначе отпечаток «меняется» на ровном месте.
func modelsFingerprintR813(models []types.LlamaCppModel) string {
	if len(models) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(models))
	for _, m := range models {
		parts = append(parts, strings.Join([]string{
			m.Name, m.State,
			strconv.Itoa(m.ContextLength),
			strconv.Itoa(m.MaxSlots),
		}, ":"))
	}
	sort.Strings(parts)
	return strings.Join(parts, "|")
}

// orderFingerprintR813 — отпечаток порядка бэкендов.
func orderFingerprintR813(order []string) string {
	if len(order) == 0 {
		return "none"
	}
	return strings.Join(order, ",")
}
