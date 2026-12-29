# R1118 — C++ cppworker: адаптер, планировщик и паритет с Go-воркером

**Дата:** 2026-12-24. **Статус:** предложение/план; первый skeleton адаптера
(health-алиасы, `/api/version`, self-registration) создан под общим слоем
R1119. Stage 0 CPU/CUDA/Vulkan link/API/device-visibility spikes выполнены:
`c/llama.cpp` напрямую, CPU — MSVC/MinGW/Linux WSL, CUDA — MSVC 19.44 + CUDA
13.3.33, Vulkan — MSVC + Vulkan SDK 1.4.328.1. Stage 1a: native `LlamaEngine`
load/context/tokenize/greedy-generation реализован и проверен на tiny synthetic
GGUF (52 KB, generated) под MSVC и MinGW. Stage 1b: engine service подключён к
адаптеру, добавлены `/api/tags`, `/api/show`, `/api/models/load|unload`,
`/api/generate` (greedy non-stream) и engine health. Stage 2a: bounded
generation queue/worker thread/AsyncResponse; Stage 2b: NDJSON streaming для
`/api/generate` на том же одном worker. Базовые текстовые `/api/chat` и `/v1/chat/completions`
(template/fallback, non-stream/NDJSON/SSE) уже есть; OpenAI `/v1/completions`,
reasoning, active cancel, usage, non-stream и buffered streaming tool calls
теперь тоже есть; дополнительно реализованы cancel_load, pull-профили,
operatorLoad/enableReasoning defaults, alias/copy/delete, managed delete,
export manifest и chunked export с HEAD/Range/conditional GET, last-prompt.
Slots/slotPlan, RPC, MoE/parallel MTP, HF bundle/advanced и полный R1124/R1126 ещё не
реализованы; локальный `/api/models/import` добавлен. Vulkan
требует build-time FetchContent Shaderc/glslang/SPIRV (сеть/кэш); runtime
нужен системный Vulkan loader/ICD. Направление: полный C++-воркер вместо
Go-воркера + C ABI-моста. **2026-12-27:** проведена сверка с последними
изменениями Go-воркера; native parity-требования — §0.1. Добавлен минимальный
standalone composition root `ol_cppworker` (CLI/env host/port/token, model
catalog, engine options); default CTest 4/4 MinGW; локальный opt-in suite:
CUDA/Vulkan 8/8, MSVC engine/routes/async 3/3, worker-runtime 11/11;
2026-12-28 Docker engine восстановлен (data disk detached); multiarch-сборка
`r1134` для `75;86;120` завершена (`cppworker:gpu-r1134`, `cppworker:r1134`,
`balancer:r1134`, `webui:r1134`, `agent:r1134`); `.dockerignore` исключает
`native/**/build*` (коммит `5d0d0c8d`). Parity smoke native vs Go `gpu-r1134`
(with tools) PASSED. Актуальный проверенный baseline на 2026-12-28 —
образы `r1252`: parity smoke native vs `cppworker:gpu-r1252` (with tools)
также PASSED; см. §0.2. После изменения reasoning-default (`include_reasoning=false`)
parity smoke против `gpu-r1252` повторно прошёл; native CUDA target пересобран.
После soft-prompt/reasoning/identity изменений полные MSVC CUDA и Vulkan CTest
наборы прогнаны заново: 8/8 each. После context-continuation/KV-prefix изменений
CUDA/Vulkan CTest снова 8/8 и parity smoke против `gpu-r1252` PASSED.
**2026-12-29 (после паузы):** проверены R1253–R1256; актуальный baseline —
`gpu-r1256`; native-vs-Go parity PASSED. Native R1253 nested tool-arg coercion,
R1254/R1255 unloading state/409 and `ggml-rpc-server` build target добавлены;
13.34 CPU/Vulkan smoke и RPC layout (D-drive Qwen3 + 13.34 Vulkan donor) PASSED.
См. §0.3.

**Общий слой:** сетевой runtime, HTTP/JSON/SSE, lifecycle, регистрация и
общие job-примитивы для всех воркеров вынесены в
[R1119](2026-12-24-common-windows-worker-runtime.ru.md). R1118 — первый
адаптер/потребитель; Boost-политика и общий runtime-контракт определяются в
R1119. Ниже описана cppworker-специфика. Блок-схема:
[cppworker](../architecture/workers/cppworker.ru.md).

**Связь с другими планами:**
[R1117](2026-12-24-gpu-backend-cuda-vulkan.ru.md) — backend-абстракция и
CUDA/Vulkan/CPU; [R1119](2026-12-24-common-windows-worker-runtime.ru.md) —
общий C++ runtime всех воркеров; [R1116](2026-12-24-native-install-offline-updates.ru.md) —
упаковка/нативная установка. План не привязан к конкретной машине, карте или
модели.

## 0.1. Последние изменения Go-воркера — native parity baseline (2026-12-27)

Перед следующим этапом сверены R1115 (MTP/operator/RPC), R1124/R1126
(chat parser/special tokens/profile/RPC log), R1123 (usage ledger) и
R1196–R1217 (backend exclusion). Go-воркер остаётся эталоном; native-порт
обязан воспроизвести:

- **OperatorLoad/capability.** `moeCacheMib`, `moeCacheCpuShare`, `nCpuMoe`,
  `mtp` — только operator-only профиль/админ-load, не inference-тело.
  `/api/models`: `operator_load`, `operator_load_planned`,
  `operator_load_applied`, `load_capabilities`, `expert_count`,
  `expert_used_count`, `nextn_predict_layers`, `mtp_stats`; `/api/models/files`
  — те же capability после ленивого header; `/api/v1/cppworker/operator-load/advice` — рекомендация без автоприменения. Гейты
  `enableMoECache`/`enableNCPUMoe`/`enableMTP`/`operatorLoadShadow` — Config/API/
  runtime overrides; R1144 учитывает host experts в fit; `overrideTensors`
  не конфликтует с `nCpuMoe` молча.
- **MTP.** R1142/R1143 helper (target/draft, verify/rollback, streaming);
  R1167–R1184 per-seq/parallel foundation, batched verify, nonstream через
  BatchedScheduler, sampling/seed, slotPlan и `ContextPerSeq`; R1189 parallel
  MTP default-on для `nextn>0`, explicit opt-out
  `CPPWORKER_ENABLE_MTP_PARALLEL=0`; R1193 reasoning-budget блокирует MTP-тик;
  R1194 полный Qwen4 RPC + parallel MTP + slotPlan + MoE cache + nCpuMoe;
  R1195 память draft. Нативный порт не должен использовать C-мост как
  обязательный слой и обязан сохранить per-seq checkpoints/rollback.
- **RPC.** R1138/R1151: build/proto gate, `rpc_servers`/`rpc_excluded` в
  capacity/plan; per-feature negotiation не вводится; неизвестный build/proto
  исключается, а не silently fallback. Role/donor и `rpc_server` публикуются
  честно; native worker не решает за балансер, какой donor eligible.
- **Backend exclusion.** R1196–R1217 — контракт балансера
  (`observed`/`eligible`/`reserved`, shadow, `rpcServers`, drain,
  `LB_BACKEND_DISABLED_SCOPE=selection` как rollback). Воркер не получает
  `disabled` как локальную true/false модель; native обязан отдавать
  identity/role/donor, RPC-server состояние и capacity evidence, а не
  фильтровать глобальную доступность.
- **Model protocol/chat.** R1124/R1126–R1129: data-driven фильтр
  `<SPECIAL_n>` по словарю/шаблону, `/api/v1/cppworker/rpc-server/log` с
  summary busy/idle/unavailable/down, профиль/reasoning-default вместо
  model-specific env, единый структурный chat parser с legacy-fallback; R840
  и глобальный chat-template override не возвращаются. R1123: usage/counts
  воркера доходят до call-ledger; generic `/api/chat` context optimizer —
  сторона балансера, не Cline-эвристика в core.
- **Текущий native baseline (по README):** Stage 2b NDJSON streaming для
  `/api/generate` на одном worker; `/api/tags`, минимальный `/api/show`,
  `/api/models/load|unload`, loaded-only `/api/models` с GGUF geometry,
  `/api/ps` (digest, architecture, parameter size/quantization, weights-only
  `size_vram`), `/v1/models`, `/api/info` (подмножество: identity/engine/
  loadedModels/uptime, без GPU/net/perf), `POST /api/show`, базовый текстовый
  `/api/chat` (template/fallback, non-stream/NDJSON) и `/v1/chat/completions`
  (OpenAI JSON/SSE) и `/v1/completions` (text/SSE), а также
  `/api/models/load-with-params` (subset: gpuLayers/contextSize/contextPerSeq/
  batchSize/parallel/nThreads/flashAttn/useMmap/kvCacheType),
  `/api/models/reload` (тот же subset с наследованием текущих параметров),
  `/api/tokenize` (exact при loaded модели,
  иначе labelled estimate) и `/api/cancel` (active + matching queued generation
  по all/model/user/id); non-stream disconnect и load/queue timeout добавлены;
  cancel_load добавлен;
  reasoning output split (thinking/reasoning/reasoning_content, streaming) и
  output-level `think`/`reasoning_effort`/`chat_template_kwargs.enable_thinking`;
  non-stream и buffered streaming tool calls уже есть (embedded template;
  JSON/XML fallback); нет полного структурного parser, prompt-template
  `enable_thinking` для моделей без embedded Jinja (common templates
  подключён), multi-slot, RPC, MoE/MTP,
  полного model lifecycle.
  Go-воркер остаётся fallback и reference; parity-тесты должны быть
  golden/contract против Docker-воркера.


## 0.2. Re-baseline R1218–R1252 (2026-12-28)

Последние изменения проекта R1218–R1252 проверены против native-плана. Новый
Go/Docker baseline — **`gpu-r1252`** (commit `d1b50f91`); native parity smoke
(with tools) против него PASSED. Влияние на нативный код/архитектуру:

- **R1218 request identity/load state/operator gates.** Новые `code` в ошибках
  operator-load (`operator_gate_disabled`/`operator_load_invalid`), effective
  gates в flags snapshot, `state="failed"` без ghost-loading строки,
  request/session identity — это контракт балансера/Go-воркера. Native уже
  отдаёт loading/failed progress и теперь стабильные error-code в
  operatorLoad-ответах (MTP-enable → `operator_gate_disabled`, остальные
  operatorLoad-ошибки → `operator_load_invalid`); flags/diagnostics snapshot
  и request/session identity остаются на стороне балансера/открыты.
- **R1219 MTP draft depth.** `operatorLoad.mtpMaxDraft` (1..16) допустим
  только при `mtp=true`; Go дефолт — 3. Native MTP пока не реализован
  (`mtp=true` → 400). Native уже разбирает и валидирует `mtpMaxDraft`
  (1..16, только при `mtp=true`) и возвращает Go-совместимые ошибки; реальное
  применение draft-depth и отображение в advice — открытая задача Stage 4.
- **R1220 / AGENTS P-9 standard-surface fidelity.** Запрещено терять
  стандартные поля (`reasoning_content`/`thinking`, `refusal`, `annotations`,
  `content`, `tool_calls`) на buffered/direct/stream/non-stream путях;
  клиент-специфичные обходы — только в явном адаптере. Native direct-пути
  сейчас сохраняют reasoning, но нужна единая матрица одной фикстуры по всем
  путям (OpenAI и Ollama), особенно tools+reasoning.
- **R1221–R1235 model operations/progress/identity.** История завершённых
  операций, `applyId`, progress/terminal progress, worker identity digest и
  диагностика принадлежат balancer/WebUI, но native обязан отдавать
  `build_identity_digest` в identity surfaces и `workerIdentityDigest` в
  self-registration (R1234). Это добавлено в адаптер/registration и покрыто
  MinGW adapter/registration тестами. Standalone root теперь читает
  `--identity-file`/`IDENTITY_FILE`/`/app/identity.json`, копирует поля и
  считает SHA-256 по raw-байтам манифеста; smoke `/api/info` и `/api/version`
  прошёл. Dirty-marker и diagnostics bundle остаются задачами упаковки.
- **R1236/R1237/R1252.** Rename `cppbackend`-файлов, bridge parity test для
  `mtp_helper`, разбиение GGUF-модулей R628 и structure guard — это Go/WebUI
  refactor. Native llama.cpp/GGUF-парсер не меняется; native build trees
  исключены из R628 guard и `.dockerignore`; parity после R1252 подтверждён.
- **R1238 dirty build identity.** Build identity получил суффикс `-dirty` для
  tracked-модификаций. Native composition root должен передавать этот признак
  при упаковке (сейчас identity fields задаются только вызывающим кодом).
- **R1239/R1240/R1241/R1250/R1251.** WebUI loading-row, LoadOperation/session
  alias, batched telemetry, measurement pool и Monitor badge — balancer/WebUI
  и Go-batched-scheduler. Native не имеет batched/slots; для Stage 3 нужно
  повторить телеметрию и слоты, но немедленного изменения direct-engine нет.
- **R1234 в native (сделано):** `CppWorkerBuildIdentity::identity_digest`
  выводится как `build_identity_digest`; registration config
  `worker_identity_digest` даёт `workerIdentityDigest` с fallback на identity.
  MinGW CTest 4/4 (adapter/reasoning/cli/registration) прошёл.
  Остаются: чтение identity-файла/SHA-256 в standalone root и полный
  diagnostics bundle.

### Native checklist по re-baseline

- [x] R1234: native fields `build_identity_digest` / `workerIdentityDigest`
  добавлены и покрыты adapter/registration тестами.
- [x] R1252: parity smoke native vs `gpu-r1252` (with tools) PASSED.
- [x] R1218: стабильные `code` для operator-load ошибок
  (`operator_gate_disabled`/`operator_load_invalid`) + route tests.
- [x] R1218: `/api/v1/cppworker/flags` snapshot (env/effective gates/models/version)
  + stable operator error codes; native diagnostics ZIP bundle now exposes
  info/flags/env/last-prompt. Go log/crash/RPC rings remain open.
- [x] R1219: native parsing/validation `mtpMaxDraft` (1..16, requires
  `mtp=true`); route tests cover requires/range/unsupported-MTP. Native MTP
  helper execution is now wired for MTP-capable models (single-sequence,
  opt-in); Qwen4-35B-A3B manual smoke loaded with `mtp=true` and generated one
  token. Parallel/default-on MTP and MTP advice remain open.
- [x] R1220/P-9: matrix direct/buffered/non-stream/auto-stream для OpenAI и
  Ollama, включая tools+reasoning. `tests/surface_matrix.py` PASSED across
  Ollama/OpenAI non-stream+stream (`echo {"x":1}` identical); buffered
  (`CPPWORKER_TOOLS_STREAM_CONTENT=0`) PASSED; balancer auto-stream
  (`LB_OPENAI_AUTO_STREAM=true`) returned 200 JSON for plain and tools+think.
