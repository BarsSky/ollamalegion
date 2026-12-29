# cppworker — C++ adapter block diagram

**Status:** architecture diagram; the adapter skeleton is implemented
([native/adapters/cppworker](../../../native/adapters/cppworker/README.md)):
health aliases, `/api/version`, opt-in self-registration and an opt-in Stage 0
CPU spike of direct `c/llama.cpp` (smoke on MSVC/MinGW/Linux CPU, CUDA and
Vulkan MSVC), a Stage 1a `LlamaEngine` (load/context/tokenize/generation (greedy + optional sampling)
on a tiny GGUF), Stage 1b engine service/routes (`/api/tags`, minimal
`/api/show`, auth load/unload, `/api/generate` non-stream, health), a bounded
generation queue/worker thread, AsyncResponse and Stage 2b NDJSON streaming for
`/api/generate` on one worker. Basic `/api/chat`, `/v1/chat/completions` and
`/v1/completions` (non-stream/SSE), non-stream and buffered streaming tool
calls, active `/api/cancel`,
usage/reasoning/stop, model-dir inventory and activity snapshots exist;
load/queue timeout, pull profiles (disabled/ignoreDefaults/enableReasoning/operatorLoad defaults), alias create/copy, managed single/split delete with a restart marker, and manifest/chunked export with HEAD/Range/conditional GET are wired; slots/multi-context slotPlan slots, the scheduler worker pool and parallel MTP per slot context are wired, while C-bridge batched decode, per-seq MTP verify/rollback, full RPC/MoE and HF bundle/advanced flows are still missing; single-sequence MTP and HF search/files/download/pull/cleanup are available. The
MSVC CUDA/Vulkan engine builds and standalone tiny-GGUF smoke passed
(2026-12-27); full CTest 8/8 in both GPU builds and Qwen3-4B chat smoke passed.
A minimal
standalone
`ol_cppworker` composition root exists (CLI/env host/port/token, model catalog,
engine options; default CTest 4/4 MinGW). **2026-12-27:** latest
Go-worker review recorded; parity baseline is §6.1 and
[R1118 §0.1](../../plans/2026-12-24-cpp-worker-network.ru.md).
**Common layer:** [R1119](../../plans/2026-12-24-common-windows-worker-runtime.ru.md).
**Balancer:** unchanged.

## 1. Purpose

The `llama.cpp` text-inference worker accepts requests from the balancer/clients,
manages models, slots/queue, batched decode and RPC layout, and serves streaming
responses. In the C++ version it remains an adapter inside the common worker
runtime; network/HTTP/JSON/SSE/health/registration come from R1119.

## 2. Block diagram

