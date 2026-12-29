# cppworker native adapter (C++17)

Status: health/version skeleton, opt-in balancer self-registration, the R1118
Stage 0 CPU/CUDA/Vulkan llama.cpp link/API smoke (full CUDA and Vulkan engine
builds and standalone tiny-model generation verified 2026-12-27), the Stage 1a
native engine,
the Stage 1b adapter wiring for a single-model opt-in engine service, the Stage
2a bounded single-worker async generation queue, and Stage 2b NDJSON streaming
on that same worker (2026-12-25). The adapter owns an explicit-load engine
service with lazy generation auto-load and one generation worker; `/api/generate` uses the common dispatch
route to return either `AsyncResponse` (`stream:false`) or `StreamResponse`
(`stream:true`, Ollama-style NDJSON), health/tags/show stay responsive while
generation runs; model load/unload reject as busy instead of blocking (unload
supports `force=true`).
Multi-slot is a context pool (multiple independent contexts on one shared
model), not yet the C-bridge batched decode path; full Go parity remains open.
RPC client layout support
is available (RPC servers are registered at model load); chat and OpenAI
chat/completions surfaces exist, including non-stream and buffered streaming
tool calls for models with an embedded chat template. The default
`OL_CPPWORKER_ENABLE_LLAMA=OFF` build remains **4/4** and its engine
routes return an explicit 503. This is the native C++ `cppworker` adapter; the
Go worker (`cmd/cppworker`) remains the reference and fallback. The common
runtime is [`native/worker-runtime`](../../worker-runtime/README.md); this
module links it and does not modify it. A minimal standalone composition root
`ol_cppworker` is provided (`src/main.cpp`): explicit CLI/env host/port/token,
model catalog (`--model`/`--models-dir`), default model and engine options; no
implicit host/GPU/model defaults. The default build exposes health/version and
503 engine routes; an engine-enabled build exposes Stage 2b `/api/generate`.

## Verified native snapshot (2026-12-29)

- MSVC builds: CPU/CUDA/Vulkan each **9/9** CTest; MinGW **5/5**.
- Native-vs-Go contract smoke against `cppworker:gpu-r1256` with Qwen3-4B and
  `--with-tools` (tools+reasoning, non-stream and streaming): **PASSED**.
- R1253 native nested tool-argument coercion (`tool_args_coercion.hpp`, anyOf/oneOf,
  integer/number/boolean, schema properties/items) has unit coverage; live
  `read_files.start_line` returned integer `3`.
- Parallel MTP verified live on Qwen3.8-9B with a 2-class slotPlan
  (`max_slots=2`, `scheduler_slots=2`): two concurrent generate requests
  returned 200; aggregated `mtp_stats` showed requests=2, accepted=2,
  drafted=6 and `flags.mtp_parallel=true`. This is per-context MTP, not yet
  C-bridge batched decode. The pre-load draft reserve is scaled to 256 MiB
  per slot context. `LlamaEngine` now also has a native batched decode
  primitive (`decode_batch`/`clear_sequence`) with a two-sequence isolation
  test, plus `generate_batch` batched greedy generation (two requests,
  per-request max_tokens) and `decode_batch_all` verify-oriented token
  logits; none are yet wired to the scheduler. Per-seq MTP primitives
  (begin/process/draft/accept/reset/checkpoint+restore) are exposed and
  live-tested on Qwen3.8 with `CPPWORKER_TEST_MTP_MODEL`; `generate_batch`
  now also runs the MTP draft/verify/restore/replay loop for explicit MTP
  with `n_seq_max>1`. Adapter/scheduler wiring is still open. Hybrid
  Qwen35/Qwen4/Qwen3Next KV plans now count only attention layers (Qwen4
  QSA K-only indexer included); Qwen3.8-9B reports 8/33 KV layers with
  source=plan. Sliding-window metadata is also read and SWA layers are capped
  at the window; a tiny SWA fixture/route test covers the plan. Loop
  metadata expands KV slots by loop visits; a geometry probe test covers
  24 physical layers / 4 loops / 72 visitation slots. SWA patterns are
  mapped back through loop visits to physical layers. `size_vram` now uses
  the KV plan, GPU layer fraction, +10% KV safety and compute reserve on
  `/api/models`, `/api/model`, `/api/ps` and capacity plan entries. Capacity
  plan `ram_usable_mb` now applies the 4 GiB system reserve and honors
  `CPPWORKER_AVAILABLE_RAM_BYTES`. Load paths reject a CPU/non-mmap part
  whose weights+KV exceed usable RAM; slotPlan contexts are summed. Remote
  RPC RAM fallback remains open.
- R1254/R1255 native unloading state: `/health` and `/api/models` expose
  `unloading`; load/load-with-params/reload/unload return 409 `model_unloading`
  with `retryAfterMs` while unload is active; serialization already comes from the
  scheduler admin gate plus engine operation mutex.
- Node 13.34 remote check after the SWA plan: native Vulkan build loaded
  gemma-4-E4B and reported SWA KV plan (7 global + 35 SWA layers, window
  512, source=plan, total 25,690,112 bytes at ctx 256). RPC layout with
  D-drive Qwen3-4B and donor `192.168.13.34:50052` loaded 200 and
  `/api/chat` returned `OK`; temp donor/worker removed.
- Native GPU smoke on node 13.34 after R1253/R1254/R1255: CPU and Vulkan builds ran
  against the node's existing Qwen3 model (`Vulkan0` RTX 5060); full native-only
  smoke (tools+reasoning/streaming): **PASSED**. Temporary files were removed.
- Latest (after runtime config/outputBudget, info occupancy/load claims and
  parity readiness changes) 13.34 CPU/Vulkan native-only smokes PASSED; RPC layout
  last ran after the same inference-affecting changes and returned load 200 /
  chat 200 (`OK`, eval 1); temp files cleaned.
- RPC client layout after R1253–R1255: current-host D-drive Qwen3 + donor
  `192.168.13.34:50052` (llama.cpp `ggml-rpc-server` Vulkan donor); `/api/models/load`
  200 and chat 200 (`OK`, eval 1). The native build emits
  `rpc-tools/ggml-rpc-server.exe`; an optional local child supervisor starts the
  donor, reports `/api/info` and `/api/v1/cppworker/rpc-server/log`, stops it
  with the worker, supports runtime `rpcServerEnabled` / `rpcServerPort`
  updates through `config/update`, exposes the explicit `-d` device manifest in
  status, and restarts an exited child with exponential backoff and a 5 restarts
  per-hour budget (CLI `--rpc-server-restart` / `--rpc-server-no-restart`,
  `CPPWORKER_RPC_SERVER_RESTART`), and supports external-node mode via
  `--rpc-external-addr` / `CPPWORKER_RPC_EXTERNAL_ADDR` (no child; status probes
  the external address and marks `external=true`/`addr`), and
  `--rpc-server-debug` / `CPPWORKER_RPC_SERVER_DEBUG` (sets `GGML_RPC_DEBUG=1`
  in the child environment and exposes `debug=true`), and include-CPU device
  discovery (`CPPWORKER_RPC_SERVER_INCLUDE_CPU`, default on; local GPU names plus
  `CPU` are passed to `-d` when explicit devices are absent). Advanced restart
  telemetry remains open.
- Single-slot `slotPlan`, MTP auto-default/guard, HF download/pull/cleanup and the
  runtime config update/reload subset (MTP/MoE/RPC gates, `maxNCtx`/`maxNPredict`,
  `toolsThinking`, reasoning budget/message, HF endpoint, operatorLoad shadow
  gate, env-file reload; 79 method/path routes) are implemented.
- Multi-class `slotPlan` profiles create real contexts per class/count and are
  exposed in model cards
  (`slot_plan`, `slot_classes`, `slot_plan_active_slots`, `max_slots`,
  `kv_unified:true`) and `/health`
  (`slot_plans`); `GET /api/v1/cppworker/config` now also returns Go-shaped
  `loaded_models` cards with `context_size`/`parallel`/`slot_plan`/`slot_classes`
  plus `default_num_predict`/`output_budget_ceiling`, and a top-level
  `outputBudget` view (reasoning default/ceiling + env source)
  (existing `models` name list retained), and profile `slotPlan` is applied even
  when the profile sets
  `ignoreDefaults`. The scheduler worker pool is resized on load to the
  slotPlan count; each slot has an independent context on the shared model.
  Primary context is sized to the largest class. `max_slots` and
  `slot_plan_active_slots` report the real slot count, and `/api/info`
  exposes `scheduler_slots`. Multi-class route tests verify 2 slots. Internal
  batching over the C bridge remains Stage C.
- R1256 prefill budget is now applied to native single-slot decode too:
  `CPPWORKER_BATCHED_PREFILL_CHUNK` caps each prompt-prefill batch (default 128,
  `0` disables the cap); it is also exposed in `/api/v1/cppworker/flags`.
  Cooperative cancellation is checked between chunks. Batched/multi-slot
  scheduling itself remains open.
- Isolated canary dry-run: separate `balancer:r1256` on alternate ports (config
  from stack, temp state) + native worker registered as `native-canary`; native
  model loaded through the balancer and `/api/chat` returned 200 (`OK`, eval 1).
  A later canary profile copy with multi-class `slotPlan` (`agent` 32K + `chat`
  16K, `ignoreDefaults:true`) loaded through the same balancer; native `/health`
  reported `slot_plans` with 2 classes, chat returned 200. `/api/info` also
  exposes `slot_plans` (Go-shaped `plan` + `classes`), `max_n_ctx`,
  `in_flight_requests`, `queue_depth`, per-model `in_flight_age_sec` /
  `in_flight_oldest_model` / `in_flight_oldest_sec`, and `load_progress`/
  `loading`/`reload_pending`/`load_claims` while a load is in progress.
  A final dry-run on the
  same profile passed `/api/chat` tools+think 200 (tool_calls), `/api/chat`
  stream 200 (done), and OpenAI stream 200 (`[DONE]`); health showed 2 classes.
  Temp balancer/data/worker were removed; production stack was not switched.
  Extended dry-run through the same isolated balancer: `/api/chat` non-stream
  and stream, `/v1/chat/completions` stream with `[DONE]`, and `/api/chat` with
  tools all returned 200. A later run with `think=true` streaming and tool
  calling returned 200 with tool_calls present. Container, temp state and worker
  were removed.
  Production stack was not switched; multi-slot/parallel MTP remain blockers
  for final canary.

A flat auto-offload planner now resolves explicit `gpuLayers:-2` loads: it
derives GPU layer count from model size, flat KV plan, local free VRAM plus free
VRAM of admitted RPC endpoints, 5% headroom and 512 MiB overhead; all layers fit
→ `-1`. When `operatorLoad.nCpuMoe` is set, expert tensors (`blk.*_exps`) of
those first blocks are excluded from the GPU weight pool; model cards expose
`expert_bytes` (Qwen4 35B-A3B: ~20.7 GB). SWA/loop/QSA and RAM-side memfit
remain open.

Still open before the Go worker can be retired: C-bridge batched decode,
per-seq verify/rollback, full memfit and the final canary. Parallel MTP per
slot context is verified; C-bridge batched decode is not yet wired. P-9 buffered and balancer auto-stream paths
have been verified separately.

## Latest Go-worker parity baseline (2026-12-29: gpu-r1256)

The Go worker remains the reference and fallback. The latest parity review is
[`docs/plans/2026-12-24-cpp-worker-network.ru.md` §0.1](../../../docs/plans/2026-12-24-cpp-worker-network.ru.md);
the native port must eventually preserve:

- operator-only `operatorLoad` (`moeCacheMib`, `moeCacheCpuShare`, `nCpuMoe`,
  `mtp`) with requested/planned/applied, capability gates and
  `/api/v1/cppworker/operator-load/advice`; never inference-body control;
- MTP target/draft helper: native supports single-sequence default-on/opt-out
  (`CPPWORKER_ENABLE_MTP` + `operatorLoad.mtp=false`), `mtp_stats`, advisor
  draft reserve, pre-load 256 MiB free RAM/VRAM guard and env reasoning-budget
  fallback; parallel MTP and per-seq verify/rollback remain;
- RPC build/client registration exists (`--rpc-enable --rpc-servers`, TCP peer
  probe, RPC devices used during model load, capacity/plan `rpc_ready`/
  `rpc_servers`/`rpc_excluded` from TCP probes plus donor build/proto gate),
  (`CPPWORKER_RPC_REQUIRE_VERSION`, `CPPWORKER_RPC_EXPECT_BUILD`,
  `CPPWORKER_RPC_NODE_HTTP_PORT`); `/api/v1/cppworker/config`, `/api/info`
  and `/api/models` expose explicit client role / configured servers /
  disabled local `rpc-server`; capacity/plan reads remote VRAM/RAM from the
  donor device manifest, while full memfit accounting remains;
- backend exclusion is balancer-owned (`observed`/`eligible`/`reserved`,
  R1196–R1217): the worker reports evidence and does not own disabled filtering;
- R1124/R1126 protocol behavior: data-driven `<SPECIAL_n>` filtering,
  `/api/v1/cppworker/rpc-server/log` summary, profile/reasoning defaults and one
  structured chat parser; R1123 usage/counts flow to the balancer call ledger.
- Latest parity after slotPlan/host-expert/debug-bundle changes against
  `cppworker:gpu-r1256` (with tools): **PARITY SMOKE PASSED**.
- Parity stability note: Go `POST /api/models/load` is asynchronous (202), so a
  stable harness must poll `/api/models` and `/api/ps` until loaded. A clean CPU
  run (`CPPWORKER_GPU_LAYERS=0`, `CPPWORKER_AUTO_OFFLOAD=false`) with readiness
  polling PASSED. Earlier intermittent failures coincided with async Go
  loading/GPU contention and were not native mismatches.
- P-9 surface matrix: `tests/surface_matrix.py` sends one tools+think fixture
  through Ollama non-stream/stream and OpenAI Chat Completions non-stream/stream
  and checks assistant payloads plus identical tool-call semantics. Latest run:
  all four returned `echo {"x":1}`; `SURFACE MATRIX PASSED`. Buffered run
  (`CPPWORKER_TOOLS_STREAM_CONTENT=0`) passed the same matrix. Balancer
  auto-stream (`LB_OPENAI_AUTO_STREAM=true`) returned 200 JSON for plain and
  tools+think non-stream requests.

Major parity items (parallel MTP, multi-slot scheduler/classes, HF bundle/advanced flows) remain unimplemented; the current
Stage 2b+ adapter covers health/identity, the single-model engine with lazy
auto-load, profiles/operatorLoad defaults, managed copy/delete/export, generate/
chat/OpenAI/completions streaming, cancel/usage/reasoning/stop, non-stream and
buffered streaming tool calls, last-prompt diagnostics, and the subset listed
below. A contract-level native-vs-Go smoke exists, including optional tool-call
checks.

## Scope

Implemented:

- `CppWorkerAdapter : ol::worker_runtime::WorkerAdapter` with `name() ==
  "cppworker"`;
- public `GET /health`, `GET /api/health` and `GET
  /api/v1/cppworker/health`; the Go-compatible `status`/`version` pair is
  extended with an `engine` object reporting real availability, loaded state
  and loaded model when the engine is enabled, or explicit `unavailable`;
- public `GET /api/version` with the bridge version plus Go-shaped build
  identity fields from `pkg/version.About.Fields()` (unchanged by the engine);
- `CppWorkerBuildIdentity`, `CppWorkerConfig`, `CppWorkerState`,
  `CppWorkerRegistrationConfig`, `CppWorkerEngineConfig` and
  `CppWorkerModelSpec` configuration objects. Engine/model configuration is
  disabled by default, has no model path/name and no implicit GPU offload;
  `generation_queue_limit` is the explicit waiting-queue bound (0 by default,
  meaning no waiting queue);
- `make_api_auth(config)` helper carrying cppworker's `authMiddleware` policy;
- adapter-owned `ol::worker_runtime::RegistrationSession` start/stop with Go
  cppworker's registration payload, 409-as-success policy and DELETE on stop;
- an opt-in `OL_CPPWORKER_ENABLE_LLAMA` build of the in-repo `c/llama.cpp`
  (static CPU `llama`/`ggml`, optionally CUDA via `OL_CPPWORKER_LLAMA_CUDA` or
  Vulkan via `OL_CPPWORKER_LLAMA_VULKAN`) with the model-independent
  `ol_cppworker_llama_smoke` target;
- the Stage 1 static library `ol_cppworker_llama_engine` with a single-owner
  RAII `LlamaEngine`, plus the Stage 1b `EngineService` owned by the adapter:
  configured name/path catalog and optional default model, explicit load/unload
  plus lazy generation auto-load with at most one loaded model, serialized engine
  access, `GET /api/tags`,
  `GET /api/show`, public generation `POST /api/generate`, and auth-wrapped
  `POST /api/models/load` and `POST /api/models/unload`;
- the Stage 2a `GenerationScheduler` owned by the adapter: one worker thread,
  bounded waiting queue, async completion, accepted-request accounting, queued
  job cancellation on stop, and an admin gate that makes load/unload return
  `409` while generation is queued/running;
- the Stage 2b streaming path: `LlamaEngine` token callbacks, an NDJSON
  `StreamResponse`/`StreamWriter` worker path sharing the same queue and admin
  gate, pre-header streaming queue reservation, start-once/finish-once stream
  handling, and honest NDJSON error frames for stopped queued streams;
- CMake static library `ol_cppworker_adapter` and executable `ol_cppworker`;
  default CTest **4/4** (adapter, reasoning parser, CLI help, registration), and
  the common runtime
  added from `../../worker-runtime` with its own tests disabled. With
  `OL_CPPWORKER_ENABLE_LLAMA=ON` the opt-in CTest set adds smoke, engine, engine
  routes and async generation. In this increment the MSVC engine-enabled
  `ol_cppworker` and `ol_cppworker_llama_routes` were built and the route test
  passed; the full seven-test opt-in suite was not rerun.

Explicitly out of scope in this increment:

- multi-slot scheduler/queue classes/priorities, parallel engine generation
  (the single worker serializes accepted requests), automatic model replacement,
  load force (stream disconnect is
  detected via `StreamWriter::closed()`, non-stream via the common runtime's
  `AsyncResponse` cancellation flag),
  model registry beyond the
  explicit catalog, model profiles,
  `/api/models/load-with-params` and `/api/models/reload` support the
  explicit subset below (including flashAttn/useMmap/kvCacheType and
  `operatorLoad.nCpuMoe`/`moeCacheMib`/`moeCacheCpuShare` with `mtp=false`);
  unsupported semantic fields return `501`, invalid/unsupported operatorLoad
  values return `400`;
- full Go cppworker parity,
  OpenAI
  logprobs,
  grammars;
- sampling controls beyond
  `temperature`/`top_k`/`top_p`/`seed`/penalties/`min_p`/`typical_p`/
  `mirostat`/`mirostat_tau`/`mirostat_eta`/`min_keep`/`top_n_sigma`/
  `xtc_probability`/`xtc_threshold`/`dry_multiplier`/`dry_base`/
  `dry_allowed_length`/`dry_penalty_last_n`/`dry_sequence_breakers`
  (generation defaults to deterministic greedy); repeated prompts reuse a
  common resident KV prefix when the model's memory supports partial removal;
- a local RPC `rpc-server` child and its log; full RPC proto negotiation/unknown-donor
  rejection and RPC `rpc_excluded` classification beyond the current gate/TCP evidence;
  CUDA/Vulkan are opt-in backends; the cgo/C ABI bridge is not used;
- `config/update` is a small subset (MTP/MoE gates, runtime limits, toolsThinking,
  reasoning budget/message); `config/reload` reloads supported `CPPWORKER_*`
  gates from an explicitly configured `--env-file`; the remaining admin/debug/
  thermal surfaces and full Go config file semantics are absent;
- access-log/error-response middleware and other admin/debug surfaces (CORS,
  OPTIONS preflight and handler-exception recovery are implemented in the
  common worker runtime);
- registration status/debug HTTP endpoints, inbound registration surfaces;
- full Go env/flag/identity-file configuration parity (the standalone CLI has
  its own explicit minimal flags; see `src/main.cpp`).

Registration is an outbound self-registration feature only and adds no HTTP
routes. The adapter uses the common runtime for HTTP, routing, auth and the
registration session. It contains no host-, GPU- or model-specific values; the
default build has no llama.cpp dependency, registers the engine routes, and
returns `503` from them (the opt-in targets are described below).

## Routes