- [x] R1231/R1234: identity-file manifest loader + SHA-256 digest в
  composition root; adapter/registration и CLI smoke прошли.
- [x] R1238: identity manifest preserves the build-identity `-dirty` commit
  stamp (loader + adapter test); native diagnostics bundle now exists.
- [ ] R1221–R1235: operation history/applyId/progress parity там, где native
  отдаёт model lifecycle; balancer-owned поля не дублировать в engine.

## 0.3. Re-baseline R1253–R1256 (2026-12-29)

Проверены изменения Go-воркера/балансера, внесённые во время паузы (коммиты
`bf73da37`, `ae4035be`, `d2e57347`, `c86a1e51`, `7af19fe6`, образы `r1256`):

| Изменение | Влияние на native | Действие |
|---|---|---|
| R1253 nested tool schema coercion | native parser boundary не валидировал/приводил вложенные `anyOf`-поля | добавлен `tool_args_coercion.hpp`; coercion во всех tool-result путях (stream/non-stream, Ollama/OpenAI), unit-тесты и live tool call с целым `start_line: 3` |
| R1253 monitor/truncation/WebUI | не native-поверхность (balancer/WebUI) | native `requested_n_ctx` в truncation-уведомления не добавляет; balancer ownership сохраняется |
| R1254 save MoE/MTP without reload | native config/update меняет только runtime env gates и не перезагружает модель | отдельного reload-действия не требуется |
| R1254 unload serialization/VRAM accounting | native уже сериализует load/unload через scheduler admin gate + engine operation mutex; состояние unload не было видно | добавлено `EngineService::unloading`; `/health`/`/api/models`/`/api/show` отдают `unloading`; после engine reset состояние снимается |
| R1255 409 during unloading | native возвращал общий `admin busy`/мог блокироваться | load/load-with-params/reload/unload проверяют `is_unloading()` и возвращают 409 `{error:"model is currently unloading",code:"model_unloading",retryAfterMs:2000,hint:...}` |
| R1256 batched prefill chunk cap | native batched scheduler отсутствует | не применяется до реализации multi-slot/batched; зафиксировано как обязательный вход в будущий scheduler |
| Новый baseline `gpu-r1256` | parity smoke против `gpu-r1256` (with tools) PASSED; RPC donor target `ggml-rpc-server` добавлен в native build | `ggml-rpc-server` Vulkan собран; 13.34 donor + D-drive model RPC layout: load 200, chat 200 |

Проверки: CPU/CUDA/Vulkan CTest **8/8**, MinGW **4/4**, native-vs-`gpu-r1256`
parity **PASSED**; 13.34 CPU/Vulkan native-only smoke **PASSED**; RPC layout
(donor `ggml-rpc-server` Vulkan on 13.34 + Qwen3 on local D): load/chat 200.
13.34 donor process and temp files cleaned after the test.

- 2026-12-29 (round 511): scheduler activity ages + `/api/info` in-flight age/
  oldest fields added.
- 2026-12-29 (round 510): latest 13.34 CPU/Vulkan native-only smokes PASSED;
  temp artifacts cleaned.
- 2026-12-29 (round 508/509): parity harness diagnosed: Go load is async 202;
  clean CPU Go + readiness polling PASSED. Previous transient failures matched
  async load/GPU contention, not native mismatches.
- 2026-12-29 (round 507): `/api/info` adds `load_claims` during load/reload
  (R303 shape).
- 2026-12-29 (round 506): `/api/info` adds load_progress/loading/reload_pending
  load-state diagnostics.
- 2026-12-29 (round 505): latest 13.34 CPU/Vulkan smokes PASSED; RPC layout
  load/chat 200; cleanup done.
- 2026-12-29 (round 504): slotPlan surfaces add `kv_unified:true`; route test
  PASSED.
- 2026-12-29 (round 503): slot_plans entries add Go-shaped `plan` object in
  health/info; route test PASSED.
- 2026-12-29 (round 502): `/api/info` adds per-model `in_flight_requests` and
  `queue_depth`; route test PASSED.
- 2026-12-29 (round 501): `/api/info` exposes `slot_plans` and `max_n_ctx`;
  route test PASSED.
- 2026-12-29 (round 500): runtime config `outputBudget` and per-model
  default_num_predict/output_budget_ceiling added; route test PASSED.
- 2026-12-29 (round 499): operator-load advice reports the MTP explicit-gate
  warning; live Qwen4 advice shows mtpLayers=1 + warning.
- 2026-12-29 (round 498): RPC child status `notes` hints added.
- 2026-12-29 (round 497): final isolated canary dry-run with multi-class slotPlan
  profile: tools+think chat, Ollama stream, OpenAI stream all 200; /health 2
  classes; cleanup done.
- 2026-12-29 (round 496): runtime config adds Go-shaped `loaded_models`
  cards + count incl. slotPlan fields; route test PASSED.
- 2026-12-29 (round 495): latest 13.34 CPU/Vulkan smokes PASSED; RPC layout
  load/chat 200 (D Qwen3 + 13.34 donor); cleanup done.
- 2026-12-29 (round 494): final parity vs gpu-r1256 after slotPlan/host-expert/
  debug-bundle changes PASSED; temp container removed.
- 2026-12-29 (round 493): debug bundle includes full local RPC child log
  (`rpc-server-log.json`), endpoint tail remains bounded; R1124 parity.
- 2026-12-29 (round 492): canary with multi-class slotPlan profile passed through
  temp r1256 balancer; native /health exposed 2 classes; chat 200; cleanup done.
- 2026-12-29 (round 491): profile `slotPlan` applied even with `ignoreDefaults`;
  multi-class profile route test now sets it and verifies load + health/model cards.
- 2026-12-29 (round 490): host-expert tensor accounting (`blk.*_exps`) added;
  model cards expose `expert_bytes`; Qwen4 live show = 20,703,084,544 bytes;
  auto planner excludes first nCpuMoe blocks' expert bytes.
- 2026-12-29 (round 489): `/health` exposes loaded `slot_plans`; route test
  covers multi-class plan + health; one active slot remains.
- 2026-12-29 (round 488): buffered native tools and balancer auto-stream P-9
  paths PASSED; temp balancer/data/worker removed.
- 2026-12-29 (round 487): P-9 surface matrix script added and PASSED for
  Ollama non-stream/stream + OpenAI non-stream/stream with tools+think; identical
  tool-call semantics; buffered/auto-stream balancer-owned.
- 2026-12-29 (round 486): multi-class slotPlan accepted for profile/body and
  exposed in model cards (`slot_plan`/`slot_classes`, active slots 1); route test
  covers 2 classes; parallel scheduler remains open.
- 2026-12-29 (round 485): R1256 native prefill chunk cap via
  `CPPWORKER_BATCHED_PREFILL_CHUNK` (default 128) and flags field; tests PASSED.
- 2026-12-29 (round 484): `/api/models` top-level `rpc_server` and `/api/v1/cppworker/flags` RPC child fields added; live checks PASSED.
- 2026-12-29 (round 483): auto GPU-layer planner includes admitted RPC free
  VRAM; live local-CPU client + 13.34 donor with `gpuLayers:-2` applied `-1`.
- 2026-12-29 (round 482): latest 13.34 CPU/Vulkan smokes PASSED; RPC layout
  (D Qwen3 + 13.34 Vulkan donor) load/chat 200; cleanup done.
- 2026-12-29 (round 481): native prompt-prefill cancellation check between chunks (R1256-adjacent); tests PASSED.
- 2026-12-29 (round 480): flat auto GPU-layer planner for explicit `gpuLayers:-2`
  (RPC disabled), with free-VRAM/KV/headroom estimate; live Vulkan Qwen3
  applied `gpuLayers=-1`. Full memfit remains open.
- 2026-12-29 (round 478): structured chat parser enabled for no-tool chat turns
  as well; native fallback remains behind chatParseEnabled. Parity vs gpu-r1256 PASSED.
- 2026-12-29 (round 479): canary dry-run with think=true streaming and tool calls
  via temporary r1256 balancer: all 200, tools present; cleanup done.
- 2026-12-29 (round 477): extended canary surfaces via temporary balancer:
  non-stream/stream chat, OpenAI stream `[DONE]`, tools chat — all 200; cleanup done.
- 2026-12-29 (round 475): isolated canary dry-run on temporary `balancer:r1256`
  (alternate ports, stack config copy, temp state): native registered as
  `native-canary`, model loaded via balancer, `/api/chat` 200 `OK` (eval 1).
  Temp container/data/worker removed; production stack untouched. Final canary
  still blocked by multi-slot/parallel-MTP parity.
- 2026-12-29 (round 476): RPC child status telemetry uptimeSec/lastExitPid/logLines/logDropped/logTail; live CPU child PASSED.
- 2026-12-29 (round 474): RPC child include-CPU discovery (R901) via local GPU names + CPU; live Vulkan child `devices=Vulkan0,CPU`.
- 2026-12-29 (round 472): RPC child debug env (`GGML_RPC_DEBUG=1`), status `debug`; live child debug status PASSED.
- 2026-12-29 (round 471): external RPC donor mode (`--rpc-external-addr`/`CPPWORKER_RPC_EXTERNAL_ADDR`); status probes external address, no child spawned. Live up/down status PASSED.
- 2026-12-29 (round 469): RPC child restart monitor with exponential backoff and
  5/hour budget; status adds devices/restarts/lastExit. Live invalid child:
  `restarts=5`, `state=failed`, `lastExit` code, budget exhausted.
- 2026-12-29 (round 468): RPC child runtime `rpcServerEnabled`/`rpcServerPort`
  via `config/update` + `RpcServerChild::reconfigure`; live enable/disable child
  transitions PASSED (running/listening → stopped, 0 processes).
- 2026-12-29: after RPC child work, 13.34 latest CPU/Vulkan native-only smoke
  PASSED; RPC layout (D Qwen3 + 13.34 Vulkan donor 50052): load 200, chat 200
  (`OK`, eval 1).
- 2026-12-29 (round 467): native local RPC donor child supervisor added:
  explicit CLI/env config, `ggml-rpc-server` build target, `/api/info` and
  `/api/v1/cppworker/models` status, `/api/v1/cppworker/rpc-server/log` live
  output, stop on adapter stop. Live CPU child: `running/listening=true`,
  state `running`, 9 lines. Still open: runtime toggle, restart budgets, device
  manifest parity.

## 1. Цель

Сделать `cppworker` полноценным **C++-процессом**:

- HTTP/сетевой слой, стриминг, отмена, backpressure — через общий runtime
  **R1119** (Boost.Beast + Boost.Asio);
- планировщик/слоты/очередь/MTP/MoE-кэш/RPC/модели — в том же C++-процессе;
- движок `llama.cpp` вызывается напрямую, без Go/cgo/C ABI-моста;
- Windows: один MSVC-тулчейн для сети, C++ и CUDA/Vulkan; без MinGW+CUDA и
  без MSVC-vs-Go ABI-шва;
- Linux: GCC/Clang;
- API/поведение совместимы с текущим Go-воркером; замена — поэтапная, с
  conformance-тестами и возможностью отката.

## 2. Вне рамок

- **Не переписывать balancer/WebUI/Go-адаптеры на C++ только ради сети.**
  Balancer не связан с CUDA/MSVC и остаётся Go; если когда-то понадобится
  полностью C++-продукт — это отдельное решение/план.
- Не менять клиентский протокол; canonical-слой/форматы остаются на своих
  местах.
- Не оптимизировать модели/кванты и не закладывать конкретные модели/GPU.
- Не делать «большой взрыв»: старый Go-воркер остаётся fallback до приёмки.
- Не обещать автоматический выигрыш производительности: C++ и Beast не
  отменяют ограничений модели/GPU; выигрыш должен быть измерен.
- Общий сетевой runtime/lifecycle/регистрация/job-примитивы — R1119; здесь
  только cppworker-адаптер и его планировщик/движок.

## 3. Почему это может быть правильным для Windows/CUDA

- Сейчас Windows-проблема — не в HTTP, а в связке **MSVC+CUDA ↔ Go/cgo
  (MinGW)**: C++/CUDA-библиотеки и Go-бинарник живут в разных ABI, а загрузка
  CUDA DLL даёт дополнительные failure modes.
- Если HTTP-слой, планировщик и движок — один C++-процесс, собранный MSVC,
  ABI-шов исчезает; CUDA-сеть/управление используют один компилятор и один
  runtime.
- Движок уже C/C++; сетевой слой — единственная большая причина сохранять
  Go/cgo в горячем пути.
- Цена: C++-код больше и сложнее; планировщик/стриминг/JSON/отмена/тесты
  придётся реализовать заново. Это отдельный крупный проект, а не замена
  библиотеки.

## 4. Выбор сетевой библиотеки (общий контекст R1119)

Выбор библиотеки и Boost-политику фиксирует
[R1119](2026-12-24-common-windows-worker-runtime.ru.md); ниже — обоснование,
которое используется в обоих планах. Cppworker не тащит свою отдельную
сетевую библиотеку.

### Рекомендация: [Boost.Beast](https://www.boost.org/doc/libs/latest/libs/beast/doc/html/index.html) + [Boost.Asio](https://www.boost.org/doc/libs/latest/libs/asio/doc/html/index.html)

- HTTP/1.1 server/client, chunked-ответы, SSE/NDJSON-стриминг, keep-alive,
  WebSocket; асинхронные чтение/запись и backpressure.
- TLS через OpenSSL; зрелая, широко используемая библиотека; Windows
  (MSVC) и Linux; хорошо документированный ASIO-модель.
- Даёт контроль над порядком закрытия, отменой, лимитами тела, таймаутами и
  стримингом — это важно для Ollama/OpenAI-поверхностей.
- Ограничение: HTTP/1.1; HTTP/2/3 не встроены. Для нашего локального
  control-plane/SSE этого достаточно; HTTP/2 можно добавить на внешнем
  proxy/балансировщике позже.
- Дополнения:
  - **nlohmann/json** — JSON (уже используется в llama.cpp/nearby code);
  - **libcurl** — исходящие HTTP-запросы, загрузки больших файлов,
    возобновление/ретраи;
  - **OpenSSL** — TLS для Beast; для Windows допустим Schannel, но
    кроссплатформенный вариант — OpenSSL.
- Сборка: CMake + MSVC на Windows (в том же toolchain, что CUDA/Vulkan),
  GCC/Clang на Linux. Boost — по политике R1119: header-only/минимальный
  набор, без полного Boost; OpenSSL/libcurl — только нужные компоненты,
  закреплённые версии. Не смешивать MinGW+MSVC-библиотеки.

### Альтернативы (почему не основная)

