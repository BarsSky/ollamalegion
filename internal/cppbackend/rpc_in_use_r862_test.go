// rpc_in_use_r862_test.go — R862 (2026-12-07).
//
// Пробы узлов раскладки против занятого rpc-server.
//
// ФАКТ llama.cpp b12969: rpc-server обслуживает РОВНО ОДНО соединение за раз
// (`listen(sockfd, 1)` + последовательный accept в ggml-rpc.cpp). Пока модель
// держит RPC-сессию, сервер сидит в rpc_serve_client, и новые соединения
// попадают лишь в очередь listen (1 слот).
//
// ДВА ЖИВЫХ ПРОГОНА 2026-12-07 (один хост: мастер + rpc-server, раскладка
// 20 CUDA / 17 RPC) показали обе стороны медали:
//
//  1. «наивная» проба (одна попытка connect) на занятом узле висит до таймаута
//     и объявляет его мёртвым → КАЖДЫЙ /api/chat получает
//     503 rpc_node_unreachable при здоровой раскладке;
//  2. отключение пробы для «занятых» узлов убирает 503, но тогда остановка
//     rpc-server во время загруженной модели роняет мастер: llama.cpp на
//     мёртвом узле вызывает abort(), контейнер перезапускается.
//
// ИТОГ: пробу не отключаем, а делаем устойчивой к занятости — повтор connect на
// таймаут (см. rpcNodeAnswers). Реально мёртвый узел отвечает отказом или
// стабильным таймаутом и после повторов, поэтому защита от abort() остаётся.
//
// Набор «занятых узлов» (rpcServersInUseR862) остаётся нужным для ФИЛЬТРА
// загрузки: ggml-rpc кэширует диспетчер по endpoint, поэтому для второй модели,
// поднимаемой на том же узле, повторная регистрация не нужна и проба только
// мешала бы (ложное исключение живого донора).
package cppbackend

import (
	"testing"
	"time"
)

// TestR862_RPCServersInUse — в наборе «занятых» только узлы ЗАГРУЖЕННЫХ моделей.
func TestR862_RPCServersInUse(t *testing.T) {
	b := NewBackend(Config{ModelsDir: t.TempDir()})
	defer b.Close()

	b.mu.Lock()
	b.models["loaded"] = &modelInstance{info: ModelInfo{
		Name: "loaded", State: StateLoaded, RPCServers: []string{"a:50052", "b:50052"},
	}}
	b.models["loading"] = &modelInstance{info: ModelInfo{
		Name: "loading", State: StateLoading, RPCServers: []string{"c:50052"},
	}}
	b.mu.Unlock()

	inUse := b.rpcServersInUseR862()
	if !inUse["a:50052"] || !inUse["b:50052"] {
		t.Fatalf("узлы загруженной модели не попали в набор: %v", inUse)
	}
	if inUse["c:50052"] {
		t.Fatalf("узел грузящейся модели не должен считаться занятым: %v", inUse)
	}
}

// TestR862_ProbeSkipsServersInUse — для ФИЛЬТРА ЗАГРУЗКИ занятые узлы не
// пробуются (диспетчер уже установлен, проба лишь отнимала бы очередь listen).
func TestR862_ProbeSkipsServersInUse(t *testing.T) {
	got := probeRPCServersR862(
		[]string{"a:50052", "b:50052", "c:50052"},
		map[string]bool{"b:50052": true},
	)
	if len(got) != 2 || got[0] != "a:50052" || got[1] != "c:50052" {
		t.Fatalf("probe list = %v, want [a:50052 c:50052]", got)
	}
	all := probeRPCServersR862([]string{"a:50052"}, nil)
	if len(all) != 1 || all[0] != "a:50052" {
		t.Fatalf("probe list without in-use = %v", all)
	}
}

// TestR862_InferenceGateStillBlocksDeadNode — гейт НЕ пропускает мёртвый узел,
// даже если модель считается загруженной с ним: именно этот пропуск ронял
// мастер (abort в llama.cpp) на живом прогоне.
func TestR862_InferenceGateStillBlocksDeadNode(t *testing.T) {
	const addr = "127.0.0.1:1" // порт закрыт — мгновенный отказ
	b := NewBackend(Config{
		ModelsDir:  t.TempDir(),
		RPCEnabled: true,
		RPCServers: []string{addr},
	})
	defer b.Close()

	b.mu.Lock()
	b.models["m"] = &modelInstance{info: ModelInfo{
		Name: "m", State: StateLoaded, RPCServers: []string{addr},
	}}
	b.mu.Unlock()

	if err := b.checkRPCNodesForInference(); err == nil {
		t.Fatal("мёртвый узел раскладки должен блокировать генерацию: иначе abort() в llama.cpp перезапустит мастер")
	}
}

// TestR862_WatchdogUnloadsOnDeadNodeEvenIfMarkedInUse — сторож обязан выгрузить
// модель, потерявшую узел, и не оправдывать себя записью о сессии.
func TestR862_WatchdogUnloadsOnDeadNodeEvenIfMarkedInUse(t *testing.T) {
	old := rpcWatchdogInterval
	rpcWatchdogInterval = 20 * time.Millisecond
	defer func() { rpcWatchdogInterval = old }()

	const addr = "127.0.0.1:1"
	b := NewBackend(Config{
		ModelsDir:  t.TempDir(),
		RPCEnabled: true,
		RPCServers: []string{addr},
	})
	defer b.Close()

	const name = "lost-node-model"
	b.mu.Lock()
	b.models[name] = &modelInstance{info: ModelInfo{
		Name: name, State: StateLoaded, RPCServers: []string{addr},
	}}
	b.mu.Unlock()

	stop := b.startRPCWatchdog(name, []string{addr})
	defer stop()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, exists := b.ModelState(name); !exists {
			return // выгружена — защита работает
		}
		if time.Now().After(deadline) {
			t.Fatal("watchdog не выгрузил модель, потерявшую узел раскладки")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
