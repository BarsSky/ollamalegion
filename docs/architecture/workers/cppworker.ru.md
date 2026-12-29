# cppworker — блок-схема C++-адаптера

**Статус:** архитектурная схема; skeleton адаптера реализован
([native/adapters/cppworker](../../../native/adapters/cppworker/README.md)):
health-алиасы, `/api/version`, opt-in self-registration и opt-in Stage 0 CPU
spike прямого `c/llama.cpp` (smoke на MSVC/MinGW/Linux CPU, CUDA и Vulkan
MSVC), Stage 1a `LlamaEngine` (load/context/tokenize/generation (greedy + optional sampling) на
tiny GGUF), Stage 1b engine service/routes (`/api/tags`, минимальный
`/api/show`, auth load/unload, `/api/generate` non-stream, health), bounded
generation queue/worker thread, AsyncResponse и Stage 2b NDJSON streaming для
`/api/generate` на одном worker. Базовые `/api/chat`, `/v1/chat/completions`
и `/v1/completions` (non-stream/SSE), non-stream и buffered streaming tool
calls, active `/api/cancel`,
usage/reasoning/stop, model-dir inventory и activity snapshots уже есть;
load/queue timeout, pull-профили (disabled/ignoreDefaults/enableReasoning/operatorLoad defaults), создание alias/copy, managed delete (single/split + marker), export manifest и chunked export с HEAD/Range/conditional GET подключены; multi-context слоты slotPlan, worker pool планировщика и parallel MTP на контекст слота подключены; C-bridge batched decode, per-seq MTP verify/rollback, полный RPC/MoE и продвинутые HF/bundle-потоки ещё не подключены; single-sequence MTP и HF search/files/download/pull/cleanup доступны.
MSVC CUDA/Vulkan engine builds и standalone tiny-GGUF smoke (2026-12-27)
выполнены; полные CTest 8/8 в обеих GPU-сборках и Qwen3-4B chat smoke прошли.
Добавлен минимальный
standalone composition root `ol_cppworker` (CLI/env host/port/token, каталог
моделей, engine options; default CTest 4/4 MinGW). **2026-12-27:**
проведена сверка с последними изменениями Go-воркера; parity baseline — §6.1
и [R1118 §0.1](../../plans/2026-12-24-cpp-worker-network.ru.md).
**Общий слой:** [R1119](../../plans/2026-12-24-common-windows-worker-runtime.ru.md).
**Балансер:** не меняется.

## 1. Назначение

Воркер текстового инференса `llama.cpp`: принимает запросы от balancer/клиентов,
управляет моделями, слотами/очередью, батч-декодом, RPC-раскладкой и отдаёт
потоковый ответ. В C++-версии остаётся адаптером внутри общего worker runtime;
сеть/HTTP/JSON/SSE/health/registration — из R1119.

## 2. Блок-схема

```text
                    Balancer / клиенты
                           │ HTTP / SSE / NDJSON
                           ▼
              ┌──────────────────────────────┐
              │ Common runtime (R1119)       │
              │ transport, auth, lifecycle,  │
              │ health, registration, metrics│
              └──────────────┬───────────────┘
                             │
              ┌──────────────▼───────────────┐
              │ cppworker adapter            │
              │ ┌──────────────────────────┐ │
              │ │ API adapters             │ │
              │ │ OpenAI / Ollama / admin  │ │
              │ └────────────┬─────────────┘ │
              │              │ validate      │
              │ ┌────────────▼─────────────┐ │
              │ │ Request pipeline         │ │
              │ │ model select → num_ctx   │ │
              │ │ → need → slotPlan        │ │
              │ │ → BatchedScheduler       │ │
              │ │ → stream/cancel/usage    │ │
              │ └───────┬─────────┬────────┘ │
              │         │         │          │
              │ ┌───────▼───┐ ┌───▼────────┐ │
              │ │ Model     │ │ Engine     │ │
              │ │ manager   │ │ adapter    │ │
              │ │ load/     │ │ C++ /      │ │
              │ │ unload/   │ │ llama.cpp  │ │
              │ │ memfit/HF │ │ CPU/CUDA/  │ │
              │ └───────┬───┘ │ Vulkan     │ │
              │         │     └─────┬──────┘ │
              │ ┌───────▼───────┐   │        │
              │ │ RPC control   │   │        │
              │ │ devices/gate  │   │        │
              │ └───────┬───────┘   │        │
              └─────────┼───────────┼────────┘
                        │           │
        ┌───────────────▼──┐   ┌────▼─────────────────────┐
        │ remote rpc-server│   │ llama.cpp context          │
        │ donors / RPC     │   │ KV, batch, slot states     │
        └──────────────────┘   └───────────────────────────┘
```

