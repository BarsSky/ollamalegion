# R900 — RAM/VRAM и split-GGUF в планировании загрузки

Дата: 2026-12-14. Статус: первый этап реализован (каталог размеров + RAM-probe +
RAM-fallback в сортировке); R973–R975 закрыли коды ошибок и лог/ошибки, R981 —
точный KV из загруженной копии при отсутствии каталога, R982 — последний план
загрузки в диагностике WebUI, R983 — TTL-фолбэк последней известной RAM,
R988 — RAM-резерв compute/process в частичном плане, R993 — RAM-fallback в
placementFit. Решение 2026-12-20: транспорт P2 — llama.cpp RPC (вариант A);
R1013 — sharded-fit и маршрутизация на мастера используют RPC-роли
main+donor как fallback без ручной таблицы `backendGroups[]`; R1014 —
готовность транспорта (RPCEnabled мастера и running/listening донора) входит
в это решение; стенд A10+A10
для живой multi-node проверки Qwen4 пока недоступен. Остальное — по списку ниже.

## 1. Живые факты A10/Qwen4

```text
Qwen4 shards: 23 GB + 12 GB ≈ 35 GB
model_size_mb в логе балансера: 22568  ← НЕ полная модель
need_mb: 23696
A10-126 total VRAM: 22502 MB
A10-126 free VRAM: 20441 MB
A10-126 RAM free: 77190 MB
```

В момент Qwen4 (`06:36`) оба A10 были свободны:

```text
06:33:25 cppworker-gpu loaded_models=0
06:33:10 A10-126 loaded_models=0
06:41:54 A10-126 загрузил Qwen3.8
06:58:57 cppworker-gpu загрузил Qwen3.8
```

Qwen3.8 загрузились **после** неудачной Qwen4.

## 2. Найденные слои

### 2.1. Worker знает сумму shards, balancer — нет

- `internal/cppbackend/split_gguf.go` `mergeSplitGGUFModels`:
  суммирует SizeBytes, Path = первый shard, SplitParts/Complete/Paths.
- `internal/cppbackend/backend_load.go` R860 использует сумму.
- `cmd/cppworker/handlers_model_dir.go` `/api/models/files` уже отдаёт
  `sizeBytes`, `splitParts`, `splitPartsPresent`, `splitComplete`,
  `splitPartPaths`.
- **Balancer** `model_catalog.go` парсил только `name`; `getModelSizeBytes`
  смотрел только профиль/загруженную модель. Для незагруженной split-модели
  размера не было, поэтому fit/сортировка работали по одному файлу или 0.

### 2.2. RAM-планирование есть, но не на всех путях

- `backend_ram_fit.go` R787 — RAM fallback (mmap + System.MemoryFree + 2048 MB).
- `availability_first.go` `canLoadModelNowR493` вызывает R787.
- `cold_load_placement.go` `coldLoadWindowFitR659` вызывает R787.
- Но:
  - `planColdLoadR659` работает только если модель уже загружена где-то
    (`modelLoadedSomewhereR493`) — для **первой** загрузки он не вызывается;
  - `placementFitForModel` — только VRAM;
  - `orderCandidatesByVramFit` — только VRAM;
  - `findLeastLoadedOnDisk` — только VRAM;
  - `getModelSizeBytes` мог вернуть 0/первый shard, из-за чего R787 не получал
    корректный shortfall.
- `backendRamFreeMBR787` брал только `System.MemoryFree` из агентских метрик.
  Сразу после старта узла этой метрики может не быть — RAM 77 GB выглядела
  «неизвестной».

### 2.3. Донор-A10 был свободен, но RPC не готов

```text
EnsureRPCLayout: применена backend=A10-126 servers=["cppworker-gpu:50052"]
R882: донор запрошен, но слоёв ему не досталось, remote_layers=0
```

У `cppworker-gpu`: `rpc_enabled=false`, `CPPWORKER_RPC_SERVER_ENABLED` пуст.
Балансер не проверил `running/listening` до «применения» раскладки.

### 2.4. Ошибки классификации

```text
reason=gguf_incompatible
```

При фактическом `unable to allocate CUDA0 buffer` (OOM). Это должно быть
`insufficient_vram`/`insufficient_ram`, а не «несовместимый GGUF».

## 3. Что реализовано в этом этапе

### 3.1. Каталог хранит артефакт

`model_catalog.go`:

- `catalogModelMeta{Name, SizeBytes, SplitParts, SplitPartsPresent,
  SplitComplete, Architecture, NLayers}`;
- `fetchBackendModelCatalog` читает все эти поля из `/api/models/files`;
- `storeEntries` сохраняет их;
- `sizeForModel` берёт максимальный полный размер;
- `splitCompleteForModel` — отдельный предикат.

### 3.2. getModelSizeBytes учитывает сумму shards

`proxy_timeout.go`:

- Tier 0 — каталог (`sizeForModel`);
- Tier 1 — профиль, но **не меньше** каталога;
- Tier 2 — загруженная модель.
- Для Qwen4 каталог теперь даст ~35 GB, а не 22568 MB.

