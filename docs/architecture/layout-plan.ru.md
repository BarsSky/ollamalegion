# LayoutPlan: независимый планировщик классов памяти и tensor split

> **Версия:** 1.0 (2026-12-17)
> **Относится к:** cppworker, `internal/layoutplan`, R906/R906.1
> **Связанные документы:** [`layer-sharding.ru.md`](layer-sharding.ru.md),
> [`parallelism.ru.md`](parallelism.ru.md),
> [`backend-potential.ru.md`](backend-potential.ru.md),
> [`../plans/2026-12-16-vram-first-tiered-allocation.ru.md`](../plans/2026-12-16-vram-first-tiered-allocation.ru.md)

## 1. Зачем этот слой

R906 уже умеет считать tiered-план: сначала VRAM (локальная и RPC GPU),
затем локальная RAM, затем RAM RPC-доноров. Решение «сколько единиц
оффлоада и в какой класс» принимает `internal/memfit`.

Отдельная задача — превратить это решение в **конкретные доли устройств**
для `llama.cpp` `tensor_split`, причём так, чтобы:

* RPC CPU/RAM никогда не считался GPU-устройством по ошибке;
* порядок устройств совпадал с порядком, который увидит C-мост;
* логика была проверяемой без живого GPU, RPC и HTTP;
* можно было сравнить новый и старый расчёт, не меняя рабочие процессы
  балансера, профилей, очередей и R908.

Эту задачу решает отдельный пакет `internal/layoutplan`. Он не знает о
`cppbackend`, `bridge`, логгере, HTTP или `GPUManager` и не принимает решение
«помещается ли модель». Он только раскладывает уже принятые `memfit` единицы.

## 2. Поток данных

```text
GGUF geometry (scanner / header / lazy resolver)
                  │
                  ▼
        memfit.Evaluate(...)
                  │ Verdict: VRAMGPULayers, RemoteCPULayers, LocalCPULayers
                  ▼
  layoutplan.FromVerdict(verdict, bridge-order devices)
                  │
                  ▼
  layoutplan.Allocation: ratio + expected units for each device
                  │
                  ▼
     tensor_split для llama.cpp
```

Встроенный путь загрузки (RPC) использует `layoutplan.Allocate` на границе
`backend_load.go`, с **фактическим** списком устройств после фильтрации
доноров. Это важно: план, посчитанный раньше в `checkVRAMForModel`, может
видеть больше устройств, чем реально уйдёт в мост.

## 3. Классы устройств и формула

| Класс | Откуда берётся | Что получает |
|---|---|---|
| `local_gpu` | локальные GPU `GPUManager`, свободная VRAM | VRAM-единицы (`VRAMGPULayers`) |
| `remote_gpu` | RPC-устройства с `Type != 0` | VRAM-единицы (`VRAMGPULayers`) |
| `remote_ram` | RPC-устройства с `Type == 0` | только `RemoteCPULayers` (fallback RAM) |

Локальная RAM не является устройством `tensor_split`: слои, оставшиеся на
CPU мастера, в `n_gpu_layers` не входят. Поэтому `LocalCPULayers` остаётся
в вердикте и диагностике, но не получает долю в `tensor_split`.

Для `VRAMGPULayers = V` и `RemoteCPULayers = R`:

* класс GPU получает долю `V / (V + R)`;
* класс RPC CPU/RAM получает долю `R / (V + R)`;
* внутри класса доля устройства пропорциональна его свободной памяти;
* если свободная память неизвестна (все нули), класс делится поровну;
* доли всех устройств суммируются в `1`.

Именно это исключает исходный дефект: RPC RAM объёмом 191 ГБ больше не
попадает в общий знаменатель GPU-класса.

## 4. Что изменилось в получении геометрии

Без полной геометрии `memfit` возвращает `StageUnknown`, и R906-ветка не
включается. В диагностическом архиве это выглядело как:

```text
R900: load plan skipped ... model catalog has no nLayers geometry
tensor split calculated (local + RPC) ... rpcGPUs=6 totalFreeMB=246251
```

Исправлены три источника потери геометрии:

1. **GGUF scalar types.** `ReadGGUFHeader` теперь читает не только
   `uint32/int32/uint64/int64/string/array/float32`, но и
   `int8/uint16/int16/float64`. Раньше любой такой скаляр в метаданных
   возвращал `unsupported GGUF metadata type`, и терялся весь заголовок
   модели (`TestR9061_GGUFHeaderSupportsAllScalarTypes`).
2. **Split GGUF.** `mergeSplitGGUFModels` сохраняет геометрию первого shard,
   а не обнуляет её при сборке записи инвентаря.
3. **Ленивое чтение.** `GetModelMeta` читает заголовок, если отсутствует
   `NKvHeads`, а не только `NLayers/NEmbd/NHeads/KeyLength`. Ошибка чтения
   заголовка теперь пишется в лог, а не остаётся невидимой.

Если геометрия всё ещё неизвестна (например, новый/неизвестный `general.architecture`
или повреждённый заголовок), после R1095 загрузка **не передаёт AUTO `-2` в
C-мост**: для `GPULayers=-2` или local-only режима она завершается
структурированной ошибкой `unknown_geometry_no_local_fit`/`load_plan_unresolved`
с числами `n_layers/n_heads/n_kv_heads/n_embd/kv_layers/kv_head_dim`.
Явное значение оператора (`0`, положительное, `-1`) сохраняет прежний путь,
но R909 по-прежнему исключает RPC-узлы; поэтому удалённая RAM без RPC не
считается доступной. Проверка локального fallback описана в
[R1095 plan](../plans/2026-12-22-load-fallback-geometry-r1095.ru.md).
R1095 также добавляет в разбор `nemotron_h`, `nemotron_h_moe`, `muse-glimmer`:
для Nemotron KV считается только по attention-слоям (`head_count_kv` массив),
для Muse — SWA-план по `sliding_window`/периоду паттерна. Это устраняет
`StageUnknown` для этих семейств до загрузки.