## 3. Ответственность

- **Common runtime:** HTTP/1.1, SSE/NDJSON, TLS, auth, лимиты, lifecycle,
  health, metrics, регистрация/heartbeat, общий конфиг/логи.
- **API adapters cppworker:** разбор и валидация Ollama/OpenAI/внутренних
  поверхностей, коды ошибок, usage, streaming-формат, preserve tool calls.
- **Request pipeline:** выбор модели, расчёт `need`, `slotPlan`, очередь,
  BatchedScheduler, приоритет/отмена, drain.
- **Model manager:** список/загрузка/выгрузка моделей, профили, memfit,
  загрузка весов, RPC-раскладка и устройства.
- **Engine adapter:** прямой вызов C++/`llama.cpp`; backend CPU/CUDA/Vulkan;
  device/memory capability; без Go/cgo-шва.
- **RPC:** `rpc-server` (child/remote), version gate, capability и
  несовместимые раскладки; протокол не меняется.
- **Observability:** запросы/слоты/модели/VRAM/RPC; identity.

## 4. Потоки

1. Запрос → common API → cppworker API adapter → валидация и выбор модели.
2. Расчёт контекста/`need` → `slotPlan`/scheduler → слот/очередь.
3. Engine adapter → llama.cpp → токены → SSE/NDJSON; usage и finish_reason.
4. Загрузка модели → memfit/VRAM/RPC plan → engine load → публикация модели.
5. Ошибка/отмена/таймаут → освобождение слота/контекста; клиенту — явный код.
6. RPC donor/мастер — version/capability gate; несовместимый состав — ошибка.

## 5. Go→C++

| Go-состав | Роль в C++ |
|---|---|
| `cmd/cppworker` (handlers, model manager, registration) | API адаптеры и cppworker adapter |
| `internal/cppbackend` | model manager + scheduler + engine adapter |
| `internal/slotplan` | slotPlan/scheduler (адаптер) |
| C bridge + `llama.cpp` | engine adapter (нативно, без C ABI-шва) |
| RPC-код/`rpc-server` | RPC control/child/remote; version gate |
| `internal/cppbackend` HF/модели | model manager/download (общий download опционально) |
| `internal/agent`/metrics | общий observability + встроенный agent при наличии |
| `pkg/version`/identity | common identity |

## 6. Тесты и приёмка

- Conformance API/stream/usage/cancel против Go-воркера; tool calls/reasoning.
- `slotPlan`/очередь/батч/отмена/длительные запросы; регрессия R1101/R1114.
- Загрузка/выгрузка/ошибки/память; CPU/CUDA/Vulkan; RPC master/donor/версии.
- R1115 MoE/MTP — только при подтверждённом capability backend.
- Go-воркер остаётся fallback до приёмки; balancer-контракт не меняется.

## 6.1. Parity baseline после проверки Go-воркера (2026-12-27)

Перед следующим этапом native-порта учтены последние изменения Go-воркера;
полный разбор — [R1118 §0.1](../../plans/2026-12-24-cpp-worker-network.ru.md).

