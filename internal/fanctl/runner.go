// runner.go — R774 (2026-11-26): запуск обхода обдува по расписанию.
//
// ЧТО ЭТО. Тонкая обвязка между чистым решением (`Loop.Step`) и внешним миром:
// «взять температуру из источника → посчитать → применить → записать причину».
// Всё, что можно проверить без железа, уже проверено в `fanctl` (обнаружение,
// кривая, гистерезис, fail-safe); здесь остаётся только расписание, поэтому
// компонент намеренно маленький.
//
// ПОЧЕМУ ОТДЕЛЬНО ОТ LOOP. Loop ничего не знает о времени (Step принимает `now`
// изнутри контроллера только для гистерезиса) и потому тестируется мгновенно.
// LoopRunner знает о тикере — его тест проверяет именно расписание и остановку по
// контексту, а не арифметику кривой.
package fanctl

import (
	"context"
	"sync"
	"time"
)

// LoopRunner — автоматический обход обдува.
type LoopRunner struct {
	// mu сериализует Tick. Run тикает в фоне, а Tick документирован как вход
	// «для тестов и статуса» — то есть может быть позван ПАРАЛЛЕЛЬНО с Run.
	// R774-петля жила с гонкой: два Step на одном Loop одновременно писали и
	// читали l.ctl (loop.go:76), и `go test -race ./internal/balancer/` падал
	// на тесте, который честно дёргает опрос статуса при работающей петле.
	// Гонка была не только тестовой: любой вызов Tick из обработчика статуса
	// при включённой автоматике (LB_THERMAL_AUTO=1) давал те же два Step.
	mu          sync.Mutex
	loop        *Loop
	thermometer Thermometer
	apply       DutyApplier
	restore     Restorer
	// currentDuty — фактические обороты канала (-1 = неизвестно); источник
	// подставляет слой исполнения (sysfs/BMC читают его сам).
	currentDuty func() int
	// onDecision — журнал решений (duty, причина, ошибка). nil = без журнала.
	onDecision func(duty int, reason string, err error)
}

// NewLoopRunner — собрать обход. profile берётся из хранилища при старте.</* параметры могут быть nil, тогда шаг ничего не применяет */
func NewLoopRunner(profile Profile, cfg LoopConfig, thermo Thermometer, apply DutyApplier, restore Restorer, current DutyApplier) *LoopRunner {
	_ = current
	return &LoopRunner{loop: NewLoop(profile, cfg), thermometer: thermo, apply: apply, restore: restore}
}

// WithJournal — подключить журнал решений (nil безопасен).
func (r *LoopRunner) WithJournal(fn func(duty int, reason string, err error)) *LoopRunner {
	if r != nil {
		r.onDecision = fn
	}
	return r
}

// Tick — один шаг обхода (без сна). Возвращает решение для тестов и статуса.
//
// Безопасен для параллельного вызова: Run и внешний опрос статуса сериализуются
// мьютексом (см. комментарий у mu).
func (r *LoopRunner) Tick() (int, string, error) {
	if r == nil || r.loop == nil {
		return -1, "no_runner", nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	tempC, ok := 0, false
	if r.thermometer != nil {
		tempC, ok = r.thermometer()
	}
	current := -1
	if r.currentDuty != nil {
		current = r.currentDuty()
	}
	duty, reason, err := r.loop.Step(tempC, ok, current, r.apply, r.restore)
	if r.onDecision != nil {
		r.onDecision(duty, reason, err)
	}
	return duty, reason, err
}

// Run — обход по расписанию до отмены контекста.
func (r *LoopRunner) Run(ctx context.Context) {
	if r == nil {
		return
	}
	interval := r.loop.Interval()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	// Первый шаг — сразу: ждать первый тик на старте сервиса незачем, если
	// карта уже горячая.
	_, _, _ = r.Tick()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _, _ = r.Tick()
		}
	}
}

// Loop — доступ к чистому обходу (для статуса API: LastError).
func (r *LoopRunner) Loop() *Loop {
	if r == nil {
		return nil
	}
	return r.loop
}
