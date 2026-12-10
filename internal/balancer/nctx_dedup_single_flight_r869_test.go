package balancer

// nctx_dedup_single_flight_r869_test.go — R869: заявка на перезагрузку окна ОДНА
// на (узел, модель), независимо от запрошенной цели.
//
// ЖИВОЙ ДЕФЕКТ. Ключ реестра включал targetNCtx, поэтому два решения с разными
// целями (два клиента с разными окнами — обычная картина при нескольких агентах)
// создавали две записи и запускали ДВЕ загрузки одной модели. cppworker отменяет
// предыдущую загрузку («model load aborted by user»), и не обслуживается ни один
// клиент. Наблюдатели (IsReloadPending/WaitReloadDone) и раньше матчили любую
// цель — расхождение было только в старте.

import (
	"sync/atomic"
	"testing"
	"time"
)

// TestR869_Dedup_SecondTargetReusesPending — второй старт с ДРУГОЙ целью не
// запускает новую перезагрузку, а возвращает существующую заявку.
func TestR869_Dedup_SecondTargetReusesPending(t *testing.T) {
	r := newReloadDedupRegistry()
	var started int32
	release := make(chan struct{})
	entered := make(chan struct{})

	first, ok := r.StartReloadIfNotPending("b1", "m", 32768, func(_ *reloadEntry) {
		atomic.AddInt32(&started, 1)
		close(entered)
		<-release // держим заявку открытой, пока тест не отпустит
	})
	if !ok {
		t.Fatal("первый старт обязан создать заявку")
	}
	// Загрузка стартует в горутине — дождаться, что она реально вошла.
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("загрузка не стартовала за 2 с")
	}
	if !r.IsReloadPending("b1", "m") {
		t.Fatal("после первого старта заявка обязана быть видимой (IsReloadPending)")
	}

	second, ok := r.StartReloadIfNotPending("b1", "m", 65536, func(_ *reloadEntry) {
		atomic.AddInt32(&started, 1)
	})
	if ok {
		t.Fatal("второй старт с другой целью НЕ имеет права запускать вторую загрузку: cppworker отменит предыдущую")
	}
	if second != first {
		t.Fatal("второй старт обязан вернуть существующую заявку (её и ждут клиенты)")
	}
	if got := atomic.LoadInt32(&started); got != 1 {
		t.Fatalf("загрузок запущено %d, want 1", got)
	}

	close(release)
	if err := r.WaitReloadDone("b1", "m", 2*time.Second); err != nil {
		t.Fatalf("ожидание заявки: %v", err)
	}
	if r.IsReloadPending("b1", "m") {
		t.Fatal("после завершения заявка обязана исчезнуть")
	}

	// После завершения новая цель снова может стартовать.
	if _, ok := r.StartReloadIfNotPending("b1", "m", 65536, func(_ *reloadEntry) {}); !ok {
		t.Fatal("после завершения новая перезагрузка обязана стартовать")
	}
}

// TestR869_Dedup_DifferentModelsIndependent — разные модели на одном узле не
// блокируют друг друга.
func TestR869_Dedup_DifferentModelsIndependent(t *testing.T) {
	r := newReloadDedupRegistry()
	release := make(chan struct{})
	if _, ok := r.StartReloadIfNotPending("b1", "m1", 32768, func(_ *reloadEntry) { <-release }); !ok {
		t.Fatal("m1: первый старт обязан создать заявку")
	}
	if _, ok := r.StartReloadIfNotPending("b1", "m2", 32768, func(_ *reloadEntry) {}); !ok {
		t.Fatal("m2: заявка на другую модель не должна переиспользовать m1")
	}
	close(release)
}