## 5. Включение и отключение

Пакет всегда доступен. Поведение cppworker управляется переменной
`CPPWORKER_LAYOUT_PLAN`:

| Значение | Поведение |
|---|---|
| `auto` (по умолчанию) | если `TierPlanSet` и план построен — RPC tensor split идёт через `layoutplan.Allocate` |
| `shadow` | план строится и логируется, но tensor split остаётся прежним |
| `legacy` / `off` | новый планировщик не используется |

Неизвестное значение не приводит к отказу: выбирается `auto`, в лог пишется
предупреждение. API, профили, формат тела запроса, маршрутизация балансера и
R908-потенциал не меняются.

Пример проверки на стенде:

```powershell
# только посмотреть план, оставив прежнюю раскладку
CPPWORKER_LAYOUT_PLAN=shadow

# полный откат
CPPWORKER_LAYOUT_PLAN=off
```

### Чек-лист стенда A10

1. Запустить cppworker с образом `gpu-r906.2`; по умолчанию `CPPWORKER_LAYOUT_PLAN=auto`.
2. Загрузить Qwen4 с тем же профилем (`parallel=2`, суммарное окно 262144).
3. В логе воркера должны быть `R906 layout plan` с `remote_ram_units=0`,
   `ratio_sum=1` и `tensorSplit`, где GPU-класс получает весь план.
   Предупреждения `R906 geometry unavailable` быть не должно.
4. В `/api/models` у загруженной модели локальный `CUDA0` должен получить
   больше 4 слоёв (в аварийном архиве было 4 локальных + 38 RPC), а свободная
   VRAM A10 — уменьшиться на величину модели/квантованного KV.
5. Если поведение расходится, включить `CPPWORKER_LAYOUT_PLAN=shadow` и
   приложить логи `R906 layout plan` / `R906 layout plan shadow` — shadow не
   меняет раскладку и безопасен для сравнения.

## 6. Сценарный тест и бенчмарк

`internal/layoutplan` не требует GPU. В `scenarios_test.go` собраны стенды от
одной малой карты до кластера из 12 GPU и нескольких RPC RAM-узлов:

* `small_single_gpu` — 1 GPU, 32 GiB RAM;
* `small_rpc_gpu` — локальная и RPC GPU + RPC RAM;
* `qwen4_like` — профиль из инцидента: Qwen4, `parallel=2`, окно 262144,
  локальная GPU, три RPC GPU и 191 GiB RPC RAM;
* `hybrid_ram` — модель не влезает в VRAM, но влезает в локальную RAM;
* `medium_stand` — три GPU и RPC RAM;
* `giant_cluster` — 4 локальных + 8 RPC GPU, большие RAM-узлы;
* `giant_shortage` — тот же кластер, но модель больше VRAM и локальной RAM.

Запуск:

```powershell
go test -tags llama_stub ./internal/layoutplan -run TestLayoutPlanScenarios -v
go test ./internal/layoutplan -run '^$' -bench BenchmarkLayoutPlanScenarios -benchtime=1x -v
```

Контрольные метрики текущего прогона (все сценарии: `ratio_sum=1.0`,
`violations=0`):

| Сценарий | Stage | VRAM units | Local RAM | Remote RAM | VRAM fill |
|---|---|---:|---:|---:|---:|
| small_single_gpu | exact_fit | 33 | 0 | 0 | 56.6% |
| small_rpc_gpu | exact_fit | 41 | 0 | 0 | 79.2% |
| qwen4_like | exact_fit | 41 | 0 | 0 | 67.5% |
| hybrid_ram | partial_offload | 25 | 25 | 15 | 98.8% |
| medium_stand | exact_fit | 81 | 0 | 0 | 85.2% |
| giant_cluster | exact_fit | 129 | 0 | 0 | 41.9% |
| giant_shortage | partial_offload | 82 | 43 | 4 | 99.5% |

Метрики бенчмарка: `vram_units`, `local_ram_units`, `remote_ram_units`,
`vram_fill_pct`, `local_ram_fill_pct`, `remote_ram_fill_pct`,
`gpu_class_pct`, `remote_ram_class_pct`, `gpu_balance_err`, `ratio_sum`,
`violations`. Время `ns/op` — только стоимость расчёта; качество раскладки
оценивается по перечисленным метрикам, а не по скорости.

Сквозной тест `TestR9062_CheckVRAMBuildsTierPlanFromSplitGeometry` проверяет
путь от split-GGUF Qwen4 с типами метаданных `uint16/int8/int16` до
`checkVRAMForModel`: план обязан выставить `TierPlanSet` и VRAM-first без
remote RAM.

## 7. Что намеренно не менялось

* R906.1 `placementPolicy` и `require_full_vram` — без изменений.
* R908-потенциал и выбор узла — отдельный контур, в этот фикс не входит.
* Балансер, профили моделей, API и WebUI не меняют контракты.
* Параллельные слоты (`RuntimeModelSlots`, `maxConcurrentRequests`) — отдельная
  настройка вместимости.
* При неизвестной геометрии старый RPC fallback больше НЕ является путём для
  AUTO `-2`: после R1095 это fail-closed (см. раздел 4). Явные слои оператора
  остаются явными; R909 по-прежнему убирает RPC.
