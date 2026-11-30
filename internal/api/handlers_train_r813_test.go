// handlers_train_r813_test.go — R813 (2026-11-30): WARN «тренажёр недоступен»
// печатается на переход состояния, а не на каждый опрос вкладки «Обучение».
//
// ЖИВОЙ ФАКТ (прод-архив 12:47): ×1120 таких WARN за 4 часа — по одному на
// каждый опрос, при полностью неизменном состоянии (сервиса trainer в сети
// балансера того стенда не было вовсе). Кольцо логов 2000 строк, то есть
// половину архива занимала одна и та же фраза.
package api

import (
	"testing"
	"time"
)

// TestR813_TrainerWarnThrottled — первый WARN пишется, повтор в пределах периода
// подавляется, после периода — снова пишется (состояние не должно исчезнуть).
func TestR813_TrainerWarnThrottled(t *testing.T) {
	resetTrainerWarnR813()
	defer resetTrainerWarnR813()

	now := time.Now()
	if !trainerWarnAllowedR813(now) {
		t.Fatal("первый WARN подавлен: оператор не узнает, что тренажёр недоступен")
	}
	if trainerWarnAllowedR813(now.Add(time.Minute)) {
		t.Fatal("WARN повторён через минуту — это и давало ×1120 в кольце")
	}
	if trainerWarnAllowedR813(now.Add(trainerWarnEveryR813 - time.Second)) {
		t.Fatal("WARN повторён раньше периода")
	}
	if !trainerWarnAllowedR813(now.Add(trainerWarnEveryR813 + time.Second)) {
		t.Fatal("после периода состояние исчезло из журнала совсем")
	}
}
