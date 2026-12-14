# R900 — RAM/VRAM и split-GGUF в планировании загрузки

Дата: 2026-12-14. Статус: первый этап реализован (каталог размеров + RAM-probe +
RAM-fallback в сортировке). Остальное — по списку ниже.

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

## 4. Что ещё нужно (следующие правки)

### P0 — единый planner

Сейчас остаются разные политики:
`placementFitForModel`, `findLeastLoadedOnDisk`, `canLoadModelNow`,
`coldLoadWindowFit`, worker `adaptive_loader`/`auto_offload`.

Нужно:

```text
PlanLoad(artifact, node, window, slots, outputReserve) -> {
  mode: full_gpu | partial_cpu | multi_node_rpc | reject,
  gpu_layers, n_ctx, use_mmap, no_kv_offload,
  weights_gpu, weights_ram, kv, reserve,
  donors[], reason
}
```

и вызвать его из **всех** путей, включая первую загрузку.
`planColdLoadR659` должен работать и для первой загрузки, а не только warm-copy.

### P0 — проверка RPC readiness

Перед «раскладка применена»:

```text
donor.rpcNode.running && listening &&
rpc_proto == master &&
llama_commit == master &&
TCP 50052 reachable
```

Иначе donor не считается; `remote_layers=0` — ошибка, не успех.

### P0 — не считать Qwen4 загружаемой на одну A10

Даже с суммой 35 GB одна A10 (22.5 GB) не вмещает. Планировщик обязан:

- явно выбрать `multi_node_rpc` (A10 + A10) или `partial_cpu`;
- не пытаться `full_gpu`;
- при `multi_node` проверить оба шарда/файлы и свободность обеих A10;
- при `partial_cpu` задать `gpu_layers`, `n_ctx`, mmap и подтвердить RAM.

### P1 — worker получает явный план

Сейчас auto-load уходит с `gpuLayers=0`/`AUTO`; worker сам решает и падает на
CUDA allocation. Балансер должен передать explicit `gpuLayers`, `nCtx`,
`useMmap`, `noKvOffload` из planner, а worker — только валидировать.

### P1 — ошибки и наблюдаемость

- `insufficient_vram`, `insufficient_ram`, `incomplete_split`,
  `rpc_not_ready`, `busy` вместо `gguf_incompatible`;
- в лог/UI: shards, total bytes, vram/ram, kv, reserve, mode, gpuLayers, donors.

### P1 — RAM всегда

- один источник RAM: agent metrics → worker `/api/models` → последний known+Ttl;
- использовать RAM не только как «shortfall + 2 GB», а в полном fit:
  weights_ram + kv_ram + compute + process reserve;
- не отказывать только из-за отсутствия агентской метрики.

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
