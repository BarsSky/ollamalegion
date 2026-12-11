// compute_reserve.go — R872 (2026-12-11): ОДИН резерв VRAM под compute-буферы.
//
// ЗАЧЕМ. Аудит по архиву diag-a1af3c1e нашёл четыре разных резерва VRAM:
// 2048 МБ (memfit воркера), 5% от карты или 512+ctx/64 (балансер, R870),
// 1.5 ГБ / 0.85 (AutoTuneNCtx, SelectStrategy) и computeBufferReserveMB
// (feasible.go). Один и тот же вопрос «влезает?» получал четыре ответа.
//
// Здесь — та часть, которая считается по ОКНУ и нужна обеим сторонам:
// резерв на CUDA-контекст и compute/графовые буферы llama.cpp. Балансер
// использует его в проверке «влезет ли окно на свободный узел» (R659), воркер —
// в оценке занятой VRAM (size_vram), по которой считается бюджет AutoTune.
//
// ЖИВОЙ ЗАМЕР (стенд 2, Ternary-Bonsai-2.5-27B-Q2_0: 7 673 МБ весов,
// 4 352 МБ KV на 131072, 16 KV-слоёв): прогноз «влезает» 12 823 МБ при
// 13 533 свободных, факт после загрузки vramUsedMB = 14 335 МБ — то есть
// ~2 300 МБ сверх «весов и KV». Это CUDA-контекст + compute/graph-буферы на
// большое окно; без них загрузка шла в partial_offload с окном, которое
// физически не создавалось.
//
// ФОРМУЛА. 512 МБ базовая часть + окно/64 МБ, оконная часть не больше 2560 МБ
// (итог до 3072): 131072 → 2560, 32768 → 1024, 8192 → 640. Числа выведены из
// живого замера выше и округлены ВВЕРХ: резерв обязан ошибаться в сторону
// «не влезет», а не «влезет и упадёт».
package cppbackend

const (
	// ComputeReserveBaseMB — CUDA-контекст и служебные буферы.
	ComputeReserveBaseMB = 512
	// computeReservePerTokenDiv — окно/64 МБ: 1 МБ на 64 токена.
	computeReservePerTokenDiv = 64
	// ComputeReserveMaxWindowMB — верхняя граница оконной части резерва.
	ComputeReserveMaxWindowMB = 2560
)

// ComputeBufferReserveMB — резерв VRAM под compute-буферы для окна window
// (СУММАРНОГО n_ctx модели). 0 при неизвестном окне: резерв не должен
// превращаться в «неизвестно» и отключать проверку.
func ComputeBufferReserveMB(window int) int {
	if window <= 0 {
		return 0
	}
	byWindow := window / computeReservePerTokenDiv
	if byWindow > ComputeReserveMaxWindowMB {
		byWindow = ComputeReserveMaxWindowMB
	}
	return ComputeReserveBaseMB + byWindow
}
