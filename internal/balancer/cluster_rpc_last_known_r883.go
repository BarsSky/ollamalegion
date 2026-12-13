// cluster_rpc_last_known_r883.go — R883 (2026-12-12): «последний известный»
// вклад узлов раскладки и картина «сколько слоёв держит донор» доезжают до
// GET /api/v1/cluster, откуда их читает Monitor.
//
// ЖИВОЙ СИМПТОМ ПОСЛЕ R881g. Monitor показывал remote_free=0 у загруженной
// модели, и это читалось как «у донора 0 памяти». Ноль здесь ОЖИДАЕМ: пока
// rpc-server донора занят генерацией, живой замер его VRAM невозможен (R881g),
// и воркер честно отдаёт vram_remote_* = 0. Но последний ИЗМЕРЕННЫЙ снимок у
// него есть (R348: vram_remote_last_known_*) и балансер уже разбирает его в
// types.LlamaCppMetrics — до R883 он никуда дальше не шёл, и панели было
// нечего показать, кроме нуля.
//
// ПОЧЕМУ ОТДЕЛЬНЫЕ ПОЛЯ, А НЕ ПОДМЕНА ЖИВЫХ. Живой вклад узлов участвует в
// решениях (загрузка/раскладка/preflight), а снапшот — нет и не должен: если
// принять прошлый замер за текущую ёмкость, балансер снова начнёт считать
// занятую память свободной (живой дефект R132). Поэтому снапшот живёт в
// отдельном rpcRemoteLastKnown с известностью (Known) и возрастом, а живые
// значения остаются в llamaCpp.vramRemote*/availableVramMb без изменений.
package balancer

import (
	"time"

	"ollama-loadbalancer/pkg/types"
)

// rpcRemoteLastKnownR883 — снапшот для показа + возраст, пересчитанный НА ЧТЕНИИ.
//
// Возраст из воркера (VramRemoteLastKnownAgeSec) — это «сколько прошло с момента
// замера до ответа /api/models». Поллер кладёт его в кэш и больше не обновляет:
// если ответ пришёл 90 с назад (или поллер вообще перестал получать ответы),
// сохранённый возраст занижен, и «12 min ago» выглядело бы свежее, чем есть.
// Поэтому к нему добавляется давность последнего УСПЕШНОГО опроса
// (MetricsManager.LlamaCppPollAge). Отрицательные значения клампятся: возраст
// снимка не может уменьшаться.
func rpcRemoteLastKnownR883(lm *types.LlamaCppMetrics, pollAge time.Duration) types.RpcRemoteLastKnown {
	if lm == nil {
		return types.RpcRemoteLastKnown{}
	}
	out := types.RpcRemoteLastKnown{
		FreeMB:  lm.VramRemoteLastKnownFreeMB,
		TotalMB: lm.VramRemoteLastKnownTotalMB,
		Nodes:   lm.VramRemoteLastKnownNodes,
		AgeSec:  lm.VramRemoteLastKnownAgeSec,
	}
	// Ноль в этих полях у воркера = «замера не было» (R348 lastKnownRemoteVRAM
	// возвращает нули, когда снимка нет). Отличаем от измеренного free=0: у
	// заполненного донора free=0 приходит вместе с nodes>0/total>0, и это ФАКТ,
	// который панель обязана показать, а не спрятать.
	out.Known = out.FreeMB > 0 || out.TotalMB > 0 || out.Nodes > 0
	if !out.Known {
		return types.RpcRemoteLastKnown{}
	}
	if out.AgeSec < 0 {
		out.AgeSec = 0
	}
	if pollAge > 0 {
		out.AgeSec += int64(pollAge / time.Second)
	}
	return out
}

// donorServesFromR877R883 — срез донора из балансера → поле снапшота кластера.
//
// Копируем явно, а не отдаём balancer-структуру в pkg/types: types не может
// импортировать балансер (import cycle), а JSON-контракт /api/v1/cluster должен
// совпадать с donorServes у /api/v1/backends (имена model/backend/layers).
func donorServesFromR877R883(d DonorServesR877) types.DonorServes {
	out := types.DonorServes{TotalLayers: d.TotalLayers, Known: d.Known}
	if len(d.Models) > 0 {
		out.Models = make([]types.DonorServedModel, 0, len(d.Models))
		for _, m := range d.Models {
			out.Models = append(out.Models, types.DonorServedModel{
				Model:   m.Model,
				Backend: m.Backend,
				Layers:  m.Layers,
			})
		}
	}
	return out
}
