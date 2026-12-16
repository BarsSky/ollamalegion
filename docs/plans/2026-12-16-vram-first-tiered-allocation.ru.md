# R906: VRAM-first tiered allocation, локальная RAM перед донорской и фиксация GPU-слоёв

Дата: 2026-12-16.

## Что было не так

Диагностический архив `diag-685f9cc4c9f0` (r902) показал, что Qwen4 получал
30 из 35 удалённых слоёв на CPU/RAM доноров, хотя VRAM мастер+доноры была
свободна. Причины:

1. R901 по умолчанию экспортирует CPU донора как RPC-устройство
   (`CPPWORKER_RPC_SERVER_INCLUDE_CPU=true`, `-d CUDA0,CPU`).
2. `remoteDevices`/`CalculateTensorSplitWithRPC` считали tensor split по
   свободной памяти ВСЕХ устройств, не разделяя VRAM и RAM. RAM донора в
   десятки раз больше VRAM, поэтому CPU-устройства получали большую долю.
3. Донорская RAM прибавлялась к локальной `FreeRAM`/`RAMAvail`, то есть
   выглядела как локальная RAM в планировщике.
4. Классификация `Type=0` (CPU/RAM) применялась к снимку планировщика, но не
   использовалась при выборе долей tensor split и реальном device list.

## R906: первый этап

Порядок расхода памяти:

1. **VRAM** — локальные GPU и удалённые RPC GPU. Используется вся доступная
   VRAM, пока в неё помещаются слои.
2. **Локальная RAM мастера** — CPU-слои и mmap; веса на CPU считаются по
   существующей политике `WeightsMmap` (mmap-страницы не резидентны, KV —
   резидентный).
3. **RAM доноров** — RPC CPU-устройства; используется только остаток, который
   не поместился в VRAM и локальную RAM. Донорские веса на RPC CPU резидентны.

Реализация:

- `memfit.Budget` получил отдельные `RemoteRAMAvail/Total/Known`;
  `UsableRemoteRAM()` не смешивается с `UsableRAM()`.
- `memfit.Verdict` теперь возвращает `GPUWeights/GPUKV` (только VRAM),
  `RemoteCPUWeights/RemoteCPUKV`, `LocalCPUWeights/LocalCPUKV`,
  `VRAMGPULayers`, `RemoteCPULayers`, `LocalCPULayers`. `GPULayers` остаётся
  `n_gpu_layers` для llama.cpp (VRAM + RPC CPU).
- `fillTierSplit` использует существующие формулы `gpuPart`/`LayerMap` и
  бинарным поиском находит минимальное число слоёв, которое нужно убрать из
  локальной RAM в донорскую.
- `CalculateTensorSplitWithRPCPriority` задаёт доли по классам:
  GPU-устройства получают `VRAMGPULayers`, RPC CPU — только
  `RemoteCPULayers`. При полностью VRAM-плане доля RPC CPU равна нулю.
- Донорская RAM больше не прибавляется к локальной `RAMAvail`; capacity plan
  отдаёт `ram_local_avail_mb` и `ram_remote_free_mb` раздельно.
- R900 для частичного плана при готовом RPC считает GPU-слои по общей VRAM
  (мастер+доноры), а не только по локальной карте.
- Явный `numGpuLayers` (кроме `-2` AUTO) и `Pinned`-профиль с конкретным
  `numGpuLayers` фиксируются: AutoTuneNCtxOnLoad, AutoTune и lazy-load не
  меняют GPU-слои. `memfit.Request.GPULayersLocked` сохраняет `0`, положительное
  значение и `-1` («все слои»); если запрошенные GPU-слои не помещаются в VRAM,
  это `does_not_fit`, а не тихий clamp.
- При загрузке новой модели, если уже загружена модель с фиксированными
  GPU-слоями, публикуется warning в лог и EventBus/WebUI с именами моделей и
  числами.

## R906.1: политика размещения модели

Реализовано в профиле модели (`LlamaCppModelProfile.PlacementPolicy`):