| Method | Path | Auth | Response |
|---|---|---|---|
| `GET` | `/health` | public | `200` `status`, `version`, `engine` state |
| `GET` | `/api/health` | public | same as `/health` |
| `GET` | `/api/v1/cppworker/health` | public | same as `/health` |
| `GET` | `/api/version` | public | `200` bridge version + build identity JSON |
| `GET` | `/api/info` | public | `200` native identity/engine/loaded-model diagnostics (documented subset; no GPU/net/perf metrics) |
| `GET` | `/api/gpu` | public | `200` `gpuCount` + `devices` from ggml GPU/IGPU backends (`index`, `name`, `description`, `type`, `vramTotalMB`, `vramFreeMB`); CPU build returns `gpuCount:0`; this is backend device telemetry, not NVML |
| `GET` | `/api/v1/cppworker/config` | public | `200` read-only native config subset (`config`, model names, uptime); no token/identity secrets |
| `PUT` | `/api/v1/cppworker/config/update` | `auth.wrap` | `200` native config-update subset: `enableMTP`, `enableMoECache`, `enableNCPUMoe`, `rpcEnabled`, `rpcServerEnabled`, `rpcServerPort`, `rpcServers`, `rpcRequireVersion`, `rpcExpectBuild`, `rpcNodeHttpPort`, `hfEndpoint`, `maxNCtx`, `maxNPredict`, `toolsThinking`, `toolsStreamContent`, `historyCompact`, `reasoningBudget`, `reasoningTokenBudget`, `reasoningBudgetMessage`, `defaultNPredictReasoning`, `reasoningMinNPredict`, `reasoningFallbackWithoutThinking`, `toolLoopLimit`, `operatorLoadShadow`, `chatParseEnabled`; unsupported keys returned in `validation_errors` |
| `POST` | `/api/v1/cppworker/config/reload` | `auth.wrap` | `200` reads `--env-file`/`CPPWORKER_ENV_FILE` and applies the supported runtime gates (`CPPWORKER_ENABLE_MTP`, MoE gates, `RPC_ENABLE`/`RPC_SERVERS`/`RPC_REQUIRE_VERSION`/`RPC_EXPECT_BUILD`/`RPC_NODE_HTTP_PORT`, `TOOLS_THINKING`, `MAX_N_CTX`, `MAX_N_PREDICT`, `REASONING_BUDGET`/`REASONING_TOKEN_BUDGET`/`REASONING_BUDGET_MESSAGE`, `HF_ENDPOINT`, `OPERATOR_LOAD_SHADOW`, `CHAT_PARSE`, `TOOLS_STREAM_CONTENT`, `HISTORY_COMPACT`, `DEFAULT_N_PREDICT_REASONING`, `REASONING_MIN_N_PREDICT`, `REASONING_FALLBACK_WITHOUT_THINKING`, `TOOL_LOOP_LIMIT`); `404` no file; response `{status:"reloaded",applied,env_file}` |
| `GET` | `/api/v1/cppworker/config/runtime` | public | `200` loaded models with name/state/size/loaded_at/options, GGUF geometry, flat `kvPlan` and split fields; `503` engine unavailable |
| `GET` | `/api/v1/cppworker/flags` | `auth.wrap` | `200` R1218 diagnostics snapshot: filtered/redacted `env` + `env_count`, `version`/`build_identity_digest`, `effective` native config + operator gates + `env_effective`, and per-model runtime facts; authMiddleware-like token required |
| `GET` | `/api/tags` | public | `200` catalog models with `name`/`model`/`loaded`/`state`/`default`/`size`/`digest`/`modified_at` and GGUF `details` (`format`, `family`/`families` when known, `parameter_size`, `quantization_level`); `digest` is SHA-256 over path+name+size (not model bytes) |
| `GET` | `/api/ollama/tags` | public | alias of `/api/tags` |
| `GET`/`POST` | `/api/show` | public | `200` configured model state; POST reads `name`/`model` JSON; includes `digest`/`modified_at`/GGUF `details` (aliases add `parent_model`); metadata when loaded; engine builds add `capabilities`/`loadCapabilities`, geometry, flat `kvPlan`, and loaded `operator_load`/`tensor_split`/`split_mode`; `404` unknown; `503` engine unavailable |
| `GET` | `/api/models` | public | `200` loaded models plus current loading/failed progress entry (`state`, `loadingProgressPct`, optional `loadingSizeBytes`/`error`), including GGUF geometry, `digest`, `modified_at`, `details` (n_heads/n_kv_heads/key/value/expert/nextn), flat `kvPlan`, `capabilities`/`loadCapabilities`, and `operator_load`/`operator_load_planned`/`operator_load_applied` when configured; empty list when none loaded; `503` engine unavailable |
| `GET` | `/api/model` | public | `200` one loaded model card by `name`/`model` query (GGUF geometry, `digest`/`modified_at`/`details`, flat `kvPlan`, `capabilities`, `loadCapabilities`, operator-load fields); `400` missing name; `404` not loaded |
| `POST` | `/api/create` | `auth.wrap` | `200 {"status":"created","name":...}`; JSON `name`, `from` (or `modelfile` with a `FROM` line); creates a `<name>.gguf.json` alias sidecar in `models_dir`, rescans, and makes the alias available immediately; `400` invalid name/source; `404` source model; `409` name/sidecar conflict; `503` models directory/engine unavailable |
| `POST` | `/api/copy` | `auth.wrap` | copies a model file (or a complete split set, `split`/`filesCopied`) into `models_dir` as `<destination>.gguf` or `<destination>-0000N-of-0000M.gguf` parts with a `<destination>.gguf.json` sidecar and refreshes the catalog; `400` missing/invalid names; `404` source; `409` existing destination/missing split part; `503` no models dir/engine |
| `GET`/`HEAD` | `/api/models/export/manifest` | `auth.wrap` | `200` export manifest for `?name=` (`name`, `model`, `split`, `complete`, `fileCount`, `totalBytes`, `parts[]` with name/size/index/exists); `403` path outside `models_dir`; `404` unknown; `503` engine unavailable |
| `GET`/`HEAD` | `/api/models/export` | `auth.wrap_stream`/`auth.wrap` | chunked binary download of a managed model file; single file or split part selected with `?part=1..N`; single `Range: bytes=...` returns `206` with `Content-Range`/`Accept-Ranges: bytes`; headers `ETag`, `Last-Modified`, `X-Model-Filename`, `X-Model-SizeBytes`, split `X-Model-Part`/`X-Model-Parts`; `If-Modified-Since` (without Range) or `If-None-Match` returns `304` (If-None-Match wins over Range); matching date/ETag `If-Range` preserves Range, stale If-Range returns full `200`; `409` split without part/incomplete set; non-numeric/trailing-junk `part`/Range values are rejected (`404`/`416`); `416` includes `Content-Range: bytes */size`; `403` path outside; `404` unknown/out-of-range/missing file; `503` unavailable |
| `POST` | `/api/models/import` | `auth.wrap` | `200` local GGUF upload (`?filename=plain.gguf`, optional `overwrite`, `size`, `sha256`) writes via `.importing` temp, verifies size/SHA-256, atomically renames, registers the model in the live catalog; `400` `filename_required`/`invalid_filename`/`invalid_gguf` (magic/version or full structural validation)/`size_mismatch`/`sha256_mismatch`; `409 model_exists`; `503` models dir missing |
| `POST` | `/api/delete` | `auth.wrap` | `200 {"status":"deleted",...}`; deletes an alias sidecar, or a managed configured GGUF under `models_dir` (single file or complete split set) plus its `.deleted.json` persistence marker and removes catalog/aliases from memory; `409` loaded/missing file/missing split part; `501` outside `models_dir`; `400` unsafe name; `404` unknown; `503` unavailable |
| `POST` | `/api/models/delete` | `auth.wrap` | alias of `/api/delete` with the same name/body contract |
| `DELETE` | `/api/delete` | `auth.wrap` | alias-sidecar deletion with `?name=`; same contract as POST `/api/delete` |
| `DELETE` | `/api/models/delete` | `auth.wrap` | alias-sidecar deletion with `?name=`; same contract as POST `/api/models/delete` |
| `GET` | `/api/models/effective` | public | `200` request/profile/default/effective ctx/kv/useMmap and loaded-model facts for `?model=`; loaded includes operator/split fields; the `profile` field exposes the cached synced profile when fetched; flat `kvPlan` and flat memory estimate (model+KV+1GiB overhead vs probed free RAM/VRAM) are included when geometry is available, with a non-authoritative note; `400` missing/invalid query |
| `GET` | `/v1/models` | public | `200` OpenAI model list for loaded models; `503` engine unavailable |
| `GET` | `/api/ps` | public | `200` Ollama loaded-model shape (`name`, `size`, `size_vram` using loaded GPU-layer options, `digest`, `expires_at`, `details` with alias `parent_model`); `503` engine unavailable |
| `POST` | `/api/models/load` | `auth.wrap` | `200` loaded/already_loaded with `applied` by default; `?wait=false` returns `202` immediately with `progressUrl`/`location`/`estimatedLoadTimeMs` and runs the load in background; accepts `plan_id` from capacity/plan; accepts the legacy name/path body plus the load-with-params option subset (`gpuLayers`, context/batch/parallel/nThreads, flashAttn/useMmap/kvCacheType, splitMode/tensorSplit, MoE operatorLoad); `409` another model loaded or generation busy; `404` unknown; `400` invalid; `500` load failure; `503` engine unavailable/stopping |
| `GET` | `/api/models/load/progress` | public | `200` last/current load progress (`name`, `state`: loading/loaded/failed, `loadingProgressPct`, `loadingSizeBytes`, `elapsedMs`, timestamps, optional `error`); no model query returns `models`/`count`; loaded model returns state loaded/100; `404` unknown/unloaded without progress |
| `GET` | `/api/models/load/progress/stream` | public | SSE `text/event-stream` load progress; single `model` closes on loaded/failed, no model emits `models`/`count` and stays open until close; keepalive comments every 15s; `404`-equivalent terminal state is an SSE `not_found` event |
| `POST` | `/api/models/load-with-params` | `auth.wrap` | `200` loaded/already_loaded with `applied` by default; `?wait=false` returns `202` + `progressUrl`; accepts `plan_id`; supports `gpuLayers`, `contextSize`, `contextPerSeq`, `batchSize`, `parallel`, `nThreads`, `flashAttn`, `useMmap`, `numa`, `enableReasoning`, `kvCacheType`, `splitMode`, `tensorSplit`, and operator `operatorLoad` (`nCpuMoe`/`moeCacheMib`/`moeCacheCpuShare`; `mtp=true` for MTP-capable models; R1219 `mtpMaxDraft` 1..16 only with `mtp=true`; native MTP is single-sequence/opt-in); `501` other load fields; `400` invalid/MoE-on-dense/MTP-on-non-MTP/MoE-cache-share-without-cache with stable `code` (`operator_gate_disabled` for MTP unavailable, `operator_load_invalid` otherwise); `404`/`409`/`500`/`503` errors |
| `GET` | `/api/models/files` | public | `200` read-only disk inventory of `models_dir` (`files`, `aliases`, `aliasCount`, `dir`, `count`, `scannedAt`); engine-enabled builds add cached GGUF header `capabilities` (`nLayers`, `architecture`, `reasoning`, `moe`, `mtpModel`, optional `maxContext`/`expertCount`/`expertUsedCount`/`nextnPredictLayers`), `loadCapabilities` (native MTP/MoE features currently off), `sizeLabel` and expert/nextn top-level fields; `dirError` when unset/unreadable; no catalog mutation |
| `GET` | `/api/infer/active` | public | `200` active + queued generation snapshot (`request_id`, `user_id`, `model`, `backend`, `active`); `503` no worker |
| `GET` | `/api/infer/users` | public | `200` active/queued counts per `X-User-Id` user; `max_per_user:0`, `enabled:false`; `503` no worker |
| `GET` | `/api/infer/metrics` | public | `200` totals + per-model counters (`requests`, errors, `cancelled`, `tokens`, `prompt_tokens_reused`, avg/p50/p95/p99) from engine-completed requests; `active_requests` includes active+queued; GPU memory totals come from ggml devices; `503` no worker |
| `GET` | `/api/rpc-link-probe` | public | `200` `application/octet-stream` deterministic payload, `bytes` clamped to 64 KiB..64 MiB (default 8 MiB), `Cache-Control: no-store`; `400` invalid bytes |
| `GET` | `/api/v1/cppworker/rpc-peers` | public | TCP probe of configured RPC endpoints: `{servers:[{addr,reachable,latencyMs,error}],reachable,total,rpcEnabled,probe:"tcp"}`, or truthful disabled (`rpcEnabled:false`) when RPC is not enabled/configured; `?bench=1&mb=N&benchPort=P` adds HTTP `linkSpeed` measurements |
| `GET` | `/api/v1/cppworker/rpc-devices` | public | native RPC-client status: configured `servers`, `enabled`, `running` (after a model load), empty local `rpc-server` child `devices`, with note |
| `GET` | `/api/v1/cppworker/link-bench` | public | `200` usage/`maxMb:64`/note for the native link-bench contract |
| `POST` | `/api/v1/cppworker/link-bench` | public | reads the body and returns `bytes`, `durationMs`, `mbps`; timing starts at request read on the serving thread (coarse; includes headers and any keepalive idle) |
| `GET` | `/api/v1/cppworker/debug/last-prompt` | `auth.wrap` | `200` latest inference snapshot (stream and non-stream) (`model`, `endpoint`, estimated `prompt_chars`, `prompt_tokens`, `generated_tokens`, `n_ctx_loaded`, `has_tools`, `status`, `timestamp`, `error`, note); `404` none recorded |
| `GET` | `/api/v1/cppworker/debug/bundle` | `auth.wrap` | `200` native diagnostics ZIP (`README.txt`, `info.json`, `identity.json`, `flags.json`, redacted `env.json`, `gpu.json`, `mtp.json`, `rpc-server-log.json`, `config.json`, `last-prompt.json`, `logs.txt`); no Go log/crash rings in the native bundle |
| `POST` | `/api/v1/cppworker/capacity/plan` | `auth.wrap` | `200` native flat capacity plan: `plan_id`, `fresh`, `models` with active query counts, free/total RAM/VRAM and layout fields, RPC `rpc_ready`/`rpc_servers`/`rpc_excluded` from TCP probes, and `expires_at`; with `lease` (default true) the token is one-time and consumed by load/reload `plan_id`; explicit non-memfit/remote-VRAM note; `400` invalid JSON/fields; `503` engine unavailable |
| `POST` | `/api/pull` | public | `hf:<repo>/<filename>` / `<repo>/<filename>` starts the HF downloader (`202`, `status:"pulling"` + progress) or returns `200` `status:"present"` when the file already exists; names without `/` return `501` (Ollama registry pull unsupported); `400` missing name/invalid JSON; `500` start failure |
| `POST` | `/api/push` | public | `501` — Ollama registry push is not supported for llama.cpp backends |
| `POST` | `/load` | `auth.wrap` | alias for `/api/models/load` (balancer warmup) |
| `GET` | `/api/v1/cppworker/crash-evidence` | `auth.wrap` | truthful `enabled:false` + note; native worker has no crash-evidence file |
| `POST` | `/api/v1/cppworker/reset-reload-counter` | `auth.wrap` | `200` truthful no-op reset (`resetCount:0`); native worker has no RAM-fallback reload counters; optional JSON `model` |
| `GET` | `/api/hf/search` | public | `200` Hugging Face search over GGUF repos (`results`, `count`, `query`), enriching each repo with weight files (`files`, `totalSize`, `hasGguf`, `recommended`); supports `limit` 1..100, optional `task`, `X-HF-Token`/Bearer; `400` missing query; `500` upstream failure; follows tree `Link` cursors up to 10 pages; Windows WinHTTP only |
| `GET` | `/api/hf/files` | public | `200` Hugging Face model weight tree (`files`, `count`, `modelId`, `revision`), sorted by size with `path`/`sizeBytes`/`format`/`isGGUF`/`quantization`; `revision` defaults to `main`; `400` missing `modelId`; `500` upstream failure; follows tree `Link` cursors up to 10 pages; Windows WinHTTP only |
| `POST` | `/api/hf/download` | public | `202` starts an asynchronous download to `models_dir` (`modelId`, optional `filename`/`revision`/`quantization`/`sizeBytes`; auto-selects a weight file when filename is omitted), returns `status:started` + progress; supports resume via `.download` Range, `400` invalid request, `500` start failure; Windows WinHTTP only |
| `GET` | `/api/hf/progress` | public | `200` current/historical download progress for `modelId` + `filename` (`downloaded`, `totalBytes`, `progressPct`, `speedBps`, `status` (`downloading`/`completed`/`failed`/`interrupted`/`cancelled`), paths, `resumable`/`resumedFrom`); `404` unknown; Windows WinHTTP only |
| `GET` | `/api/hf/downloads` | public | `200` `active`, `history`, and `orphans` (`.download` files not attached to active tasks); Windows WinHTTP only |
| `POST` | `/api/hf/cancel` | public | `200` cancels an active download by `modelId` + `filename`, removes its `.download` partial (Go cancel semantics), and waits for its thread to stop; `404` no active download; Windows WinHTTP only |
| `DELETE`/`POST` | `/api/hf/cleanup` | public | `200` deletes a downloaded final file and/or `.download` partial by `filename` (query for DELETE, JSON for POST); returns `status:"deleted"` + `result` (`tempDeleted`, `finalDeleted`, `bytesFreed`) or `status:"noop"` for missing files; `400` invalid/missing filename; Windows WinHTTP only |
| `GET` | `/api/v1/cppworker/rpc-server/log` | `auth.wrap` | truthful disabled RPC server log (`enabled:false`, `state:"disabled"`, empty `lines`) |
| `GET` | `/api/v1/cppworker/operator-load/advice` | public | `200` MoE/MTP facts, context, optional `freeVramMb`/`freeRamMb`; with a budget for a MoE model returns `estimated=true`, `recommendedOperatorLoad`, `estimatedFit`/`rpcRecommended`, budget and warnings; dense returns `estimated=true` + not-MoE reason; no budget stays descriptive; `400` missing/invalid model, `404` no metadata |
| `POST` | `/api/v1/cppworker/operator-load/advice` | public | same as GET with optional JSON `model`/`name`, `contextSize`, `gpuLayers`, `kvCacheType`, `freeVramMb`, `freeRamMb` overrides |
| `GET` | `/metrics` | public | `200` Prometheus text exposition: totals, active counts, model labels, request count/tokens/cancelled/prompt_tokens_reused, GPU-memory gauges, duration quantiles/sum/count |
| `GET` | `/api/v1/cppworker/metrics` | public | same documented native identity/engine subset as `/api/info` |
| `GET` | `/api/models/active-queries` | public | `200` active/queued counts per model or `?model=<name>` (`activeQueries`); `503` no worker |
| `POST` | `/api/models/refresh` | public | `200` fresh disk inventory using the same shape/capabilities as `/api/models/files`; discovers new single/split GGUFs into the live catalog and prunes/refreshes alias sidecars |
| `POST` | `/api/cancel` | `auth.wrap` | `200` `{"cancelled":N,"by":"all|model|user|id"}` for active and matching queued generation(s); with `cancel_load:true`, `model`, and no cancelled generation returns `by:"load"` plus `status:"cancel_requested|no_active_load"`; `404` unknown `request_id`; `503` no worker |
| `POST` | `/api/tokenize` | `auth.wrap` | `200` exact tokenizer counts when the model is loaded, otherwise labelled heuristic estimate; `text` and/or `messages`; `400` invalid input |
| `POST` | `/api/models/reload` | `auth.wrap` | `200` reloaded with `applied` by default; `?wait=false` returns `202` + `progressUrl`; accepts `plan_id`; requires a currently loaded model; same option subset as `load-with-params` (including `flashAttn`/`useMmap`/`numa`/`enableReasoning`/`kvCacheType`/`splitMode`/`tensorSplit`); `force=true` cancels the model's generations, waits up to 5s for the admin gate, then unloads/loads and returns `force`/`cancelled`; `501` other fields; `400`/`404`/`409`/`503` errors |
| `POST` | `/api/models/unload` | `auth.wrap` | `200` unloaded; `force=true` (query/body) cancels the model's generations and any active load, waits up to 5s for the admin gate, then unloads; `409` busy; `404` not loaded; `400` invalid; `503` engine unavailable/stopping |
| `POST` | `/api/chat` | public | `200` non-stream assistant message or NDJSON stream; accepts `think` bool/string, `options.temperature`/`top_k`/`top_p`/`min_p`/`typical_p`/`seed`/penalties, `template` (explicit chat template override), `format`/`grammar`, `logit_bias`, and `tools`/`tool_choice`/`parallel_tool_calls` (embedded or override template; JSON/XML `<tool_call>` fallback); tool-path reasoning echo follows `CPPWORKER_TOOLS_THINKING` (`auto` default, `on`, `off`); returns Ollama `tool_calls` with `done_reason=tool_calls`; streaming tools forward content deltas while holding back tool-call markers (`CPPWORKER_TOOLS_STREAM_CONTENT`, default on; `false` restores buffered content) and emit the final tool-call frame; `400` invalid messages/sampling or tools without a model/override template; `501` `raw`; `409` model conflict; `503` engine unavailable |
| `POST` | `/v1/chat/completions` | public | `200` OpenAI `chat.completion` or SSE `chat.completion.chunk` stream; accepts `stop`, `stream_options.include_usage`, `temperature`/`top_p`/`seed` (native `top_k`), output-level `think`/`chat_template_kwargs.enable_thinking`/`reasoning_effort`, `tools`/`tool_choice`/`parallel_tool_calls`, and `response_format` (`text`, `json_object`, `json_schema`); JSON-schema grammar constrains generation; returns OpenAI `tool_calls` with `finish_reason=tool_calls`; streaming tools forward content deltas with marker holdback and emit tool-call/usage chunks (`CPPWORKER_TOOLS_STREAM_CONTENT`); `400` tools without a template, invalid sampling or invalid response_format; `501` response_format with tools/functions/function_call; `400`/`409`/`503` errors |
| `POST` | `/v1/completions` | public | `200` OpenAI `text_completion` or SSE chunks; accepts `stop`, `temperature`/`top_p`/`seed` (native `top_k`), and `response_format` (`text`, `json_object`, `json_schema`) with GBNF grammar; `echo` prepends the raw prompt; `logprobs` 0..5 returns token/top alternatives in non-stream and per-token SSE chunks; `501` best_of/suffix/functions; `400`/`409`/`503` errors |
| `POST` | `/api/embed` | public | `200` Ollama `{"model","embeddings":[[...]],"prompt_eval_count"}` with `input` string or array; auto-loads a configured model; `400`/`409`/`503` errors |
| `POST` | `/api/embeddings` | public | `200` legacy `{"embedding":[...]}` for `input`/`prompt` string; auto-loads a configured model |
| `POST` | `/v1/embeddings` | public | `200` OpenAI `list`/`data`/`usage` for `input` string or array; auto-loads a configured model |
| `POST` | `/api/generate` | public | dispatch: `stream=false` async `200` normal Ollama JSON; `stream=true` `200` `application/x-ndjson` StreamResponse; accepts `system`, `raw`, `template` (explicit chat template override), `context` token-id array for continuation, `options.temperature`/`top_k`/`top_p`/`min_p`/`typical_p`/`seed`/`num_predict`/penalties, `format`/`grammar`, `logit_bias`; returns per-response `context` (prompt prefix + generated tokens); `409` wrong loaded model/admin busy; `429` queue full; `400`/`404`/`503` errors |
| `POST` | `/api/ollama/generate` | public | alias of `/api/generate` (same dispatch/streaming/options/errors) |

