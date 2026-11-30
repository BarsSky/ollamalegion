// rpc_layout_node_r814_test.go — R814 (2026-11-30): залипший узел раскладки не
// должен получать приказ вечно и молча.
//
// ЖИВОЙ ФАКТ (прод-архив 12:47). Донор WIN-I9 получал приказ поднять узел
// раскладки каждые 2 минуты — ×163 за 5 часов, состояние «starting» (процесс
// есть, порт не слушается) не менялось ни разу, потому что у донора другой
// коммит llama.cpp. В журнале это выглядело как нормальная работа, а кольцо
// логов теряло 163 строки из 2000.
//
// ЧТО ПРОВЕРЯЕТСЯ:
//   - интервал повтора растёт и упирается в предел (самовосстановление остаётся,
//     но не молотит диск донора каждые 2 минуты);
//   - серия «состояние не меняется» считается по факту, а не по времени;
//   - смена состояния (упал / поднялся) сбрасывает серию — реакция остаётся
//     немедленной, как требовал R159.
package balancer

import (
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// TestR814_BackoffGrowsAndCaps — 2 → 4 → 8 → 16 → 30 (предел) → 30 минут.
func TestR814_BackoffGrowsAndCaps(t *testing.T) {
	want := []struct {
		streak int
		expect time.Duration
	}{
		{0, 2 * time.Minute},
		{1, 2 * time.Minute},
		{2, 4 * time.Minute},
		{3, 8 * time.Minute},
		{4, 16 * time.Minute},
		{5, 30 * time.Minute},
		{8, 30 * time.Minute},
		{50, 30 * time.Minute}, // счётчик не должен «переполняться» в ноль
	}
	for _, c := range want {
		if got := rpcNodeOrderBackoffR814(c.streak); got != c.expect {
			t.Errorf("backoff(streak=%d) = %v, ожидалось %v", c.streak, got, c.expect)
		}
	}
	if rpcNodeOrderMaxBackoffR814 <= rpcNodeOrderRetryInterval {
		t.Fatal("предел backoff не больше базового интервала: рост ничего не даёт")
	}
}

// TestR814_StuckNodeBacksOffButKeepsRetrying — повторяется, но реже; серия растёт
// только пока состояние не меняется.
func TestR814_StuckNodeBacksOffButKeepsRetrying(t *testing.T) {
	p, rec := newRPCNodeTestProxy(t, types.BackendRoleDonor)
	reportNodeStateAt(p, "node-1", true, false, 50052) // «starting», процесс есть

	if changed, _ := p.EnsureRPCNodeServing("node-1"); !changed {
		t.Fatal("подготовка: первый приказ не отправлен")
	}
	if streak := p.rpcNodeOrderStreakFor("node-1"); streak != 1 {
		t.Fatalf("серия после первого приказа = %d, ожидалось 1", streak)
	}

	// Прошло больше БАЗОВОГО интервала — второй приказ обязан уйти
	// (самовосстановление сохранено).
	backdateOrder(p, "node-1", rpcNodeOrderRetryInterval+time.Minute)
	if changed, _ := p.EnsureRPCNodeServing("node-1"); !changed {
		t.Fatal("после базового интервала приказ не повторён: самовосстановление сломано")
	}
	if streak := p.rpcNodeOrderStreakFor("node-1"); streak != 2 {
		t.Fatalf("серия после второго приказа = %d, ожидалось 2", streak)
	}

	// Прошло столько же, сколько в первый раз, но серия уже 2 → интервал 4 мин.
	// Именно этого не хватало: раньше приказ уходил каждые 2 минуты вечно.
	backdateOrder(p, "node-1", rpcNodeOrderRetryInterval+time.Minute)
	if changed, _ := p.EnsureRPCNodeServing("node-1"); changed {
		t.Fatal("при серии 2 приказ повторён по базовому интервалу: backoff не действует")
	}
	// А после удвоенного интервала — снова уходит.
	backdateOrder(p, "node-1", rpcNodeOrderBackoffR814(2)+time.Minute)
	if changed, _ := p.EnsureRPCNodeServing("node-1"); !changed {
		t.Fatal("после удвоенного интервала приказ не повторён: узел не поднимется никогда")
	}
	if streak := p.rpcNodeOrderStreakFor("node-1"); streak != 3 {
		t.Fatalf("серия после третьего приказа = %d, ожидалось 3 (порог предупреждения)", streak)
	}
	if n := len(nodePushes(rec)); n != 3 {
		t.Errorf("приказов узлу = %d, ожидалось 3", n)
	}
}

// TestR814_StateChangeResetsStreak — узел упал: реакция немедленная, серия с нуля
// (иначе backoff от прошлой аварии отложил бы реакцию на новую).
func TestR814_StateChangeResetsStreak(t *testing.T) {
	p, _ := newRPCNodeTestProxy(t, types.BackendRoleDonor)
	reportNodeStateAt(p, "node-1", true, false, 50052)

	if changed, _ := p.EnsureRPCNodeServing("node-1"); !changed {
		t.Fatal("подготовка: первый приказ не отправлен")
	}
	backdateOrder(p, "node-1", rpcNodeOrderRetryInterval+time.Minute)
	if changed, _ := p.EnsureRPCNodeServing("node-1"); !changed {
		t.Fatal("подготовка: второй приказ не отправлен")
	}
	if streak := p.rpcNodeOrderStreakFor("node-1"); streak != 2 {
		t.Fatalf("серия = %d, ожидалось 2", streak)
	}

	// Узел упал — состояние изменилось.
	reportNodeStateAt(p, "node-1", false, false, 50052)
	if changed, _ := p.EnsureRPCNodeServing("node-1"); !changed {
		t.Fatal("упавший узел не получил приказ сразу: ждём backoff вместо реакции")
	}
	if streak := p.rpcNodeOrderStreakFor("node-1"); streak != 1 {
		t.Fatalf("серия после смены состояния = %d, ожидалось 1 (новая авария — новый счёт)", streak)
	}
}

// TestR814_UpStateClosesStreak — узел поднялся: серия закрыта, следующая авария
// не наследует счётчик.
func TestR814_UpStateClosesStreak(t *testing.T) {
	p, _ := newRPCNodeTestProxy(t, types.BackendRoleDonor)
	reportNodeStateAt(p, "node-1", true, false, 50052)
	if changed, _ := p.EnsureRPCNodeServing("node-1"); !changed {
		t.Fatal("подготовка: первый приказ не отправлен")
	}

	// Воркер сообщил, что узел поднялся и слушает порт.
	reportNodeStateAt(p, "node-1", true, true, 50052)
	if changed, _ := p.EnsureRPCNodeServing("node-1"); changed {
		t.Fatal("поднятому узлу отправлен новый приказ")
	}
	if streak := p.rpcNodeOrderStreakFor("node-1"); streak != 0 {
		t.Fatalf("серия после подъёма узла = %d, ожидалось 0", streak)
	}
}