- `auto` (пустое значение) — текущий трёхступенчатый приоритет
  VRAM → локальная RAM → RAM доноров;
- `require_full_vram` — модель обязана целиком поместиться в VRAM; локальная и
  донорская RAM для её слоёв не используются, partial offload запрещён;
- `allow_partial_offload` — частичная выгрузка разрешена, порядок тот же, что у
  `auto`.

Это отдельное свойство модели, а не глобальный флаг: разные модели имеют разные
требования к стабильности при частичном оффлоаде.

Реализация R906.1:

- поле профиля проверяется `ValidateProfile`/API (`400` на неизвестное значение)
  и сохраняется через merge-обновление; WebUI-мастер профиля показывает
  селектор `auto` / `require_full_vram` / `allow_partial_offload`;
- `applyProfileLoadParams` (балансер) кладёт `placementPolicy` в тело загрузки
  cppworker; cppworker принимает поле в `/api/models/load`,
  `/api/models/load-with-params`, `/api/models/reload` и в lazy-load;
- `memfit.Request.RequireFullVRAM` превращает любой не-`exact_fit` вердикт в
  `does_not_fit` с причиной `placement_policy_requires_full_vram`; сообщение
  содержит требуемый объём (веса + KV), доступную VRAM и запрет RAM/partial;
- `LoadModelOpts.PlacementPolicy` передаётся в `checkVRAMForModel`, поэтому
  политика действует и для `numGpuLayers`/AUTO, и для явного числа слоёв;
  R871-проверка «донор не нужен» получает тот же `memfit.Request` и не может
  перезаписать политику/`GPULayersLocked` локальным exact_fit.

## Контракт для следующего этапа (пока не реализовано)

### Компенсирование между загруженными моделями

Когда загружено несколько моделей и только одна полностью помещается в VRAM,
будущий планировщик должен уметь перераспределять GPU-слои автоматических
моделей. Контракт входа:

- список загруженных моделей и их `ModelSpec`;
- текущие `VRAMGPULayers`, `RemoteCPULayers`, `LocalCPULayers`;
- `GPULayersLocked` / `HasFixedGPULayers` — жёстко зафиксированные слои;
- политика возможностей (`auto`, `require_full_vram`, `allow_partial_offload`);
- доступная VRAM/локальная RAM/донорская RAM и активные запросы.

Правила:

1. Зафиксированные GPU-слои никогда не пересчитываются; их пользователь меняет
   только вручную.
2. Компенсирование применяется только к моделям с `auto`/`allow_partial_offload`
   и только когда нет активных запросов, либо через существующий механизм
   отложенной перезагрузки.
3. Сумма VRAM-слоёв и KV не должна превышать доступную VRAM; остаток уходит по
   тому же порядку VRAM → локальная RAM → донорская RAM.
4. Изменение раскладки — это reload, поэтому результат обязан проверяться по
   фактическим `deviceLayers`; при недостижимости — вернуть прежнюю раскладку.
5. Если фиксированная модель мешает компенсированию, это warning оператору, а не
   молчаливое изменение её слоёв.

## Проверки R906

- `internal/memfit`: новые тесты tier-поряда, локальной RAM перед донорской,
  отказа при нехватке всей суммы и сохранения locked-значений.
- R906.1: `TestR9061_RequireFullVRAMRejectsPartialAndRAM` (memfit),
  валидация/merge/reload-body политики (balancer и api), приём
  `placementPolicy` обоими эндпоинтами cppworker и WebUI-тест мастера профиля.
- `internal/cppbackend`: тесты приоритетного tensor split (нулевая доля RPC CPU
  при VRAM-плане, деление классов по памяти), capacity plan с раздельными RAM.
- `internal/balancer`: AutoTune не трогает фиксированные GPU-слои; warning при
  загрузке новой модели; R900 использует общую VRAM для частичного плана.
- `cmd/cppworker`: lazy-load не подменяет явное число слоёв, профильные
  AutoTune/memfit проверки.
