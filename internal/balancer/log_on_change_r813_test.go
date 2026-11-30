// log_on_change_r813_test.go — R813 (2026-11-30): журнал отвечает на вопрос, а
// не повторяет «ничего не изменилось».
//
// ЖИВОЙ ДЕФЕКТ (прод-архив 12:47, кольцо 2000 строк): четыре повторяющиеся
// строки занимали почти весь архив, причём страж «порядок изменился?» сравнивал
// отсортированный список с ВХОДНЫМ списком того же вызова, а вход приходил из map
// (порядок случайный) — то есть проверка «логировать только изменения» сама
// печатала на каждый запрос (×2884).
package balancer

import (
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// TestR813_EventLoggedOnTransitionOnly — первое событие печатается, повтор того
// же состояния — нет, смена состояния — снова да.
func TestR813_EventLoggedOnTransitionOnly(t *testing.T) {
	resetChangeLogR813()
	defer resetChangeLogR813()

	if !changedR813("vram_order:m", "a,b,c") {
		t.Fatal("первое событие не напечатано: «ничего не происходило» стало бы неотличимо от «журнал не работает»")
	}
	if changedR813("vram_order:m", "a,b,c") {
		t.Fatal("повтор того же порядка напечатан повторно — это и был шум ×2884")
	}
	if !changedR813("vram_order:m", "b,a,c") {
		t.Fatal("ПЕРЕХОД порядка не напечатан: изменение обязано попасть в журнал")
	}
	if changedR813("vram_order:m", "b,a,c") {
		t.Fatal("повтор после перехода напечатан повторно")
	}
}

// TestR813_KeysIndependent — состояния разных моделей не мешают друг другу.
func TestR813_KeysIndependent(t *testing.T) {
	resetChangeLogR813()
	defer resetChangeLogR813()

	if !changedR813("vram_order:model-a", "x,y") {
		t.Fatal("первое событие model-a не напечатано")
	}
	if !changedR813("vram_order:model-b", "x,y") {
		t.Fatal("событие другой модели подавлено: ключ обязан включать модель")
	}
}

// TestR813_ModelsFingerprintIgnoresOrder — порядок моделей в JSON воркера не
// должен выглядеть как изменение состояния.
func TestR813_ModelsFingerprintIgnoresOrder(t *testing.T) {
	a := types.LlamaCppModel{Name: "m1", State: "loaded", ContextLength: 8192, MaxSlots: 1}
	b := types.LlamaCppModel{Name: "m2", State: "loading", ContextLength: 4096, MaxSlots: 2}

	if got, want := modelsFingerprintR813([]types.LlamaCppModel{a, b}), modelsFingerprintR813([]types.LlamaCppModel{b, a}); got != want {
		t.Fatalf("отпечаток зависит от порядка: %q != %q", got, want)
	}
	if modelsFingerprintR813(nil) != "none" {
		t.Fatal("пустой список моделей обязан иметь свой отпечаток: «моделей нет» — это состояние")
	}
	// Смена ОКНА — это событие (решение о росте окна пересчитывают по нему).
	wider := a
	wider.ContextLength = 65536
	if modelsFingerprintR813([]types.LlamaCppModel{a}) == modelsFingerprintR813([]types.LlamaCppModel{wider}) {
		t.Fatal("смена окна модели не отражена в отпечатке")
	}
	// Смена состояния загрузки — тоже событие.
	loading := a
	loading.State = "loading"
	if modelsFingerprintR813([]types.LlamaCppModel{a}) == modelsFingerprintR813([]types.LlamaCppModel{loading}) {
		t.Fatal("смена состояния модели не отражена в отпечатке")
	}
}

// TestR813_PollerStateTransitionIsVisible — переход через тот же отпечаток, что
// использует поллер: загрузка модели обязана напечататься, тишина — нет.
func TestR813_PollerStateTransitionIsVisible(t *testing.T) {
	resetChangeLogR813()
	defer resetChangeLogR813()

	idle := []types.LlamaCppModel{}
	loaded := []types.LlamaCppModel{{Name: "m", State: "loaded", ContextLength: 32768, MaxSlots: 1}}

	if !changedR813("metrics:bk", modelsFingerprintR813(idle)) {
		t.Fatal("исходное состояние не напечатано")
	}
	if changedR813("metrics:bk", modelsFingerprintR813(idle)) {
		t.Fatal("тик поллера без изменений попал в журнал")
	}
	if !changedR813("metrics:bk", modelsFingerprintR813(loaded)) {
		t.Fatal("загрузка модели НЕ попала в журнал — оператор не увидит главное событие")
	}
}

// TestR813_ThrottledSoftLogStillShowsState — правило R488 продолжает работать:
// состояние видно раз в минуту, а не на каждый запрос.
func TestR813_ThrottledSoftLogStillShowsState(t *testing.T) {
	resetSoftLogThrottleR488()
	defer resetSoftLogThrottleR488()

	now := time.Now()
	if !softLogAllowedR488("bk", "session_copy_busy", now, softLogEveryR488) {
		t.Fatal("первое наблюдение подавлено")
	}
	if softLogAllowedR488("bk", "session_copy_busy", now.Add(30*time.Second), softLogEveryR488) {
		t.Fatal("наблюдение в пределах минуты напечатано повторно")
	}
	if !softLogAllowedR488("bk", "session_copy_busy", now.Add(2*time.Minute), softLogEveryR488) {
		t.Fatal("устойчивое состояние исчезло из журнала совсем — оператор не увидит, что заявка ждёт слот")
	}
}
