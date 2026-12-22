# План R1095: геометрия GGUF, запрет AUTO `-2` и локальный fallback после RPC

**Дата:** 2026-12-22. **Статус:** R1095.1–4 реализованы; full Go tests зелёные.
Реальные GGUF-файлы Nemotron/Muse на локальном стенде отсутствуют, поэтому
live-проверка на них и операторские header-фикстуры ещё нужны.
**Основание:** архивы `105501` (r1094) и разбор `Nemotron-Labs-Cascade-3-30B-A3B`,
`Muse-Glimmer-1.5-30B-Uncensored-Q4_K_M`, `Qwen4-35B-A3B-UD-Q4_K_M`.

## Наблюдаемый дефект

- В `R906` для Nemotron/Muse: `geometry unavailable`, `n_layers` — эвристика
  (80/60 вместо реальных 52), `n_embd=0`, `n_heads=0`, `kv_head_dim=0`.
- `R909` отключает RPC-серверы (правильный fail-closed), но после этого
  `checkVRAMForModel` не строит локальный план.
- В C-мост уходит `gpuLayers=-2` (AUTO). В llama.cpp любое отрицательное
  `n_gpu_layers` означает «все слои на GPU» — см.
  `c/llama.cpp/src/llama-model.cpp::n_gpu_layers()`.
- Nemotron (26 ГБ) пытается целиком влезть в A10 22 ГБ → `unable to allocate
  CUDA0 buffer`.
- Локальной RAM у worker ~5,4 ГБ, удалённой ~191 ГБ — последняя доступна
  только через RPC, который уже отключён. Автоматической раскладки на RAM на
  этапе первой загрузки нет (`tryRamFallbackReload` — только inference-time).

## Правки по слоям

### 1. Корень: архитектуры GGUF (worker)

- [x] Добавить в `ggufModelArchs` (`internal/cppbackend/backend_gguf.go`)
  `nemotron_h`, `nemotron_h_moe`, `muse-glimmer` (точные имена подтверждены
  `llama-arch.cpp`; синтетические заголовки читаются).
- [x] Для Nemotron-H/MoE читать `attention.head_count_kv` как массив по слоям:
  слой с `head_count_kv=0` (и `n_ff=0`) — рекуррентный Mamba-2, KV только у
  attention-слоёв; добавлено правило в `kv_layers.go` с `exact=true` при массиве.
- [x] Для Muse-Glimmer поддержать `muse-glimmer`, `sliding_window`/SWA-паттерн
  и 52 слоя.
- [ ] Тесты: синтетические GGUF-заголовки сделаны (`gguf_arch_r1095_test.go`,
  включая R906-путь); **реальные header-фикстуры от оператора отсутствуют** —
  нужны файлы Nemotron/Muse для проверки точной раскладки.

### 2. Не пропускать `-2` в C-мост

- [x] В `checkVRAMForModel` при `StageUnknown` не возвращать исходный
  `opts.GPULayers=-2` без решения: для AUTO/local-only — ошибка
  `unknown_geometry_no_local_fit`, явные слои оператора остаются явными.
- [x] В `LoadModelWithOpts` guard: `GPULayers == -2` после планирования —
  ошибка `load_plan_unresolved`, а не вызов `bridge.LoadModelWithEarlyHandle`.
- [x] Явный `-1` (все слои) от оператора не путать с AUTO `-2`.

### 3. Fallback после отключения/отказа RPC

- [x] После R909/недоступности RPC пересчитывается локальный бюджет
  (`MemfitBudgetLocal`); если модель влезает частично — явный `gpu_layers`,
  `UseMmap=true` для partial/cpu-only; если не влезает — fail-fast
  `insufficient_local_memory` с числами (`model_size`, local VRAM, local RAM,
  dropped RPC). R909 остаётся в коде; для неизвестной геометрии AUTO теперь
  fail-closed.
- [x] Удалённая RAM без RPC не используется; локальный допуск проверяется по
  резидентным весам VRAM+RAM (mmap не превращает невлезающую модель в fit).
- [x] При отказе RPC-гейта/моста после RPC-плана: заранее проверенный
  `LocalFallbackPlanR1095`; одна локальная попытка; иначе
  `rpc_load_failed_local_insufficient`, без повторов.
- [x] R909 не отключён и RPC не форсируется при неизвестной геометрии.

### 4. Наблюдаемость и защита данных

- [x] Struct-лог загрузки: `plan_source` (local/rpc/local_fallback/fail),
  `geometry_known`, `rpc_servers`, `rpc_servers_dropped`, `fallback_reason`,
  `gpu_layers`, `local_vram_mb`, `local_ram_mb`, `remote_ram_mb`.
- [x] Ошибка загрузки в API/WebUI — типизированные причины
  (`unknown_geometry_no_local_fit`, `insufficient_local_memory`,
  `rpc_load_failed_local_insufficient`, `load_plan_unresolved`,
  `insufficient_memory`) и diagnostics с числами; классификатор
  `cmd/cppworker/load_failure_reason.go` обновлён.
- [ ] Muse-Glimmer: битый файл на стенде не заменялся (файла нет локально);
  проверка header/tensor bounds при импорте не реализована — это отдельная
  профилактика, не часть R1095.

## Что не является решением

- Глобальная замена `-2` на `0`: 26 ГБ на 5 ГБ локальной RAM / диск — не
  раскладка на RAM, а деградация или OOM.
- Отключение `R909`/принудительный RPC без геометрии.
- Уменьшение `num_ctx`/`gpu_layers` или профиль с захардкоженной геометрией как
  постоянное решение.
- Повторные ретраи повреждённого Muse-файла.

## Порядок работ

1. Зафиксировать этот план и текущие архивы.
2. Отдельно воспроизвести зависание балансера на двух лёгких моделях и двух
   клиентах на локальном стенде (R1094) и разобрать его — не смешивать с
   RPC-fallback.
3. После проверки — реализация пунктов 1–4 с тестами и docs/CHANGELOG.

## Проверка (2026-12-22)

- `internal/cppbackend/gguf_arch_r1095_test.go`: Nemotron-H/MoE (52 слоя,
  13 attention/KV, FFN-массив, `exact=true`), Muse-Glimmer (52 слоя: 39 SWA +
  13 global по умолчанию и 26/26 по скалярному периоду 2), R906/checkVRAM без
  `StageUnknown`.
- `internal/cppbackend/load_plan_r1095_test.go`: explicit local plan, fail-fast
  с числами, запрет mmap-весов как fit, guard `-2`, один RPC→local retry,
  fail-fast без local plan, применение fallback.
- `cmd/cppworker/load_plan_r1095_test.go`: типизированная классификация и
  diagnostics в `load_failure`.
- Full Go (2026-12-22): `pkg/types` 0.91 с, `internal/agentadapter` 1.28 с,
  `internal/cppbackend` 76.08 с, `cmd/cppworker` 48.92 с,
  `internal/balancer` 480.62 с, `internal/api` 99.34 с,
  `internal/runtimeoverrides` 0.86 с, `pkg/logger` 1.01 с,
  `cmd/balancer` 1.05 с — зелёные.
- **Не проверено live:** локальных GGUF Nemotron/Muse/Qwen4 нет; реальные
  header-фикстуры оператора нужно добавить. Live-проверка RPC→local retry на
  реальном тяжёлом файле также не выполнялась (unit-уровень покрыт).