- **OperatorLoad/capability:** operator-only `moeCacheMib`, `moeCacheCpuShare`,
  explicit `grammar`, `format`, `logit_bias`, sampling penalties/min_p/typical_p,
  generate template/system/raw и
  operator_load-поля карточки для Ollama;
  native: nCpuMoe/moeCache
  применены, split-shard path
  нормализуется в первый shard, inventory группирует части и суммирует размеры,
  MTP и advisor
  memory-fit ещё нет; `/api/models` — `operator_load`, `planned`, `applied`,
  `load_capabilities`, `expert_count`, `nextn_predict_layers`, `mtp_stats`;
  `/api/models/files` — capability после ленивого header;
  `/api/v1/cppworker/operator-load/advice` — рекомендация без автоприменения.
- **MTP:** helper target/draft + per-seq verify/rollback; R1167–R1195;
  parallel MTP default-on для `nextn>0` с явным opt-out; R1193
  reasoning-budget блокирует MTP-тик; R1194 полный Qwen4-прогон RPC +
  parallel MTP + slotPlan + MoE cache + nCpuMoe; draft reserve и
  `mtp_stats`; fail-closed без MTP-слоя.
- **RPC:** build/proto gate, `rpc_servers`/`rpc_excluded` в capacity/plan;
  feature negotiation отсутствует; role/donor/`rpc_server` честно отдаются.
- **Backend exclusion (R1196–R1217):** контракт балансера
  `observed`/`eligible`/`reserved`; воркер не владеет `disabled` и не
  фильтрует глобальную доступность, а отдаёт identity/role/donor/RPC/capacity.
- **Protocol/chat (R1124/R1126):** data-driven `<SPECIAL_n>`, `/rpc-server/log`
  summary, профиль/reasoning-default вместо model-specific env, единый chat
  parser; R1123 usage/counts доходит до call-ledger балансера.
- **Native status:** Stage 2b+; 79 маршрута. Реализованы load/reload/unload/cancel, pull-профили с owner/disabled/ignoreDefaults/operatorLoad/enableReasoning defaults, alias create/copy/delete, managed delete single/split с `.deleted.json` marker, `/api/models/export/manifest`, chunked `/api/models/export` с HEAD/Range/If-Range/ETag/304, локальный `/api/models/import`, `/api/models/files`/refresh, карточки `/api/models`/`/api/model`/`/api/tags`/`/api/show` с digest/details/alias parent_model, `/api/ps`, `/api/gpu` ggml device telemetry, activity/metrics, debug/last-prompt (stream и non-stream) и diagnostics ZIP bundle, chat/OpenAI/SSE/tools/reasoning/usage/stop, sampling controls, embeddings, tokenize и operator-load advice. Multi-context классы slotPlan, пул слотов планировщика и parallel MTP на контекст слота подключены; остаются C-bridge batched decode, per-seq MTP verify/rollback, локальный RPC server child/полный proto, HF bundle/advanced flows (search/files/download/pull/cleanup реализованы через WinHTTP) и часть Go-parity; Docker engine восстановлен 2026-12-28; multiarch-сборка `r1134` для `75;86;120` завершена, parity smoke native vs Go `gpu-r1134` (with tools) прошёл; актуальный baseline — `gpu-r1256`, parity против него также PASSED; R1253 nested tool-arg coercion и R1254/R1255 unloading state/409 теперь покрыты native. R1234: native отдаёт `build_identity_digest`/`workerIdentityDigest`; R1218: `/api/v1/cppworker/flags` и stable operator error-code; R1219 `mtpMaxDraft`; structured chat parser теперь покрывает no-tool и tool ходы, с native fallback.
  Conformance — golden/contract против Docker-воркера; Go-воркер fallback.

## 7. Открытые вопросы

- Объём API adapters, переносимых из Go без изменения поведения.
- Порядок поддержки RPC/слотов относительно базового inference.
- Какие agent/метрики входят в common, а какие остаются в адаптере.

Подробный план реализации: [R1118](../../plans/2026-12-24-cpp-worker-network.ru.md).