| Библиотека | Плюсы | Ограничения для нас |
|---|---|---|
| **[Drogon](https://github.com/drogonframework/drogon)** | высокоуровневый HTTP/WebSocket framework, Windows/Linux, быстрый, routing/JSON/streaming | больше framework/lock-in; собственные контроллеры/модель; для точного контроля над нестандартными API/отменой/слотом может потребоваться обход; зависимость крупнее |
| **[uWebSockets](https://github.com/uNetworking/uWebSockets)** | очень высокая производительность, HTTP/WebSocket, Windows/Linux | ниже уровень; сильнее ориентирован на WebSocket; больше ручной работы для HTTP-API/SSE-контроля |
| **[cpp-httplib](https://github.com/yhirose/cpp-httplib)** | простой, один заголовок, уже есть в vendor llama.cpp, streaming API | поток на соединение/блокирующая модель; не лучший выбор для многих одновременных стримов и тонкого backpressure; чаще прототип |
| **Poco/Net** | зрелый, кроссплатформенный | тяжелее, меньше современной асинхронной эргономики; не даёт преимуществ перед Beast |
| **Seastar** | высокая производительность | Linux-only, не подходит для Windows |
| **Crow/Pistache** | простые C++ frameworks | меньше подтверждённой зрелости/поддержки для нашего профиля |

**Итог:** Beast/Asio — основной кандидат по надёжности, переносимости и
контролю; Drogon — приемлемая альтернатива, если приоритет — скорость
разработки и готовые контроллеры. Выбор фиксируется в spike.

## 5. Архитектура C++-воркера

`net`, HTTP/SSE, auth/лимиты, общий lifecycle и регистрация принадлежат
common runtime R1119; ниже cppworker-адаптер и его части.

```text
cppworker (C++, использует common runtime R1119)
 ├─ net      R1119: Boost.Beast/Asio, HTTP/1.1, SSE/NDJSON, auth, limits, cancel
 ├─ api      Ollama/OpenAI/внутренние поверхности cppworker; streaming/usage/errors
 ├─ scheduler slots/queue/batching/prefix-cache/MTP/MoE; drain
 ├─ engine   llama.cpp напрямую; CPU/CUDA/Vulkan; RPC device registry
 ├─ models   загрузка/выгрузка/профили/GGUF/mmap/память
 ├─ rpc      master/donor coordination; rpc-server child
 └─ obs      health, metrics, logs, identity, diagnostics (общие + cppworker)
```

- **Сеть:** единый `io_context`/пул потоков; асинхронные чтения/записи;
  `strand` на соединение/сессию; ограниченные очереди и backpressure;
  отмена через соединение/токен; корректный drain при остановке.
- **Стриминг:** SSE (`text/event-stream`) и Ollama NDJSON без буферизации
  всего ответа; flush/keepalive; таймауты; отмена не должна ждать конца
  генерации.
- **Планировщик:** перенос поведения Go-воркера (слоты/классы/need,
  batched-декод, очередь, приоритеты, slotPlan, RPC) с conformance-тестами;
  без изменения внешней семантики.
- **Движок:** прямой вызов llama.cpp; C ABI-мост не нужен. Backend-выбор и
  CUDA/Vulkan/CPU — по [R1117](2026-12-24-gpu-backend-cuda-vulkan.ru.md);
  Windows CUDA — MSVC.
- **Протокол инструментов/контекст:** сохранять passthrough/явные метаданные;
  не переносить в C++ эвристики по тексту/именам клиентов (AGENTS P-1..P-3).
- **Данные/безопасность:** TLS, лимиты размера, таймауты, защита от
  медленных клиентов; токены/секреты — как сейчас, без клиентского контроля.
- **Логи/identity:** те же поля, что у Go-воркера; C++-воркер должен
  проходить существующие health/identity проверки.

## 6. Сборка

- **Windows:** MSVC + Windows SDK + Boost/OpenSSL; CUDA-вариант — CUDA
  Toolkit, Vulkan-вариант — Vulkan SDK; один тулчейн для сети/C++/backend.
  MinGW+CUDA не используется. CUDA runtime — app-local; специфика загрузки —
  R1117/R1116.
- **Linux:** GCC/Clang + Boost/OpenSSL; CUDA/Vulkan — по R1117.
- **CMake:** отдельные цели `cppworker-cpu`, `-cuda`, `-vulkan` (или
  dual-backend по решению R1117); `rpc-server` — соответствующие варианты.
- **Зависимости:** Boost/OpenSSL/libcurl/nlohmann/json — закреплённые версии,
  лицензии/notices; не тащить лишние компоненты Boost, если можно собрать
  только нужные.
- **ABI/CRT:** единый runtime-набор; не смешивать Debug/Release и разные CRT в
  одном процессе; CUDA-DLL ищутся в private-каталоге.
- **Кроссплатформенность:** никаких платформенных `#ifdef` в бизнес-логике,
  кроме сетевого/загрузочного слоёв; сетевой API — общий.

## 7. Паритет и миграция

- Новый C++-воркер собирается **отдельным бинарником** и запускается на
  отдельном порту/узле; старый Go-воркер остаётся fallback.
- Conformance-набор:
  - `/api/tags`, `/api/show`, загрузка/выгрузка, `/api/chat` (stream и
    non-stream), OpenAI-совместимые поверхности, внутренние admin-эндпоинты;
  - коды ошибок, заголовки, usage/finish_reason, SSE/NDJSON-разделители,
    keepalive, отмена, таймауты;
  - tool calls, reasoning, chat templates, slotPlan/need, очередь, RPC;
  - одинаковые фикстуры для Go- и C++-воркера; без привязки к конкретной
    модели.
- Порядок переноса:
  1. health/models/auth/metrics + базовый inference;
  2. streaming/cancel/usage/ошибки;
  3. tool calls/reasoning/chat templates;
  4. scheduler/slots/queue/prefix-cache;
  5. RPC/слоты/MTP/MoE;
  6. canary на одном узле, затем переключение; Go-воркер — откат.
- **Не заменять** Go-воркер до подтверждённого паритета; не запускать две
  тяжёлые модели на одной карте ради сравнения без плана ресурсов.

## 8. Тесты

- **Сеть:** HTTP/1.1, chunked/SSE/NDJSON, keep-alive, медленный клиент,
  разрыв соединения, таймауты, лимиты тела, backpressure, TLS, cancel,
  конкурентные соединения, malformed JSON, повторные запросы.
- **API-паритет:** golden/contracts против Go-воркера; заголовки/коды/JSON;
  streaming-чанки; tool calls/reasoning; usage; order/stop.
- **Планировщик:** слоты, need, очередь, приоритеты, slotPlan, батчи,
  отмена, выгрузка; conformance с текущими тестами.
- **Backend:** CPU/CUDA/Vulkan, RPC, wrong driver/DLL, no-CUDA/no-Vulkan,
  переключение backend по R1117.
- **Надёжность:** ASan/TSan (где доступно), fuzz парсера HTTP/JSON,
  стресс-тесты, утечки; Windows MSVC и Linux.
- **Производительность:** одинаковые условия/повторы; отдельно сетевой
  overhead, prefill/decode, TTFT; не смешивать с изменением модели/квантизации.
- **Не завязывать тесты на конкретную модель/карту**: capability-профили и
  тестовые GGUF.

## 9. Этапы

### Этап 0. Spike: сеть + движок + MSVC

- [x] CPU Windows/Linux-часть: common runtime R1119 + прямой `c/llama.cpp` как
  static CPU-only library; opt-in `OL_CPPWORKER_ENABLE_LLAMA`; smoke
  `ol_cppworker_llama_smoke` прошёл на MSVC 19.44, MinGW GCC 13.2 и Linux WSL
  GCC 15.2. Linux build 40 MB, удалён после проверки.
- [x] CUDA-вариант Windows MSVC: `OL_CPPWORKER_LLAMA_CUDA=ON`, CUDA 13.3.33,
  smoke с `gpu_offload_supported=true` и видимой CUDA-устройством; MinGW+CUDA
  отклоняется на configure; build 494.3 MB / ~30 мин, удалён после замера.
- [x] Vulkan-вариант Windows MSVC: `OL_CPPWORKER_LLAMA_VULKAN=ON`, Vulkan SDK
  1.4.328.1, smoke с `gpu_offload_supported=true` и Vulkan GPU device. Build
  372.56 s, 948.7 MB (Shaderc FetchContent), удалён. MinGW+Vulkan и
  CUDA+Vulkan отклоняются.
- [ ] Linux GPU-вариант отдельно не проверялся (Linux CPU smoke прошёл).
- [ ] Проверить MSVC+CUDA/Vulkan без Go/cgo: загрузка runtime DLL, статические
  инициализаторы, отсутствие silent-exit, model load/e2e (smoke пока проверяет
  только backend/device visibility, не kernels/inference).
- [ ] Проверить Vulkan-вариант (без CUDA) на том же C++-каркасе.
- [ ] Выбор Beast/Drogon и Boost-политику зафиксировать в R1119; cppworker
  использует выбранный common runtime, а не альтернативную библиотеку.

**Выход:** доказанный каркас C++-воркера и выбор библиотеки; без замены
Go-воркера. CPU MSVC/MinGW-часть выхода получена 2026-12-25; GPU/Linux-части
и загрузка модели ещё впереди.

### Этап 1. Минимальный C++-воркер

- [ ] Конфиг/identity, health, auth, лимиты, логи.
- [x] Stage 1a engine: `LlamaEngine` RAII load/unload/context/tokenize/greedy
  generate; configurable params; error cases; deterministic tiny GGUF fixture
  (52 KB, generated через gguf-py) и opt-in CTest 4/4 под MSVC/MinGW.
- [x] Stage 1b: `/api/tags`, минимальный `/api/show`, auth-protected
  `/api/models/load|unload`, `/api/generate` greedy non-stream, engine health;
  opt-in CTest **5/5** MSVC/MinGW на tiny GGUF.
- [ ] Полный model registry/profiles; `/api/info` full;
  Go-exact `/api/show` response и полный формат `/api/models`; расширенные
  поля `load-with-params`/`reload`.
- [x] Stage 2b: один NDJSON streaming-путь для `/api/generate` на одном
  worker-е, pre-header reservation, admin gate; opt-in CTest 6/6 по README
  (в этой проверке native-тесты не перезапускались).
- [x] Standalone `ol_cppworker` (CLI/env: host/port/token, `--model`/
  `--models-dir`, default model, engine options); выборочно собран MinGW,
  default CTest 3/3 (adapter/CLI/registration), smoke `/health`/`/api/version`
  и 503 для `/api/tags`/load проверены. Полный Go config/identity/logs не
  реализован; opt-in engine build частично проверен (routes test/standalone).
- [x] Loaded-only `GET /api/models` (`models`,`count`, name/state/size/default/
  loaded_at), `GET /api/ps` (digest formula Go, architecture/parameter size/
  quantization, weights-only `size_vram`, expires_at) и `GET /v1/models`;
  MinGW default CTest 3/3, MSVC opt-in route test и standalone smoke с tiny
  GGUF прошли. Полные Go memory/fit/operator/model-lifecycle поля и `/api/info`
  ещё не реализованы; `size_vram` пока не учитывает KV/buffer reserve.
- [x] `/api/models` дополнен GGUF geometry (`architecture`, `n_layers`, `n_embd`,
  `n_vocab`, `context_size`, `parallel`, `batch_size`); добавлены
  `GET /api/info` (identity/engine/loadedModels/uptime subset) и
  `POST /api/show`; MinGW default CTest 3/3, MSVC route test прошёл.
  Полный Go `/api/info` (GPU/net/query metrics) и model lifecycle ещё нет.
- [x] Базовый `POST /api/chat`: messages system/user/assistant/tool, embedded
  llama.cpp chat template или Go-compatible manual fallback, non-stream JSON и
  NDJSON streaming, usage/done_reason; format/grammar/template/raw/
  logit_bias явно `501`; `think` принимается как output-level control. Tiny
  fixture расширен `<`, `|`, `>` для role-markers;
  MinGW default CTest 3/3, MSVC route test (включая non-stream chat и 501),
  standalone streaming smoke прошли. Non-stream tools добавлены позже (см.
  R1118 tool-call check).
- [x] Базовый OpenAI `POST /v1/chat/completions`: `chat.completion` с usage,
  SSE `chat.completion.chunk` + `[DONE]`, OpenAI-форма ошибок для dispatch;
  functions/function_call явно `501`; `response_format` теперь поддержан
  (text/json_object/json_schema → GBNF — грамматика); `reasoning_effort` и
  `chat_template_kwargs.enable_thinking` принимаются как output-level control.
  MinGW default CTest 3/3, MSVC route test и standalone non-stream/SSE smoke
  прошли. Non-stream tools добавлены позже; reasoning поддержан.
- [x] Базовый OpenAI `POST /v1/completions`: `text_completion` с usage и SSE
  chunks + `[DONE]`; `stop` поддерживается; echo/logprobs/best_of/suffix/n!=1
  явно `501`.
  MinGW default CTest 3/3, MSVC route test и standalone non-stream/SSE smoke
  прошли.
- [x] `POST /api/models/load-with-params` (auth): explicit subset
  `gpuLayers`, `contextSize`, `contextPerSeq`, `batchSize`, `parallel`,
  `nThreads`; `flashAttn`, `useMmap`, `kvCacheType` добавлены отдельным
  пунктом ниже; per-load overrides в `EngineService`; unsupported semantic fields
  (`slotPlan`, `operatorLoad`, advanced, profiles и т.п.) — явный `501`;
  MinGW default CTest 3/3 и MSVC route test (batchSize=8 проверен через show)
  прошли. Полный model registry/profiles/lazy/reload ещё нет.
- [x] Load/reload runtime options `flashAttn` (-1/0/1), `useMmap` (bool),
  `kvCacheType` (f32/f16/bf16/f8_e4m3/q8_0/q4_0/q4_1/iq4_nl/q5_0/q5_1):
  mapped to `llama_model_params.load_mode`, `llama_context_params.flash_attn_type`
  and `type_k`/`type_v`; inherited/stored in effective reload options and
  reported in `applied`. MSVC route test loads with flashAttn=0, useMmap=true,
  kvCacheType=f16 and checks applied; CTest 4/4 and route/async passed.
- [x] `POST /api/models/reload` (auth): требует currently loaded model,
  наследует effective options из последнего load (включая load-with-params),
  применяет тот же subset overrides, unload+load; unsupported поля — `501`.
  MSVC route test (batchSize 8 → 16, show подтверждает) и MinGW default
  CTest 3/3 прошли. Полный registry/profiles/lazy ещё нет.
- [x] `POST /api/tokenize` (auth): `text`/`messages`, loaded-model exact
  `llama_tokenize` (add_special/parse_special true) и labelled conservative
  estimate при отсутствии модели; MinGW default CTest 3/3 (estimate) и MSVC
  route test (tokenizer, tokens=2 для `a`) прошли.
- [x] Tokenize развязан от generation: отдельный `tokenize_mutex`, не
  operation mutex; deterministic async test с gated generation подтверждает,
  что `/api/tokenize` отвечает во время активной генерации. Load/unload/
  shutdown берут tokenize mutex при замене/освобождении engine.
- [x] `POST /api/cancel` (auth): кооперативная отмена active + matching queued
  генераций по all/model/user/id, `done_reason="cancelled"`; request_id/
  user_id из `X-Request-Id`/`X-User-Id`, неизвестный id → 404; queued cancel
  сохраняет порядок очереди и завершает job cancelled (gated test);
  cancel_load и non-stream disconnect реализованы и покрыты async-тестами.
  Deterministic async test с gated generation подтверждает `cancelled=1`,
  пустой вывод и последующий `cancelled=0`; `/api/info.cancel_supported`
  теперь true при наличии scheduler. MinGW default CTest 3/3, MSVC route/async
- [x] CUDA/Vulkan MSVC engine builds и standalone smoke: `build-llama-cuda-msvc`
  (CUDA 13.3.33/arch 86) и `build-llama-vulkan-msvc` (Vulkan SDK 1.4.328.1),
  target `ol_cppworker`; tiny GGUF с `--n-gpu-layers 1` загружен на CUDA0/
  Vulkan0 (RTX 3070), `/api/generate` вернул `aaaa`, `/api/show`/`/api/ps`/
  unload прошли. Позже полные CUDA/Vulkan CTest suites прогнаны: 8/8 each.
- [x] Reasoning output split: shared `ReasoningStreamState`/tag-pair parser
  (R1124/R1126 reasoning tag set, not full structured chat parser); non-stream
  and streaming fields for generate/chat/OpenAI/completions; unit tests;
  4/4 default CTest; route/async regressions passed. Prompt-implied reasoning
  is now propagated from `EngineService` into generate/chat/OpenAI/completions;
  request `think` policy is wired for `/api/chat` and OpenAI chat (generate has
  no think field). tests прошли.
- [x] cancel_load/non-stream disconnect, queue/load timeouts, OpenAI finish/
  usage semantics реализованы; async/route тесты покрывают соответствующие пути.
- [x] Сетевые/жизненные тесты: health/auth/load/unload/tags/show/cancel/
  streaming/tool/export/delete/last-prompt; локальные прогоны зелёные.

### Этап 2. Паритет inference/API

- [x] Lazy generation auto-load: `/api/generate`, `/api/chat`,
  `/v1/chat/completions`, `/v1/completions` загружают отсутствующую
  configured-модель (или default_model) через nonblocking admin gate; ошибки
  маппятся в 404/409/500/503; model replacement по-прежнему запрещён. Route test
  покрывает auto-load generate + unload; CTest 4/4 и MSVC route/async прошли.
- [x] R1123 usage-поля `/api/generate` (non-stream и финальный NDJSON):
  `context` tokens, `tokens`, `durationMs`, `tokensPerSec`; OpenAI SSE
  `stream_options.include_usage` (default true, false опускает usage).
  Async tests проверяют generate usage и OpenAI SSE usage on/off; CTest 4/4 и
  route/async прошли.
- [x] `/api/generate` context continuation: response returns prompt+generated
  token ids; accepted `context` is evaluated before the new prompt (BOS is not
  duplicated); routes test covers first response, continuation and invalid
  context type.
- [x] Prompt-side `enable_thinking`: подключён `LLAMA_BUILD_COMMON=ON` и
  `llama-common`; `LlamaEngine::format_chat` использует
  `common_chat_templates_apply` при embedded chat template и передаёт
  `request.include_reasoning` как `enable_thinking`; без шаблона сохранён
  `llama_chat_apply_template`/manual fallback. Qwen3.8 smoke: think=false →
  видимый ответ, prompt_eval_count=32; think=true → reasoning, prompt=30.
  CTest 4/4 и MSVC route/async прошли.
- [x] CUDA/Vulkan пересобраны с `LLAMA_BUILD_COMMON=ON` после common/stop
  изменений: target `ol_cppworker`; Qwen3.8 CUDA think=false/true сохраняет
  prompt-side thinking; Qwen3-4B Vulkan отдаёт чистый `Hi!` при max_tokens=4
  (частичный `<|im` не утекает).
- [x] 2026-12-27 GPU verification after tool/special-token/GGUF-capability
  changes: `ol_cppworker` и `ol_cppworker_llama_smoke` пересобраны в
  `build-llama-cuda-msvc` и `build-llama-vulkan-msvc`; полные CTest
  **8/8** в обеих сборках (adapter/reasoning/cli/registration/llama_smoke/
  engine/routes/async), CUDA0/Vulkan0 RTX 3070, `gpu_offload_supported=true`;
  Qwen3-4B `/api/chat` на обеих сборках с `--n-gpu-layers -1` вернул `Hi!`,
  `done_reason=stop`, `eval_count=2`. GPU-тесты используют tiny/CPU fixtures;
  отдельные GPU-compute тесты моделей не добавлены.
- [x] Prometheus metrics: `GET /metrics` exposes the same engine metrics in
  text exposition format (totals, active counts, per-model labels, duration
  quantiles/sum/count); `GET /api/v1/cppworker/metrics` aliases `/api/info`.
  Route tests check text content type, series and model labels.
- [x] Inference metrics: `GET /api/infer/metrics` reports totals and
  per-model counters/durations from engine-completed generate/embed calls
  (`requests`, errors, cancelled, tokens, avg/p50/p95/p99 over the last 256
  samples), active/queued count and loaded-model count, loaded/unloaded totals;
  route test covers totals/per-model counters. Native does not expose GPU
  memory, prefix state, token-latency or Prometheus `/metrics`; error/cancel
  rates are computed over completed engine calls.
- [x] Generation activity observability: `GET /api/infer/active`,
  `GET /api/infer/users`, `GET /api/models/active-queries` (active+queued,
  optional model filter); gated test проверяет active/queued distinction,
  per-user/per-model counts и пустой snapshot после завершения.
- [x] Model-dir inventory: `GET /api/models/files` и `POST /api/models/refresh`
  возвращают отсортированные `.gguf` (`name`, size, sizeBytes, quantization,
  modifiedAt), `dir`/`count`/`scannedAt` или `dirError`; live catalog
  дополняется новыми single/split GGUF без удаления/перезагрузки существующих,
  alias sidecars обновляются. Route test на tiny-фикстуре прошёл; CTest 4/4 и
  MSVC route/async.
- [x] OpenAI SSE shape parity: finish-чанк с `delta:{content:null,role:assistant}`
  и отдельный финальный usage-чанк с `choices:[]` (Go r1193); тест проверяет
  порядок finish→usage и отсутствие usage при include_usage=false. CTest 4/4 и
  MSVC route/async прошли.
- [x] Plain `/api/chat` streaming parity: начальный пустой assistant-кадр и
  финальный done-кадр с полным видимым content (Go plain-mode), как и у Go;
  async test проверяет кадры/конкатенацию; parity_smoke расширен streaming
  `/api/chat` и прошёл против Go r1193.
- [x] Contract parity smoke native vs Docker/Go: `tests/parity_smoke.py`
  сравнивает health/tags/ps/show(POST)/generate/chat/OpenAI chat/completions/
  tokenize по структуре, а также NDJSON `/api/chat` и OpenAI SSE
  finish→usage/include_usage=false; прогон против
  `ollama-legion/cppworker:gpu-r1193` и native CPU на одном Qwen3-4B GGUF
  прошёл (Go r1193: POST show, generate done_reason/eval_count отсутствуют).
  Опция `--with-tools` дополнительно сравнивает non-stream и streaming
  Ollama/OpenAI tool calls (done/finish reason, имя функции, аргументы, id,
  пустой visible content, initial/final NDJSON, SSE tool-call и usage chunks);
  прогон против Go r1193 и native CPU PASSED. Это не полный conformance и не
  CTest.
- [x] Client stop strings: `/api/generate`/`/api/chat` `options.stop` (string
  или массив), OpenAI `stop` на chat/completions; mapped в engine stop-механизм
  с holdback; route tests покрывают generate/chat/OpenAI stop и non-matching
  stop; CTest 4/4 и MSVC route/async прошли.
- [x] Template/protocol stop strings: common `additional_stops` + message
  delimiters + `<|im_end|>`/`<|endoftext|>`/`<|end|>`/`<|eot_id|>`/`</s>`
  передаются в generation; multi-token stop удерживает хвост и не утекает в
  streaming. Engine tests: single-token stop (text empty, generated=1) и
  multi-token `aa` holdback; Qwen3-4B chat smoke: `Hi!` вместо
  `Hi! <|im_end|>`, `done_reason=stop`.
- [x] Output-level reasoning control: `/api/chat` `think` (bool/string),
  `/v1/chat/completions` `think` / `chat_template_kwargs.enable_thinking` /
  `reasoning_effort`; reasoning fields hidden when disabled; prompt-side
  enable_thinking now goes through the common template path above, with the
  direct C API fallback still unable to carry it.
  Route tests cover think true/false/low and reasoning_effort=none; default
  CTest 4/4; route/async tests passed.
- [x] Non-stream Ollama/OpenAI tool calls: `tools`/`tool_choice`/
  `parallel_tool_calls`, tool-call history (`assistant.tool_calls`, `role:tool`,
  `tool_call_id`/name), tool definitions passthrough, Ollama object and OpenAI
  string arguments, generated call IDs, `done_reason`/`finish_reason=tool_calls`,
  and content cleanup. Embedded chat templates use common parsing; Qwen-style
  JSON and `<function=...>` XML `<tool_call>` blocks use a fallback parser.
  `parse_special=true` for generation prompts brings Qwen tool prompts to
  Go-equivalent token counts/output. Route tests cover no-template `400`
  (stream and non-stream); adapter parser unit tests cover JSON/XML/plain text;
  Qwen3-4B and Qwen3.8 control smokes returned tool calls and tool-result
  follow-up answers; parity smoke `--with-tools` against Go r1193 PASSED.
  Remaining: full R1124/R1126 structured parser.
- [x] Configurable generation engine timeout:
  `generation_timeout_ms` (`--generation-timeout-ms`,
  `CPPWORKER_GENERATION_TIMEOUT_MS`, 0=off) stops engine execution with
  `done_reason="timeout"`; timer starts at engine execution (queue wait
  excluded). Route test covers tiny generation timeout; load/queue timeout and
  `cancel_load` remain absent.
- [x] Read-only runtime config: `GET /api/v1/cppworker/config` returns the
  native config subset + model names + uptime (no token); GET
  `/api/v1/cppworker/config/runtime` returns loaded-model options/geometry;
  route test covers both. `config/update` and env-file `config/reload` were
  later added; full Go config-file/defaults persistence/reload remains absent.
- [x] Ollama `format`: `/api/chat` and `/api/generate` accept `"json"` or a
  JSON schema and attach it as grammar; route tests constrain tiny output to
  `true`. No prompt-side JSON instruction/fence stripping.
- [x] Alias creation: `POST /api/create` writes a sidecar from `from`/modelfile
  `FROM`, rescans via `EngineService::refresh_aliases()` (models guarded by
  state mutex) and makes the alias visible/loadable immediately; route test
  covers create, tags, files, load and show. Copy/delete still absent.
- [x] NUMA option: boolean `numa` accepted by load/reload and profile, wired
  to `llama_numa_init` (distribute/disabled) and echoed in `applied`; route
  test covers profile-applied `numa:false`.
- [x] Profile refresh/lookup: cached profiles have a 30s lazy TTL and lookup
  falls back to the `.gguf` stem, configured model file stem and alias source
  stem; fake-balancer tests use the file-owner key.
- [x] Profile follow-up: cached profiles also apply to lazy generation
  auto-load, and `/api/models/effective` exposes the cached profile; fake
  balancer tests cover both paths.
- [x] Pull-based model profile subset: load/reload fetch
  `/api/v1/cppworker/model-profiles` from the configured balancer and apply
  context/batch/GPU layers/flash attention/useMmap/KV/parallel defaults when
  the request leaves them unset; disabled => 403, ignoreDefaults skips.
  Fake-balancer route test verifies application.
- [x] Configured GGUF deletion: `/api/delete` removes an unloaded managed
  model under `models_dir` (single file or complete split set), writes a
  `.deleted.json` marker so the config entry stays hidden after restart, and
  drops aliases pointing at it; route tests cover single and split delete +
  restart. Out-of-dir remains 501; loaded models/aliases and missing parts are
  409.
- [x] Streaming+embedding preserve test: chat stream sets `/api/chat`, and a
  following `/api/embed` leaves the streaming snapshot intact.
- [x] Last-prompt docs: README now states embedding routes are not recorded
  and do not overwrite the snapshot.
- [x] Stress note: after one transient MSVC async failure, 35 consecutive
  engine/routes/async runs passed; the failure was not reproduced.
- [x] Embedding aliases preserve test: `/api/embeddings` and `/v1/embeddings`
  after generation also leave the last-prompt endpoint unchanged.
- [x] Embedding-after-inference test: embeddings do not overwrite an existing
  generation last-prompt snapshot.
- [x] Embedding aliases exclusion: async test also covers `/api/embeddings`
  and `/v1/embeddings`; all three leave last-prompt at 404.
- [x] Embedding exclusion test: `/api/embed` returns embeddings and does not
  populate debug/last-prompt (404 remains).
- [x] Empty last-prompt test: before any inference the debug endpoint returns
  404 with an error body.
- [x] Non-stream Ollama chat last-prompt: `/api/chat` non-stream test checks
  assistant message and last-prompt endpoint/model/status.
- [x] Non-stream completions last-prompt: `/v1/completions` non-stream test
  checks choices/usage and last-prompt endpoint/model/status.
- [x] Non-stream last-prompt test: `/v1/chat/completions` non-stream records
  endpoint/model/status in debug/last-prompt.
- [x] Streaming completions last-prompt: `/v1/completions` SSE test covers a
  finish_reason frame (skipping the usage chunk) and checks last-prompt endpoint
  `/v1/completions`/model `tiny`.
- [x] Streaming last-prompt mapping tests: async chat stream records
  `/api/chat`, OpenAI chat stream records `/v1/chat/completions`, both model
  `tiny`; generation endpoint already covered.
- [x] Streaming last-prompt: EngineService stores its last generate result;
  adapter stream dispatch records the snapshot after streaming completes;
  async streaming test checks `/api/v1/cppworker/debug/last-prompt`.
- [x] Architecture last-prompt sync: RU/EN cppworker architecture status now
  says debug/last-prompt covers streaming and non-streaming inference.
- [x] README summary sync: top-level "current Stage 2b+" paragraph now lists
  profiles/lifecycle/export, last-prompt and buffered streaming tools and names
  the still-missing parallel MTP/RPC/slots/import/HF bundle/advanced.
- [x] Final embedding/last-prompt sweep: MinGW 4/4, runtime 11/11, MSVC 3/3 ×3,
  CUDA/Vulkan 8/8 each, docs gates green; temp logs cleaned.
- [x] Post-last-prompt-tests sweep: MinGW 4/4, runtime 11/11, MSVC 3/3 ×3,
  CUDA/Vulkan 8/8 each, docs gates green; session temp logs cleaned.
- [x] Post-streaming sweep: after last-prompt/streaming changes, MinGW 4/4,
  runtime 11/11, MSVC engine/routes/async 3/3 ×3, CUDA/Vulkan 8/8 each, and
  docs gates remain green.
- [x] Final local sweep (round 151): MinGW 4/4, worker-runtime 11/11,
  MSVC engine/routes/async 3/3 ×3, CUDA 8/8, Vulkan 8/8, docs gates green;
  untracked/modified files from other sessions were left unstaged.
- [x] README export/HEAD sync: model-export bullet and routing note no longer
  claim HEAD/Content-Length are absent; HEAD is documented only for export and
  export-manifest routes.
- [x] Full GPU CTest revalidation: CUDA MSVC 8/8 and Vulkan MSVC 8/8 passed
  after the HEAD/export/runtime changes; runtime CTest 11/11 and default
  MinGW 4/4 also remained green.
- [x] Architecture handoff status: `docs/architecture/workers/cppworker.{ru,en}.md`
  updated from the outdated "no full lifecycle/profiles" wording to the current
  79-route Stage 2b+ state (profiles, lifecycle/delete/copy, export HTTP,
  remaining parallel MTP/RPC/slots/import/HF bundle/advanced and blocked Docker conformance).
- [x] HEAD precedence tests: If-None-Match wins over Range (`304`); If-Modified-Since
  is ignored when Range is present (`206`).
- [x] HEAD date If-Range: HEAD tests cover matching Last-Modified preserving
  206 and stale date returning full 200.
- [x] Split HEAD stale If-Range: stale ETag falls back to full 200 part
  length.
- [x] Split HEAD date If-Range: matching part Last-Modified keeps 206 length.
- [x] Split HEAD weak If-Range: weak part ETag falls back to full part 200.
- [x] Split HEAD If-Range: matching part ETag keeps 206 Range length for a
  split HEAD request.
- [x] Split HEAD If-Modified-Since: split part HEAD with matching Last-Modified
  returns 304 without a body.
- [x] Split HEAD conditionals: split part HEAD with matching ETag returns
  `304` without a body.
- [x] HEAD If-Range/split Range tests: strong ETag If-Range keeps 206 length,
  weak ETag falls back to full 200; split HEAD Range returns 206 with
  per-part Content-Range.
- [x] HEAD Range: `HEAD /api/models/export` supports single Range (206 with
  Content-Range/Content-Length, 416 with bytes */size), honors If-Range, and
  ignores If-Modified-Since when Range is present; async test covers 206/416.
- [x] HEAD conditionals: `HEAD /api/models/export` evaluates If-None-Match
  (weak/list/`*`) and If-Modified-Since as `304`; async test covers both.
  Range is still ignored on HEAD.
- [x] HEAD error/auth tests: HEAD export returns `401` without token, `404`
  for unknown model, and `403` for a path outside models_dir, all bodyless.
- [x] Split HEAD tests: `HEAD` for split part returns part headers/Content-Length;
  split without `part` returns `409` with an empty body.
- [x] Runtime HEAD length test: `test_http_server` now verifies an explicit
  handler `Content-Length` (12345) is preserved on HEAD with a bodyless
  response; runtime CTest stays 11/11.
- [x] Export HEAD: `HEAD /api/models/export` returns file/model headers with
  an explicit `Content-Length` and no body; worker-runtime HEAD handling now
  preserves explicit Content-Length. Async test covers it.
- [x] Split export Range/ETag tests: async test covers `part=2` Range `206`
  with per-part `Content-Range`, split ETag presence, and part 2
  `If-None-Match` → `304`.
- [x] Documentation sync: removed stale "export remains unimplemented" text
  from the model inventory section; export/inventory wording now matches the
  implemented endpoints.
- [x] Strict export integers: part and Range numeric fields require full
  consumption; trailing-junk values now yield `404`/`416`; async tests cover
  `part=1x` and `Range: bytes=0x-3`.
- [x] Export condition/interaction tests: non-matching If-None-Match with
  Range returns `206`; If-Modified-Since is ignored with Range; incomplete
  split manifest reports missing part and export returns `409`.
- [x] If-Range validator strength: weak ETags no longer satisfy If-Range
  (only strong ETag or matching date); async test covers W/ + Range fallback.
- [x] If-None-Match precedence: ETag matching now runs before Range and returns
  `304`; async tests cover weak/list tags, `*`, and ETag+Range.
- [x] Export ETag conditionals: `200/206/304` carry a size+mtime ETag;
  `If-None-Match` without Range returns `304`; ETag-form `If-Range` preserves
  Range when matching and falls back to full `200` when stale; async test
  covers all three.
- [x] Export If-Range: a matching Last-Modified date preserves `206` Range; a
  stale date or ETag-form If-Range falls back to full `200`; async test covers
  both.
- [x] Export conditional GET: `If-Modified-Since` without Range returns
  `304` with `Last-Modified`/model headers and no body; async test covers it.
- [x] Export Last-Modified: 200/206 export responses include an HTTP-date
  `Last-Modified` derived from the source file mtime; async test checks it.
- [x] Export auth/path tests: async test checks unauthorized manifest (`401`)
  and `403` for both manifest and export when the model is outside
  `models_dir`.
- [x] Range 416 headers: invalid/unsatisfiable export ranges now include
  `Content-Range: bytes */size`; async unsatisfiable test asserts it.
- [x] Manifest HEAD: `HEAD /api/models/export/manifest` returns the manifest
  headers/Content-Length without a body; async test checks status and headers.
- [x] Export Range edge tests: suffix range (`bytes=-16`), unsatisfiable range
  (`416`), and multi-range rejection (`416`) are covered by the async HTTP test.
- [x] Export byte ranges: `GET /api/models/export` accepts a single
  `Range: bytes=...`, returns `206` with `Content-Range` and `Accept-Ranges`,
  and `416` for invalid/unsatisfiable ranges; async test covers `bytes=10-25`.
- [x] Split export test: async HTTP test covers split manifest (two parts),
  `409` without `part`, and byte-identical `part=2` download with
  `X-Model-Part`/`X-Model-Parts` headers.
- [x] Export surface: authenticated `/api/models/export/manifest` and chunked
  `/api/models/export` serve single/split managed files under `models_dir`;
  async HTTP test verifies manifest size/parts and byte-identical download.
  Manifest/export support HEAD (export HEAD carries file Content-Length);
  export GET supports Range/conditional GET but remains chunked. Local
  `/api/models/import` is implemented with filename/path validation, `.importing`
  temp file, size/SHA-256 checks, atomic rename and live-catalog registration;
  Hugging Face downloads remain out of scope; an engine-route test imports a
  tiny GGUF, loads it from the live catalog and generates with it.
- [x] Split copy: `/api/copy` duplicates every part of a complete split model
  under the destination prefix, writes a sidecar pointing at part 1 and
  reports `split`/`filesCopied`; dummy split route test covers destination
  files, sidecar and tags.
- [x] Configured-delete alias cleanup: removing a managed model now removes
  both alias metadata and its alias catalog entry; route test covers a loaded
  alias conflict (`409`) and post-delete absence of the alias.
- [x] Profile edge tests: fake-balancer tests now cover `disabled` → 403 and
  `ignoreDefaults` → no injected contextSize; existing load/profile tests stay
  green.
- [x] `/api/ps` parity: size_vram uses the loaded model's GPU-layer option and
  alias details include parent_model; route test covers loaded alias.
- [x] Alias metadata: `/api/tags` and `/api/show` details include
  `parent_model` for alias entries; route test covers created alias.
- [x] Last-prompt diagnostics: authenticated
  `/api/v1/cppworker/debug/last-prompt` records non-stream inference metadata
  (model/endpoint/counts/tools/status); route test covers `/api/generate`.
- [x] Profile operatorLoad defaults: pull profiles apply
  nCpuMoe/moeCacheMib/moeCacheCpuShare/mtp when the request has no
  operatorLoad; fake-balancer test covers zero-valued subset and echo.
- [x] Model card metadata: `/api/models` and `/api/model` include digest,
  modified_at and GGUF details; route tests check loaded card fields.
- [x] Model-list states: `/api/models` includes a loading or failed progress
  entry (with percent/size/error) when no loaded entry exists; route test
  covers failed broken-model state. Also replaced dangling temporary-JSON
  range-for loops in route tests.
- [x] Reasoning defaults: loaded `enableReasoning` now defaults reasoning mode
  for `/api/chat` and `/v1/chat/completions` when the request does not set
  `think`/`enable_thinking`/`reasoning_effort`; explicit request values win.
- [x] `enableReasoning` compatibility: boolean accepted by load/reload and
  profiles, stored in load options, echoed in `applied`, effective/profile and
  runtime loaded-model views; profile test covers it.
- [x] Show parity details: `/api/show` includes digest, modified_at and GGUF
  details; tags parameter_size falls back to layer/embedding estimate; route
  tests updated.
- [x] Tags modified_at: `/api/tags` adds RFC3339 `modified_at` from the source
  file mtime; route test checks the field.
- [x] Tags parity details: `/api/tags` now includes stable path/name/size
  SHA-256 digest and GGUF `details` (format/family/families/parameter_size/
  quantization_level); route test checks digest/details.
- [x] Link bench: `GET/POST /api/v1/cppworker/link-bench` reports bytes,
  duration and MB/s using a worker-runtime request-read timestamp; route test
  covers GET contract and POST throughput response.
- [x] Model file copy: `POST /api/copy` copies the selected source GGUF into
  `models_dir`, writes a destination alias sidecar, refreshes the catalog and
  returns `copied`; route test checks independent file/size and tags.
- [x] Ollama transport aliases: `GET /api/ollama/tags` and
  `POST /api/ollama/generate` delegate to the native tags/generate handlers;
  route test included.
- [x] Load progress details: `loadingSizeBytes` (split-aware model size) and
  `elapsedMs`; SSE events include size. Route test checks loaded/100/size/elapsed.
- [x] DRY sampling: `dry_multiplier`/`dry_base`/`dry_allowed_length`/
  `dry_penalty_last_n`/`dry_sequence_breakers` wired to
  `llama_sampler_init_dry`; route test covers valid and invalid values.
- [x] Greedy-filter correctness: top_k/top_p/min_p/typical_p/top_n_sigma/XTC
  are attached before the no-temperature greedy fallback; mirostat bypasses
  them. Existing route tests pass.
- [x] Sampling controls: `top_n_sigma` and XTC (`xtc_probability`/
  `xtc_threshold`) wired to llama.cpp samplers; route tests cover valid and
  invalid values.
- [x] Sampling controls: `mirostat` 0/1/2, `mirostat_tau`, `mirostat_eta` and
  `min_keep` on Ollama/OpenAI request fields, wired to llama.cpp mirostat
  samplers and min_keep; route test covers valid and invalid values.
- [x] Capacity plan leases: `lease:true` issues a one-time 60s `plan_id`;
  load/load-with-params/reload consume it via `plan_id`; reuse/expiry/model
  mismatch returns 409. Route test covers valid consume and reuse conflict.
- [x] Capacity plan subset: authenticated `POST /api/v1/cppworker/capacity/plan`
  returns a fresh flat native probe with model active counts, RAM/VRAM totals,
  disabled RPC maps and a non-memfit/no-lease note; route test included.
- [x] Transfer/RPC surface disclosure: `/api/pull` and `/api/push` return
  explicit 501; `/api/v1/cppworker/rpc-devices` truthfully reports empty
  disabled devices; route tests included.
- [x] Stale alias pruning: `/api/models/refresh` drops alias catalog entries
  whose sidecars disappeared while keeping a currently loaded alias; route
  test removes a sidecar and verifies it vanishes from tags.
- [x] Delete method parity: alias deletion now also accepts HTTP `DELETE` on
  `/api/delete` and `/api/models/delete` with `?name=`; route test included.
- [x] Alias deletion: `POST /api/delete` and `/api/models/delete` remove only
  an alias sidecar from disk and the live catalog, refuse loaded aliases, and
  leave configured GGUF deletion explicitly `501`; route test included.
- [x] RPC status surfaces: `/api/v1/cppworker/rpc-peers` and
  `/api/v1/cppworker/rpc-server/log` truthfully report disabled RPC with
  empty peers/logs; route tests included. No RPC backend is created.
- [x] Effective flat memory estimate: `/api/models/effective` reports
  model+KV+1GiB required bytes against probed free RAM/VRAM with fits flags and
  an explicit non-Go-memfit note; route test updated.
- [x] Load progress SSE: `/api/models/load/progress/stream` emits terminal
  loaded SSE for a loaded model (async SSE route test) and progress/all events
  via tracked background threads.
- [x] Load progress polling: `/api/models/load/progress` reports the latest
  load state (loading/loaded/failed), percentage from llama.cpp progress
  callback, timestamps and error; route tests cover loaded and failed states.
- [x] Async load failure progress: `wait=false` background errors
  (validation/conflict/load) are recorded as `state=failed` with error and
  covered by a route test (unknown model).
- [x] Opt-in async load response: `wait=false` on load/reload returns 202 with
  Location/progressUrl/estimatedLoadTimeMs and continues in background; route
  test polls progress until loaded. Default remains sync.
- [x] Force reload: `POST /api/models/reload?force=true` cancels matching
  generations, waits for the admin gate, then unloads/loads with merged
  options; gated async test covers cancellation and reloaded state.
- [x] Force unload: `POST /api/models/unload?force=true` cancels matching
  generations and active load, waits up to 5s for admin, then unloads; gated
  async test verifies cancelled generation and unloaded state.
- [x] Async model load + `cancel_load`: load/load-with-params/reload dispatch
  through AsyncResponse on a tracked background thread; `/api/cancel` with
  `cancel_load:true` sets the llama.cpp progress-callback flag; engine
  pre-cancelled-load test and route no-active-load test cover it.
- [x] Explicit chat-template override: `/api/chat` and `/api/generate` accept
  `template`; LlamaEngine format_chat uses common_chat_templates_init override;
  engine test verifies prompt role/content/assistant prefix, route tests cover
  both surfaces.
- [x] Loaded operator/split facts in `/api/show` and
  `/api/models/effective`; route test covers show after load-with-params.
- [x] `/api/show` capabilities: GGUF capabilities/loadCapabilities, geometry
  and flat kvPlan; route test covers loaded tiny fields.
- [x] Visibility sweep: `/api/models/files` adds geometry and flat `kvPlan`
  (max context/f16), model cards add `tensor_split`/`split_mode`, runtime
  config adds geometry/`kvPlan`/split fields; route tests cover files/cards/
  runtime.
- [x] Legacy `/api/models/load` extended options: shares the load-with-params
  option parser (ctx/batch/parallel/flash/useMmap/kv/split/operatorLoad),
  validates MoE/MTP gates, returns `applied`; route test covers batchSize and
  kvCacheType on legacy load.
- [x] Model-card geometry/KV plan: `/api/models` and `/api/model` expose
  top-level n_heads/n_kv_heads/key/value/expert/nextn fields and flat `kvPlan`
  from loaded context/KV type; route tests cover both cards.
- [x] Flat KV plan: `/api/models/effective` reports `kvPlan` from GGUF
  geometry (estimated flat layout, bytesPerToken/totalBytes for f16/bf16/q8_0/
  q4_0) and keeps memory-fit unavailable; route test covers q8_0 ctx=128.
- [x] Non-stream client-disconnect cancellation: common `AsyncResponse`
  carries an optional cancellation flag; HttpServer peek-reads the peer close
  and sets it, cppworker shares it with the scheduler/engine; runtime async
  test and gated cppworker disconnect test pass.
- [x] Multi-GPU split controls: load-with-params/reload accept `splitMode`
  (-1 default, 0..3) and non-negative `tensorSplit`, apply llama.cpp model
  params, echo applied; route test loads tiny with splitMode=0/tensorSplit=[1].
  Actual multi-GPU behavior not exercised.
- [x] Operator-load model-card visibility: `/api/models`, `/api/model`, and
  `/api/v1/cppworker/config/runtime` expose `operator_load`,
  `operator_load_planned`, and `operator_load_applied` from stored load
  options; route test covers fields after load-with-params.
- [x] `/api/generate` template/system/raw: applies embedded chat template to
  system/user prompt by default, falls back to `system + "\n" + prompt`,
  raw=true bypasses both; route tests cover system/raw parsing. No template
  override.
- [x] Distribution filters: Ollama/OpenAI `min_p`/`typical_p` parsed, range
  [0,1], wired to llama min_p/typical samplers; route test covers acceptance and
  invalid min_p rejection. Exact behavior with samplers remains sampler-level.
- [x] Sampling penalties: Ollama/OpenAI `repeat_penalty`, `frequency_penalty`,
  `presence_penalty`, `repeat_last_n` wired to llama penalties sampler (after
  logit bias, before grammar/temperature); route test verifies repeat penalty
  after logit bias. Other samplers (min_p/typical/mirostat/DRY) remain open.
- [x] `logit_bias`: `/api/generate`, `/api/chat`, OpenAI chat/completions accept
  token-id→bias maps; values clamp [-100,100], invalid keys skipped, out-of-vocab
  IDs dropped, sampler bias runs before grammar/temperature. Route test redirects
  tiny greedy token 0 to token 1.
- [x] Explicit Ollama `grammar`: `/api/generate` and `/api/chat` accept a GBNF
  string and attach it to the sampler (explicit grammar overrides template
  grammar); route tests constrain tiny generation to `true`. `format`/template
  overrides and logit_bias remain unsupported.
- [x] OpenAI `response_format`: `/v1/chat/completions` accepts `text`,
  `json_object`, `json_schema`; schema → GBNF (common chat template or direct
  fallback) attached to sampler; `response_format` with tools → 501;
  `/v1/completions` now accepts the same response_format through direct prompt
  grammar; `/api/chat` still does not. Route tests constrain tiny generation to
  JSON `true` for both chat and completions; invalid type → 400.
- [x] Split GGUF model sizes: `/api/tags`, `/api/show` and loaded model cards
  sum sizes across matching parts; route test asserts the summed size for the
  second-shard fixture.
- [x] Split GGUF load normalization: a configured later shard path resolves
  to the first matching shard in the same directory before llama.cpp load;
  route test uses a valid first copy plus an empty second shard and loads by
  the second path. Inventory groups split parts into one card with summed size,
  present/complete flags and part paths; route test covers grouping.
- [x] OperatorLoad MoE subset: load-with-params/reload accept
  `operatorLoad.nCpuMoe`/`moeCacheMib`/`moeCacheCpuShare` (mtp=false) and map
  to llama.cpp tensor overrides / context MoE cache; MoE-on-dense, excessive
  nCpuMoe, share-without-cache and mtp=true are rejected. Dense-route tests
  cover zeros and rejection paths; actual MoE load was not exercised because no
  small MoE fixture is available. loadCapabilities now reports MoE cache/nCpuMoe
  availability for MoE models; MTP remains off.
- [x] Operator-load advice surface (initial degraded): GET/POST
  `/api/v1/cppworker/operator-load/advice` reports GGUF MoE/MTP facts and
  context/gpu layers; without budget it stays descriptive and omits a
  recommendation.
- [x] Cooperative model-load timeout: `load_timeout_ms`
  (`--load-timeout-ms`, env `CPPWORKER_LOAD_TIMEOUT_MS`) via llama.cpp load
  progress callback plus post-load check; engine test loads tiny with 1 ms
  timeout and expects timeout error/unloaded state. Async load and cancel_load
  were later added.
- [x] Proactive generation-queue timeout: `generation_queue_timeout_ms`
  (`--generation-queue-timeout-ms`, env
  `CPPWORKER_GENERATION_QUEUE_TIMEOUT_MS`) expires queued non-stream requests
  with `504` and streams with an error frame even while the active generation
  is running; async test with GenerationGate covers it. Load timeout and
  cancel_load is now implemented; load progress/force remain absent.
- [x] Operator-load advisor budget override: advice accepts `freeVramMb` /
  `freeRamMb` and uses a conservative trunk/expert/KV/overhead estimate to
  return `recommendedOperatorLoad` (`nCpuMoe`, `moeCacheMib: 0`),
  `estimatedFit`, `rpcRecommended`, budget and warnings. Pure algorithm tests
  cover dense, ample-budget, tight-budget and no-budget cases. Manual smoke
  against Qwen4-35B-A3B metadata with 6600/38000 MiB returned nCpuMoe=40,
  estimatedFit=false, rpcRecommended=true. Automatic free-memory probing was
  then added: advisor probes system RAM and ggml GPU free memory when the
  request does not override the budget; CUDA-build smoke against Qwen4 metadata
  reported freeVramMb≈7113/freeRamMb≈36778 and nCpuMoe=40. MTP recommendation
  remains absent.
- [x] RPC link probe: `GET /api/rpc-link-probe?bytes=` returns deterministic
  binary payload (64 KiB..64 MiB clamp, default 8 MiB); route test covers
  payload/content-type/cache-control and invalid bytes. This is a probe only;
  no RPC backend/session is created.
- [x] Streaming client-disconnect cancellation: common `StreamWriter` exposes
  `closed()` (write-driven close/queue-overflow signal); cppworker token
  callbacks check it and request cooperative cancellation for generate/chat/
  OpenAI/tool streams. Non-stream disconnect is covered by the common
  `AsyncResponse` cancel flag (peek-read on peer close), wired to the scheduler
  cancellation flag; runtime async test and cppworker gated disconnect test
  pass.
- [x] Effective-config surface: `GET /api/models/effective?model=` returns
  request/profile/default/effective ctx/kv/useMmap, loaded ctx/gpu/kv/mmap and
  `differs_from_effective`; profile is empty and memory-fit is explicitly
  unavailable (no memfit/operatorLoad advisor). Route tests cover 200 and
  missing-model 400.
- [x] Alias discovery: `<name>.gguf.json` sidecars in `models_dir` with a
  resolvable `source` (direct file, configured model name, or one-level chain)
  are added as catalog aliases at startup; `/api/tags`/`/api/show`/load work
  through the alias, and `/api/models/files` exposes `aliases`/`aliasCount`.
  Route test with a temporary copied GGUF + alias sidecar covers tags, load,
  show and files; `/api/create` and refresh-time rescan were later added;
  copy/delete were also added later.
- [x] Model card surface: `GET /api/model?name=` returns a loaded model card
  (same geometry as `/api/models`, GGUF `capabilities` and Go-shaped
  `loadCapabilities`); `/api/models` and `/api/models/files` also carry
  `loadCapabilities`. Native reports `moe`/`moeCache`/`nCpuMoe` and enables
  `mtpFeature`/`mtp` for MTP-capable models; non-MTP models keep MTP false.
  Route tests cover 200/400/404.
- [x] Embeddings API: engine `embed()` uses the model context in embedding
  mode and returns the first `n_embd` vector per input; `/api/embed`
  (Ollama batch), `/api/embeddings` (legacy) and `/v1/embeddings` (OpenAI
  list/data/usage) are scheduled through the same worker/operation lock and
  auto-load configured models. Engine/route tests use tiny fixture (32 floats,
  batch/legacy/OpenAI shapes); Qwen3-4B CPU smoke returned 2×2560-float
  embeddings for a two-input batch and a following chat returned `Hi!`;
  CUDA/Vulkan Qwen3-4B smokes also returned 2×2560 embeddings and chat `Hi!`.
  No streaming/truncation implementation.
- [x] Optional sampling controls: `LlamaEngine` builds a llama.cpp sampler
  chain when `temperature > 0` (top_k/top_p/temperature/dist with optional
  seed); default remains greedy. Ollama `options.temperature`/`top_k`/`top_p`/
  `seed` parsed on generate/chat; OpenAI chat/completions accept top-level
  `temperature`/`top_p`/`seed` plus native `top_k`; ranges/types are validated.
  Engine and route tests use `top_k=1` for deterministic output and cover
  invalid temperature; Qwen/CPU/GPU smoke revalidation pending after this
  change. Remaining sampling controls (repeat/typical/etc.) are not implemented.
- [x] R1134 GGUF capability facts in model-dir inventory: engine-enabled
  `/api/models/files`/refresh read the GGUF header through the llama.cpp GGUF C
  API and add cached capabilities (`nLayers`, `architecture`, `reasoning`,
  `moe`/`mtpModel`, optional `maxContext`/`expertCount`/`expertUsedCount`/
  `nextnPredictLayers`, `sizeLabel`, expert/nextn top-level fields). Tiny
  fixture route test verifies nLayers/maxContext/architecture and false
  moe/mtp; cache keyed by path+mtime+size. Standalone `/api/models/files` smoke
  on real Qwen3-4B reported nLayers=36/maxContext=262144/moe=false/mtp=false,
  and Qwen3.8 reported architecture=qwen35, nLayers=33, nextnPredictLayers=1,
  mtpModel=true, reasoning=true. Remaining: aliases, split parts, kvLayers/KV
  plan, operatorLoad advisor.
- [x] R1124/R1126 special-token filter: tokenizer
  control/user-defined/unknown/unused/EOG texts are collected from the loaded
  vocabulary, token texts referenced by the active template are allowed,
  unreferenced named tokens and `<SPECIAL_n>` placeholders are dropped, and
  streaming holdback/flush plus stop-string preservation are implemented.
  Unit tests mirror Go `TestSpecialMarker*` cases; a new deterministic fixture
  with token 0 marked control `<SPECIAL_30>` and a chat template verifies the
  generated control token is removed while token count is retained; Qwen3-4B
  chat smoke still returns `Hi!`; engine/routes/async tests pass.
- [x] Buffered streaming tool calls: `/api/chat` emits the initial empty
  assistant frame and final `message.tool_calls` + `done_reason=tool_calls`;
  OpenAI SSE emits the buffered `delta.tool_calls`/`finish_reason=tool_calls`
  chunk, optional usage chunk and `[DONE]`; plain text fallback streams buffered
  content; tool preflight requires an embedded template. Parity smoke
  `--with-tools` streaming checks against Go r1193 PASSED; Qwen3-4B control
  smoke matched the Go frame shape (Go r1193 also emits an observation
  `: prefill_started_at` comment, not part of the JSON contract).
  Remaining: full prompt/parser parity and token-count/timing nuances.
- [x] Reasoning defaults: `/api/chat` и `/v1/chat/completions` без явного
  `think`/profile-дефолта используют `include_reasoning=false`, как Go
  `EnableReasoning=false`; явные значения и loaded/profile-дефолты побеждают.
- [x] Prompt-side `enable_thinking` для fallback-шаблонов: Go-совместимый
  language-aware soft instruction добавлен в manual/llama_chat_apply_template
  fallback (при `n_ctx >= 1024`); engine test покрывает EN/RU/disabled. Полный
  conformance против Go-воркера остаётся открытым.
- [ ] Usage/counts в ответах и call-ledger; `/rpc-server/log` summary,
  metrics/диагностика; совместимость с балансером.
- [ ] Profile/reasoning defaults и model-family data без model-specific env.

### Этап 3. Планировщик и слоты

- [x] Частично (Stage 2a/2b): bounded generation queue + один worker thread +
  AsyncResponse + NDJSON streaming для `/api/generate`; queue full 429; admin
  gate 409 busy; clean stop; active id/user cancel сделан (gated tests);
  queued cancel, proactive generation-queue timeout и cooperative load timeout
  сделаны (gated/engine tests); non-stream disconnect cancel тоже добавлен.
- [ ] Слоты/классы/need, batched-декод, slotPlan (включая R1184
  `ContextPerSeq`/maxSlotCtx), приоритеты, несколько параллельных генераций,
  drain/reload.
- [x] Prefix-cache: single-sequence KV prefix reuse for a repeated/shared
  prompt; `prompt_tokens_reused` is reported by the engine test; cache is
  invalidated on embedding/load/error. Multi-slot/state parity remains open.
- [ ] Регрессия очереди/активных слотов/длительных запросов.

### Этап 4. RPC, MoE, MTP

- [ ] RPC: native RPC client (`GGML_RPC=ON`, explicit local+RPC device list,
  `rpc_enable`/`rpc_servers`, TCP peer probe) и реальная загрузка/генерация
  через донор 13.34 проверены. Остаются proto/build gate, `rpc_excluded` и
  capacity integration, unknown-donor rejection, а также role/donor/`rpc_server`
  отчётность; локального `rpc-server` child и его логов у native нет.
- [ ] MoE: `operatorLoad`/capability/gates, кэш/размещение экспертов,
  host-expert fit (R1144), advisor (R1141), `operator_load_*`/`mtp_stats`.
- [ ] MTP: single-sequence native helper + auto default-on/opt-out через
  env gate/`operatorLoad.mtp=false` реализованы; cumulative `mtp_stats`
  отдаётся в карточках; reasoning-budget с явным `reasoning_budget`
  (chat/OpenAI chat) + env fallback MTP→normal; advisor учитывает 256 MiB
  VRAM/RAM draft reserve. Остаются parallel MTP, per-seq verify/rollback,
  фактический load-time memory guard (R1155/R1166/R1195) и сверка с
  R1115 Appendix A.
- [ ] Backend exclusion — не локальный disabled-фильтр воркера: сохранять
  evidence для balancer-owned observed/eligible/reserved и drain; R1196–R1217.
- [ ] Тесты смешанных/failed backend-составов и disabled/drain.

### Этап 5. Canary и замена

- [ ] Сборка/упаковка C++-воркера в R1116; CUDA/Vulkan engine build/smoke
  2026-12-27 выполнены, packaging/canary остаются.
- [ ] Canary на одном узле; сравнение метрик/ошибок; откат на Go.
- [ ] Перевод по ролям; удаление Go-воркера — только после приёмки и
  отдельного решения.

## 10. Риски и открытые решения

1. **Объём переписывания** — сеть/планировщик/API/тесты; риск отставания от
   Go-функций. Контрмера: отдельный бинарник, conformance, поэтапный canary,
   Go-fallback.
2. **C++ память/потоки** — сложнее отладка; ASan/TSan/fuzz, bounded queues,
   RAII, один io_context/ясные strand-правила.
3. **Boost/OpenSSL/сборка** — закреплённые версии, CMake, MSVC; не смешивать
   MinGW и MSVC; проверить лицензии.
4. **HTTP/2** — Beast только HTTP/1.1; нужен ли HTTP/2? Сейчас нет; внешний
   proxy может добавить позже.
5. **Полный C++-продукт** — переписывать ли balancer/WebUI? Рекомендация: нет;
   это не связано с CUDA/MSVC. Отдельное решение, если нужен единый язык.
6. **Выбор библиотеки** — Boost.Beast (рекомендую) vs Drogon (скорость
   разработки); фиксируется в R1119; cppworker использует только выбранный
   common runtime.
7. **Совместимость с R1117/R1116** — C++-воркер не отменяет backend-абстракцию,
   формат патчей/пакетов и runtime-паки.
8. **Не обещать ускорение** — выигрыш только от измерения; сетевой overhead
   редко является главным узким местом по сравнению с моделью/GPU.

## 11. Журнал

- 2026-12-24: план зафиксирован; код/тесты/стенды не менялись. Направление
  «полный C++ cppworker с Boost.Beast» предложено как способ убрать
  Go/cgo↔MSVC/CUDA шов; balancer остаётся Go; требуется отдельное решение о
  старте.
- 2026-12-25: Stage 0 CPU spike: `c/llama.cpp` подключён напрямую через
  `add_subdirectory`, static CPU-only; `OL_CPPWORKER_ENABLE_LLAMA=ON`; smoke
  target вызывает llama backend/API и проходит на MSVC и MinGW. Build-каталоги
  после замера (MSVC 138.3 MB, MinGW 38.0 MB) удалены; default adapter build
  остаётся 2/2. Linux WSL GCC 15.2 CPU smoke также прошёл (build 40 MB,
  удалён). CUDA MSVC smoke прошёл: CUDA 13.3.33, RTX 3070, offload=true,
  backend_device_count=2; build 494.3 MB / ~29 мин 45 с, удалён. Vulkan MSVC
  smoke прошёл: Vulkan SDK 1.4.328.1, RTX 3070, offload=true,
  backend_device_count=2; build 372.56 s / 948.7 MB (Shaderc FetchContent),
  удалён. Stage 0 GPU device-visibility evidence получен. Stage 1a: `LlamaEngine`
  реализован, tiny GGUF fixture 52 KB генерируется gguf-py. Stage 1b: engine
  service + `/api/tags`, `/api/show`, auth load/unload, `/api/generate`
  non-stream, health; opt-in CTest 5/5 на MSVC/MinGW. Scheduler/streaming ещё
  не начаты. Stage 2a: `GenerationScheduler` с bounded queue/worker thread,
  `/api/generate` через AsyncResponse, queue full 429, admin busy 409, clean
  stop; opt-in CTest 6/6 на MSVC/MinGW. Stage 2b: NDJSON streaming для
  `/api/generate` на том же worker (README; CTest 6/6 не перезапускался в
  этой проверке); cancel/load timeout, slots, RPC и MTP ещё
  не начаты.
- 2026-12-29: финальный parity smoke native vs `gpu-r1252` после config/MoE/
  toolsThinking/maxNCtx — PASSED; temp container удалён.
- 2026-12-29: latest Vulkan после maxNPredict повторно проверен на 13.34:
  `parity_smoke --native-only --with-tools` PASSED; temp-файлы удалены.
- 2026-12-29: после maxNPredict/config изменений CUDA/Vulkan пересобраны, CTest 8/8.
- 2026-12-29: latest Vulkan после config reload повторно проверен на 13.34:
  `parity_smoke --native-only --with-tools` PASSED; temp-файлы удалены.
- 2026-12-29: после config/reload/env-file CUDA/Vulkan пересобраны, CTest 8/8.
- 2026-12-29: после RPC gate env reload CUDA/Vulkan пересобраны, CTest 8/8.
- 2026-12-29: pre-pause parity smoke native vs `gpu-r1252` после всех изменений —
  PASSED; temp container удалён.
- 2026-12-29: parity smoke native vs `gpu-r1252` после RPC gate config fields —
  PASSED; temp container удалён.
- 2026-12-29: latest Vulkan после RPC gate config fields снова проверен на
  13.34: `parity_smoke --native-only --with-tools` PASSED; temp-файлы удалены.
- 2026-12-29: финальный latest Vulkan на 13.34 после всех config/RPC изменений:
  `parity_smoke --native-only --with-tools` PASSED; temp-файлы удалены.
- 2026-12-29: финальный parity smoke native vs `gpu-r1252` после всех runtime
  config/RPC/reload изменений — PASSED; temp container удалён.
- 2026-12-29: после reasoning/HF env reload CUDA/Vulkan пересобраны, CTest 8/8.
- 2026-12-29: config/reload также REASONING_BUDGET и HF_ENDPOINT — live applied.
- 2026-12-29: config/reload RPC gate keys REQUIRE_VERSION/EXPECT_BUILD/
  NODE_HTTP_PORT; live applied/env_effective подтверждены.
- 2026-12-29: после RPC gate config fields CUDA/Vulkan пересобраны, CTest 8/8.
- 2026-12-29: latest Vulkan после hfEndpoint снова проверен на 13.34:
  `parity_smoke --native-only --with-tools` PASSED; temp-файлы удалены.
- 2026-12-29: после hfEndpoint config update CUDA/Vulkan пересобраны, CTest 8/8.
- 2026-12-29: latest Vulkan после reasoningBudget снова проверен на 13.34:
  `parity_smoke --native-only --with-tools` PASSED; temp-файлы удалены.
- 2026-12-29: после reasoningBudget config update CUDA/Vulkan пересобраны, CTest 8/8.
- 2026-12-29: после lazy shadow fix CUDA/Vulkan пересобраны, CTest 8/8.
- 2026-12-29: latest CPU после lazy validation проверен на 13.34:
  `parity_smoke --native-only --with-tools` PASSED; temp-файлы удалены.
- 2026-12-29: финальная RPC-раскладка после lazy validation: D Qwen3 +
  13.34 donor load/chat 200 ("OK.").
- 2026-12-29: latest Vulkan после tools streaming проверен на 13.34:
  `parity_smoke --native-only --with-tools` PASSED; temp-файлы удалены.
- 2026-12-29: 13.34 unreachable (ping/SSH timeout) during latest verification;
  balancer also logs RPC donor 192.168.13.34:50052 unavailable. Mandatory
  13.34 latest smoke/RPC rerun deferred until node returns.
- 2026-12-29: `REASONING_FALLBACK_WITHOUT_THINKING`/`reasoningFallbackWithoutThinking`
  (default on) — reasoning-only retry for non-stream and streaming tools/no-tools paths.
- 2026-12-29: live Qwen3 streaming tool-loop: 3 tool-call turns, 4th returns
  guard text with 0 tool calls; native-vs-Go parity + CPU/CUDA/Vulkan/MinGW green.
- 2026-12-29: streaming tool-loop guard `CPPWORKER_TOOL_LOOP_LIMIT`/
  `toolLoopLimit` (default 3; model+X-Session-ID; 30m TTL); config/update/reload.
- 2026-12-29: reasoning budget defaults/min `DEFAULT_N_PREDICT_REASONING` (8192)
  + `REASONING_MIN_N_PREDICT` (1024, 0 disables), scoped to reasoning-capable
  architectures/names; non-reasoning tiny think=true remains plain generation.
- 2026-12-29: live history compact Qwen3: old 4 KB tool arg body → digest,
  prompt_eval_count 680 → 215.
- 2026-12-29: `CPPWORKER_HISTORY_COMPACT`/`historyCompact` (auto→off native,
  on→stable SHA-256 argument digests, anchors preserved); config/update/reload.
- 2026-12-29: native self-registration env mapping + live fake-balancer POST
  `{id:canary-test,host:127.0.0.1,cppWorkerPort:18313,...}` — verified.
- 2026-12-29: tools content streaming: parity native vs `gpu-r1252` PASSED;
  CUDA/Vulkan CTest 8/8.
- 2026-12-29: `CPPWORKER_TOOLS_STREAM_CONTENT`/config/update `toolsStreamContent`:
  content-дельты tools-пути с holdback маркеров (Ollama/OpenAI), default on;
  live Qwen3 tool_choice=none → deltas `hello`, final content empty.
- 2026-12-29: `CPPWORKER_CHAT_PARSE`/config/update `chatParseEnabled`:
  legacy text/reasoning/fallback tool parser; config update/reload + adapter-тест.
- 2026-12-29: parity smoke native vs `gpu-r1252` после lazy validation —
  PASSED; temp container удалён.
- 2026-12-29: latest Vulkan после lazy validation проверен на 13.34:
  `parity_smoke --native-only --with-tools` PASSED; temp-файлы удалены.
- 2026-12-29: после lazy operatorLoad validation CUDA/Vulkan пересобраны, CTest 8/8.
- 2026-12-29: CUDA/Vulkan test rebuild после lazy profile теста — CTest 8/8.
- 2026-12-29: CUDA/Vulkan test rebuild после lazy shadow теста — CTest 8/8.
- 2026-12-29: lazy shadow route-тест: profile operatorLoad снят из loaded options — passed.
- 2026-12-29: route-тест lazy profile nCpuMoe на dense → 400 capability mismatch — passed.
- 2026-12-29: lazy generation load валидирует profile operatorLoad (capability gates).
- 2026-12-29: README уточняет lazy generation shadow для profile operatorLoad.
- 2026-12-29: shadow-гейт распространён на lazy generation load (profile operatorLoad).
- 2026-12-29: сравнение shadow: non-shadow tiny load вернул applied.operatorLoad
  {"mtp":false}; shadow — applied:{}.
- 2026-12-29: финальная RPC-раскладка после shadow mode: D Qwen3 + 13.34
  donor load/chat 200 ("OK.").
- 2026-12-29: parity smoke native vs `gpu-r1252` после shadow mode — PASSED;
  temp container удалён.
- 2026-12-29: handoff-снимок дополнен operatorLoad shadow semantics.
- 2026-12-29: latest Vulkan после shadow mode проверен на 13.34:
  `parity_smoke --native-only --with-tools` PASSED; temp-файлы удалены.
- 2026-12-29: после operatorLoad shadow CUDA/Vulkan пересобраны, CTest 8/8.
- 2026-12-29: live shadow load tiny с operatorLoad.mtp=false: applied={} —
  operator-блок снят после валидации.
- 2026-12-29: `CPPWORKER_OPERATOR_LOAD_SHADOW`/config/update
  `operatorLoadShadow`: валидация operatorLoad без применения (shadow plan);
  flags/model APIs + adapter-тест — passed.
- 2026-12-29: config/update `reasoningBudget` + adapter-тест — passed.
- 2026-12-29: config/update `hfEndpoint` + adapter-тест — passed.
- 2026-12-29: config/update RPC gate поля rpcRequireVersion/rpcExpectBuild/
  rpcNodeHttpPort + adapter-тест — passed.
- 2026-12-29: финальная RPC-раскладка с D-моделью текущего хоста и донором
  13.34: load 200, chat 200 ("OK.").
- 2026-12-29 (pre-pause checkpoint): нативный worker содержит 79 маршрутов;
  runtime config update/reload покрывает MTP/MoE/RPC gates, limits, toolsThinking,
  reasoning, HF и operatorLoad shadow; lazy generation load валидирует
  profile operatorLoad (route-тест nCpuMoe на dense → 400); shadow-drop
  profile operatorLoad также покрыт route-тестом; проверены
  CPU/CUDA/Vulkan CTest 8/8, MinGW 4/4,
  parity native vs `gpu-r1252` (tools+reasoning), Vulkan/CPU smoke на 13.34 и
  RPC-раскладка с D-моделью текущего хоста. Открыты: multi-slot/full
  slotPlan, parallel MTP,
  local RPC child, memfit, P-9 buffered/auto-stream, full R1124/R1126 parser,
  canary.
- 2026-12-29: latest Vulkan после route-count теста снова проверен на 13.34:
  `parity_smoke --native-only --with-tools` PASSED; temp-файлы удалены.
- 2026-12-29: после route_count/79-assert CUDA/Vulkan пересобраны, CTest 8/8.
- 2026-12-29: `Router::route_count()` + adapter assert 79 маршрутов — passed.
- 2026-12-29: исправлен счётчик маршрутов: фактически 79 (README/архитектура/план).
- 2026-12-29: финальные CUDA/Vulkan test rebuild после reload-тестов — CTest 8/8.
- 2026-12-29: финальные CUDA/Vulkan test rebuild после shadow reload coverage — CTest 8/8.
- 2026-12-29: adapter-тест config/reload расширен operatorLoadShadow — passed.
- 2026-12-29: adapter-тест config/reload расширен reasoningBudget+HF endpoint — passed.
- 2026-12-29: adapter-тест config/reload расширен RPC_REQUIRE_VERSION — passed.
- 2026-12-29: adapter-тест config/reload (BOM env-file, MAX_N_CTX/toolsThinking) — passed.
- 2026-12-29: исправлены устаревшие ограничения README/архитектуры:
  config/update/reload реализованы; MoE/single-slot slotPlan отмечены; открыты
  multi-slot, local RPC child, parallel MTP, parser/canary.
- 2026-12-29: handoff-снимок уточнён: runtime config update/reload покрывает
  MTP/MoE/RPC gates, limits, toolsThinking, reasoning, HF; 79 routes.
- 2026-12-29: handoff-снимок в native README: CPU/CUDA/Vulkan 8/8, r1252 parity,
  13.34 CPU/Vulkan smoke, RPC D-drive layout, slotPlan/MTP/HF/config subset;
  открытые пункты перечислены.
- 2026-12-29: latest Vulkan после RPC config перепроверен на 13.34:
  `parity_smoke --native-only --with-tools` PASSED; temp-файлы удалены.
- 2026-12-29: после RPC env reload/config update CUDA/Vulkan пересобраны, CTest 8/8.
- 2026-12-29: config/reload env-file RPC gates
  `CPPWORKER_RPC_ENABLE`/`CPPWORKER_RPC_SERVERS` (future loads) — live verified.
- 2026-12-29: config/update `rpcEnabled`/`rpcServers` (future loads; capacity
  immediately sees them) — live applied, rpc_ready=true.
- 2026-12-29: `POST /api/v1/cppworker/config/reload` + `--env-file`
  (`CPPWORKER_ENV_FILE`): reload supported runtime CPPWORKER_* gates; BOM
  обработан; live applied enableMTP/toolsThinking/maxNCtx.
- 2026-12-29: `CPPWORKER_MAX_N_PREDICT`/config-update `maxNPredict` output
  cap (default 16384); tiny num_predict=10 → eval_count=1.
- 2026-12-29: `CPPWORKER_MAX_N_CTX`/config-update `maxNCtx` cap
  (per-sequence × parallel); tiny load 512 → applied 128.
- 2026-12-29: adapter-тест config/update+`toolsThinking`; CUDA/Vulkan после
  config-subset снова CTest 8/8.
- 2026-12-29: `CPPWORKER_TOOLS_THINKING` auto/on/off + config/update
  `toolsThinking`; live env `on` подтверждён.
- 2026-12-29: adapter-тест config/update MoE gates + unknownField и flags effective — passed.
- 2026-12-29: MoE gates `CPPWORKER_ENABLE_MOE_CACHE`/`CPPWORKER_ENABLE_N_CPU_MOE`:
  config/update + flags; disabled gate → operator_gate_disabled (live).
- 2026-12-29: `PUT /api/v1/cppworker/config/update` subset: `enableMTP`,
  `reasoningTokenBudget`, `reasoningBudgetMessage`; 200 applied/validation_errors,
  env mutation for future loads/generation; остальные ключи отклоняются в
  validation_errors; config/reload остаётся отсутствующим.
- 2026-12-29: latest Vulkan повторно проверен на 13.34 после RPC cache/MTP
  guard: Vulkan0 RTX 5060, `parity_smoke --native-only --with-tools` PASSED,
  временные файлы удалены.
- 2026-12-29: после RPC identity cache пересобраны CUDA/Vulkan, CTest 8/8; README limitations обновлены.
- 2026-12-29: RPC build/proto gate cache 120 s (как Go); повторный
  capacity/load использует кэш; mismatch-load по-прежнему отклоняется.
- 2026-12-29: latest MSVC CUDA и Vulkan пересобраны после MTP guard/profile
  slotPlan; CTest 8/8 каждый.
- 2026-12-29: route-тест profile single-slot `slotPlan` (fake profile,
  contextSize=256/parallel=1, batchSize=32) — passed.
- 2026-12-29: MTP pre-load guard: при активном single-seq MTP load/reload/
  lazy-load требуют не менее 256 MiB свободной локальной RAM/VRAM (advisor
  reserve + actual guard; не полный memfit). Qwen4 auto-MTP load/chat прошёл
  (mtp_stats.requests=1).
- 2026-12-29: latest native CPU vs temporary `cppworker:gpu-r1252` parity smoke
  (Qwen3-4B, `--with-tools`, streaming reasoning/tools) PASSED; temp container
  удалён, существующий stack не затронут.
- 2026-12-29: RPC peers measurement: `/api/v1/cppworker/rpc-peers?bench=1`
  отправляет HTTP POST в peer `/api/v1/cppworker/link-bench` и отдаёт
  `linkSpeed` (как Go); live на 13.34 benchPort 18092, 1 MiB → ~62.5 MB/s.
- 2026-12-29: native Vulkan build на 13.34 (Windows host, RTX 5060): запущен
  `ol_cppworker` Vulkan с C-моделью Qwen3, Vulkan0 подтверждён в логе;
  `parity_smoke --native-only --with-tools` (tools+reasoning, streaming, OpenAI)
  прошёл. RPC-раскладка с D-моделью current host ранее проверена; финальный
  D-прогон на 13.34 не требуется, т.к. D на текущем хосте.
- 2026-12-29: `slotPlan` single-slot subset: load/reload принимают version 1 с
  одной класс-группой `count=1` и ctx/total_ctx, кратными 256; маппится в
  `n_ctx`/`parallel=1` (validated на tiny); single-slot `slotPlan` из profile
  также применяется как default. Multi-slot планы и профильный multi-slot
  `slotPlan` остаются открытыми.
- 2026-12-29: RPC-клиент native: `GGML_RPC=ON`, `--rpc-enable`/`--rpc-servers`
  (env `CPPWORKER_RPC_ENABLE`/`CPPWORKER_RPC_SERVERS`), явный device list
  local+RPC, TCP-probe `/rpc-peers`; Qwen3 с D-диска текущего хоста загружен и
  сгенерирован через донор 13.34:50052 (RPC0/RPC1 в раскладке); полный
  `parity_smoke --native-only --with-tools` через RPC прошёл. MSVC CPU/CUDA/
  Vulkan сборки с RPC: CTest 8/8; live-раскладки CUDA0/Vulkan0 + RPC0/RPC1
  с той же D-моделью и донором 13.34:50052 загружены и сгенерированы. RPC proto
  gate (build/proto donor gate реализован и проверен на 13.34: mismatch
  отклонён, matching identity загружен); capacity/plan отдаёт rpc_ready/
  rpc_servers/rpc_excluded с учётом TCP и того же build/proto gate; remote
  VRAM/RAM accounting по donor manifest и RPC-логи остаются открытыми; role/
  donor/rpc_server reporting отдаётся в config/info/models (native — RPC client
  без child); полный memfit ещё не реализован.
- 2026-12-29: предварительный native CPU smoke на узле 13.34 (SSH):
  `ol_cppworker.exe` собран из 1f80edb7, запущен на порту 18271 с
  `--n-gpu-layers 0` и уже имеющейся моделью
  `C:\ollama\ollamalegion\models\Qwen3-4B-Instruct-2507-Q4_K_M.gguf`;
  `parity_smoke --native-only --with-tools` прошёл (tools+reasoning, streaming,
  OpenAI, tokenize). Модели на диске D находятся на текущем хосте и
  предназначены для проверки RPC-раскладки с 13.34; на самом 13.34 диска D
  нет, там модели лежат на C. Временные файлы на узле удалены. Это
  предварительная проверка, не финальный RPC/CUDA/Vulkan-прогон.
- 2026-12-27: сверка последних изменений Go-воркера (R1134–R1195 MTP/operator/
  RPC, R1124/R1126 protocol, R1123 usage, R1196–R1217 backend exclusion);
  добавлен §0.1, обновлены Stage 2b/4 и native handoff. Native-код в этой
  проверке не менялся, native-тесты не перезапускались; Go worker остаётся
  fallback.

## 0.5. Multi-slot foundation (2026-12-29)

- `LlamaEngine` leases `llama_model` from a process-wide cache keyed by
  model-affecting config; extra engine instances share weights and create
  independent contexts. Regression test: two contexts load/generate, first
  unloads, second remains usable.
- Stage A (round 513): multi-worker `GenerationScheduler` added with bounded
  `max_active_slots`, per-slot active/cancel/activity state and
  `EngineGenerateRequest.slot_id`; default adapter path remains max_active_slots=1.
  `ol_cppworker_slot_scheduler` regression test proves two overlapping jobs and
  distinct slot ids.
- Stage B (round 514): EngineService creates one context per slotPlan
  class/count on the shared model (class-sized `n_ctx`; primary sorted to the
  largest class), generation uses the scheduler `slot_id` with per-slot mutexes
  instead of the global generation lock, and load/reload/unload/lazy-load sync
  the scheduler worker pool to the slot count. Loaded cards expose
  `max_slots`/`slot_plan_active_slots` and `/api/info` exposes
  `scheduler_slots`; multi-class route test verifies 2 slots, 2 max_slots and
  scheduler_slots=2. Slot contexts are independent contexts, not yet the
  C-bridge batched decode path.
- Stage C partial (round 515): each multi-slot context creates its own MTP
  helper on the shared model; `EngineService::mtp_stats` sums stats across
  all slot contexts; advisor wording and `flags.mtp_parallel` reflect active
  multi-context MTP (`enable_batched_parallel` remains false). Live
  Qwen3.8-9B slotPlan (2 classes, max_slots=2, scheduler_slots=2): two
  concurrent generate requests returned 200, aggregated mtp_stats
  requests=2/accepted=2/drafted=6. MTP draft reserve now scales by slot count
  (256 MiB per context). C-bridge batched decode and per-seq verify/rollback
  remain open.
- Stage C2 partial (round 517): `LlamaEngine::decode_batch`/`clear_sequence`
  added as a native direct-engine batched decode primitive (`llama_batch_ext`
  + one `llama_process(DECODE)` for multiple sequences, per-sequence last-token
  logits), with a two-sequence isolation regression test. This is the
  functional equivalent of the C-bridge batched decode contract but is not
  wired to the scheduler yet; C-bridge layer and per-seq MTP rollback remain.
- Stage C2 progress (round 518): `LlamaEngine::generate_batch` added — batched
  greedy prefill/decode over N sequences via `decode_batch`, with a
  two-request regression test (max_tokens per request, token isolation).
  Sampling/tools/reasoning/MTP and scheduler wiring remain outside this
  primitive; C-bridge layer and per-seq MTP rollback remain open.
- Stage D partial (round 519): GGUF scan reads `full_attention_interval`,
  `attention.recurrent_layers`, and `attention.indexer.key_length`; hybrid
  Qwen35/Qwen4/Qwen3Next KV plans count only attention layers and the Qwen4
  QSA K-only indexer cache. Live Qwen3.8-9B card: `source=plan`,
  `exact=true`, `kvLayers=8/33`, `recurrentLayers=25`, 32768 B/token
  (the flat rule would report 135168). SWA/loop and RAM-side memfit remain
  open.
- Stage C2 progress (round 520): `LlamaEngine::decode_batch_all` added for
  verify-oriented batched decode (one logits row per batch token, matching
  C-bridge `bridge_batched_decode_all`); two-sequence test added. Scheduler
  wiring and per-seq MTP verify/rollback remain open.
- Stage C3 progress (round 521): `LlamaEngine` exposes per-seq MTP
  primitives (begin/process_batch/draft/accept/reset/checkpoint
  save/restore target+draft); explicit MTP with n_seq_max>1 creates a
  multi-seq helper. Optional `CPPWORKER_TEST_MTP_MODEL` live path exercised
  Qwen3.8-9B prompt decode + per-seq begin/checkpoint/draft/restore/reset;
  normal CTest skips it without the env. Scheduler wiring remains open.
- Stage C3 progress (round 522): `generate_batch` has an explicit-MTP
  verify/replay path (first token, per-seq begin, draft, verify via
  `decode_batch_all`, accept or restore+replay, greedy token assembly).
  Optional `CPPWORKER_TEST_MTP_MODEL` live test runs two-request batched MTP
  generation on Qwen3.8-9B and checks MTP request stats. Adapter/scheduler
  wiring remains open.
- Stage D progress (round 523): GGUF scan reads sliding-window metadata and
  SWA pattern; KV plan separates global/SWA layers and caps SWA cache at the
  window. New tiny SWA fixture + route test (source=plan, exact=true, 1 SWA
  layer, totalBytes=window-bound). Loop/RAM remain open.
- Remote verification (round 524, node 13.34, native Vulkan): gemma-4-E4B
  SWA KV plan reports 42 layers / 7 global / 35 SWA, window 512, source=plan,
  exact=true, totalBytes=25,690,112 at ctx=256. RPC layout with the current
  host's D-drive Qwen3-4B and donor 192.168.13.34:50052 loaded 200 and
  `/api/chat` returned OK; temporary processes/files were removed.
- Stage D progress (round 525): loop metadata (`num_loops`, `loop.core_start`
  / `loop.start`, `loop.core_end` / `loop.end`) drives visitation-slot KV
  expansion; pure KV geometry test seam covers loop and mixed SWA/global
  cases. SWA patterns also map loop visits back to physical layers (probe:
  4 layers / 2 loops / 6 visits / 3 global + 3 SWA). RAM-side memfit remains
  open.
- Stage D progress (round 527): `size_vram` is now estimated from the
  model KV plan (SWA/loop/QSA/hybrid), GPU layer fraction, +10% KV safety
  buffer and compute reserve; exposed in /api/models, /api/model, /api/ps
  and capacity plan model entries, with a non-zero route test.
- Stage D progress (round 528): capacity plan `ram_usable_mb` now applies the
  Go 4 GiB RAM reserve; `CPPWORKER_AVAILABLE_RAM_BYTES` override is honored.
  This is budget reporting; load-time RAM fit remains open.
- Stage D progress (round 529): load paths run a RAM fit check on CPU
  weights + CPU KV against free RAM minus 4 GiB, summing slotPlan class
  contexts; non-mmap weights are counted. Route test forces 4 GiB available
  and verifies `useMmap=false` rejection. Remote RPC RAM
  fallback and exact mmap page-cache policy remain open.
- Still pending: C-bridge batched decode/scheduler wiring, remote RAM
  fallback/mmap policy, production canary.

## 0.4. Итоговый статус native на 2026-12-29 (round 512)

Реализовано и проверено:

- model lifecycle/load/reload/unload/cancel, profiles/operatorLoad/advisor,
  RPC client + local RPC child (toggle/restart/debug/external/include-CPU/log/status),
  MoE capability/estimate/host-expert accounting, single-sequence MTP +
  `mtpMaxDraft` + explicit-gate warning;
- chat/OpenAI/Ollama, SSE/NDJSON, tools (включая nested schema coercion),
  reasoning/thinking, usage, history compaction, tool-loop guard, prefill
  cancellation/chunk cap, structured parser for tool and no-tool turns;
- R1234 identity digest, R1218 flags/error codes, P-9 direct/buffered/auto-stream
  matrix, GGUF/structure guard, capacity/auto GPU planner with local/admitted-RPC
  VRAM and `nCpuMoe` host experts, model cards/info/config/health/load-state
  surfaces, full local RPC log in debug bundle;
- Windows MSVC CPU/CUDA/Vulkan and MinGW CTest suites; latest parity against
  `cppworker:gpu-r1256`; latest CPU/Vulkan smoke and RPC layout on 13.34;
  isolated canary dry-runs through temporary `balancer:r1256` (including
  multi-class slotPlan, tools/thinking/streaming).

Остаётся до полного Stage 5 / final canary:

- параллельный multi-slot scheduler (сейчас один активный слот; multi-class
  slotPlan принимается и отображается, `max_slots` остаётся 1);
- parallel MTP и per-seq verify/rollback;
- полный Go memfit (SWA/loop/QSA и RAM-side accounting);
- production canary и перевод ролей; Go-воркер остаётся fallback.