These seventy-nine method/path routes are registered. `/api/models`, `/api/ps` and `/v1/models`
are loaded-only and intentionally minimal: `/api/models` carries
name/state/size/default/loaded_at, `/api/ps` uses Go's digest formula and
reports GGUF architecture/parameter size/quantization with a weights-only
`size_vram` estimate (KV/buffer reserve not yet modelled), and `/v1/models`
uses OpenAI id/object/created/owned_by/capabilities. None carries the full Go
memory/fit/operator fields. `/api/tags` lists the configured catalog. Unlike Go,
`/api/show` accepts both `GET` query and Go-style `POST` JSON; all other Go
surfaces remain `404`. `/api/info` is a deliberately documented subset:
build identity, `version`, `engine`, `loadedModels`, `totalModels`, `models`,
`cancel_supported` and `uptimeSeconds`; Go GPU/network/query/USAGE metrics are
not yet implemented.

When the engine is available, `POST /api/generate` is registered through the
common dispatch route. A valid `stream=false` request returns `AsyncResponse`;
the owned worker completes the final normal JSON response. A valid
`stream=true` request reserves a bounded queue slot before headers and returns
a `StreamResponse` producing Ollama-style NDJSON from the same worker.
Validation, engine-unavailable, queue-full and admin-busy failures are normal
JSON `Response`s chosen by the dispatch handler; in particular a streaming
queue-full request is rejected with `429` before any stream headers are sent.
When the engine is unavailable there is no worker/queue to enqueue into; the
same route performs the existing explicit `503`. Queue-full uses **`429 Too
Many Requests`** (engine-unavailable remains `503`), and a model load/unload
that would wait for generation returns **`409 Conflict`** rather than blocking
the io_context thread. The exact queue bounds and stop semantics are described
in the Stage 2a section below.

The common router is exact-path and method-aware:

- query strings are ignored for matching
  (`/api/v1/cppworker/health?probe=1` and `/api/version?detail=1` match);
  `/api/show` and `/api/models/unload` parse `name`/`model` aliases;
- a wrong method on a known path returns `405` with `Allow: GET` or
  `Allow: POST`; for example `GET /api/models/load` and `GET /api/generate`
  advertise `POST`, while `POST /api/tags` and `POST /api/show` advertise
  `GET`;
- unknown paths and out-of-scope Go routes (the debug bundle, etc.) return `404`;
- trailing-slash variants are not registered; `HEAD` is registered only for
  `/api/models/export` and `/api/models/export/manifest`.

## Auth decision

The four health/version routes, `/api/info`, `/api/tags`, `/api/show`,
`/api/models`, `/api/ps`, `/v1/models`, `/api/generate`, `/api/chat` and
`/v1/chat/completions` and `/v1/completions` are public. This matches Go's public health/version/generate/tags/show surface
(Go's `/api/show` is POST, while this adapter's GET variant is public). The
adapter wraps only `POST /api/models/load` and `POST /api/models/unload` with
`ol::worker_runtime::ApiAuth`, matching Go's use of `authMiddleware` around
model load/unload. The inbound token is not copied into adapter state, logged,
or emitted in any HTTP response. The two registration tokens below also travel
outbound only and are never returned by a worker route.

`make_api_auth(config)` prepares the common auth object used by the wrapped
load/unload handlers with cppworker's rules:

- `Authorization: Bearer` first, `X-API-Token` fallback;
- per-route enforcement, **not** `before_routing`, matching Go's
  `authMiddleware(next)` wrappers: public routes and unknown paths are not
  gated;
- compact `{"error":"unauthorized"}` 401 body;
- an empty token enables the common runtime's dev mode/pass-through, matching
  Go's behavior when no API_TOKEN env is configured.

`CppWorkerConfig::api_token` is used by `make_api_auth()` at the composition
root. It is also Go's `resolveAPIToken()` equivalent for the worker token
advertised in the registration payload as `cppWorkerApiToken`, unless
`registration.cppworker_api_token` overrides it. If a composition root enables
`ApiAuth::before_routing` instead, the common runtime gates every non-`/health`
request before the adapter sees it (including `/api/health` and
`/api/version`); cppworker must keep `before_routing=false`. That is a runtime
policy choice, not a route added by this adapter.

The tests start `WorkerRuntime` with a non-empty token and prove that the
health/version routes remain `200` without a token or with wrong Bearer /
`X-API-Token` values. The default engine is disabled, so the public engine
routes report `503` without authentication; the protected load/unload routes
return `401` without a valid token and `503` with one. Unknown paths without a
token still return `404` (not `401`), as required by the per-route policy. The
opt-in route test additionally proves that with an enabled engine,
`/api/tags`, `/api/show` and `/api/generate` need no token while load/unload
reject tokenless or wrong-token requests and accept a valid Bearer token or
`X-API-Token`. Load/unload stay on the sync `auth.wrap` path in Stage 2a (they
reject an active generation with `409` instead of being queued); the async
`wrap_async` helper was not needed.

## Health contract

`GET /health`, `/api/health` and `/api/v1/cppworker/health` return `200`,
`Content-Type: application/json`, with the Go-compatible `status`/`version`
pair plus an explicit `engine` object:

```json
{
  "status": "ok",
  "version": "1.2.0-dev",
  "engine": {
    "available": true,
    "loaded": false,
    "state": "unloaded",
    "loaded_model": ""
  }
}
```

- When the engine service is available, `version` is the real llama.cpp
  version (`llama_version()`), and `engine.state` is `"loaded"` or `"unloaded"`.
  `engine.loaded_model` names the loaded model only in the loaded state.
- `engine.available` is true only when this build was compiled with
  `OL_CPPWORKER_ENABLE_LLAMA=ON`, `CppWorkerEngineConfig::enabled` is true, and
  the catalog/default-model configuration is valid.
- When the engine is unavailable (the module was built without llama.cpp, the
  engine config is disabled, or its catalog is invalid), `engine.available` is
  false and `engine.state` is `"unavailable"`. Then `version` falls back to
  `CppWorkerState::bridge_version` (default `"initializing"`), and clearing
  that value still reports `"initializing"` rather than an empty version.
- The engine is single-model: at most one `loaded_model` is possible. The
  service remains available after `stop()` but unloads the model.
- `status` remains `"ok"` while the process is serving; engine unavailability is
  expressed by the `engine` object and by the `503` responses on engine routes.
- The extra `engine` object extends rather than replaces the Go pair; consumers
  that ignore unknown JSON keys keep working.
- `/api/version` is intentionally separate: its top-level `version` remains the
  bridge/build identity from `CppWorkerState`, not the llama.cpp health version.

`POST`/`PUT`/`DELETE` on these paths return `405` with `Allow: GET` from the
common router. Go's ServeMux handlers answer any method; the `405` is the
intentional exact-router contract in this increment.

## Version contract

`GET /api/version` mirrors Go `handleCppWorkerVersion` as far as the skeleton
can without inventing build facts:

- `"version"` is the bridge/engine version (`CppWorkerState::bridge_version`,
  default `"initializing"`). It is **not** the distribution version. It remains
  untouched by the Stage 1b engine; when an engine is available, `/health`
  reports the llama.cpp version instead while this endpoint stays build
  identity.
- build identity comes from `CppWorkerConfig::build_identity` and mirrors
  `pkg/version.About`:

| Build identity field | JSON key | Go source |
|---|---|---|
| `service` | `build_service` | `About.Service` |
| `version` | `build_version` | `About.Version` |
| `image_tag` | `build_image_tag` | `About.ImageTag` |
| `commit` | `build_commit` | `About.Commit` |
| `commit_full` | `build_commit_full` | `About.CommitFull` |
| `commit_date` | `build_commit_date` | `About.CommitDate` |
| `build_date` | `build_date` | `About.BuildDate` |
| `author` | `build_author` | `About.Author` |
| `llama_commit` | `llama_commit` | `About.LlamaCommit` |
| `llama_date` | `llama_date` | `About.LlamaDate` |
| `rpc_proto` | `rpc_proto` | `About.RPCProto` |
| `identity_digest` | `build_identity_digest` | `About.IdentityDigest` (R1234) |

`"build"` is the summary string from `pkg/version.About.String()`:
`"<build_version> (commit <commit>, <build_date>)"`, omitting missing parts.

With every field configured, the response is:

```json
{
  "build": "r261224-test (commit abc1234, 2026-12-24T01:00:00Z)",
  "build_author": "Build Bot <build@example.com>",
  "build_commit": "abc1234",
  "build_commit_date": "2026-12-24T00:00:00Z",
  "build_commit_full": "abc1234def5678abc1234def5678abc1234def56",
  "build_date": "2026-12-24T01:00:00Z",
  "build_identity_digest": "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
  "build_image_tag": "r261224-0100",
  "build_service": "cppworker",
  "build_version": "r261224-test",
  "llama_commit": "d5c9f2a",
  "llama_date": "2026-12-01",
  "rpc_proto": "6.0.0",
  "version": "0.2.0-test-backend"
}
```

Omission and cleaning rules (matching `About.Fields()` / `cleanStampR486`):

- empty, whitespace-only and case-insensitive `"unknown"` values are omitted;
  no field is published as `"unknown"` build data;
- configured values are trimmed before publication;
- with an empty build identity, the response is just
  `{"version":"initializing"}` (no build fields are invented);
- `"build"` follows `About.String()` exactly, including its `"unknown"`
  placeholder when `build_version` is absent but `commit`/`build_date` exist
  (`"unknown (commit abc1234, ...)"`);
- Go's handler additionally sets `"build"` to `"unknown"` when `About` is
  completely empty, while `About.Fields()` omits it. This skeleton omits
  `"build"` when there is no identity data, following the "omit empty values"
  contract;
- cleaning treats ASCII whitespace and ASCII-case `"unknown"` (Go's
  `TrimSpace`/`EqualFold` also cover Unicode; build stamps are ASCII).

There is no build-stamp/identity-file loader in this increment. Empty defaults
mean "no build identity known", not "this binary is unstamped in production".
A future composition root should fill `build_identity` from build metadata.
R1234 adds the `identity_digest`/`build_identity_digest` plumbing. The
standalone root accepts `--identity-file <path>`, `IDENTITY_FILE`, or uses
`/app/identity.json` when present; it copies the manifest fields and computes
`build_identity_digest` as SHA-256 over the raw file bytes. A missing explicit
file is a startup error; an absent default file keeps empty identity.

## Balancer self-registration

Opt-in, outbound self-registration mirrors
`cmd/cppworker/balancer_register.go` and uses the common
`ol::worker_runtime::RegistrationSession`. It registers no HTTP routes. A
session is created only when `enabled` is true and the trimmed `balancer_url`,
`backend_id`, `advertise_host` and a non-zero `advertise_port` are all set;
otherwise registration is a no-op. Registration tokens are optional.

Defaults in `CppWorkerRegistrationConfig`:

| Field | Default | Go source |
|---|---|---|
| `enabled` | `false` | auto-registration is opt-in |
| `timeout` | `10000 ms` | `http.Client{Timeout: 10 * time.Second}` |
| `backend_id`, `advertise_host` | empty | env/`os.Hostname()`; no machine default here |
| `advertise_port` | `0` | `cfg.Port`/env; 0 disables here |
| `gpu_mode` | `"auto"` | `CPPWORKER_REGISTER_GPU_MODE` default |
| `weight` | `100` | hardcoded in Go |
| `max_concurrent_requests` | `1` | `effectiveNParallel()` fallback without batched scheduling |
| `max_models` | `4` | hardcoded in Go |
| `labels` | `["cppworker","auto-registered"]` | Go cppworker labels |
| `retry_interval` | `30000 ms` | `CPPWORKER_REGISTER_RETRY_INTERVAL` default |
| `max_attempts` | `0` (unlimited) | `CPPWORKER_REGISTER_MAX_RETRIES` default |
| `heartbeat_interval` | `0` (disabled) | opt-in; see the heartbeat note below |

`max_concurrent_requests` is configurable and is not derived from the host,
GPU, model or loaded-model count. Its default `1` matches Go
`effectiveNParallel()` when no batched scheduler capacity is configured. The
Stage 2a worker still allows one active generation and keeps this Go-compatible
registration value at `1`; a later multi-slot scheduler supplies the real
capacity.

Payload (POST `/api/v1/backends`):

```json
{
  "id": "cppworker-test",
  "name": "cppworker-test",
  "host": "worker.test",
  "cppWorkerPort": 18095,
  "backendType": "llama_cpp",
  "gpuMode": "auto",
  "weight": 100,
  "maxConcurrentRequests": 3,
  "maxModels": 4,
  "labels": ["cppworker", "auto-registered"],
  "cppWorkerApiToken": "<worker-api-token>",
  "buildInfo": "d5c9f2a",
  "workerVersion": "r261225-identity",
  "workerCommit": "abc1234",
  "workerBuildDate": "2026-12-25T01:00:00Z",
  "workerRpcProto": "6.0.0",
  "workerIdentityDigest": "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
}
```

- `id` and `name` both use the trimmed `backend_id`; `host` uses
  `advertise_host`; `cppWorkerPort` uses the explicit `advertise_port`, not the
  WorkerRuntime listener's ephemeral port.
- `backendType` is `llama_cpp`, `gpuMode` defaults to `auto` (an empty override
  also normalizes to `auto`), and the Go payload has no `apiStyle` field.
- `labels` default to the Go cppworker list and can be overridden.
- `cppWorkerApiToken` is `registration.cppworker_api_token`, falling back to
  `CppWorkerConfig::api_token` like Go's `resolveAPIToken()`. It is omitted when
  empty. The outbound balancer credential is `registration.api_token`, sent as
  `X-API-Token`; it is not part of the JSON payload.
- `buildInfo` is `registration.build_info`, falling back to
  `build_identity.llama_commit` (Go `llamaBuildInfoR101`).
- `workerVersion` / `workerCommit` / `workerBuildDate` / `workerRpcProto` /
  `workerIdentityDigest` are the registration overrides, falling back to the
  matching `build_identity` fields (`version`, `commit`, `build_date`,
  `rpc_proto`, `identity_digest`). Empty, whitespace-only and literal
  `"unknown"` values are omitted (`omitempty` / `cleanStampR486` behavior).
- Settings not listed in the payload schema above (`apiStyle`, extra metadata)
  are not sent.

Registration POST/GET/DELETE use `X-API-Token: <registration.api_token>` when
that token is non-empty. A 409 response is an idempotent success (Go cppworker
policy): the session does not retry it and, being registered, performs a
best-effort DELETE on stop. A registered worker always deletes its backend on
stop (`unregister_on_stop=true`), targeting
`/api/v1/backends/<url-encoded backend_id>`.

Heartbeat note: Go's `heartbeatLoop` probes the worker's own `/health`; the
common `RegistrationSession` heartbeat is instead `GET /api/v1/backends/{id}`.
To avoid changing traffic against the balancer by default, cppworker keeps
`heartbeat_interval` at `0`. Setting it explicitly enables that common GET
heartbeat.

### Native self-registration environment

The native composition root now maps the Go worker registration variables into
`CppWorkerRegistrationConfig`:

- `CPPWORKER_BALANCER_URL` (non-empty enables registration);
- `CPPWORKER_BALANCER_TOKEN` (fallback `LB_API_TOKEN`);
- `CPPWORKER_REGISTER_NAME` (default `cppworker-<hostname>`);
- `CPPWORKER_ADVERTISE_HOST` (default hostname);
- `CPPWORKER_ADVERTISE_PORT` (default listener port);
- `CPPWORKER_REGISTER_RETRY_INTERVAL`, `CPPWORKER_REGISTER_HEARTBEAT`,
  `CPPWORKER_REGISTER_MAX_RETRIES`, `CPPWORKER_REGISTER_GPU_MODE`;
- `CPPWORKER_REGISTER_DISABLE`.

The outbound `cppWorkerApiToken` is the native inbound API token. Registration
payload fields and DELETE-on-stop remain owned by the common registration
session.

### Local RPC donor child

When explicitly enabled (`--rpc-server-enable` / `CPPWORKER_RPC_SERVER_ENABLED`,
with `CPPWORKER_RPC_SERVER_BIN`, bind/port/devices), `ol_cppworker` starts the
llama.cpp `ggml-rpc-server` child and exposes its state through `/api/info`,
`/api/v1/cppworker/models` (`rpc.rpcServer`) and
`GET /api/v1/cppworker/rpc-server/log`. The child is stopped on adapter stop.
The worker still reports `rpcRole: "client"` for model loading; local endpoints
must remain explicit in `--rpc-servers` / `CPPWORKER_RPC_SERVERS`.

## Config and state

`include/ol/adapters/cppworker/cppworker_adapter.hpp`:

