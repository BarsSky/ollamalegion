// lazyload_layers.go — R834 (2026-12-03): раскладка слоёв на ленивой
// загрузке считается ТЕМ ЖЕ типом KV-кэша, что применит загрузка, а число
// слоёв по умолчанию отдаётся llama.cpp.
//
// ЖИВОЙ ФАКТ (стенд 8 ГБ, Qwen3.8-9B Q4_K_M, окно 32768). Ленивая загрузка
// (первый клиентский запрос) считала раскладку адаптивной стратегией и грузила:
//
//	"gpu_layers":23, "n_ctx":32768,
//	"explanation":"partial_offload: kvType=f16, gpuLayers=23/33,
//	               attn_per_layer=167MB, ram_needed=1670MB"
//
// При этом мост грузил KV в **q8_0** (дефолт cppworker) — план считал KV вдвое
// больше реального и резал 10 слоёв; а прямая загрузка того же окна без
// `gpuLayers` дала **34/34** (`offloaded 34/34`, CUDA0 4812 MiB).
// То есть одна и та же модель на одной и той же карте получала разную
// раскладку в зависимости от того, кто её грузит.
//
// ДВЕ ПРИЧИНЫ, ОБЕ ЗДЕСЬ.
//
//  1. ТИП KV РАСХОДИЛСЯ. `SelectStrategy` начинала перебор с f16 (порядок
//     f16 → q8_0 → q4_0), а `opts.KVCacheType` в загрузку вообще не
//     передавался — мост подставлял свой дефолт q8_0. План и факт считались
//     по разным типам (KV на 32768: f16 ≈ 1.07 ГБ против q8_0 ≈ 0.51 ГБ).
//     Теперь тип берётся из `effectiveKVCacheTypeForLoad` (явный → профиль →
//     дефолт cppworker) — та же функция, которой считает гейт n_ctx, — и
//     передаётся в загрузку.
//
//  2. ЧИСЛО СЛОЁВ СЧИТАЛОСЬ ПО РАЗМЕРУ ФАЙЛА. `meta.SizeBytes` — размер
//     .gguf (5.78 ГБ), а на GPU реально уходит 4.81 ГБ: файл включает
//     метаданные и раскладку, которую llama.cpp не переносит целиком. Плюс
//     бюджет VRAM в стратегии = 0.85 × свободной (blanket-запас) и сверху
//     ещё 1 ГБ overhead. В итоге план видел «не влезает» там, где llama.cpp
//     укладывал все слои. Поэтому по умолчанию (оператор не задал число)
//     раскладку отдаём llama.cpp: `gpu_layers=-1` = «сколько влезет», и он же
//     аккуратно оставляет слои в RAM, если не влезает (живой замер 64k:
//     30/34 — деградация, а не отказ).
//
// ЧЕГО НЕ МЕНЯЕМ. Если оператор задал число слоёв (CPPWORKER_GPU_LAYERS ≥ 0
// или профиль) — оно уважается. Для стадий `cpu_only`/`fallback_*` план
// остаётся в силе: там стратегия сознательно говорит «в VRAM не влезает»,
// и отдавать это llama.cpp незачем.
package main

// lazyLoadStrategyKVTypeR834 — тип KV-кэша для ПЛАНА раскладки: тот же, что
// применит загрузка (явный параметр → профиль модели → дефолт cppworker).
func lazyLoadStrategyKVTypeR834(modelName, explicit string) string {
	return effectiveKVCacheTypeForLoad(modelName, explicit)
}

// lazyLoadAutoLayersR834 — какое число слоёв передать в загрузку.
//
//	requested < 0  и стадия exact_fit/partial_offload → -1 (auto: решает llama.cpp)
//	requested < 0  и стадия cpu_only/fallback_*     → план (в VRAM не влезает)
//	requested >= 0 (оператор задал)                  → план (он ≤ requested)
//
// Возвращает (gpuLayers, auto).
func lazyLoadAutoLayersR834(requestedGPULayers int, strategy LoadStrategyResult) (int, bool) {
	if requestedGPULayers >= 0 {
		// R906: явное число GPU-слоёв пользователя не подменяется планом
		// стратегии. Прежний код отдавал strategy.GPULayers, из-за чего
		// numGpuLayers=30 при плане 23 тихо превращался в 23.
		return requestedGPULayers, false
	}
	switch strategy.Stage {
	case "exact_fit", "partial_offload":
		return -1, true
	}
	return strategy.GPULayers, false
}