### 3.3. RAM-probe при отсутствии агентской метрики

`backend_ram_fit.go`:

- если `System.MemoryFree` нет, запрашивает `GET /api/models` воркера;
- читает `available_ram_mb`, `total_ram_mb`, `available_vram_mb`, `max_n_ctx`;
- кэш 15 с;
- это позволяет учитывать RAM сразу после старта, не ожидая heartbeat.

### 3.4. RAM-fallback в сортировке кандидатов

`orderCandidatesByVramFit`:

- если free VRAM < need, но `ramFallbackAllowsLoadR787` разрешает
  (mmap + RAM), узел остаётся `fits`, помечается `ram`;
- лог `R787` с shortfall/RAM/source.

### 3.4a. Явный первый план загрузки

`load_plan.go` + вызов в `ensureModelLoadedOnBackend`:

- `planLoadR900(size, nLayers, freeVRAM, freeRAM, ctx)` возвращает
  `full_gpu | partial_cpu | reject`;
- full GPU считается с запасом 5% на 8k окне и до 15% на 131k (KV растёт с
  окном, а не фиксирован);
- partial явно считает `gpuLayers`, оставляя запас VRAM и требуя RAM с
  коэффициентом 0.8;
- `planLoadR900WithLayout` использует общую VRAM мастер+доноры, только если
  воркер отчитался `rpc_enabled`/`rpc_servers_active`, а доноры прошли
  readiness; тогда full-план получает режим `multi_node_rpc`;
- auto-load при partial передаёт воркеру **явный `gpuLayers`** и (если окно не
  задано) `contextPerSeq=8192`, вместо `AUTO`/`gpuLayers=0`;
- при reject возвращает ошибку с числами, не доводя до CUDA OOM;
- неизвестные nLayers или RAM не дают выдумывать план.

### 3.4b. RPC readiness до «раскладка применена»

`rpc_readiness.go` + `rpc_layout_guard.go`:

- TCP-проба донора дополняется проверкой `metrics.RPCNode`;
- если воркер отчитался `running=false`/`listening=false`, донор исключается
  из `alive` и попадает в `dead` с WARN;
- `known=false` (старый образ/нет телеметрии) не блокирует;
- занятый донор с фактическими слоями остаётся живым (R885).

### 3.4c. WebUI диагностики

`diagnostics.js`/`pages.css`:

- каждый блок (кроме вводного) получил кнопку сворачивания
  `aria-expanded` + `aria-controls`;
- состояние хранится в `localStorage` (`diag.collapsed.<id>`);
- плавающая кнопка `diagScrollFab` «Вниз» → у низа «Вверх»,
  `IntersectionObserver`-независимая (scroll/rAF), `prefers-reduced-motion`,
  `safe-area-inset-bottom`, скрыта вне активной страницы/без прокрутки;
- ключи `diag.collapse/expand/scroll_down/scroll_up` в ru/en.

### 3.4d. Reasoning budget alias

`reasoningBudgetEnvR784` теперь читает `CPPWORKER_REASONING_TOKEN_BUDGET`,
а при его отсутствии — ненулевой `CPPWORKER_REASONING_BUDGET`. Раньше compose
передавал второе имя, а R784 его не видел; 0 из soft-настройки по-прежнему
означает «без лимита» и не включает принудительное закрытие.

## 4. Что ещё нужно (следующие правки)

### P0 — свести все пути к одному planner

`planLoadR900` уже используется в auto-load, но остаются отдельные политики:
`placementFitForModel`, `findLeastLoadedOnDisk`, `canLoadModelNow`,
`coldLoadWindowFit`, worker `adaptive_loader`/`auto_offload`.
Их нужно перевести на тот же результат (или явно оставить как справочные, без
права менять план).

- R993 (2026-12-20): `placementFitForModel` теперь учитывает RAM-fallback
  (mmap + shortfall + 2 GB) по метрикам агента и помечает такие бэкенды
  `RAMFallbackBackends`; `resolveAutoStrategy` пишет `RAM-fallback: N` в
  reason. R994: `findLeastLoadedOnDisk` (холодный старт 3c) использует ту же
  проверку `ramFallbackAllowsFromMetricsR994` без сетевых проб. R995: общая
  формула применена и в R787, а placementFit/холодный старт читают RAM через
  `backendRamFreeCachedR995` (агент → cached probe, без сети под p.mu).
- R1011 (2026-12-20): аудит оставшихся путей. `planLoadR900` — auto-load;
  `placementFitForModel`, `findLeastLoadedOnDisk`, `canLoadModelNowR493`,
  `orderCandidatesByVramFit`, `coldLoadWindowFitR659`, `backend_rejections`,
  `capacity_snapshot` используют R787/общую проверку; worker
  `adaptive_loader`/`auto_offload` — отдельный бинарник на `memfit` (общие
  KV-таблицы). В пределах балансера сведение закрыто; остаются живая
  multi-node Qwen4 и выбор транспорта для P2.