```cpp
struct CppWorkerBuildIdentity {
    std::string service;
    std::string version;
    std::string image_tag;
    std::string commit;
    std::string commit_full;
    std::string commit_date;
    std::string build_date;
    std::string author;
    std::string llama_commit;
    std::string llama_date;
    std::string rpc_proto;
};

struct CppWorkerRegistrationConfig {
    bool enabled = false;
    std::string balancer_url;
    std::string api_token;              // outbound X-API-Token
    std::chrono::milliseconds timeout{10000};
    std::string backend_id;
    std::string advertise_host;
    std::uint16_t advertise_port = 0;
    std::string gpu_mode = "auto";
    int weight = 100;
    int max_concurrent_requests = 1;
    int max_models = 4;
    std::vector<std::string> labels{"cppworker", "auto-registered"};
    std::string build_info;
    std::string worker_version;
    std::string worker_commit;
    std::string worker_build_date;
    std::string worker_rpc_proto;
    std::string cppworker_api_token;    // advertised cppWorkerApiToken
    std::chrono::milliseconds retry_interval{30000};
    std::size_t max_attempts = 0;
    std::chrono::milliseconds heartbeat_interval{0};
};

struct CppWorkerModelSpec {
    std::string name;
    std::string path;
};

struct CppWorkerEngineConfig {
    bool enabled = false;               // disabled by default
    std::vector<CppWorkerModelSpec> models;
    std::string default_model;          // optional, must name a catalog entry
    std::int32_t n_gpu_layers = 0;      // 0 = CPU; explicit offload only
    std::uint32_t n_ctx = 512;
    std::uint32_t n_batch = 2048;
    std::uint32_t n_ubatch = 512;
    std::uint32_t n_seq_max = 1;
    std::int32_t n_threads = 0;
    std::int32_t n_threads_batch = 0;
    bool check_tensors = false;
    std::uint32_t default_max_tokens = 32;
    std::uint32_t generation_timeout_ms = 0;
    std::uint32_t generation_queue_timeout_ms = 0;
    std::uint32_t load_timeout_ms = 0;
    std::uint32_t generation_queue_limit = 0;
};

struct CppWorkerConfig {
    CppWorkerBuildIdentity build_identity;
    std::string api_token;              // inbound token + cppWorkerApiToken fallback
    CppWorkerRegistrationConfig registration;
    CppWorkerEngineConfig engine;        // optional; disabled/empty by default
};

struct CppWorkerState {
    std::string bridge_version = "initializing";
};

ol::worker_runtime::ApiAuth make_api_auth(const CppWorkerConfig& config);
```

The engine/model structs live in
`include/ol/adapters/cppworker/engine_config.hpp` and are included by
`cppworker_adapter.hpp`.

- `CppWorkerConfig` holds build identity, auth input, registration config and
  the optional engine/model catalog. It is immutable after construction.
- `CppWorkerEngineConfig` has no model path/name defaults, is disabled by
  default, and defaults to CPU (`n_gpu_layers == 0`). Setting `enabled=true`
  without a valid catalog/default-model configuration leaves the engine
  unavailable and routes return `503`.
- `generation_timeout_ms` (0 = off, CLI `--generation-timeout-ms`, env
  `CPPWORKER_GENERATION_TIMEOUT_MS`) cooperatively stops a generation when the
  engine execution exceeds the limit and reports `done_reason="timeout"`.
  The timer starts when engine execution begins; queue wait is excluded. It is
  not a load timeout.
- `load_timeout_ms` (0 = off, CLI `--load-timeout-ms`, env
  `CPPWORKER_LOAD_TIMEOUT_MS`) is checked from llama.cpp's model-load progress
  callback and after model load; timeout returns a load error and leaves no
  loaded model. Context creation itself has no cancellation callback, so the
  bound is cooperative.
- `generation_queue_timeout_ms` (0 = off, CLI
  `--generation-queue-timeout-ms`, env `CPPWORKER_GENERATION_QUEUE_TIMEOUT_MS`)
  expires queued generation requests with HTTP `504` (streams receive an error
  frame) even while the active generation is still running. It is separate from
  the engine execution timeout.
- `generation_queue_limit` is the maximum number of generation requests waiting
  behind the single active generation; the active request is not counted. `0`
  (the default) means no waiting queue, but one active generation is still
  accepted. Total accepted generation work is `1 + generation_queue_limit`.
  There is no host/CPU-count-derived value.
- `CppWorkerState` holds the bridge version used by `/api/version` and as the
  `/health` version fallback when no real engine is available. `/health`
  reports the actual llama.cpp version and loaded state when the engine is
  available. `snapshot()` returns a copy under the adapter state mutex.
- `build_identity.version` (`build_version`) and
  `state.bridge_version` (`version`) are intentionally separate: distribution
  build tag versus bridge/engine identity.
- `api_token` is consumed by `make_api_auth()`: the same auth object wraps
  `POST /api/models/load` and `POST /api/models/unload`. It is also the
  registration `cppWorkerApiToken` fallback. `registration.api_token` is the
  outbound balancer credential. Public routes serialize neither token.
- The adapter receives the already-built `ApiAuth` through
  `WorkerAdapter::register_routes` and wraps only the load/unload handlers.
  The adapter owns an `EngineService` and, when the engine is available, a
  `GenerationScheduler` worker. `stop()` drains/cancels the worker before
  shutting down/unloading the engine; the registration session is
  started/stopped by `start()`/`stop()` as before. Generation requests lazily
  load the requested configured model when the engine is idle; there is still no
  automatic replacement of a different loaded model.

## Build and test

Boost.Beast/Asio must stay header-only; do not link a compiled Boost library.
The common runtime resolves Boost from `OL_BOOST_INCLUDE_DIR` (preferred) or
`BOOST_ROOT` and exports the include path plus the vendored nlohmann/json. The
adapter CMake lists no machine path and configures `../../worker-runtime` with
`OL_WORKER_RUNTIME_BUILD_TESTS=OFF`, so CTest runs only the two adapter tests
by default. The default adapter build has no llama.cpp or other engine
dependency; it still registers the engine routes and returns `503` from them.
The opt-in Stage 0 smoke, Stage 1 engine, Stage 1b adapter service and Stage 2a
async generation targets are described below.

Windows, MinGW (verified with GCC 13.2.0, CMake 4.2.0-rc2, Ninja 1.13.2):

```powershell
cmake -S native/adapters/cppworker -B native/adapters/cppworker/build-mingw -G Ninja `
  -DCMAKE_CXX_COMPILER=C:/MinGW/bin/g++.exe -DOL_BOOST_INCLUDE_DIR=C:/MinGW/include
cmake --build native/adapters/cppworker/build-mingw -j 4
ctest --test-dir native/adapters/cppworker/build-mingw --output-on-failure
```

Result: static library and both test executables built; **CTest 2/2 passed**
(`ol_cppworker_adapter`, `ol_cppworker_registration`).

Windows, MSVC (verified with MSVC 19.44.35229.0, using header-only Boost from
`C:/MinGW/include`):

```bat
call "C:\Program Files (x86)\Microsoft Visual Studio\2022\BuildTools\VC\Auxiliary\Build\vcvars64.bat"
cmake -S native/adapters/cppworker -B native/adapters/cppworker/build-msvc -G Ninja -DCMAKE_CXX_COMPILER=cl.exe -DOL_BOOST_INCLUDE_DIR=C:/MinGW/include
cmake --build native/adapters/cppworker/build-msvc -j 4
ctest --test-dir native/adapters/cppworker/build-msvc --output-on-failure
```

Result: static library and both test executables built; **CTest 2/2 passed**
(`ol_cppworker_adapter`, `ol_cppworker_registration`).

Build directories are ignored by `.gitignore` (`build-*`). To build only the
library, pass `-DOL_CPPWORKER_ADAPTER_BUILD_TESTS=OFF`.

## R1118 Stage 0 llama.cpp spike (opt-in CPU/CUDA/Vulkan)

`OL_CPPWORKER_ENABLE_LLAMA` is `OFF` by default. When `ON`, this module adds the
in-repo `c/llama.cpp` checkout (overridable with
`OL_CPPWORKER_LLAMA_SOURCE_DIR`) via `add_subdirectory`, builds it directly as
static libraries (CPU by default; CUDA opt-in), builds
`ol_cppworker_llama_smoke`, and (Stages 1/1b) builds the engine library, its
opt-in CTests and the adapter-owned engine service described below. The Stage 0
smoke itself does not alter adapter routes; the Stage 1b service below wires the
engine into the adapter. There is no multi-slot scheduler or general worker
lifecycle, no cgo/C ABI bridge and no `c/bridge` dependency; the Stage 2a
single-worker generation queue is described below. No file under
`c/llama.cpp` was modified.

`OL_CPPWORKER_LLAMA_CUDA` and `OL_CPPWORKER_LLAMA_VULKAN` are `OFF` by default.
Each requires `OL_CPPWORKER_ENABLE_LLAMA=ON` and MSVC; MinGW+CUDA and
MinGW+Vulkan are rejected at configure time, and the two GPU options are
mutually exclusive. The CUDA variant builds llama.cpp's CUDA backend
(`GGML_CUDA=ON`) while the CPU backend stays enabled (`GGML_CPU=ON`). The Vulkan
variant does the same with `GGML_VULKAN=ON`. CUDA paths are left to the installed
toolkit; no CUDA path or GPU architecture is hardcoded here. Vulkan uses the
installed Vulkan SDK (`VULKAN_SDK` for headers/loader) and llama.cpp's own pinned
Shaderc/glslang/SPIRV-Tools/SPIRV-Headers FetchContent sources in the build
tree; nothing is vendored into this repository.

The wrapper sets these normal CMake variables before adding llama.cpp:

```text
BUILD_SHARED_LIBS=OFF
LLAMA_BUILD_COMMON=ON   # chat templates/enable_thinking; tools/server stay off
LLAMA_BUILD_TESTS=OFF
LLAMA_BUILD_EXAMPLES=OFF
LLAMA_BUILD_TOOLS=OFF
LLAMA_BUILD_SERVER=OFF
LLAMA_BUILD_APP=OFF
LLAMA_BUILD_UI=OFF
LLAMA_BUILD_MTMD=OFF
LLAMA_CONNECT=OFF
LLAMA_USE_SYSTEM_GGML=OFF
LLAMA_TOOLS_INSTALL=OFF
LLAMA_TESTS_INSTALL=OFF
GGML_BUILD_TESTS=OFF
GGML_BUILD_EXAMPLES=OFF
GGML_BACKEND_DL=OFF
GGML_CCACHE=OFF
GGML_CPU=ON
GGML_BLAS=OFF
GGML_CUDA=OFF (ON only with OL_CPPWORKER_LLAMA_CUDA=ON; then GGML_CUDA_NCCL=OFF)
GGML_HIP=OFF
GGML_METAL=OFF
GGML_MUSA=OFF
GGML_OPENCL=OFF
GGML_RPC=ON (native RPC client device registration; no local rpc-server child)
GGML_SYCL=OFF
GGML_VULKAN=OFF (ON only with OL_CPPWORKER_LLAMA_VULKAN=ON)
GGML_WEBGPU=OFF
```

llama.cpp's own CPU defaults `GGML_NATIVE=ON`, `GGML_OPENMP=ON` and
`GGML_LLAMAFILE=ON` are kept. The CPU backend is always enabled; CUDA or Vulkan
is added only by the matching option. The build graph contains no llama.cpp
CLI/server/tools/examples/common/test targets (only the llama/ggml/vendor
libraries, the smoke target and the adapter test targets remain). Enabling the
llama option requires both a C and a C++ compiler (`CMAKE_C_COMPILER` and
`CMAKE_CXX_COMPILER`); CMake detects the assembler. The CUDA option additionally
needs `nvcc` from the local CUDA Toolkit on `PATH` and the MSVC host compiler;
`CMAKE_CUDA_ARCHITECTURES` is not set by this module (pass one, or leave
llama.cpp's native default), so the target GPU architecture is a build-time
choice. The Vulkan option needs the installed Vulkan SDK; `find_package(Vulkan)`
resolves it from `VULKAN_SDK`, and no Vulkan path is hardcoded.

`OL_CPPWORKER_LLAMA_SOURCE_DIR` defaults to `../../../c/llama.cpp` relative to
this module, so no machine path is hardcoded. `tests/llama_smoke.cpp` calls
`llama_backend_init()`, `llama_model_default_params()`,
`llama_context_default_params()`, `llama_version()`,
`llama_print_system_info()`, `llama_supports_gpu_offload()`,
`ggml_backend_dev_count()`/`ggml_backend_dev_*()`, and `llama_backend_free()`.
It takes no model path and never loads a model. It prints every visible backend
device (name, backend, type, description). Its GPU-offload expectation defaults
to the compile-time value from CMake (1 with CUDA or Vulkan, 0 without); the
runtime environment variable `OL_CPPWORKER_LLAMA_EXPECT_GPU_OFFLOAD` can override
it with `1/true/yes/on` or `0/false/no/off`. It exits non-zero unless the
version/system info are valid, default `n_ctx`/`n_batch` are positive, the
actual offload support matches the expectation, and a GPU device is visible
when GPU offload is expected (or none is visible when it is not).

Windows MSVC 19.44.35229.0 (primary):

```bat
call "C:\Program Files (x86)\Microsoft Visual Studio\2022\BuildTools\VC\Auxiliary\Build\vcvars64.bat"
cmake -S native/adapters/cppworker -B native/adapters/cppworker/build-llama-msvc -G Ninja -DCMAKE_BUILD_TYPE=Release -DCMAKE_C_COMPILER=cl.exe -DCMAKE_CXX_COMPILER=cl.exe -DOL_BOOST_INCLUDE_DIR=C:/MinGW/include -DOL_CPPWORKER_ENABLE_LLAMA=ON
cmake --build native/adapters/cppworker/build-llama-msvc --target ol_cppworker_llama_smoke -j 4
ctest --test-dir native/adapters/cppworker/build-llama-msvc -R ol_cppworker_llama_smoke --output-on-failure
```

Result: configure 10.7 s; 81 build edges in 115.14 s; smoke exit 0. The build
directory measured 138.4 MB (`llama.lib` 63.89 MB, `ggml-base.lib` 6.44 MB,
`ggml-cpu.lib` 3.74 MB, `ggml.lib` 0.62 MB, smoke exe 2.05 MB). The MSVC build
reported upstream warnings (unknown `#pragma GCC` C4068 and C4244 conversions)
but no errors.

Windows MSVC 19.44.35229.0 with CUDA 13.3.33 (Stage 0 CUDA spike; RTX 3070,
compute capability 8.6):

```bat
call "C:\Program Files (x86)\Microsoft Visual Studio\2022\BuildTools\VC\Auxiliary\Build\vcvars64.bat"
cmake -S native/adapters/cppworker -B native/adapters/cppworker/build-llama-cuda-msvc -G Ninja -DCMAKE_BUILD_TYPE=Release -DCMAKE_C_COMPILER=cl.exe -DCMAKE_CXX_COMPILER=cl.exe -DCMAKE_CUDA_COMPILER=nvcc -DCMAKE_CUDA_HOST_COMPILER=cl.exe -DCMAKE_CUDA_ARCHITECTURES=86 -DOL_BOOST_INCLUDE_DIR=C:/MinGW/include -DOL_CPPWORKER_ENABLE_LLAMA=ON -DOL_CPPWORKER_LLAMA_CUDA=ON
cmake --build native/adapters/cppworker/build-llama-cuda-msvc --target ol_cppworker_llama_smoke -j 4
ctest --test-dir native/adapters/cppworker/build-llama-cuda-msvc -R ol_cppworker_llama_smoke --output-on-failure
```

Result: CMake found CUDAToolkit 13.3.33; nvcc 13.3.33 was identified with host
compiler MSVC 19.44.35229.0 and `CMAKE_CUDA_ARCHITECTURES=86`; configure took
34.93 s. The target built 254 edges in **1785.23 s** (29 min 45 s, `-j 4` on an
8-core CPU; the CPU-only spike builds also compiled concurrently for part of
that run). The build directory measured **494.3 MB** (`llama.lib` 63.89 MB,
`ggml-cuda.lib` 140.35 MB, `ggml-cpu.lib` 3.74 MB, `ggml-base.lib` 6.44 MB,
`ggml.lib` 0.62 MB, smoke exe 68.35 MB). nvcc/CCCL emitted C4244 and
loop-unreachable diagnostics from upstream code; the build succeeded with no
`c/llama.cpp` changes.

The CUDA smoke exited 0 with one visible GPU:

```text
backend_device[0]=CUDA0 backend=CUDA type=GPU description=NVIDIA GeForce RTX 3070
backend_device[1]=CPU backend=CPU type=CPU description=AMD Ryzen 7 PRO 5750G with Radeon Graphics
llama_version=1.2.0-dev
llama_system_info=CUDA : ARCHS = 860 | USE_GRAPHS = 1 | FA_QUANTS = q4_0-q4_0,q8_0-q8_0,f16-f16,bf16-bf16,f8_e4m3-f8_e4m3 | CPU : SSE3 = 1 | SSSE3 = 1 | AVX = 1 | AVX2 = 1 | F16C = 1 | FMA = 1 | LLAMAFILE = 1 | OPENMP = 1 | REPACK = 1 |
model_defaults.n_gpu_layers=-1
context_defaults.n_ctx=512 n_batch=2048 n_ubatch=512
expected_gpu_offload=true
gpu_offload_supported=true
backend_device_count=2 gpu_device_count=1
```

The CUDA runtime also printed to stderr:

```text
ggml_cuda_init: found 1 CUDA devices (Total VRAM: 8191 MiB):
  Device 0: NVIDIA GeForce RTX 3070, compute capability 8.6, VMM: yes, VRAM: 8191 MiB
```

`nvidia-smi` reported `NVIDIA GeForce RTX 3070, 617.42, 8.6`. The MinGW+CUDA
combination is rejected by CMake (`OL_CPPWORKER_LLAMA_CUDA supports MSVC only`)
and was not built.

Windows MSVC 19.44.35229.0 with Vulkan SDK 1.4.328.1 (Stage 0 Vulkan spike;
RTX 3070):

```bat
call "C:\Program Files (x86)\Microsoft Visual Studio\2022\BuildTools\VC\Auxiliary\Build\vcvars64.bat"
cmake -S native/adapters/cppworker -B native/adapters/cppworker/build-llama-vulkan-msvc -G Ninja -DCMAKE_BUILD_TYPE=Release -DCMAKE_C_COMPILER=cl.exe -DCMAKE_CXX_COMPILER=cl.exe -DOL_BOOST_INCLUDE_DIR=C:/MinGW/include -DOL_CPPWORKER_ENABLE_LLAMA=ON -DOL_CPPWORKER_LLAMA_VULKAN=ON
cmake --build native/adapters/cppworker/build-llama-vulkan-msvc --target ol_cppworker_llama_smoke -j 4
ctest --test-dir native/adapters/cppworker/build-llama-vulkan-msvc -R ol_cppworker_llama_smoke --output-on-failure
```

`VULKAN_SDK` was set by the installed SDK; no SDK path was passed to CMake.
CMake found `C:/VulkanSDK/1.4.328.1/Lib/vulkan-1.lib` (version 1.4.328) and
the SDK's `glslc`/`glslangValidator`; configure took 14.33 s. llama.cpp's
Vulkan backend additionally downloads its pinned Shaderc, glslang,
SPIRV-Tools and SPIRV-Headers FetchContent sources into the build tree (from
the URLs/SHA256 pins in `c/llama.cpp`), so this build needs network access once
(or a prepared FetchContent cache); no files were added to this repository.
The target built in **372.56 s** (6 min 12.56 s, `-j 4`): 110 top-level build
edges plus the nested pinned Shaderc build (267 steps). The build directory
measured **948.7 MB** (`llama.lib` 63.89 MB, `ggml-vulkan.lib` 18.74 MB,
`ggml-cpu.lib` 3.74 MB, `ggml-base.lib` 6.44 MB, `ggml.lib` 0.62 MB, smoke exe
10.09 MB); most of the size is the fetched Shaderc/glslang/SPIRV sources and
objects. No `c/llama.cpp` changes were needed.

The Vulkan smoke exited 0 with one visible GPU:

```text
backend_device[0]=Vulkan0 backend=Vulkan type=GPU description=NVIDIA GeForce RTX 3070
backend_device[1]=CPU backend=CPU type=CPU description=AMD Ryzen 7 PRO 5750G with Radeon Graphics
llama_version=1.2.0-dev
llama_system_info=Vulkan : CPU : SSE3 = 1 | SSSE3 = 1 | AVX = 1 | AVX2 = 1 | F16C = 1 | FMA = 1 | LLAMAFILE = 1 | OPENMP = 1 | REPACK = 1 |
model_defaults.n_gpu_layers=-1
context_defaults.n_ctx=512 n_batch=2048 n_ubatch=512
expected_gpu_offload=true
gpu_offload_supported=true
backend_device_count=2 gpu_device_count=1
```

The Vulkan backend printed `ggml_vulkan: Found 1 Vulkan devices` with
`NVIDIA GeForce RTX 3070 (NVIDIA)` and `ggml_vulkan: codegen: on (shaderc)`.
The installed environment also emitted Vulkan validation-layer diagnostics
(unknown newer extension structures/layer version) during device creation;
they did not prevent backend initialization or the smoke exit status 0.

