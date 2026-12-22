# План R1095: геометрия GGUF, запрет AUTO `-2` и локальный fallback после RPC

**Дата:** 2026-12-22. **Статус:** план зафиксирован, реализация ещё не начата.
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

- [ ] Добавить в `ggufModelArchs` (`internal/cppbackend/backend_gguf.go`)
  `nemotron_h`, `nemotron_h_moe`, `muse-glimmer` (проверить точные
  `general.architecture` по файлам; в llama.cpp они уже есть).
- [ ] Для Nemotron-H/MoE читать `attention.head_count_kv` как массив по слоям:
  слой с `head_count_kv=0` (и `n_ff=0`) — рекуррентный Mamba-2, KV только у
  attention-слоёв; добавить правило в `kv_layers.go` с `exact=true`, если массив
  присутствует.
- [ ] Для Muse-Glimmer поддержать `muse-glimmer`, `sliding_window`/SWA-паттерн
  и 52 слоя.
- [ ] Тесты: синтетические GGUF-заголовки + реальные header-фикстуры от
  оператора; `R906` не должен давать `StageUnknown` для этих архитектур.

### 2. Не пропускать `-2` в C-мост

- [ ] В `checkVRAMForModel` при `StageUnknown` не возвращать исходный
  `opts.GPULayers=-2` без решения: либо явный локальный план, либо ошибка.
- [ ] В `LoadModelWithOpts` guard: `GPULayers == -2` после планирования —
  ошибка `load_plan_unresolved`, а не вызов `bridge.LoadModelWithEarlyHandle`.
- [ ] Явный `-1` (все слои) от оператора не путать с AUTO `-2`.

### 3. Fallback после отключения/отказа RPC

- [ ] После `filterRPCServersForUnknownPlanR909` пересчитывать локальный бюджет
  (VRAM + RAM). Если модель влезает частично — явный `gpu_layers`, `UseMmap=true`,
  статус `partial_offload`/`cpu_only`; если не влезает — fail-fast с числами
  (`model_size`, local VRAM, local RAM, dropped RPC).
- [ ] Не использовать удалённую RAM без RPC; не делать скрытый disk-backed
  mmap-пониженный режим для 26 ГБ без явного решения оператора.
- [ ] При отказе RPC уже во время загрузки: один локальный retry только при
  заранее проверенном local fit; иначе структурированный
  `rpc_load_failed_local_insufficient`, без бесконечных повторов.
- [ ] Не отключать `R909` и не форсировать RPC при неизвестной геометрии.

### 4. Наблюдаемость и защита данных

- [ ] Struct-лог загрузки: `plan_source` (local/rpc/fail), `geometry_known`,
  `rpc_servers`, `fallback_reason`, `gpu_layers`, `local_vram_mb`,
  `local_ram_mb`, `remote_ram_mb`.
- [ ] Ошибка загрузки в API/WebUI — причина (`unknown_geometry`,
  `insufficient_local_memory`, `corrupt_gguf`) вместо голого CUDA OOM.
- [ ] Muse-Glimmer: заменить битый файл, проверить размер/SHA; полезный
  предохранитель — проверка GGUF header/tensor bounds при импорте, но это
  профилактика, а не замена файла.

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