```text
                    Balancer / clients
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

## 3. Responsibilities

- **Common runtime:** HTTP/1.1, SSE/NDJSON, TLS, auth, limits, lifecycle,
  health, metrics, registration/heartbeat, shared config/logging.
- **cppworker API adapters:** parse/validate Ollama/OpenAI/internal surfaces,
  error codes, usage, streaming format; preserve tool calls.
- **Request pipeline:** model choice, `need`, `slotPlan`, queue,
  BatchedScheduler, priority/cancel, drain.
- **Model manager:** list/load/unload models, profiles, memfit, weight
  downloads, RPC layout/devices.
- **Engine adapter:** direct C++/`llama.cpp`; CPU/CUDA/Vulkan; device/memory
  capability; no Go/cgo seam.
- **RPC:** `rpc-server` (child/remote), version gate, capabilities and
  incompatible layouts; protocol unchanged.
- **Observability:** requests/slots/models/VRAM/RPC; identity.

## 4. Flows

1. Request → common API → cppworker API adapter → validation and model choice.
2. Context/`need` calculation → `slotPlan`/scheduler → slot/queue.
3. Engine adapter → llama.cpp → tokens → SSE/NDJSON; usage and finish_reason.
4. Model load → memfit/VRAM/RPC plan → engine load → publish model.
5. Error/cancel/timeout → release slot/context; explicit client error.
6. RPC donor/master → version/capability gate; incompatible composition fails.

## 5. Go→C++

| Go component | Role in C++ |
|---|---|
| `cmd/cppworker` (handlers, model manager, registration) | API adapters and cppworker adapter |
| `internal/cppbackend` | model manager + scheduler + engine adapter |
| `internal/slotplan` | slotPlan/scheduler (adapter) |
| C bridge + `llama.cpp` | engine adapter (native, no C ABI seam) |
| RPC code/`rpc-server` | RPC control/child/remote; version gate |
| `internal/cppbackend` HF/models | model manager/download (shared download optional) |
| `internal/agent`/metrics | common observability + embedded agent if present |
| `pkg/version`/identity | common identity |

## 6. Tests and acceptance

- API/stream/usage/cancel conformance against the Go worker; tool calls/reasoning.
- `slotPlan`/queue/batch/cancel/long requests; regression R1101/R1114.
- Load/unload/errors/memory; CPU/CUDA/Vulkan; RPC master/donor/versions.
- R1115 MoE/MTP only with confirmed backend capability.
- Go worker remains fallback until acceptance; balancer contract unchanged.

## 6.1. Parity baseline after the Go-worker review (2026-12-27)

Latest Go-worker changes are captured in
[R1118 §0.1](../../plans/2026-12-24-cpp-worker-network.ru.md):

- **OperatorLoad/capability:** operator-only `moeCacheMib`, `moeCacheCpuShare`,
  explicit `grammar`, `format`, `logit_bias`, sampling penalties/min_p/typical_p,
  generate template/system/raw and
  operator_load model-card fields for Ollama; native:
  nCpuMoe/moeCache are applied, split-shard paths
  normalize to the first shard, inventory groups split parts and sums sizes,
  while MTP and advisor
  memory-fit remain absent; `/api/models` — `operator_load`, requested/planned/applied,
  `load_capabilities`, expert/nextn metadata, `mtp_stats`; `/api/models/files`
  lazy-header capability; `/api/v1/cppworker/operator-load/advice` advisory
  only.
- **MTP:** target/draft helper with per-seq verify/rollback; R1167–R1195;
  parallel MTP default-on for `nextn>0` with explicit opt-out; R1193
  reasoning-budget blocks the MTP tick; R1194 full Qwen4 RPC + parallel MTP +
  slotPlan + MoE cache + nCpuMoe; draft reserve and `mtp_stats`; fail-closed
  without an MTP layer.
- **RPC:** build/proto gate, `rpc_servers`/`rpc_excluded` in capacity/plan;
  no per-feature negotiation; truthful role/donor/`rpc_server` reporting.
- **Backend exclusion (R1196–R1217):** balancer-owned
  `observed`/`eligible`/`reserved`; the worker must not own disabled filtering;
  it reports identity/role/donor/RPC/capacity evidence.
- **Protocol/chat (R1124/R1126):** data-driven `<SPECIAL_n>`, `/rpc-server/log`
  summary, profile/reasoning defaults instead of model-specific env, one chat
  parser; R1123 worker usage/counts reaches the balancer call ledger.
- **Native status:** Stage 2b+; 79 routes. Load/reload/unload/cancel, pull profiles with owner/disabled/ignoreDefaults/operatorLoad/enableReasoning defaults, alias create/copy/delete, managed single/split delete with a `.deleted.json` marker, `/api/models/export/manifest`, chunked `/api/models/export` with HEAD/Range/If-Range/ETag/304, local `/api/models/import`, `/api/models/files`/refresh, `/api/models`/`/api/model`/`/api/tags`/`/api/show` cards with digest/details/alias parent_model, `/api/ps`, `/api/gpu` ggml device telemetry, activity/metrics, stream/non-stream debug/last-prompt and a diagnostics ZIP bundle, chat/OpenAI/SSE/tools/reasoning/usage/stop, sampling controls, embeddings, tokenize and operator-load advice exist. Multi-context slotPlan classes, the scheduler slot pool and parallel MTP per slot context are wired; C-bridge batched decode, per-seq MTP verify/rollback, the local RPC server child/full proto path, HF bundle/advanced flows (search/files/download/pull/cleanup are implemented via WinHTTP) and some Go parity remain; Docker was restored on 2026-12-28; the `r1134` `75;86;120` multiarch build completed and the native-vs-Go `gpu-r1134` parity smoke (with tools) passed; the current baseline is `gpu-r1256` and parity against it also PASSED; R1253 nested tool-arg coercion and R1254/R1255 unloading state/409 are now covered natively. R1234 native exposes `build_identity_digest`/`workerIdentityDigest`; R1218 adds `/api/v1/cppworker/flags` and stable operator error codes; R1219 `mtpMaxDraft`; the structured chat parser now covers no-tool and tool turns, with native fallback.
  Conformance is golden/contract against the Docker worker; Go remains fallback.

## 7. Open questions

- Which API adapters are moved from Go without behavior changes.
- Order of RPC/slots against baseline inference.
- Which agent/metrics belong to the common layer vs the adapter.

Detailed implementation plan: [R1118](../../plans/2026-12-24-cpp-worker-network.ru.md).