Runtime dependencies from `dumpbin /dependents`: `vulkan-1.dll`, the MSVC
runtime (`MSVCP140.dll`, `VCRUNTIME140*.dll`, `VCOMP140.DLL` for OpenMP) and
Windows system DLLs. No Shaderc DLL or other Vulkan SDK payload is linked: the
smoke still exited 0 after removing `C:\VulkanSDK\1.4.328.1\Bin` from `PATH`.
`vulkan-1.dll` resolved from `C:\Windows\System32`. Vulkan runtime packaging
therefore needs the system Vulkan loader and the NVIDIA ICD/driver, plus the
normal MSVC runtime/OpenMP redistribution; the Vulkan SDK is a build-time
requirement. The smoke was not run with a model path.

### Latest GPU verification (2026-12-27)

After the tool-call, R1124/R1126 special-token and GGUF-capability changes,
both MSVC GPU builds were rebuilt:

- `build-llama-cuda-msvc` (CUDA 13.3.33, arch 86) and
  `build-llama-vulkan-msvc` (Vulkan SDK 1.4.328.1);
- full `ctest` in both builds: **8/8 passed**
  (adapter, reasoning, cli, registration, llama_smoke, engine, routes, async);
- `llama_smoke` reported CUDA0 / Vulkan0 (RTX 3070),
  `gpu_offload_supported=true`, one GPU device;
- Qwen3-4B `/api/chat` with `--n-gpu-layers -1` returned `Hi!`,
  `done_reason=stop`, `eval_count=2` on both builds.
  The test suite uses tiny/CPU fixtures plus the device-visibility smoke;
  there is no GPU-compute model test in CTest yet.

The MinGW+Vulkan combination is rejected by CMake
(`OL_CPPWORKER_LLAMA_VULKAN supports MSVC only`) and was not built.
The MinGW+Vulkan combination is rejected by CMake
(`OL_CPPWORKER_LLAMA_VULKAN supports MSVC only`) and was not built.

Windows MinGW GCC 13.2.0:

```powershell
cmake -S native/adapters/cppworker -B native/adapters/cppworker/build-llama-mingw -G Ninja `
  -DCMAKE_BUILD_TYPE=Release -DCMAKE_C_COMPILER=C:/MinGW/bin/gcc.exe `
  -DCMAKE_CXX_COMPILER=C:/MinGW/bin/g++.exe `
  -DOL_BOOST_INCLUDE_DIR=C:/MinGW/include -DOL_CPPWORKER_ENABLE_LLAMA=ON
cmake --build native/adapters/cppworker/build-llama-mingw --target ol_cppworker_llama_smoke -j 4
ctest --test-dir native/adapters/cppworker/build-llama-mingw -R ol_cppworker_llama_smoke --output-on-failure
```

Result: configure 15.4 s. The first build failed after 11.91 s in
`ggml-cpu.c`: this MinGW-w64 header set defines `_WIN32_WINNT=0x0A00` but has no
`THREAD_POWER_THROTTLING_STATE`. A MinGW-only, target-scoped
`_WIN32_WINNT=0x0601` compile definition on `ggml-cpu` avoids the missing
Windows 11 code path; the remaining 72 build edges then completed in 90.75 s
(about 103 s total wall time including the failed attempt). The build directory
measured 38.0 MB (`libllama.a` 9.83 MB, `ggml-base.a` 1.21 MB, `ggml-cpu.a`
1.64 MB, `ggml.a` 0.07 MB, smoke exe 11.37 MB). The MinGW-only define disables
the Windows 11 thread-power-throttling hint for that target; the MSVC build
keeps it.

Linux WSL (Ubuntu, GCC 15.2.0, CMake 4.2.3, Unix Makefiles; header-only
Boost from the existing MinGW include tree because no Linux Boost was
installed):

```bash
cmake -S native/adapters/cppworker -B /tmp/ol-cppworker-llama-linux \
  -DCMAKE_BUILD_TYPE=Release -DOL_BOOST_INCLUDE_DIR=/mnt/c/MinGW/include \
  -DOL_CPPWORKER_ENABLE_LLAMA=ON
cmake --build /tmp/ol-cppworker-llama-linux --target ol_cppworker_llama_smoke -j 4
ctest --test-dir /tmp/ol-cppworker-llama-linux -R ol_cppworker_llama_smoke --output-on-failure
```

Result: CPU-only llama.cpp static build and smoke **passed**; build directory
measured 40 MB and was removed. A pinned Linux Boost tree is still required for
production.

Both Windows CPU smoke runs (with CUDA disabled) print:

```text
backend_device[0]=CPU backend=CPU type=CPU description=AMD Ryzen 7 PRO 5750G with Radeon Graphics
llama_version=1.2.0-dev
model_defaults.n_gpu_layers=-1
context_defaults.n_ctx=512 n_batch=2048 n_ubatch=512
expected_gpu_offload=false
gpu_offload_supported=false
backend_device_count=1 gpu_device_count=0
```

The CPU system info string reported `SSE3`, `AVX`, `AVX2`, `F16C`, `FMA`,
`LLAMAFILE`, `OPENMP` and `REPACK` (MinGW additionally reported `BMI2`).
After the expectation/device-list change, both CPU smoke binaries were rebuilt
and re-run; both exited 0 with `expected_gpu_offload=false` and
`gpu_offload_supported=false`. Forcing
`OL_CPPWORKER_LLAMA_EXPECT_GPU_OFFLOAD=1` on the MSVC CPU binary correctly made
it exit 1. `ctest -R ol_cppworker_llama_smoke` passed on the MSVC CPU, MinGW
CPU, CUDA MSVC, Vulkan MSVC and Linux WSL CPU builds. The default
`OL_CPPWORKER_ENABLE_LLAMA=OFF` build remains **CTest 2/2** green on both
Windows toolchains.

All Stage 0/1/1b/2a opt-in build directories were removed after measuring them.
Stage 0 per-build footprints: CPU MSVC 138.4 MB, CPU MinGW 38.0 MB, CUDA MSVC
494.3 MB, Vulkan MSVC 948.7 MB; the Linux WSL CPU build (40 MB, outside this
module) was removed as well. Stage 2a full CPU opt-in builds measured 266.6 MB
(MSVC) and 115.6 MB (MinGW), including the worker runtime, adapter tests, smoke
target, engine tests, engine-route tests, async generation tests and generated
fixtures. The commands above recreate them; the source and CMake changes are
the reproducible part.

Stage 0 link/API smoke evidence is now present for Windows MSVC CPU, MinGW CPU,
CUDA MSVC and Vulkan MSVC, plus Linux WSL CPU. Linux GPU remains out of scope.

## R1118 Stage 1 native engine slice (opt-in)

`src/llama_engine.hpp` and `src/llama_engine.cpp` add a single-owner RAII
`LlamaEngine` and the static library `ol_cppworker_llama_engine`. Both are added
only when `OL_CPPWORKER_ENABLE_LLAMA=ON`. The engine calls the llama.cpp C API
directly. Stage 1 itself added only this library; Stage 1b links it through the
owned engine service, and Stage 2a runs its generation on the owned worker.

API summary (see `src/llama_engine.hpp`):

- `LlamaEngineConfig` has an explicit `model_path`, model parameters
  (`n_gpu_layers` default 0 = CPU, `load_mode`, `check_tensors`), context
  parameters (`n_ctx`, `n_batch`, `n_ubatch`, `n_seq_max`, `n_threads`,
  `n_threads_batch`). No model path is compiled into production code.
- `load(error)` validates the configuration, calls `llama_backend_init()`, loads
  the model and creates the context; failures leave the engine unloaded and set
  an error. Missing/invalid model files, already-loaded calls, invalid batch
  configuration and context-creation failure are handled. Backend registration
  is process-wide; `unload()` frees the engine's context/model but does not call
  `llama_backend_free()`.
- `unload()` frees the context and model in order; the destructor calls it.
  `is_loaded()`, `config()` and `metadata()` expose the engine state.
- `metadata()` returns `n_vocab`, `n_ctx_train`, `n_embd`, `n_layer`, actual
  context values (`n_ctx`, `n_batch`, `n_ubatch`, `n_seq_max`) and the llama.cpp
  model description. llama.cpp may round context/batch values; the metadata is
  the effective value.
- `tokenize(text, tokens, error, options)` uses `llama_tokenize` directly with
  optional add-special/parse-special flags.
- `generate(prompt, options)` tokenizes, clears the KV cache, decodes the prompt
  in `n_batch` chunks with explicit positions (using the extended
  `llama_batch_ext` API), and greedily samples at most `max_tokens` tokens. It
  stops on end-of-generation, a chat-template/protocol stop string (for example
  `<|im_end|>`), the requested token bound, or context capacity. Stop strings
  are matched across token pieces with trailing-prefix holdback, so a multi-token
  marker is not streamed to the client; a trailing partial marker is dropped at
  the max-token/context boundary. Client stop strings (`/api/generate` and
  `/api/chat` `options.stop`, OpenAI `stop` on chat/completions) feed the same
  mechanism.
  `LlamaGenerationResult` exposes `text`, `prompt_tokens`, `generated_tokens`,
  `prompt_token_count`, `generated_token_count`, `stop_reason` and `error`.
  Repeated calls clear state and are deterministic for the same
  model/backend/options.
- The engine is **not thread-safe**: `load()`, `unload()`, `tokenize()` and
  `generate()` must be serialized by the caller and must not run reentrantly;
  the read-only accessors must not race with load/unload either. This is
  documented in the header. Stage 1 itself adds no scheduler/locking; the
  Stage 2a generation scheduler serializes engine access.

The opt-in CTest fixture is generated at build time in the build tree, not
downloaded and not checked in:

- `tests/make_tiny_llama_gguf.py` uses the repo's `c/llama.cpp/gguf-py` plus
  numpy to write a one-layer Llama-architecture GGUF: 35-token vocabulary, 32
  embedding width, 4 attention heads, 64-wide FFN, 256-token context, 12 F32
  tensors, 52,064 bytes. All weight tensors are zero and the norm weights are
  one, so greedy sampling deterministically selects token 0 (`"a"`).
- Two fixtures are generated: the normal model (EOS = 30) and an EOG-stop
  variant with EOS = 0. The normal fixture generates `"aaaaaa"` for a six-token
  request; the EOS variant verifies the EOG stop path.
- They are written to `build-llama-*/test-models/` by a CMake custom command and
  passed to the test executable as arguments. The paths are test-only; no
  production code contains a fixture/model path. Python 3 (3.14.0 here) and
  numpy (2.5.1) are needed only when the opt-in engine test is enabled. The
  `gguf-py` path defaults to `${OL_CPPWORKER_LLAMA_SOURCE_DIR}/gguf-py` and can
  be overridden with `OL_CPPWORKER_GGUF_PY_DIR`.
- No fixture is checked into the repository and no model is downloaded. Running
  the generator twice yields identical bytes: SHA-256
  `E06A38E03653F355CCE3772BB50171E543CD6329230E13A962677ADDA06BD824` for the
  normal fixture.

CPU Windows MSVC (MSVC 19.44.35229.0, CMake 4.2.0-rc2, Ninja 1.13.2):

```bat
call "C:\Program Files (x86)\Microsoft Visual Studio\2022\BuildTools\VC\Auxiliary\Build\vcvars64.bat"
cmake -S native/adapters/cppworker -B native/adapters/cppworker/build-llama-msvc -G Ninja -DCMAKE_BUILD_TYPE=Release -DCMAKE_C_COMPILER=cl.exe -DCMAKE_CXX_COMPILER=cl.exe -DOL_BOOST_INCLUDE_DIR=C:/MinGW/include -DOL_CPPWORKER_ENABLE_LLAMA=ON -DOL_CPPWORKER_LLAMA_CUDA=OFF -DOL_CPPWORKER_LLAMA_VULKAN=OFF
cmake --build native/adapters/cppworker/build-llama-msvc -j 4
ctest --test-dir native/adapters/cppworker/build-llama-msvc --output-on-failure
```

Result (current full Stage 2a opt-in build): clean configure **12.2 s**; clean
configure+build+CTest **161.94 s** wall time at `-j 4` (116 build edges); build
directory **266.6 MB**; **CTest 6/6 passed** (`ol_cppworker_adapter`,
`ol_cppworker_registration`, `ol_cppworker_llama_smoke`,
`ol_cppworker_llama_engine`, `ol_cppworker_llama_routes`,
`ol_cppworker_llama_async`). The engine test reported 0.28 s, the route test
0.21 s, the async generation test 0.24 s and the full suite 3.17 s. The build
directory included the full opt-in build (worker runtime, adapter tests, smoke,
engine tests, route tests, async generation test and generated fixtures), not
just the engine library; it was removed after measurement.

CPU Windows MinGW (GCC 13.2.0, CMake 4.2.0-rc2, Ninja 1.13.2):

```powershell
cmake -S native/adapters/cppworker -B native/adapters/cppworker/build-llama-mingw -G Ninja `
  -DCMAKE_BUILD_TYPE=Release -DCMAKE_C_COMPILER=C:/MinGW/bin/gcc.exe `
  -DCMAKE_CXX_COMPILER=C:/MinGW/bin/g++.exe `
  -DOL_BOOST_INCLUDE_DIR=C:/MinGW/include -DOL_CPPWORKER_ENABLE_LLAMA=ON `
  -DOL_CPPWORKER_LLAMA_CUDA=OFF -DOL_CPPWORKER_LLAMA_VULKAN=OFF
