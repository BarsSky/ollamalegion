package modelreplication

// R909: детерминированный тест гонки unload vs syncLoadedInstances.
//
// syncLoadedInstances снимает «где модель загружена» вне g.mu. Если между
// снимком и захватом g.mu приходит unload (DropInstance), старый снимок не
// должен вернуть только что снятый инстанс как LOADED. Именно эта гонка
// давала флейк TestLlamaModelLoadedConfirmsReplica_R81.

import (
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

func TestSyncLoadedInstancesSkipsStaleSnapshotAfterUnloadR909(t *testing.T) {
	mgr := NewModelGroupManager()
	mgr.SetEnabled(true)
	if err := mgr.CreateGroup(types.ModelGroupConfig{
		ModelName:    "r909-race-model",
		MinInstances: 1,
		MaxInstances: 2,
	}); err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}

	mgr.mu.RLock()
	g := mgr.groups["r909-race-model"]
	mgr.mu.RUnlock()
	g.mu.Lock()
	g.Instances["r909-c1"] = &types.ModelInstanceState{
		BackendID:  "r909-c1",
		Status:     types.ModelStateLoaded,
		LoadedAt:   time.Now(),
		LastUsedAt: time.Now(),
	}
	g.mu.Unlock()

	started := make(chan struct{})
	release := make(chan struct{})
	mgr.SetLoadedBackendsFn(func(string) []string {
		close(started)
		<-release
		return []string{"r909-c1"}
	})

	done := make(chan struct{})
	go func() {
		mgr.syncLoadedInstances(g)
		close(done)
	}()

	<-started
	// Снимок уже снят (loadedFn вернёт c1), но g.mu ещё не взят.
	// Приходит событие выгрузки — оно должно победить устаревший снимок.
	if !mgr.DropInstance("r909-race-model", "r909-c1") {
		t.Fatal("DropInstance не нашёл инстанс")
	}
	close(release)
	<-done

	g.mu.RLock()
	_, exists := g.Instances["r909-c1"]
	g.mu.RUnlock()
	if exists {
		t.Fatal("устаревший снимок syncLoadedInstances воскресил инстанс после unload")
	}
}
