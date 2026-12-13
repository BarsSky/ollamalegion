// rpc_layout_freeze_r886_test.go — R886 (2026-12-12).
//
// ЖИВОЙ ДЕФЕКТ. Донор отдаёт веса по каналу ~31 Мбит/с; полная загрузка 65/65
// занимает больше 5 минут. Старый rpcLayoutFreezeMaxR870=5m срабатывал посреди
// честной загрузки, гард отправлял rpcEnabled=false, и загрузка теряла донора:
// следующая загрузка шла локально (31/64, 34 слоя на CPU).
package balancer

import (
	"testing"
	"time"
)

func TestR886_FreezeLimitCoversSlowRPCLoad(t *testing.T) {
	// 30 минут — не «вечность»: зависшая загрузка снимается штатными
	// таймаутами/статусом, а живой медленный канал не должен обрываться гардом.
	if rpcLayoutFreezeMaxR870 < 15*time.Minute {
		t.Fatalf("rpcLayoutFreezeMaxR870 = %v: меньше 15 минут — медленная RPC-загрузка "+
			"снова будет прервана сменой раскладки (живой дефект 65/65 → 31/64)",
			rpcLayoutFreezeMaxR870)
	}
}