cmake --build native/adapters/cppworker/build-llama-mingw -j 4
ctest --test-dir native/adapters/cppworker/build-llama-mingw --output-on-failure
```

Result (current full Stage 2a opt-in build): configure **5.4 s**; clean
configure+build+CTest **181.94 s** wall time at `-j 4` (116 build edges); build
directory **115.6 MB**; **CTest 6/6 passed** (engine test 0.52 s, route test
0.53 s, async generation test 0.49 s, full suite 6.07 s). The MinGW+CUDA and
MinGW+Vulkan options remain rejected. The default
`OL_CPPWORKER_ENABLE_LLAMA=OFF` adapter build remains **CTest 2/2** on both
MSVC and MinGW.

Engine test coverage in `tests/test_llama_engine.cpp`:

- missing path, empty path and an invalid (non-GGUF) file fail `load()` with
  explicit errors and leave the engine unloaded;
- loading while already loaded is rejected;
- invalid `n_batch` is rejected before model loading; a context-creation failure
  is forced with `n_seq_max=1000` and reported as `failed to create llama
  context`;
- the tiny model loads, metadata matches the fixture (32 vocab, 256 train
  context, 32 embedding width, 1 layer, 256 actual context, 16 batch, 8 ubatch,
  1 sequence), and the model description is non-empty;
- tokenization: `"a"` → `[0]` without special tokens, `[29,0]` with BOS, and
  `"ab"` → `[0,1]`; empty prompt with add-special tokenizes to `[29]`;
- greedy generation: `"a"` with `max_tokens=6` produces text `"aaaaaa"`, six
  token-0 ids, `stop_reason=max_tokens`, and repeated calls produce identical
  results; `max_tokens=0` produces no tokens/text; a large request stops at
  `context_limit` after 254 generated tokens (256 context minus the 2-token
  prompt);
- the EOS variant stops with `stop_reason=eos` and emits no EOS token;
- a prompt chunking test uses `n_batch=2`, `n_ubatch=1` and `"aaaa"` (BOS plus
  four tokens) and still generates `"aaa"`;
- `unload()` clears loaded state/metadata, and a subsequent `load()` succeeds
  and generates identically.

The Stage 0 CPU smoke target was rebuilt as part of this opt-in build and still
passes. CUDA/Vulkan were not rebuilt in this round (Stage 1/1b inference
evidence is CPU only); configure-only regression checks with the CUDA and
Vulkan options still generated the adapter-service, smoke, engine and
engine-route targets (CUDA configure 21.5 s, Vulkan configure 11.8 s). Full GPU
builds and GPU engine inference remain untested here. The default
`OL_CPPWORKER_ENABLE_LLAMA=OFF` build still has only the two adapter tests.

## R1118 Stage 1b adapter wiring (opt-in engine service)

`CppWorkerEngineConfig` is described above. The adapter constructs one
`EngineService` in its constructor from `config.engine`; the adapter library
compiles the real engine path only when `OL_CPPWORKER_ENABLE_LLAMA=ON`. Without
that option the same service source provides the unavailable path and the
engine routes return `503` with an explicit "built without
OL_CPPWORKER_ENABLE_LLAMA" error.

Service semantics:

- **Lazy generation auto-load; explicit load/unload.** `start()` does not load
  a model. Absolute load/unload handlers remain explicit, but a generation
  request (`/api/generate`, `/api/chat`, `/v1/chat/completions`,
  `/v1/completions`) whose configured model is not loaded attempts to load it
  synchronously while holding the nonblocking admin gate. A missing/default
  model name resolves through `default_model` and can trigger the same load.
  Load errors map to the normal `404`/`500`/`409`/`503` responses. A different
  already-loaded model still returns `409`; there is no automatic replacement.
- **Inference metrics.** `/api/infer/metrics` reports engine-level completed
  request totals and per-model request/error/cancel/token counters plus
  average and p50/p95/p99 duration over the last 256 samples. `active_requests`
  includes active and queued jobs; `active_models` is the loaded-model count.
  GPU memory, prefix-state, token-latency and unload-timeout fields are zero or
  omitted. `/metrics` exposes the same samples in Prometheus text format;
  `/api/v1/cppworker/metrics` is an alias of the native `/api/info` subset.
- **Generation activity observability.** `/api/infer/active` returns the
  active request plus queued jobs, `/api/infer/users` aggregates them by
  `X-User-Id`, and `/api/models/active-queries` aggregates per model (optionally
  filtered by `?model=`). Counts include queued jobs; queued/active metadata is
  copied under the scheduler mutex. Requests without `X-Request-Id`/`X-User-Id`
  appear with empty identity fields.
- **Split GGUF sizes.** `/api/tags`, `/api/show` and loaded model cards report
  the summed byte size of all split parts, not only the first shard.
- **Split GGUF load path.** If a configured model path points at a later
  shard (`*-00002-of-0000N.gguf`), load resolves the first matching shard in
  the same directory before calling llama.cpp. `/api/models/files` groups
  split parts into one card with summed size, present/complete flags and
  `splitPartPaths`.
- **Alias discovery and creation.** At startup, `<name>.gguf.json` sidecars in
  `models_dir` with an existing `source` (including one-level alias chains) are
  added as configured model aliases; `/api/tags`/`/api/show`/load work through
  the alias, and `/api/models/files` reports `aliases`/`aliasCount`.
  `POST /api/create` (auth-wrapped) writes a new sidecar from `from` or a
  `modelfile` `FROM` line and rescans immediately; `POST /api/models/refresh`
  also rescans. Alias deletion is supported through `/api/delete` and
  `/api/models/delete` (alias sidecar only, loaded aliases refused). Refresh
  prunes stale alias entries whose sidecar vanished (loaded alias kept until
  unload). `/api/copy` copies the source file into `models_dir` and creates a
  standalone alias sidecar for the destination; split models are copied only by
  the selected source file.
- **Operator-only MoE load policy.** `/api/models/load-with-params` and
  `/api/models/reload` accept `operatorLoad` with `nCpuMoe`,
  `moeCacheMib`, `moeCacheCpuShare`, and `mtp` for MTP-capable models. `nCpuMoe` compiles to
  first-N-layer expert tensor buffer overrides (`CPU`); `moeCacheMib` /
  `moeCacheCpuShare` map to llama.cpp context MoE-cache parameters. MoE fields
  on a dense model, `nCpuMoe` above the layer count, or
  `moeCacheCpuShare` without a positive `moeCacheMib` are rejected with `400`;
  `mtp=true` on a non-MTP model is rejected with `operator_gate_disabled`.
  Applied fields are echoed in `applied.operatorLoad`; values are not
  auto-selected. Native MTP is single-sequence and opt-in. With
  `CPPWORKER_OPERATOR_LOAD_SHADOW=1` (or `operatorLoadShadow` via config/update)
  the operator block is still validated but is dropped before engine load
  (shadow plan); this also applies to lazy generation loads that inherit profile
  operatorLoad. `flags.effective.operator_load_shadow` reports the gate.
- **Runtime configuration.** `/api/v1/cppworker/config` exposes the native
  config subset, model names and uptime (no API token, no node/identity
  secrets); `/api/v1/cppworker/config/runtime` lists loaded models with applied
  options and GGUF geometry. `config/update` applies the documented runtime
  subset; `config/reload` reloads supported `CPPWORKER_*` gates from an explicit
  `--env-file`/`CPPWORKER_ENV_FILE`. `chatParseEnabled`/`CPPWORKER_CHAT_PARSE=0`
  disables the structured llama.cpp chat parse for tool turns and uses the
  native text/reasoning/fallback-tool parser. Reasoning-capable models
  (architecture/model-name detection) use `CPPWORKER_DEFAULT_N_PREDICT_REASONING`
  (default 8192) when no output budget is supplied and raise explicit budgets
  below `CPPWORKER_REASONING_MIN_N_PREDICT` (default 1024; 0 disables), capped
  by `maxNPredict`. Non-reasoning models keep their plain output budget even
  when `think` is accepted. Non-stream and streaming chat responses retry
  once without thinking when settings are reasoning-only
  (`CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING`, default on). Streaming tool turns
  use the Go-compatible consecutive tool-call guard (`CPPWORKER_TOOL_LOOP_LIMIT`,
  default 3; 0 disables) and return the guard text instead of a repeated call.
  Full Go config-file/defaults persistence and reload are not implemented.
- **Operator-load advisor.** `/api/v1/cppworker/operator-load/advice` reports
  MoE/MTP model facts and accepts an explicit `freeVramMb`/`freeRamMb` budget
  override (body or query). With a MoE model and budget it estimates trunk /
  expert / KV / overhead demand and returns `recommendedOperatorLoad`
  (`nCpuMoe`, `moeCacheMib: 0`), `estimatedFit`, `rpcRecommended`, reason,
  warnings and budget fields. Dense models return `estimated=true` with the
  not-a-MoE reason. Without an explicit override the endpoint probes free
  system RAM (Windows/Linux) and free GPU memory through llama.cpp's ggml
  devices; builds without a GPU or with unavailable probe data fall back to a
  descriptive/no-recommendation response. `operatorLoad` for MoE cache /
  nCpuMoe is accepted by load/reload; single-sequence MTP load is available
  for MTP-capable models; full memfit equivalence remains open.
- **Transfer surfaces.** `/api/push` returns explicit `501`; `/api/pull`
  accepts `hf:<repo>/<filename>` (or `<repo>/<filename>`) and delegates to the
  native HF downloader. Hugging Face
  search/files/download/progress/downloads/cancel/cleanup are available under
  `/api/hf/*` (Windows WinHTTP), including `.download` resume and orphan
  listing; bundle-specific HF flows remain unavailable. RPC client endpoints
  are configured by the composition root and registered on model load; no
  local `rpc-server` child exists.
- **Capacity plan subset.** `/api/v1/cppworker/capacity/plan` serves a fresh
  flat native probe: model states/active query counts, free/total RAM/VRAM,
  RPC `rpc_ready`/`rpc_servers`/`rpc_excluded` populated from bounded TCP
  probes and the same donor build/proto gate used at model load (version/proto
  rejects land in `rpc_excluded`); admitted donors contribute remote VRAM/RAM
  from `/api/v1/cppworker/rpc-devices` and reported device memory. `lease:true` issues a one-time
  60s `plan_id` (with `expires_at`) that load/load-with-params/reload consume
  via the `plan_id` request field; reuse/expiry/model mismatch returns `409`;
  `lease:false` issues a non-stored precheck token. It does not implement Go
  memfit, snapshot sequencing, cgroup limits, swap, `allow_last_known` or full
  RPC classification; RPC readiness/TCP/build-proto evidence and remote VRAM/RAM
  from the donor manifest are reported, and the response carries a note.
- **Debug bundle.** `/api/v1/cppworker/debug/bundle` returns a stored
  (uncompressed) ZIP with `README.txt`, `info.json`, `identity.json`,
  `flags.json`, redacted `env.json`, `gpu.json`, `mtp.json`, `rpc-server-log.json`,
  `config.json`, `last-prompt.json` (or `{"available":false}`) and `logs.txt`
  with a bounded native startup/inference event ring. It is the native
  diagnostics subset; Go log buffers and crash-evidence are not present.
- **Prefix-cache counters.** `/api/infer/metrics` and `/metrics` expose
  `prompt_tokens_reused` per model/total
  (`cppworker_prompt_tokens_reused_total`).
- **Request identity.** Inference responses echo the effective request id in
  `X-Request-Id`; when absent, the worker generates `gen-`/`chat-`/`oai-`/
  `oai-cmpl-` identities and records them in last-prompt/debug events. Other
  HTTP responses generate/echo a `req-` id when no handler supplied one.
- **Last-prompt diagnostics.** `/api/v1/cppworker/debug/last-prompt` records
  the last generate/chat/OpenAI inference request, including streaming calls
  (recorded after the stream completes from the engine's last result). It
  reports counts/model/endpoint/status (`request_id` is generated as
  `gen-<nanos>`/`chat-<nanos>`/`oai-<nanos>`/`oai-cmpl-<nanos>` when the
  client sends no `X-Request-Id`; `prompt_tokens_reused` exposes KV-prefix
  reuse): `prompt_chars` is an estimate
  (prompt length or sum of chat message contents), prompt text/head/tail and
  tokenizer details are deliberately omitted. Embedding routes (`/api/embed`,
  `/api/embeddings`, `/v1/embeddings`) are not recorded and do not overwrite
  an existing snapshot.
- **Link bench.** `/api/v1/cppworker/link-bench` reports received bytes,
  duration and MB/s using the worker-runtime request-read timestamp. The
  timestamp is thread-local and set when the next request read begins; it is
  coarse (includes headers and any keepalive idle) and not available to async
  handler threads. No RPC session is created.
- **RPC client layout.** When `rpc_enabled` and `rpc_servers` are configured,
  the engine builds a llama.cpp device list (local non-CPU devices first, then
  remote RPC devices; explicit `model_params.devices`) before model load.
  `/api/v1/cppworker/rpc-peers` performs a bounded TCP probe per endpoint and,
  with `?bench=1`, measures throughput by POSTing `mb` MiB to the peer's
  `/api/v1/cppworker/link-bench` (default 8 MiB, capped 512); `rpc-devices` reports the configured client endpoints and
  whether a model is loaded. The native worker has no local `rpc-server` child,
  so `/api/v1/cppworker/rpc-server/log` stays truthfully disabled. RPC proto
  donor build/proto gate rejects mismatch (`version_mismatch`,
  `rpc_proto_mismatch`, strict `version_unknown`) both at load and in
  capacity/plan `rpc_excluded`; `/api/v1/cppworker/config` reports
  `llamaBuild`/`rpcProto`/`rpcRole`/`rpcServer`, `/api/info` exposes the RPC
  client role, and `/api/models` exposes `rpc_enabled`/`rpc_servers_active`/
  `rpc_ready`; capacity/plan reports remote VRAM/RAM from the donor manifest;
  full memfit accounting remains open.
- **RPC link probe.** `/api/rpc-link-probe` serves deterministic binary bytes
  for link/throughput probes. It does not by itself create an RPC backend; RPC
  client registration happens when a model load is configured with endpoints.
- **Effective configuration.** `/api/models/effective?model=` resolves
  request → default for `ctx`/`kvCacheType`/`useMmap`, reports the loaded
  context and `differs_from_effective`. When GGUF geometry is available it
  reports `kvPlan` (`estimated:true`, `source:"flat"`, layers/heads/dims/cache
  type/context, `bytesPerToken`, `totalBytes` for f16/bf16/q8_0/q4_0) and a
  flat `memory` estimate: model bytes + KV + 1 GiB overhead compared with
  probed free RAM/VRAM (`fitsRam`/`fitsVram`/`fits`), with a note that this is
  not the Go memfit planner. Synced model profiles are applied to load/reload
  defaults and lazy generation auto-load, and `/api/models/effective` exposes
  the cached `profile`; there are no profile override/apply APIs or
  SWA/indexer-aware KV plan.
- **MTP.** The Go `c/bridge/csrc/mtp_helper.cpp` is compiled into the native
  engine target. MTP requires `CPPWORKER_ENABLE_MTP=1` (Go default: disabled);
  with that gate enabled, MTP-capable models auto-enable the draft/MTP context
  by default (`operatorLoad.mtp=false` opts out; explicit `true` also works) and
  generation uses the helper (sampling/grammar/stop
  controls with fallback for unsupported sampler options); single sequence
  only. Qwen4-35B-A3B manual smoke loaded with `mtp=true` and returned one
  generated token. Loaded MTP models expose cumulative `mtp_stats`
  (`active`/`requests`/`drafted`/`accepted`/`generated`). Operator-load advice
  adds a 256 MiB VRAM/RAM draft reserve for single-sequence MTP fit estimates,
  and load paths reject active MTP when local free RAM or VRAM is below that
  reserve (pre-load guard, not full memfit).
  Explicit
  `reasoning_budget` on `/api/chat` and `/v1/chat/completions`, or env-driven
  `CPPWORKER_REASONING_TOKEN_BUDGET`/`CPPWORKER_REASONING_BUDGET`, forces MTP
  requests onto the normal path, where the reasoning-budget controller forces
  the closing marker; single-sequence default-on/opt-out is implemented,
  parallel MTP and memory reserve remain open.
- **enableReasoning.** `enableReasoning` is accepted on load/reload/profile and
  stored/echoed in `applied`, the cached profile and runtime loaded-model view.
  For `/api/chat` and `/v1/chat/completions` it is the default reasoning mode
  when the request does not explicitly set `think`, `chat_template_kwargs.enable_thinking`
  or `reasoning_effort`; explicit request values win. Without a loaded/profile
  default the native chat/OpenAI default is reasoning off, matching Go's
  `EnableReasoning=false`. Native generate surfaces remain per-request/direct.
- **Export metadata.** Export responses carry `Last-Modified` from the source
  file mtime and evaluate `If-Modified-Since` (without Range) as `304`. ETag /
  `If-None-Match` is not evaluated yet; `If-Range` honors a matching HTTP date
  and otherwise returns the full representation.
- **Model export.** `GET /api/models/export/manifest` lists single/split parts
  with sizes and completeness; `GET /api/models/export` streams the selected
  file as chunked `application/octet-stream` with model/part headers. Both are
  `auth.wrap`/`auth.wrap_stream` protected and only serve paths under
  `models_dir`. Both support `HEAD`; export GET supports single byte ranges
  (`206`) and conditional GET; export HEAD returns `Content-Length` while GET
  stays chunked. Import and Hugging Face downloads are not implemented.
- **Split copy.** `/api/copy` now duplicates a complete split set under the
  destination prefix and points the sidecar at part 1. Missing/incomplete
  source parts or existing destination parts fail without leaving a sidecar;
  split copy is covered by a dummy-part route test.
- **NUMA.** `/api/models/load-with-params`, reload (and legacy load body) accept
  boolean `numa`; true calls `llama_numa_init(GGML_NUMA_STRATEGY_DISTRIBUTE)`,
  false calls `...DISABLED`, and the effective value is echoed in `applied`.
  Profile `numa` is applied when the request leaves it unset. This is a
  process-global llama.cpp setting; no per-model NUMA audit is reported.
- **Multi-GPU split controls.** `/api/models/load-with-params` and reload accept
  `splitMode` (-1 default, 0 none, 1 layer, 2 row, 3 tensor) and `tensorSplit`
  (non-negative finite numbers) and pass them to llama.cpp model params.
  `applied` echoes both. Actual multi-GPU offload is not exercised on the
  single-GPU stand.
- **Loaded operator/split facts.** `/api/show?name=` and
  `/api/models/effective` loaded object include `operator_load` (node-side
  requested/applied aliases) and `tensor_split`/`split_mode` when set.
- **Show capabilities.** `/api/show` includes GGUF `capabilities`,
  `loadCapabilities`, top-level geometry and a flat `kvPlan` (loaded context and
  KV type, or max context/f16 when unloaded).
- **Model-card geometry and KV plan.** Loaded cards expose top-level
  `n_heads`/`n_kv_heads`/`key_length`/`value_length`/`expert_count`/
  `expert_used_count`/`nextn_predict_layers` when present, plus the flat
  `kvPlan` estimate using loaded context and KV type (default f16) and
  `tensor_split`/`split_mode` from loaded options.
- **Operator-load visibility.** Loaded model cards expose `operator_load`,
  `operator_load_planned`, and `operator_load_applied` from the stored load
  options (native currently stores the same requested/applied values), in
  `/api/models`, `/api/model`, and `/api/v1/cppworker/config/runtime`.
- **Load capabilities.** Model cards and file inventory include Go-shaped
  `loadCapabilities` (`moe`, `moeCache`, `nCpuMoe`, `mtpModel`, `mtpFeature`,
  `mtp`, `source`, `mode`, `reason`). For MoE models native now reports
  `moeCache`/`nCpuMoe` available and `mode="on"`; dense models keep them off.
  MTP-capable models advertise `mtpFeature`/`mtp=true` only when
  `CPPWORKER_ENABLE_MTP=1` (Go default: disabled); `operatorLoad.mtp=true`
  is accepted only with that gate. Native helper wiring is single-sequence
  and opt-in; parallel/default-on MTP remains open.
- **GGUF capability cards.** With the engine enabled, file inventory entries
  include capabilities scraped from the GGUF header via the llama.cpp GGUF C
  API (`nLayers`, `architecture`, `reasoning`, `moe`/`mtpModel`,
  `maxContext`, optional expert/nextn counts, `sizeLabel`), geometry and a
  flat `kvPlan`; split-part fields are also present for split GGUFs. Results
  are cached by path + mtime + size. Missing metadata emits no capability block.
- **Model name history.** The native engine reads `.name_history.json`
  (Go-compatible alias → path map, resolving `/app/models/<file>` against the
  configured `models_dir`) and records successful loads, so previously used
  aliases survive restarts.
- **Model-dir inventory.** `/api/models/files` scans the explicitly configured
  `models_dir` and returns sorted `.gguf` entries (`name`, `size`, `sizeBytes`,
  `quantization`, `modifiedAt`) plus `dir`/`count`/`scannedAt` or `dirError`;
  entries include GGUF metadata and split grouping. `POST /api/models/refresh`
  rescans `models_dir` for new single/split GGUF models and alias sidecars
  without removing or reloading existing entries. Local GGUF import is implemented via
  `POST /api/models/import`; Hugging Face search/files/download/pull/cleanup are
  implemented via WinHTTP; bundle-specific HF flows remain open;
  export is implemented (`/api/models/export/manifest`, `/api/models/export`);
  configured GGUF deletion covers unloaded managed single-file
  and complete split sets under `models_dir`: every part is removed, a
  `<name>.deleted.json` marker hides the config entry on restart, and aliases
  pointing at it are dropped from the live catalog (sidecar files remain).
  Out-of-`models_dir` deletion returns `501`; a missing split part returns
  `409`.
- **At most one loaded model.** Loading the already-loaded name returns
  `200 {"status":"already_loaded",...}`; loading a different configured model
  returns `409` until the current one is explicitly unloaded. There is no
  automatic replacement.
- **Serialized engine access.** The service serializes load/unload/generate
  with one operation mutex. Stage 2a dispatches generation to its single worker
  thread, so the io_context no longer waits for a long generation; `/health`,
  `/api/tags` and `/api/show` read a separate small state snapshot. Load/unload
  reject with `409` while generation is queued/running (see Stage 2a), and
  `stop()` cancels queued jobs and waits for the active generation before
  unloading the model. The `LlamaEngine` itself remains single-owner and
  non-thread-safe.
- **Explicit catalog resolution.** When the engine is compiled and enabled, the
  catalog is validated at construction (non-empty names/paths, unique names,
  valid default model, non-zero `default_max_tokens`). A missing model file is
  reported only when load is attempted; a configured but broken entry still
  appears in `/api/tags` as configured/unloaded. Names and paths are not
  derived from the host or compiled from test fixtures.
- **Async load/unload.** Load/reload run on tracked background threads and
  expose `/api/models/load/progress`; `/api/cancel` supports cooperative
  `cancel_load`. A load failure returns an error and leaves the service
  unloaded. Unload remains synchronous; both unload and reload support
  `force=true` with cancellation and a 5s admin-gate wait.
  Context/thread parameter validity is enforced by
  `LlamaEngine::load`; an invalid engine context/thread configuration therefore
  fails the load rather than being silently corrected. Stage 2a adds an admin
  busy gate: load/unload reject `409` instead of waiting while generation is
  queued/running.

Model routes (in addition to the table above):

- `GET /api/tags`: returns `{"models":[...]}` with every configured entry,
  `name`/`model`, `loaded`, `state`, `default`, and `size` when the configured
  file can be stat'ed. The local full path is not exposed. It works when the
  engine is enabled before any model is loaded.
- `GET /api/show?name=...` (or `?model=...`, or the default model when both are
  omitted): returns the configured model's loaded state and metadata for a
  loaded model (`n_vocab`, `n_ctx_train`, `n_embd`, `n_layer`, `n_ctx`,
  `n_batch`, `n_ubatch`, `n_seq_max`, model description). An unloaded model
  returns state only; no runtime metadata is invented. Unknown names return
  `404`.
- Async load opt-in: `?wait=false` on load/reload returns `202 Accepted` with
  `Location`/`progressUrl` and `estimatedLoadTimeMs` immediately; the operation
  continues in the tracked background thread. If the operation then fails
  (including validation/conflict before engine load), the progress record is
  set to `failed` with the error. Default remains the synchronous `200`
  contract (Go defaults to async).
- **Pull-based model profiles.** When `registration.balancer_url` is set,
  load/reload lazily fetch `GET /api/v1/cppworker/model-profiles` (X-API-Token
  from registration; timeout from registration). Supported profile fields are
  `contextLength`, `batchSize`, `numGpuLayers`, `flashAttn`, `useMmap`,
  `numa`, `enableReasoning`, `kvCacheType` and `parallel`, applied only when the request did not set the
  field. `disabled` rejects the load with `403`; `ignoreDefaults` skips load
  defaults. Profile `operatorLoad` (nCpuMoe/moeCacheMib/moeCacheCpuShare/mtp)
  is applied only when the request carries no operatorLoad. Fetch failure is
  ignored (no cached profiles). A successful cache
  is reused for 30 seconds, then the next load/reload/auto-load retries the
  fetch (lazy TTL, no background timer). Lookup tries the request name, `.gguf`
  stem, configured model file stem, and alias source stem. Per-model sampling
  profiles are not consumed. Profile `operatorLoad` is consumed as a
  load-default subset. A single-slot `slotPlan` (version 1, one class with
  `count=1`, 256-token-aligned `ctx`/`total_ctx`) is accepted by load/reload and
  maps to `n_ctx`/`parallel=1`; the same single-slot plan is also consumed as a
  profile load default. Multi-slot plans remain unsupported.
  Profiles also apply to lazy generation auto-load; `/api/models/effective`
  shows the cached profile. Fake-balancer route tests verify load/reload and
  lazy-auto-load defaults via the file-owner profile key.
- Model load/reload handlers run on a background thread and complete through
  `AsyncResponse`; `/api/cancel` with `cancel_load:true` flips the active
  llama.cpp load cancellation flag checked by its progress callback.
- Force reload: `POST /api/models/reload?force=true` cancels matching
  generations, waits for the admin gate, then unloads/loads with the merged
  options; response includes `force` and cancelled count.
- Force unload: `POST /api/models/unload?force=true` (or body `force`)
  cancels active generations for the model, requests load cancellation, waits
  up to 5 seconds for the admin gate, and then unloads; a gated async test
  covers cancellation plus unload.
- Progress polling/streaming: `/api/models/load/progress?model=` returns the
  latest load record (`loading`/`loaded`/`failed`, percentage, size, elapsed
  seconds-resolution timing, timestamps, error); `/api/models/load/progress/stream`
  emits SSE events (including size) and closes for a terminal single-model state.
- `POST /api/models/load`: JSON body accepts the `name` or `model` alias, plus
  optional `path`. A provided name/model must exist in the catalog; if both
  `name` and `model` are present they must match. A path, if provided, must
  match the selected catalog entry; a path-only request may resolve a unique
  catalog entry. An absent name/path falls back to `default_model`. The legacy
  endpoint also accepts the extended runtime option subset shared with
  load-with-params (including context/batch/parallel, flashAttn/useMmap/
  kvCacheType, splitMode/tensorSplit and operatorLoad) and returns `applied`.
  Success is `{"status":"loaded"|"already_loaded","name":...,"model":...,"applied":...}`.
  Auth-wrapped.
- `POST /api/models/unload`: accepts `name` or `model` from the query string or
  a JSON body (or falls back to `default_model`). Query/body aliases must
  agree. Success is `{"status":"unloaded","name":...}`. Unloading an
  unknown/unloaded model returns `404`. Auth-wrapped.
- `POST /api/generate`: JSON body fields used here are `model` (optional when
  `default_model` is configured), `prompt` (required, non-empty), `stream`
  (must be false if present), and a bounded token count through `max_tokens`,
  `maxTokens` or `options.num_predict`. Conflicting/zero/negative/non-integer
  values return `400`; absent count uses `CppWorkerEngineConfig::default_max_tokens`.
  The loaded model must match the resolved model, otherwise `409`.
  On success the Ollama-style non-stream response is:

```json
{
  "model": "tiny",
  "created_at": "2026-12-25T00:00:00Z",
  "response": "aaaaaa",
  "done": true,
  "done_reason": "length",
  "context": [],
  "tokens": 6,
  "durationMs": 12,
  "tokensPerSec": 500.0,
  "prompt_eval_count": 2,
  "eval_count": 6
}
```

  `done_reason` is `"stop"` for EOG and `"length"` for the token/context bound.
  `/api/generate` (non-stream and the final NDJSON frame) also reports
  `context: []`, `tokens`, `durationMs` and `tokensPerSec`; OpenAI SSE sends a
  finish chunk followed by a separate usage chunk with empty `choices` when
  `stream_options.include_usage` is true (default), and honors
  `include_usage=false`. Generation defaults to deterministic greedy; optional
  `temperature`/`top_k`/`top_p`/`seed` sampling uses a llama.cpp sampler chain;
  other sampling controls, context input/output continuation,
  reasoning-request policy beyond output-level controls, grammar and keepalive
  are not
  implemented; `/api/chat` supports tool definitions, tool-call history and
  non-stream/buffered streaming tool calls. Stage 1b itself had no streaming;
  Stage 2a moved accepted requests onto the single generation worker, and
  Stage 2b adds NDJSON streaming for `stream=true`. The non-stream
  request/response shape above is unchanged.

File placement and test-only paths: no model path is compiled into the adapter
or service. The integration test passes the generated fixture paths at runtime
through `CppWorkerEngineConfig::models`; production defaults contain no model
name/path. The route test is built only when `OL_CPPWORKER_ENABLE_LLAMA=ON` and
`OL_CPPWORKER_ADAPTER_BUILD_TESTS=ON`.

### Stage 1b test coverage

`tests/test_cppworker_engine_routes.cpp` (opt-in `ol_cppworker_llama_routes`)
covers:

- a three-entry catalog (`tiny`, `tiny-eos`, deliberately missing `broken`) and
  default model `tiny`, using the same generated fixtures as the engine test;
- initial `/health` (real engine version, available/unloaded state),
  `/api/version` build identity, `/api/tags` three configured/unloaded entries
  and `/api/show` unloaded metadata state;
- auth: load/unload reject tokenless and wrong-token requests, load accepts
  Bearer, unload accepts X-API-Token, public tags/show/generate work without
  auth;
- load by `model` and `name` aliases, idempotent already-loaded result, `409`
  for a second model, `404` unknown and `500` for the deliberately missing
  fixture path, plus path mismatch rejection;
- loaded `/health` and `/api/tags`, loaded `/api/show` engine metadata, and
  absence of the local full path from tags/show (and of the API token from the
  checked responses);
- non-stream greedy generation with explicit `max_tokens`, default model with
  `options.num_predict`, `maxTokens`, invalid `stream` types → `400`, and
  validation of malformed JSON, missing/empty prompt, empty/unknown/wrong
  models, zero/negative and conflicting max-token fields;
- unload by query, body, already-unloaded `404`, reload, failed-load state, and
  `adapter.stop()` unloading a loaded model (verified through `/health` and
  subsequent `409` on generate);
- missing model/name resolution: with no `default_model`, generate and load
  return `400` rather than inventing a model;
- an engine-disabled adapter returning `503` on tags, show, generate, load and
  unload, with the explicit engine health state.

### Opt-in build/test evidence (CPU)

Current full opt-in builds include the Stage 2a/2b async generation target; the
suite is now six tests.

- **MSVC 19.44.35229.0:** clean configure 12.2 s; clean configure+build+CTest
  **161.94 s** at `-j 4` (116 build edges); build directory **266.6 MB**;
  **CTest 6/6** (adapter, registration, smoke, engine, engine routes, async
  generation). The async test passed from the generated fixture; the full suite
  took 3.17 s in the clean run.
- **MinGW GCC 13.2.0:** clean configure 5.4 s; clean configure+build+CTest
  **181.94 s** at `-j 4`; build directory **115.6 MB**; **CTest 6/6** (engine
  0.52 s, route 0.53 s, async generation 0.49 s, full suite 6.07 s).
- **Default `OL_CPPWORKER_ENABLE_LLAMA=OFF`:** CTest **2/2** on both MSVC and
  MinGW; the engine routes are registered and return `503` as described above.
- **CUDA/Vulkan:** no full GPU rebuild was run. Configure-only checks with
  CUDA 13.3.33 (22.7 s) and Vulkan SDK 1.4.328.1 (10.9 s) succeeded and still
  generated the adapter service, smoke, engine, engine-route and async
  generation targets (including the adapter's link dependency on the engine).
  GPU engine inference remains untested.
- These opt-in build directories were removed after measurement; only the
  default adapter build dirs remain.

## R1118 Stage 2a bounded async generation (opt-in engine service)

`CppWorkerEngineConfig::generation_queue_limit` is the explicit waiting-queue
bound. The scheduler is created only when the engine service is available
(compiled with `OL_CPPWORKER_ENABLE_LLAMA=ON`, config enabled, valid catalog);
without an available engine there is no worker and `/api/generate` keeps the
existing explicit `503` path. When a scheduler exists, `POST /api/generate` is
registered as a common async route; the handler validates and returns
`AsyncResponse` immediately, and the single worker thread calls the engine and
completes the normal Ollama-style JSON `Response`.

Scheduling and validation:

- **One worker, one active generation.** A single dedicated worker thread owns
  engine generation. Accepted requests are serialized; no second generation
  runs concurrently.
- **Bounded waiting queue.** `generation_queue_limit` counts waiting requests
  behind the active generation. `0` means no waiting queue, but one active
  request is still accepted. Total outstanding accepted requests are therefore
  `1 + generation_queue_limit`. The limit is never derived from the host or CPU
  count.
- **Dispatch admission.** The handler performs the existing JSON/model/prompt/
  max-token checks and a nonblocking loaded-state preflight
  (`EngineService::validate_generate`). For `stream=false`, a valid request
  returns `AsyncResponse`; the worker's final `generate()` repeats the engine
  checks and produces the response. Validation, unavailable, admin-busy and
  queue-full errors are normal JSON `Response`s; the no-scheduler fallback
  keeps the synchronous `503` described above. Stage 2b adds the pre-header
  streaming reservation path below.
- **Queue full.** If the active slot, waiting queue and any streaming
  reservations are already occupied, the new request is rejected with
  `429 Too Many Requests` and an explicit JSON error. For a streaming request
  this rejection happens before stream headers are sent. `429` was chosen for
  backpressure so it remains distinguishable from the existing `503`
  engine-unavailable/stopping responses.
- **Responsive read surfaces.** The io_context never performs engine generation.
  `/health`, `/api/tags` and `/api/show` read the engine service's state snapshot
  and return while generation is queued/running; they do not wait on the engine
  operation mutex or the generation worker.
- **Structured output.** OpenAI `/v1/chat/completions` accepts
  `response_format` `text`, `json_object`, and `json_schema` (schema object or
  JSON string). The schema becomes a GBNF grammar attached to the sampler;
  embedded chat templates get it through `common_chat_templates_apply`, while
  the fallback prompt path builds the grammar directly with
  `json_schema_to_grammar`. `/v1/completions` accepts the same response_format
  values through the direct prompt grammar path. `response_format` with tools
  is rejected with `501`; `/api/chat` does not accept it.
- **Reasoning output.** Generate/chat/OpenAI/completions responses split known
  reasoning tags (the Go `reasoning_content.go` tag-pair set) into `thinking`
  / `reasoning` / `reasoning_content` and visible content. Streaming uses the
  same incremental parser with trailing-partial-tag holdback. Prompt-aware
  implied-open handling is propagated from `EngineService::generate()` after
  template rendering to `/api/generate`, `/api/chat` and OpenAI chat/completions.
  `/api/chat` and `/v1/chat/completions` parse `think` (bool/string) and OpenAI
  `chat_template_kwargs.enable_thinking` / `reasoning_effort`. When the model
  embeds a chat template, `common_chat_templates_apply` renders the prompt with
  `enable_thinking` for prompt-side reasoning control (verified with Qwen3.8:
  think=false produced a visible answer and prompt_eval_count=32; think=true
  produced reasoning and prompt_eval_count=30). Models without an embedded
  template keep the direct `llama_chat_apply_template`/manual fallback and now
  receive the Go language-aware soft thinking prompt when `enable_thinking` is
  on and `n_ctx >= 1024`; smaller contexts skip it to avoid prompt overflow.
- **Distribution filters.** Ollama options and OpenAI request fields accept
  `top_k`, `top_p`/`min_p`/`typical_p` in [0,1], `top_n_sigma` and XTC;
  filters are added to the sampler chain even when temperature is omitted, and
  the no-temperature fallback is greedy over the remaining tokens. Order is
  top_k → typical → top_p → top_n_sigma → min_p → XTC → temperature/dist (or
  greedy). `mirostat` bypasses these filters.
- **DRY repetition penalty.** Ollama/OpenAI request fields accept
  `dry_multiplier` (0..100; >0 activates), `dry_base` (0..100), non-negative
  `dry_allowed_length` and `dry_penalty_last_n`, and a string array
  `dry_sequence_breakers` (default newline, colon, quote, asterisk). The DRY
  sampler is inserted after penalties and before grammar/filters.
- **Top-n-sigma and XTC.** Ollama/OpenAI request fields accept `top_n_sigma`
  (-1..100, applied when >0), `xtc_probability` and `xtc_threshold` (0..1);
  XTC is added to the sampler chain only when probability >0 and uses
  `min_keep` plus the request seed.
- **Mirostat and min_keep.** Ollama/OpenAI request fields accept `mirostat`
  (0/1/2), `mirostat_tau` (0..100, default 5.0), `mirostat_eta` (0..1, default
  0.1) and `min_keep` (non-negative, applied to typical/top_p/min_p with a
  minimum of 1). Mirostat 1/2 uses llama.cpp `llama_sampler_init_mirostat`
  variants; when mirostat is active and no temperature is supplied, 0.8 is
  used. Route test covers valid mirostat/min_keep and invalid mirostat=3.
- **Sampling penalties.** Ollama and OpenAI surfaces accept `repeat_penalty`,
  `frequency_penalty`, `presence_penalty`, and `repeat_last_n`; the values feed
  `llama_sampler_init_penalties` after logit bias and before grammar/temperature.
  `repeat_last_n` defaults to 64 when penalties are active; repeat penalty 0 is
  treated as disabled (1.0). Route test uses logit bias + repeat penalty on tiny
  to redirect the second generated token from `a` to `b`.
- **Ollama format.** `/api/chat` and `/api/generate` accept `format`:
  `"json"` maps to `{"type":"object"}`, an object/array is used as JSON schema,
  and a schema grammar is attached to the sampler. Explicit `grammar` still
  overrides format-derived grammar. No prompt-side JSON instruction or JSON
  fence stripping is added.
- **Logit bias.** `/api/generate`, `/api/chat`, `/v1/chat/completions` and
  `/v1/completions` accept `logit_bias` as a token-id → bias object. Values are
  clamped to [-100, 100], invalid token-id keys are skipped, zero biases are
  ignored, and IDs outside the loaded vocabulary are dropped before the sampler
  chain. The sampler applies bias before grammar/temperature.
- **Generate prompt template.** `/api/generate` applies the model's embedded
  chat template to a system/user prompt pair by default (system optional); if
  the template is unavailable or fails, the fallback is `system + "\n" + prompt`.
  `raw:true` bypasses both template and system. An explicit `template` string
  overrides the embedded template for generate and chat (the same Jinja/common
  chat-template path); explicit override still falls back to the manual prompt
  if it fails to compile.
- **Explicit GBNF grammar.** `/api/generate` and `/api/chat` accept a
  `grammar` string and attach it to the sampler; an explicit grammar overrides
  any template-derived grammar. Invalid grammar is reported by the sampler
  initialization path.
- **Tokenize during generation.** `/api/tokenize` takes a separate tokenize
  mutex instead of the engine operation mutex, so exact counts do not wait for a
  running generation (Go R722/D2). Load, unload and shutdown still take the
  tokenize mutex while replacing/freeing the engine, and tokenization is
  serialized with those lifecycle operations.
- **Load/unload while generation is outstanding.** Load/unload handlers use a
  nonblocking scheduler admin gate. If any generation is queued or running, or
  another admin operation is already in progress, they return `409 Conflict`
  with an explicit busy error instead of blocking the io_context thread; they
  do not queue behind generation. While a load/unload is in progress, a
  generation submission that races with it returns `409` as well.
  Loading and unloading while idle run on the background worker; generation
  auto-load is still synchronous on the request thread and has no progress
  surface. Explicit load cancellation uses the cooperative progress callback.
  There is still no automatic model replacement.
- **Clean stop.** `CppWorkerAdapter::stop()` first stops the scheduler:
  - new submissions are rejected with `503`;
  - queued non-stream jobs are canceled and completed with
    `503 {"error":"worker is stopping; queued generation was not started"}`;
  - queued streaming jobs are canceled with an NDJSON
    `{"error":"worker is stopping; queued generation was not started"}` frame
    and a finished stream;
  - the active generation (non-stream or streaming) is allowed to finish and
    completes with its normal/final frame; stop waits for it;
  - the worker thread is joined (no detached threads).
  Then the engine service is shut down/unloaded and registration is stopped.
  Every accepted AsyncResponse/stream is completed by the scheduler (queued
  jobs by cancellation, the running job by its final response). `stop()` is
  idempotent.
  `WorkerRuntime` now holds an executor work guard until its adapter stop has
  joined the generation worker, so delayed completions can be posted and
  delivered while the io_context runs. A composition root must still run and
  join its io_context; the new async test additionally validates the queued
  `503`s and the delayed running `200`.
- **Admin busy contract.** While a queued/running generation exists,
  `POST /api/models/load` and `/unload` return `409`; when the worker is
  stopping they return `503`. Idle load/unload behavior is unchanged.
- **Limits after Stage 2b.** `/api/generate` `stream:true` returns NDJSON;
  `/api/cancel` can cooperatively cancel the active generation and matching
  queued jobs by all/model/user/id (id/user come from `X-Request-Id`/`X-User-Id`);
  queued cancellation keeps queue ordering and finishes the job with
  `done_reason="cancelled"`. Both stream and non-stream client disconnects
  request cooperative cancellation (stream via `StreamWriter::closed()`,
  non-stream via the common `AsyncResponse` cancel flag); cancel_load
  cancellation, priority/class scheduling, parallel slots, model registry, RPC/MTP or
  advanced OpenAI chat; generation engine timeout is configurable.
  Queue-full uses `429`, generation
  admission while an admin operation owns the engine uses `409`, and
  stopping/unavailable uses `503`.

The deterministic test gate is module-owned and test-build-only:
`GenerationScheduler` exposes before-generate and post-enqueue hooks only when
compiled with `OL_CPPWORKER_TEST_HOOKS`; CMake defines that macro only when
both `OL_CPPWORKER_ENABLE_LLAMA=ON` and the adapter tests are enabled. A
deployment build should pass `OL_CPPWORKER_ADAPTER_BUILD_TESTS=OFF`; no hooks
are compiled then, and no model path or name is present in production code.
Tests gate the first generation, perform
health/tags/load/unload/queue-limit requests while it is held, then release it;
no timing-based sleep is used to decide when a generation is active.

### Stage 2a test coverage

`tests/test_cppworker_async_generation.cpp` (opt-in
`ol_cppworker_llama_async`) runs real HTTP through `WorkerRuntime` and covers:

- async non-stream `POST /api/generate` final `200` JSON and counts (with a
  matching `Content-Length`);
- a bounded queue with `generation_queue_limit=2`: first request gated active,
  two more accepted/waiting; `/health` and `/api/tags` answered in under the
  request timeout while generation is held; load/unload return `409`; a fourth
  generation returns `429`; after release all three accepted requests complete
  with the expected final JSON;
- serialized execution: only one generation started while the first was gated;
- clean stop with one active and two queued generations: queued requests
  complete promptly with `503` cancellation while stop waits, the active request
  finishes with `200` after release, stop returns only after it completes, and
  no stop thread or worker is left detached;
- authenticated load/unload work again once generation is idle;
- the existing opt-in route test's direct dispatch helper now drains
  `AsyncResponse` for engine-enabled generation, in addition to its existing
  catalog/auth/tags/show/validation/load/unload/unavailable coverage.

### Stage 2a build/test evidence (CPU)

- Clean MSVC and MinGW opt-in builds pass the six-test suite; the new
  `ol_cppworker_llama_async` test passed in **0.24 s** on MSVC and **0.49 s**
  on MinGW in the clean runs. The full build/test numbers and footprints are in
  the opt-in build/test evidence above.
- Default `OL_CPPWORKER_ENABLE_LLAMA=OFF` builds remain **2/2** on both
  toolchains and return `503` from the engine routes.
- No CUDA/Vulkan rebuild was run. Configure-only checks succeeded and included
  the adapter service and the async test target; GPU generation remains
  untested.

## R1118 Stage 2b NDJSON streaming (same single worker)

Stage 2b adds an optional token callback to the engine/service and an NDJSON
streaming response on the existing single generation worker; there is still
only one active generation at a time.

- **Engine/service callback.** `LlamaEngine::generate(prompt, options,
  on_token)` invokes `on_token` synchronously for each generated non-EOG piece
  while still accumulating the complete `result.text`, tokens and counts. An
  empty callback is equivalent to the non-stream overload. A callback
  exception stops generation and is reported through `result.error`. The
  existing non-stream API and engine tests keep their behavior.
  `EngineService::generate(request, on_token)` runs the same validation and
  operation mutex as the non-stream call and forwards the callback to the
  engine.
- **Dispatch route.** `POST /api/generate` is registered with
  `Router::add_dispatch`. It returns a normal `Response` for engine-unavailable,
  validation, admin-busy and streaming queue-full failures; a valid
  `stream=false` request returns the existing `AsyncResponse`; and a valid
  `stream=true` request returns a `StreamResponse` with
  `Content-Type: application/x-ndjson`. `stream:true` is no longer `501` when an
  engine/worker is available; non-boolean `stream` values remain `400`. With no
  engine/worker the dispatch handler returns the explicit synchronous `503`.
- **Pre-header reservation.** For `stream:true`, the handler validates the
  request, calls `EngineService::validate_generate` and then reserves a bounded
  queue slot (`GenerationScheduler::reserve_stream`) before returning
  `StreamResponse`. The reservation counts toward the same
  `1 + generation_queue_limit` capacity and blocks load/unload through the same
  admin gate. Queue-full is therefore returned as a normal JSON `429` before any
  `200` stream headers; admin-busy/stopping return `409`/`503` before headers.
  `StreamResponse::start` commits the reserved slot into the worker queue once
  the transport supplies its `StreamWriter`. If header delivery fails and the
  start closure is destroyed without running, the reservation releases its slot
  automatically.
- **NDJSON worker frames.** On success the worker writes one frame per
  generated piece and a final frame:

```json
{"model":"tiny","created_at":"...","response":"a","done":false}
...
{"model":"tiny","created_at":"...","response":"","done":true,
 "done_reason":"length","prompt_eval_count":2,"eval_count":3}
```

  The concatenation of `response` fields equals the non-stream `response`;
  `created_at` is a UTC RFC3339-style value, and the final frame carries counts
  and `done_reason`. `/api/chat` NDJSON streams start with an empty assistant
  frame and carry `message.content`/`message.thinking` deltas; the final done
  frame carries the complete visible `message.content` (Go plain-mode
  contract). OpenAI SSE finish chunks carry `delta.content=null` and
  `delta.role=assistant`; the usage object is a separate final chunk with
  `choices: []`, matching the Go r1193 sequence. Generation errors and stop-time stream failures write an
  explicit `{"error":"..."}` NDJSON frame and finish the stream. The shared
  `StreamSink` makes transport `finish()` a finish-once operation, and the
  worker has one owner for job completion.
- **Stop behavior.** The scheduler cancels queued streaming jobs by writing the
  stop error frame and finishing them; a running stream is allowed to finish
  its final done/error frame before the worker join. A stream reservation that
  has not yet been started is rejected with an NDJSON error frame if its start
  later runs after stop. The adapter never detaches the worker; every accepted
  stream ends in a complete chunked response.
- **Admin/read behavior.** Streaming jobs count as active generation:
  load/unload return `409` while a stream is queued/running/reserved; health,
  tags and show remain responsive through the engine state snapshot.
- **Active and queued cancellation scope.** `/api/cancel` supports `request_id`,
  `user_id`, `model` and all-scope cancellation for the active generation and
  matching queued jobs tracked from `X-Request-Id`/`X-User-Id`; an unknown
  `request_id` returns `404`. Generated ids are not tracked; queued
  cancellation signals the queued job and leaves
  queue ordering intact.
- **Client disconnect cancellation.** Streaming uses `StreamWriter::closed()`
  (checked from token callbacks and buffered tool generation, write-driven via
  write error/queue overflow); non-stream uses `AsyncResponse::cancel`, set by
  the common HTTP runtime from a peek-read when the peer closes, and shared
  with the scheduler/engine cancellation flag. A closed transport requests
  cooperative cancellation with `done_reason="cancelled"`. Generation engine
  execution can also be bounded by `generation_timeout_ms` (queue wait
  excluded, `done_reason="timeout"`); queue wait and model-load timeouts are
  configurable, and `cancel_load:true` cooperatively aborts an explicit load via
  its progress callback. `/api/cancel`
  supports request_id/user/model/all for active and queued generations;
  generated request ids are still not assigned.
- **io_context lifetime.** `WorkerRuntime` keeps a work guard until its adapter
  stop has joined the worker, so queued `503`/error completions and the final
  running frame can be posted while the io_context is running. The async test
  relies on that common guard rather than adding its own.

### Stage 2b test coverage

`tests/test_cppworker_async_generation.cpp` (the same opt-in
`ol_cppworker_llama_async` test) additionally runs real HTTP streaming cases:

- complete NDJSON token frames plus final `done`/counts, exact concatenated
  `response`, default-model/`options.num_predict` streaming, and a `200`
  `Content-Type: application/x-ndjson` chunked response;
- non-stream `200` still carries a matching `Content-Length` and no chunked
  transfer;
- a held stream plus a queued stream: `/health` and `/api/tags` are served,
  load/unload return `409`, a third stream is rejected as a normal JSON `429`
  (not a `200` stream), and both accepted streams finish after release;
- clean stop with a running stream and a queued stream: the queued stream gets
  a complete `200` NDJSON stopping-error frame, the running stream gets its
  final done/counts frame after release, stop waits for it, and no worker or
  stop thread is detached;
- engine-disabled `stream:true` returns `503`, invalid/missing prompt returns
  `400`, and an unknown model returns `404`;
- the route test's direct helper checks the new dispatch behavior, invalid
  stream types, and unavailable streaming; the default LLAMA-OFF tests include a
  streaming `503` assertion.

## Test coverage

`tests/test_cppworker_adapter.cpp` covers:

- adapter name, default and injected config/state, default engine disabled
  with an empty model catalog/default model, CPU-only offload and no waiting
  generation queue, and `make_api_auth` policy (Bearer first, per-route,
  non-empty token rejects a tokenless request);
- all three health aliases with configured/default state, the
  `"initializing"` state fallback, the extended three-field JSON shape with
  explicit `engine` availability/loaded state, and `Content-Type`;
- all version identity fields, their Go source mapping, `build` summary,
  omission of empty/`"unknown"`/whitespace values, trimming, and the empty
  identity response;
- direct-router and real-HTTP engine routes with the default disabled engine:
  `GET /api/tags`, `GET /api/show` and `POST /api/generate` return `503`;
  protected load/unload return `401` without a token and `503` with one;
  wrong methods return `405` with `Allow: GET`/`POST`;
- a `WorkerRuntime` on `127.0.0.1:0` with a non-empty `ApiAuth` token:
  health/version routes stay public with no token and with wrong Bearer /
  `X-API-Token` values; queries match the public routes; unknown,
  trailing-slash and out-of-scope Go routes return `404`; unknown paths
  without a token return `404` under cppworker's per-route auth policy;
- no API token in any tested response body or header.

`tests/test_cppworker_registration.cpp` covers:

- registration defaults: disabled, no host/URL/id/port, 10 s timeout, 30 s
  retry, 0 attempts = unlimited, heartbeat 0 (disabled), gpuMode `auto`,
  weight 100, maxConcurrentRequests 1, maxModels 4 and the Go cppworker labels;
- a fake balancer on the common `HttpServer`: retry after two transient POST
  failures, `POST /api/v1/backends` target, `Content-Type: application/json`,
  outbound `X-API-Token`, and the full payload (id/name/host, cppWorkerPort,
  llama_cpp, gpuMode, weight, capacity, labels, cppWorkerApiToken, buildInfo and
  worker identity), including the absence of `apiStyle`;
- token/identity fallbacks to `config.api_token` and `build_identity`, and
  omission of unconfigured optional fields (including `"unknown"`/blank);
- 409 treated as idempotent success with no retries, and DELETE on stop for both
  201 and 409 registrations (target and outbound token checked);
- disabled, missing and blank URL/id/host/port configurations that contact
  neither the balancer nor DELETE on stop;
- default-disabled heartbeat sending no GET, and the opt-in heartbeat sending
  `GET /api/v1/backends/{id}` with the outbound token;
- absence of the inbound token, outbound balancer token and cppWorkerApiToken
  from all three health aliases and `/api/version` bodies and headers while
  registration is active;
- clean `WorkerRuntime` lifecycle on `127.0.0.1:0` with an explicit advertised
  port: payload advertises the configured port (not the ephemeral listener),
  routes stay live, stop is bounded, exactly one DELETE is sent and the
  destructor does not delete a second time.

When `OL_CPPWORKER_ENABLE_LLAMA=ON`, `tests/llama_smoke.cpp` is additionally
built and registered as the `ol_cppworker_llama_smoke` CTest test. It validates
the direct llama.cpp link, backend initialization, default model/context
parameters, version/system info and visible backend devices without a model
path. Its compile-time GPU-offload expectation is false for CPU builds and true
for `OL_CPPWORKER_LLAMA_CUDA=ON` or `OL_CPPWORKER_LLAMA_VULKAN=ON` builds; the
runtime environment override is described above. The same option also builds
`tests/test_llama_engine.cpp` as `ol_cppworker_llama_engine`,
`tests/test_cppworker_engine_routes.cpp` as `ol_cppworker_llama_routes`, and
`tests/test_cppworker_async_generation.cpp` as
`ol_cppworker_llama_async`, using the generated GGUF fixtures. The route test
covers the Stage 1b catalog, auth, load/show/tags, non-stream generation,
missing/unavailable errors, stop and unload behavior described above, with its
direct-dispatch helper draining the async non-stream generate route and checking
the streaming validation/unavailable dispatch cases. The async test covers the
Stage 2a worker queue, response delivery, io responsiveness, queue bound,
concurrent accepted requests, busy load/unload and clean stop, plus the Stage
2b NDJSON streaming, pre-header queue reservation, streaming health/tags
responsiveness and streaming stop cases.
The CUDA and Vulkan options are mutually exclusive and MSVC-only in this
spike. The default CTest set is four tests (adapter, reasoning parser, CLI
help, registration).

## 2026-12-27 CUDA/Vulkan engine build/run verification

- Configured `build-llama-cuda-msvc` with MSVC 19.44, CUDA 13.3.33,
  `CMAKE_CUDA_ARCHITECTURES=86`, `OL_CPPWORKER_ENABLE_LLAMA=ON` and
  `OL_CPPWORKER_LLAMA_CUDA=ON`; built target `ol_cppworker` (272 edges, ~25 min
  at `-j 8`, including CPU and CUDA llama.cpp backends).
- Standalone smoke used the deterministic tiny GGUF and
  `--n-gpu-layers 1`: load succeeded, `/api/show` reported the loaded model,
  logs showed `CUDA0 (NVIDIA GeForce RTX 3070)` and `offloaded 1/2 layers to
  GPU`, `/api/generate` returned `aaaa` with `eval_count=4`, `/api/ps` returned
  `size_vram=52864`, and unload succeeded.
- Configured `build-llama-vulkan-msvc` with the installed Vulkan SDK 1.4.328.1
  and `OL_CPPWORKER_LLAMA_VULKAN=ON`; built target `ol_cppworker` (128 edges,
  including the pinned Shaderc/ggml-vulkan nested build).
- Standalone Vulkan smoke with the same tiny GGUF and `--n-gpu-layers 1`:
  load/show/generate/unload passed; logs showed `Vulkan0 (NVIDIA GeForce RTX
  3070)`, `codegen: on (shaderc)`, `offloaded 1/2 layers to GPU`, and
  `/api/generate` returned `aaaa` with `eval_count=4`; `/api/ps` reported
  `size_vram=52864`.
- These runs verify native CUDA and Vulkan engine loading/generation on the
  RTX 3070. They are not full CUDA/Vulkan test-suite runs; the earlier Stage 0
  CUDA/Vulkan link/API-only status is superseded for both backends.
- Both GPU build directories were later reconfig/rebuild targets `ol_cppworker`
  with `LLAMA_BUILD_COMMON=ON` and the stop-marker changes. Qwen3.8 CUDA smoke
  reproduced prompt-side thinking (think=false visible answer, prompt=32;
  think=true reasoning, prompt=30); Qwen3-4B Vulkan smoke returned clean
  `Hi! ` with `done_reason=length` and `eval_count=4` instead of leaking a
  partial `<|im...` stop marker.

## Native vs Go/Docker contract parity smoke

`tests/parity_smoke.py` compares the native worker with a running Docker/Go
worker on portable response structure (not model text): `/health`, `/api/tags`,
`/api/ps`, `POST /api/show`, `/api/generate`, `/api/chat` (including NDJSON streaming), `/v1/chat/completions`
(including SSE finish/usage chunk ordering and `include_usage=false`),
`/v1/completions` and `/api/tokenize`. With `--with-tools` it also compares
non-stream and streaming Ollama/OpenAI `get_weather` tool calls, and probes
`think=true` tool responses for reasoning/thinking field-presence symmetry
inside and across native/Go, including streaming reasoning frames. Both workers must already have their selected
models loaded. `--native-only` skips the Go side and uses the same surface
checks as a standalone native smoke (useful for the 13.34 native run).

```powershell
python native/adapters/cppworker/tests/parity_smoke.py `
  --native-url http://127.0.0.1:18231 `
  --go-url http://127.0.0.1:18230 `
  --native-model qwen3 `
  --go-model Qwen3-4B-Instruct-2507-Q4_K_M `
  --api-token parity-token `
  --with-tools
```

The probe was run against a temporary `ollama-legion/cppworker:gpu-r1252`
container and the native CPU engine with the same Qwen3-4B GGUF; all checks
passed, including streaming tools+reasoning field presence. The Go r1252 image answers `POST /api/show` (not GET) and omits
`done_reason`/`eval_count` on `/api/generate`, so the script uses POST show and
treats those two generate fields as optional. The streaming `/api/chat` checks
confirmed the initial empty frame and final content equals the concatenation of
deltas on both sides. OpenAI SSE checks confirmed finish→usage chunk ordering
and absence of a usage chunk with `include_usage=false` on both sides. This is a
contract smoke, not a claim of full Go parity and not part of CTest. The
`--with-tools` run against the same image compared non-stream and streaming
tool-call `done_reason`/`finish_reason`, function name, arguments object/string
form, IDs, empty visible content, initial `/api/chat` frame, final tool_calls
frame, SSE tool-call chunk and usage chunk; all checks passed.

## Limitations and next increments

Known differences from the Go worker in this increment:

- only the seventy-nine method/path routes above exist; the Go middleware stack
  (access logging, error-response wrapping) remains incomplete; CORS, request
  IDs and handler-exception recovery are implemented in the common runtime,
  `/load` and the other Go handlers
  are absent;
- no `HEAD`/`OPTIONS` support; no admin `authMiddleware` routes beyond the
  load/unload handlers; `/api/models`/`/api/ps` are minimal loaded-model views
  and `/api/info` is a subset; `/api/models/load-with-params` and
  `/api/models/reload` support only the listed subset (including runtime
  flashAttn/useMmap/kvCacheType); `/api/chat` supports non-stream and buffered
  streaming tool calls for models with an embedded chat template (Qwen-style
  JSON/XML fallback), accepts OpenAI `response_format` JSON grammar and
  `logit_bias`, rejects template
  overrides with `501`, and returns `400` when tools are supplied without a
  template;
- the `"build"`-on-empty deviation described in the version contract;
- the common router's compact `404`/`405` bodies and method-aware 405s differ
  from Go `ServeMux` handler dispatch; `/api/show` accepts both `GET` query and
  Go-compatible `POST` JSON here;
- no model registry, multi-slot scheduler, queue classes/priorities, parallel
  engine generation, load force or automatic replacement; the
  service holds at most one loaded model, lazily auto-loads a requested
  configured model when idle, and returns `409` when a different model is
  loaded. A single worker serializes accepted
  generation requests; load/unload return `409` busy while generation is queued
  or running, and `stop()` waits for the active generation before unloading;
- the engine service is started/stopped by the adapter; `start()` does not
  load a model, generation routes lazily auto-load a configured model, and
  `stop()` unloads the loaded model.
  `/health` and the read-only list/show surfaces use a small state snapshot, so
  they do not need to acquire the engine operation mutex;
- generation defaults to deterministic greedy. `/api/generate` accepts `model`,
  `prompt`, `stream=false` (normal async JSON) or `stream=true` (NDJSON
  streaming), `max_tokens`/`maxTokens`/`options.num_predict`, and sampling
  `options.temperature`/`top_k`/`top_p`/`seed`; other Ollama sampling options
  and context input/output continuation are not implemented. `/api/chat`
  accepts the same `options` sampling controls; OpenAI chat/completions accept
  top-level `temperature`, `top_p`, `seed` (plus native `top_k` extension) and
  `max_tokens`/`max_completion_tokens`. `/api/chat` splits reasoning output into
  `thinking`/`reasoning` (or `reasoning_content` on OpenAI), parses
  output-level `think`/reasoning controls, preserves tool definitions and
  tool-call history, and parses non-stream and buffered streaming model tool
  calls; full R1124/R1126 structured parsing, prompt-template `enable_thinking`
  for fallback templates, grammar/format, logit bias, template overrides and
  owner-specific reasoning policy are not implemented; generation uses the
  embedded/fallback template, greedy by default or the optional sampler chain.
  Chat-template prompts are tokenized
  with `parse_special=true`, matching `bridge_infer`. Embedding routes use the
  loaded model context in embedding mode, return the first `n_embd` vector per
  input, and serialize through the same generation worker/operation lock; they
  do not stream and do not implement truncation or batch-specific limits.
  Generated text passes an
  R1124/R1126 data-driven special-token filter: tokenizer
  control/user-defined/unknown/unused/EOG token texts not referenced by the
  active template are dropped, template-referenced tokens remain, and
  `<SPECIAL_n>` placeholders are filtered unless declared by the template;
  streaming holdback/flush mirrors the Go worker and stop strings are
  preserved. Streaming is `/api/generate` and `/api/chat`
  NDJSON plus basic `/v1/chat/completions` and `/v1/completions` SSE chunks;
  OpenAI `/v1/completions` supports `echo` and `logprobs` (non-stream and per-token SSE). Queue/load timeouts and stream/non-stream
  disconnect cancellation are implemented; `/api/cancel` cooperatively stops
  active and queued generations by all/model/user/id with `done_reason="cancelled"`
  for non-stream and final NDJSON frames; generated request ids are not
  implemented; a queued stream canceled
  by stop ends with an explicit
  NDJSON error frame;
- the `/api/tags` and `/api/show` shapes are minimal and truthful: they list
  configured names, default/loaded state and file size when readable, and show
  engine metadata only for a loaded model. Full paths are not exposed. A
  configured entry whose file is missing still lists as configured; only load
  fails;
- the `/health` top-level `version` is the real llama.cpp version only when the
  engine service is available; otherwise it is the state/bridge fallback. The
  `engine` object carries the availability/loaded state. `/api/version` stays
  build identity;
- the Stage 0 smoke is link/API/device visibility only. The Stage 1 `LlamaEngine`
  is single-owner and not thread-safe; the adapter service serializes all engine
  access. The engine's greedy path uses one sequence and clears the KV cache at
  the start of each `generate()`;
- the Stage 1/1b/2a tests generate toy one-layer/35-token models at build time
  with Python 3, numpy and `gguf-py`; the models have all-zero weights and fixed
  greedy token 0, so they prove load/context/tokenize/generate/HTTP plumbing,
  not model quality or real-model inference. The fixture/model paths are
  test-only and live in the build tree;
- engine inference evidence is MSVC and MinGW on CPU and MSVC CUDA/Vulkan
  (2026-12-27 full builds + tiny-model generation). The Stage 0 CUDA/Vulkan
  smoke targets remain opt-in link/API checks and were superseded by those
  engine runs;
- the opt-in llama builds keep `GGML_NATIVE=ON`, so the measured artifacts use
  host CPU flags (MSVC `/arch:AVX2`; MinGW `-march=native`). Pass
  `-DGGML_NATIVE=OFF` for a portable CPU build; that variant was not measured
  here. CUDA architecture is selected with `CMAKE_CUDA_ARCHITECTURES` (86 for
  the RTX 3070 run) and is not hardcoded; RPC is built as a native client
  backend, while CUDA and Vulkan remain opt-in and mutually exclusive);
- the CUDA build links CUDA runtime/cuBLAS/cuBLASLt DLLs from the local toolkit
  (CUDA 13.3 on Windows has no static cuBLAS), and the smoke was run with the
  toolkit `bin` on `PATH`. Packaging those DLLs is out of scope. The 2026-12-27
  CUDA engine build and standalone tiny-model run prove CUDA model
  loading/generation, but not a full CUDA test-suite run;
- the Vulkan build uses llama.cpp's pinned FetchContent sources for Shaderc,
  glslang, SPIRV-Tools and SPIRV-Headers; they are downloaded into the build
  tree and are not vendored into this repository, so a clean Vulkan build needs
  network access once (or a prepared FetchContent cache). The Vulkan smoke
  needs the system `vulkan-1.dll` (System32) plus the NVIDIA Vulkan ICD/driver
  and normal MSVC runtime/OpenMP DLLs; the Vulkan SDK `bin` directory is not
  required at runtime. The environment emitted validation-layer diagnostics
  during device creation; they did not fail the smoke. The 2026-12-27 Vulkan
  engine build and standalone tiny-model run prove Vulkan model
  loading/generation, but not a full Vulkan test-suite run; runtime DLL
  packaging remains out of scope;
- the CUDA spike took about 29 min 45 s and 494.3 MB at `-j 4`; the Vulkan spike
  took about 6 min 13 s and 948.7 MB. Their build directories, like the CPU
  spike directories, were removed after measurement;
- MinGW requires the target-scoped `_WIN32_WINNT=0x0601` workaround described
  above for this header set; MSVC is the primary Windows toolchain, and
  MinGW+CUDA and MinGW+Vulkan are rejected at configure time;
- registration follows Go's payload/policy, but its optional heartbeat is the
  common balancer GET (default disabled) rather than Go's local `/health`
  probe, and registration config is supplied by the composition root rather
  than parsed from CPPWORKER_* env vars; no registration status is exposed over
  HTTP and no logging is emitted for review.

Next increments, in the order expected by the adapter architecture:

1. **Multi-slot scheduler/model registry**: replace the single worker/model
   service with a model registry, slot classes/priorities, parallel/batched
   generation, explicit or lazy load policy, request cancel/timeout, load
   progress/force, unload safety, and the Go-compatible `/api/models`/`/api/ps`
   surfaces plus richer `/api/tags`/`/api/show` metadata.
2. **Inference and streaming**: sampling controls, stop strings, context
   continuation, streaming/NDJSON/SSE, cancel/usage, chat/tools/reasoning,
   embeddings and OpenAI/Ollama API surfaces.
3. **Admin auth and observability**: remaining `authMiddleware` routes
   (reload, config, debug, thermal, downloads, tokenize), metrics, logging,
   registration status and identity/build stamp loading.
4. **Standalone composition root**: worker executable, env/flag parsing for
   adapter/registration/engine/identity settings and graceful shutdown.
   RPC/MTP and backend-specific multi-GPU behavior remain later stages.

This module adds no standalone binary and does not modify Go code, the
balancer, Docker files, docs/plans, `native/worker-runtime/`, or any other
adapter.


- `/api/models` now includes the top-level `rpc_server` status object, and `/api/v1/cppworker/flags` exposes RPC child configuration in `effective`.