`planColdLoadR659` по-прежнему требует warm-copy; для первой загрузки теперь
работает load_plan_r900, но два планировщика должны быть сведены в один.

### P0 — multi-node Qwen4: осталась живая проверка

`planLoadR900WithLayout` выбирает `multi_node_rpc`, если общая VRAM
мастер+доноры + RPC readiness даёт full-план. Нужно проверить на A10+A10:
- оба Qwen3.8 выгружены;
- оба shard'а доступны;
- `remote_layers>0`;
- `n_ctx=8192`, затем 32768.
Без живой проверки это ещё не доказанный multi-node.

### P1 — полный KV в плане

Сейчас KV-запас — 15% весов + 512 MB. Использовать `coldLoadGeometryR659` /
KVPlan, когда модель уже где-то загружена, и catalog-геометрию для первой.

- R981 (2026-12-20): если каталог не отдал KVPlan, а модель уже загружена,
  план берёт геометрию `coldLoadGeometryR659` и строит `KVPlan` через
  `kvPlanFromLoadedProfileR900`; для первой загрузки без каталога остаётся
  процентный fallback 15% + 512 MB.

### P1 — ошибки и наблюдаемость

- `insufficient_vram`, `insufficient_ram`, `incomplete_split`,
  `rpc_not_ready`, `busy` вместо `gguf_incompatible`;
  - R973 (2026-12-20): сделаны `insufficient_vram` (CUDA/VRAM-маркеры) и
    `insufficient_ram` (явные RAM-маркеры) в классификаторе `cppworker`;
    общие OOM без ресурсного маркера остаются `insufficient_resources`.
    Балансер показывает разные тексты для VRAM и RAM (`balancer.load_failure.*`).
  - R974 (2026-12-20): добавлены `incomplete_split` (split + missing/incomplete),
    `rpc_not_ready` (rpc + not ready/refused/unavailable) и `busy` (busy/active
    queries); для каждого есть RU/EN-сообщение балансера. Классификация по
    текстовым маркерам; реальные живые случаи ещё нужно подтвердить.
- в лог/UI: shards, total bytes, vram/ram, kv, reserve, mode, gpuLayers, donors;
  - R975 (2026-12-20): в лог `R900: load plan` добавлены `size_bytes`,
    `split_parts`/`split_parts_present`/`split_complete`, `rpc_ready`, `donors`;
    сообщение reject теперь содержит mode, gpu_layers, kv_margin, rpc_ready и
    donors. Каталог отдаёт `splitInfoForModel`.
  - R982 (2026-12-20): последний план загрузки (после R973–R975) виден в
    WebUI → Диагностика → «Последний план загрузки» и в `/api/v1/diag/summary`
    (`last_load_plan`); показаны шарды, веса/размер, VRAM/RAM, KV/резерв,
    режим/слои, доноры, RPC и причина.
  - R997 (2026-12-20): `load_plan_history` (последние 10 планов, новые первыми)
    в `/api/v1/diag/summary`; WebUI показывает историю отдельной таблицей под
    последним планом, копируемый JSON включает обе части. Сравнение планов
    (diff) остаётся на будущее.

### P1 — RAM всегда

- один источник RAM: agent metrics → worker `/api/models` → последний known+Ttl;
  - R983 (2026-12-20): последний успешный worker-probe (`available_ram_mb`)
    используется до 60 с, если свежий probe/агентская метрика недоступны;
    просроченный или неуспешный снимок не считается known RAM.
  - R995 (2026-12-20): placementFit и холодный старт 3c берут RAM через
    `backendRamFreeCachedR995` (агент → cached probe без сетевой пробы), а
    R787 использует ту же общую формулу.
  - R996 (2026-12-20): `backendRamFreeMBR787` сначала проверяет cached probe,
    и только затем идёт в сеть; порядок источников RAM одинаков для всех
    fit-путей.
- использовать RAM не только как «shortfall + 2 GB», а в полном fit:
  weights_ram + kv_ram + compute + process reserve;
  - R988 (2026-12-20): частичный план R900 считает
    `CPU-веса + KV + 2048 MB` резерва compute/process; RAM-fallback R787
    (`shortfall + 2 GB`) остаётся отдельным консервативным путём.
- не отказывать только из-за отсутствия агентской метрики (R900 probe есть,
  R983 добавил TTL-фолбэк).

## 5. Тесты

Добавлены:

```text
TestR900_SplitGGUFSizeUsesAllShards
TestR900_IncompleteSplitIsNotLoadable
TestR900_GetModelSizeUsesCatalog
```

Нужны:

- split 23+12 → 35 и отказ для complete=false;
- профиль не занижает сумму;
- RAM известна/неизвестна, direct probe;
- A10 20 GB + RAM 77 GB → partial_cpu;
- A10 + A10 → multi_node, но только после unload Qwen3.8;
- busy/active donor не выбирается;
- incomplete split не загружается;
- ошибки классифицируются;
- planner logs same numbers in UI.
