package balancer

// rpc_layout_freeze_r870_test.go — R870: состав раскладки НЕ меняется, пока на
// узле грузится модель.
//
// ЖИВОЙ АРХИВ (diag-a1af3c1e, стенд 2: ASTRA-I9 мастер + WIN-I9 донор).
// Модель Ternary-Bonsai-2.5-27B-Q2_0 (7.15 ГиБ) не легла ни локально, ни на
// донора, потому что гард менял состав прямо во время загрузки:
//
//	08:24:31 RPC-раскладка передана в мост servers=[192.168.151.103:50052]
//	         tensor split [0.522, 0.478] totalFreeMB=14915
//	08:24:46 RPC-режим изменён через API rpc_enabled=false servers=null
//	08:25:02 ERROR background load failed … failed to create context
//	08:25:14 RPC-режим изменён через API rpc_enabled=true servers=[...]
//	09:03:15 / 09:04:30 — то же самое ещё дважды.
//
// llama.cpp строит контекст по составу, который был на старте загрузки: снятие
// донора посредине ломает создание контекста. Правило: пока модель грузится,
// конфиг раскладки не трогаем; смена применяется следующим тиком после загрузки
// (и принудительно — если загрузка висит дольше rpcLayoutFreezeMaxR870).

import (
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

func testBackendR870() *types.Backend {
	return &types.Backend{ID: "ASTRA-I9", Host: "192.168.50.151", CppWorkerPort: 18092}
}

func TestR870_LayoutChangeDeferredWhileLoading(t *testing.T) {
	p := &Proxy{}
	p.rpcLoadProbe = func(b *types.Backend) (bool, bool) { return true, true }
	b := testBackendR870()

	if !p.layoutChangeDeferredR870(b.ID, b, "layout|false|", "layout|true|192.168.151.103:50052") {
		t.Fatal("смена раскладки во время загрузки обязана откладываться (иначе failed to create context)")
	}
	// Повторный тик гарда: всё ещё грузится — по-прежнему откладываем, но отметка
	// входа в заморозку не сдвигается (иначе предел никогда не наступит).
	p.mu.RLock()
	first := p.rpcLayoutFrozenSince[b.ID]
	p.mu.RUnlock()
	if first.IsZero() {
		t.Fatal("момент входа в заморозку не запомнен")
	}
	time.Sleep(2 * time.Millisecond)
	if !p.layoutChangeDeferredR870(b.ID, b, "layout|false|", "layout|true|192.168.151.103:50052") {
		t.Fatal("повторный тик обязан откладывать так же")
	}
	p.mu.RLock()
	second := p.rpcLayoutFrozenSince[b.ID]
	p.mu.RUnlock()
	if !second.Equal(first) {
		t.Fatalf("момент входа в заморозку сдвинулся: %v → %v (предел заморозки не наступит никогда)", first, second)
	}
}

func TestR870_LayoutChangeAppliedWhenLoadFinished(t *testing.T) {
	p := &Proxy{}
	loading := true
	p.rpcLoadProbe = func(b *types.Backend) (bool, bool) { return loading, true }
	b := testBackendR870()

	if !p.layoutChangeDeferredR870(b.ID, b, "old", "new") {
		t.Fatal("во время загрузки смена должна откладываться")
	}
	loading = false
	if p.layoutChangeDeferredR870(b.ID, b, "old", "new") {
		t.Fatal("после окончания загрузки смена обязана пройти")
	}
	p.mu.RLock()
	_, frozen := p.rpcLayoutFrozenSince[b.ID]
	p.mu.RUnlock()
	if frozen {
		t.Fatal("отметка заморозки не снята после окончания загрузки")
	}
}

func TestR901_LayoutChangeDeferredWhileLoaded(t *testing.T) {
	p := &Proxy{}
	loadedState := true
	p.rpcOccupancyProbe = func(b *types.Backend) (loading, loaded, known bool) {
		return false, loadedState, true
	}
	b := testBackendR870()
	if !p.layoutChangeDeferredR870(b.ID, b, "old", "new") {
		t.Fatal("смена rpcServers под загруженной моделью обязана откладываться")
	}
	p.mu.RLock()
	reason := p.rpcLayoutReason[b.ID]
	p.mu.RUnlock()
	if reason != rpcLayoutDeferredLoadedReasonR901 {
		t.Fatalf("reason = %q, want %q", reason, rpcLayoutDeferredLoadedReasonR901)
	}
	// Даже после формального лимита R870 загруженная модель не даёт менять layout.
	p.mu.Lock()
	p.rpcLayoutFrozenSince[b.ID] = time.Now().Add(-rpcLayoutFreezeMaxR870 - time.Second)
	p.mu.Unlock()
	if !p.layoutChangeDeferredR870(b.ID, b, "old", "new") {
		t.Fatal("загруженную модель нельзя разморозить по таймауту loading")
	}
	loadedState = false
	if p.layoutChangeDeferredR870(b.ID, b, "old", "new") {
		t.Fatal("после unload смена раскладки должна быть разрешена")
	}
}

func TestR870_LayoutChangeNotDeferredWhenStateUnknown(t *testing.T) {
	p := &Proxy{}
	// Проба не получила ответа (worker недоступен/старый): блокировать раскладку
	// из-за отсутствия телеметрии нельзя.
	p.rpcLoadProbe = func(b *types.Backend) (bool, bool) { return false, false }
	if p.layoutChangeDeferredR870("A10-126", testBackendR870(), "old", "new") {
		t.Fatal("без достоверного состояния раскладку не замораживаем")
	}
}

func TestR870_FreezeHasHardLimit(t *testing.T) {
	p := &Proxy{}
	p.rpcLoadProbe = func(b *types.Backend) (bool, bool) { return true, true }
	b := testBackendR870()

	if !p.layoutChangeDeferredR870(b.ID, b, "old", "new") {
		t.Fatal("первый тик обязан отложить")
	}
	// Эмулируем длинную загрузку: заморозка началась раньше предела.
	p.mu.Lock()
	p.rpcLayoutFrozenSince[b.ID] = time.Now().Add(-rpcLayoutFreezeMaxR870 - time.Second)
	p.mu.Unlock()

	if p.layoutChangeDeferredR870(b.ID, b, "old", "new") {
		t.Fatal("зависшая загрузка не должна замораживать раскладку навсегда")
	}
}

func TestR870_ReasonVisibleForAPI(t *testing.T) {
	p := &Proxy{}
	p.rpcLoadProbe = func(b *types.Backend) (bool, bool) { return true, true }
	b := testBackendR870()
	if !p.layoutChangeDeferredR870(b.ID, b, "old", "new") {
		t.Fatal("ожидалась заморозка")
	}
	p.mu.RLock()
	reason := p.rpcLayoutReason[b.ID]
	p.mu.RUnlock()
	if reason != rpcLayoutDeferredReasonR870 {
		t.Fatalf("причина для API = %q, want %q", reason, rpcLayoutDeferredReasonR870)
	}
}
