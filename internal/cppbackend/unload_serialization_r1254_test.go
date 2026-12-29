package cppbackend

import (
	"context"
	"sync"
	"testing"
	"time"
)

// countingLockerR1254 считает входы в modelLock: до R1254 отменённый tick
// доходил до BatchedDecode и брал modelLock, после — обязан выйти раньше.
type countingLockerR1254 struct {
	mu    sync.Mutex
	locks int
}

func (c *countingLockerR1254) Lock() {
	c.mu.Lock()
	c.locks++
	c.mu.Unlock()
}

func (c *countingLockerR1254) Unlock() {}

func (c *countingLockerR1254) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.locks
}

// TestR1254_UnloadSerializedWithLoad — публичный UnloadModel обязан ждать
// освобождения load single-flight. Иначе запись модели исчезает из реестра
// до FreeModel, а новая загрузка может стартовать поверх ещё занятой VRAM и
// получить двойную аллокацию.
func TestR1254_UnloadSerializedWithLoad(t *testing.T) {
	b := &Backend{models: map[string]*modelInstance{
		"m": {info: ModelInfo{Name: "m", State: StateLoaded}},
	}}
	b.loadSingleFlight.Lock()

	done := make(chan error, 1)
	go func() { done <- b.UnloadModel("m") }()

	select {
	case err := <-done:
		b.loadSingleFlight.Unlock()
		t.Fatalf("UnloadModel вернулся, пока load single-flight удерживался: %v", err)
	case <-time.After(100 * time.Millisecond):
		// ожидаемо: unload ждёт окончания/освобождения загрузки
	}
	b.loadSingleFlight.Unlock()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("UnloadModel после освобождения lock: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("UnloadModel не завершился после освобождения load single-flight")
	}
	if _, ok := b.models["m"]; ok {
		t.Fatal("модель осталась в реестре после unload")
	}
}

// TestR1254_UnloadingStateVisible — пока FreeModel ждёт batched decode,
// модель обязана оставаться в реестре как unloading: новые запросы её не
// видят как loaded, а /api/models не показывает «модели нет при занятой VRAM».
func TestR1254_UnloadingStateVisible(t *testing.T) {
	inst := &modelInstance{info: ModelInfo{Name: "m", State: StateLoaded}}
	inst.unloading.Store(true)
	b := &Backend{models: map[string]*modelInstance{"m": inst}}

	if st, ok := b.ModelState("m"); !ok || st != StateUnloading {
		t.Fatalf("ModelState = %q, %v; want unloading, true", st, ok)
	}
	list := b.ListModels()
	if len(list) != 1 || list[0].State != StateUnloading {
		t.Fatalf("ListModels = %+v; want one unloading model", list)
	}
	if _, err := b.getModelInstance("m"); err == nil {
		t.Fatal("getModelInstance вернул unloading-модель; запрос может попасть в снимаемый handle")
	}
	if got, err := b.GetModel("m"); err != nil || got.State != StateUnloading {
		t.Fatalf("GetModel = %+v, %v; want unloading", got, err)
	}
}

// TestR1254_BatchedTickHonorsCanceledContext — force-unload отменяет context
// scheduler'а. До R1254 tick() не проверял его в начале, поэтому после
// force-detach мог войти в decode со снятым handle. Проверяем, что отменённый
// context не запускает работу (и не трогает model).
func TestR1254_BatchedTickHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	s := &BatchedSessionState{
		ID:        1,
		SeqID:     0,
		Prompt:    []int32{1, 2, 3},
		NextToken: 1,
		MaxTokens: 8,
		TokenCh:   make(chan int32, 8),
		DoneCh:    make(chan struct{}),
	}
	lock := &countingLockerR1254{}
	bs := &BatchedScheduler{
		nBatch:    64,
		nParallel: 1,
		modelLock: lock,
		sessions:  map[BatchedSessionID]*BatchedSessionState{1: s},
	}
	// model == nil: до R1254 tick всё равно доходит до BatchedDecode и берёт
	// modelLock; после проверки context — не должен.
	bs.tick(ctx)
	if got := lock.count(); got != 0 {
		t.Fatalf("отменённый tick дошёл до BatchedDecode: modelLock взят %d раз", got)
	}
}
