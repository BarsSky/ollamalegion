# Concurrency: model slots, balancer limit and effective admission

> **Version:** 1.0 (2026-12-17)
> **Applies to:** cppworker, balancer, WebUI (`GGUF Models`, Settings → Capacity)
> **Related:** [`layout-plan.md`](layout-plan.md),
> [`../api/env-vars.md`](../api/env-vars.md),
> [`../features/cppworker-model-params.md`](../features/cppworker-model-params.md)

> **R1100 (2026-12-22) — current rule for llama.cpp.** Capacity is the sum of
> `max_slots` of loaded models; `parallel` comes from the model profile (or a
> manual load), and client auto-load now honours it. Operator
> `maxConcurrentRequests`/`maxModels` are no longer ceilings for known llama.cpp
> slots and are hidden in WebUI; `maxConcurrentRequests` remains a fallback for
> unknown slots only, and `maxModels` does not participate in loading.
> The backend-wide ceiling sections below describe legacy/non-llama cases and
> diagnostic fields.

## R1101: mixed context-window slots

A model profile may define `slotPlan` (`total_ctx`, `classes[]` with
`name/count/ctx/priority/allow_spill`, `reserve`, `policy`). This is operator
configuration, not inference from a client name or text: classes are defined in
WebUI/API, while `X-OllamaLegion-Slot-Class` may only select an existing class.
Without the header the worker uses best-fit by `need = max(explicit num_ctx,
prompt + budget + 1)`. A small request waits for the minimal sufficient class
and does not occupy a larger slot unless that class has `allow_spill=true`.

With a plan the worker sets `kv_unified=true`, loads `n_ctx=total_ctx` and
`n_seq_max=number of slots`, and allocates `seq_id`/logical `cap` through
`internal/slotplan` (including `BatchedScheduler`). `c/llama.cpp` is unchanged:
per-request `n_ctx_slot_cap` (Go `GenerationParams.SlotCap`) now really limits
the `prompt+n_predict` check in the C bridge; `n_ctx_override` keeps its former
reload-threshold semantics. The API exposes `slot_plan`, `slot_classes` (active/waiting) and
the effective `kv_unified`; `context_per_seq` is the max class and
`context_size` is the total pool. With `slotPlan=nil` the previous API and
behaviour remain. Reload is required.

## 1. Admission boundaries: model and backend-wide ceiling

Parallelism has **three distinct layers**, and they must not be confused:

| Layer | What it is | Where it is set | When it applies |
|---|---|---|---|
| **Model slots** (`parallel`) | the worker's physical limit: how many sessions the loaded model really holds (`max_slots`) | model profile (`parallel`), otherwise cppworker `defaultNParallel` | after loading/reloading the model |
| **Backend-wide ceiling** | optional operator throttle; does not replace model capacity | Settings → Capacity / `PUT /api/v1/backends/{id}/limits` | **immediately**, without reloading the model |
| **Loaded-model facts** | `RuntimeModelSlotsByModel` from cppworker; `RuntimeModelSlots` = sum of model slots for UI/compatibility | polling `/api/models` | after loading/reloading/unloading a model |

Admission for model `M` on backend `B`:

```
active(B, M) < slots(B, M)
and (if a ceiling is set) active(B) < min(sum slots(B, *), RuntimeMaxConcurrentRequests)
```

A request for model B does not wait because model A is busy: each model has its
own active counter and lease. `RuntimeMaxConcurrentRequests` is a separate
backend-wide upper throttle (D-PM-1); `0` means auto, i.e. only the sum of model
slots. If the operator sets a limit below that sum, it caps the total flow but
does not replace an individual model's capacity.

## 2. Why GGUF Models showed a different number

`parallel` on the GGUF Models page is the **loaded model's slots**, a fact reported by the worker (`max_slots`). “Max Concurrent” in settings changed the **balancer admission limit** and could not change `parallel` of an already loaded model. These were two different numbers with similar names.

The loaded-model card now shows both separately:

* `parallel=2 (max 2)` — worker slots;
* `admission=1/2` — how many requests the balancer admits out of how many slots.

If the model profile changed but the model was not reloaded, the `parallel` chip is marked and shows both values:

```
parallel=1 (профиль 2 → нужен reload)
```

This means saving the profile has not yet been applied to the running instance. Click “Apply (reload)” or reload the model.

## 3. What to change where

| Goal | Where to change | Model reload required |
|---|---|---|
| Increase real model parallelism | model profile → “Parallel sequences” (`parallel`) → “Apply (reload)” | **yes** |
| Cap balancer admission below the slots | Settings → Capacity → “Balancer limit” | **no**, applies immediately |
| Return to automatic admission by slots | set the limit to `0` in Settings → Capacity | **no** |
| Change the default for models without a profile | Backend options → `defaultNParallel` (or cppworker defaults) | yes, for a new load/reload |
| Globally disable model-slot accounting | `LB_CAPACITY_FROM_MODEL_SLOTS=false` | balancer restart; **not required** in normal use |

`LB_CAPACITY_FROM_MODEL_SLOTS` is enabled by default. There is no need to set it through env for normal operation; it remains an advanced emergency switch for stands with non-standard semantics.

`defaultNParallel` is the fallback for models without a profile: the model profile (`parallel`) wins. R901 automatically enables the batched path when `parallel > 1` on load/reload. Changing `defaultNParallel` does not change an already loaded model.

## 4. API view

`GET /api/v1/backends` and `GET /api/v1/backends/{id}` expose:

* `runtimeModelSlots` — sum of loaded-model slots (compatibility field);
* `runtimeModelSlotsByModel` — slots of each loaded model;
* `runtimeMaxConcurrentRequests` — operator backend-wide limit (0 = auto);
* `effectiveMaxConcurrentRequests` — effective admission;
* `maxConcurrentRequests` — the same effective value (legacy name);
* `maxConcurrentRequestsSource` — `model_slots` | `model_slots_unknown` | `operator` | `node` | `static`;
* `runtimeCapacityOperatorSet` — whether the value was explicitly set by the operator (including `0 = auto`);
* `nodeClaimedCapacity` — diagnostic node claim; it does not override known model slots.
* A node-owned runtime is reported as `runtimeMaxConcurrentRequests=0` (auto) in the editable API/UI surface: the limit field must not show `n_parallel=1` as an operator decision; the raw claim stays in `nodeClaimedCapacity`.

`LastKnownNCtx` and reload-cycle counters are also stored per
`(backend, model)` (R1072), so one loaded model's window cannot leak into
preflight/reload decisions for a sibling. `growthBlockersR288`,
`waitStreamsIdleR271` and `guardModelOpR292` inspect active streams of the target
model; an operation that can really evict a sibling still uses the backend-wide
check. `GET /api/v1/gguf/backends` also
includes these fields on the backend card, so the GGUF page can show `admission`
without a second request. Per-model admission
is verified with two loaded models at `parallel=1`: each request passes while
that model's own slot is free and the backend-wide ceiling is not exhausted.

Example:

```powershell
curl -s -H "X-API-Token: $TOKEN" http://127.0.0.1:18081/api/v1/backends |
  jq '.backends[] | {id, runtimeModelSlots, runtimeMaxConcurrentRequests, effectiveMaxConcurrentRequests, maxConcurrentRequestsSource}'
```

## 5. WebUI changes

* The “Capacity” button on the Backends page opens the same settings section; this is the single canonical admission control.
* Settings → Capacity:
  * “Model slots” — fact from the worker;
  * “Balancer limit” — editable operator intent (`0 = auto`);
  * “Admitted” — effective value and its source;
  * inline explanation: slots need reload, the limit applies immediately.
* GGUF Models → Loaded:
  * `parallel` chip — model slots only;
  * `admission` chip — `effective/slots`, warns when not fully used;
  * warning when the profile's saved `parallel` differs from the loaded model.
* The Monitor “parallelism is not fully used” banner no longer sends the operator looking for an env flag: it points to the balancer limit and the model profile.

## 6. Quick checklist

1. Set `parallel` in the model profile.
2. Click “Apply (reload)”; confirm the `parallel` chip no longer says “нужен reload”.
3. In Capacity set `0` (auto) or the desired limit; no reload is needed.
4. Check `admission=.../...` in the model card or the `/api/v1/backends` fields.
5. If `admission` is below slots, check whether the balancer limit is set below the slots.

## 7. `n_ctx` and `n_batch` are different limits

R909 fixes a live Cline failure: a 25 057-token prompt with `batchSize=1024`
and `parallel=2` crashed cppworker. The model was loaded with
`contextPerSeq=131072` (262 144 total), so **the context window was large enough**.
The failure was the size of a single `llama_decode` call:

| Parameter | Meaning | Example |
|---|---|---|
| `n_ctx` / `contextPerSeq` | how many tokens the model can keep in KV cache | 131072 per slot |
| `n_batch` | how many tokens one `llama_decode` processes per call | 1024 |
| `n_ubatch` | internal compute micro-batch | depends on the load |

`llama.cpp` requires `n_tokens <= n_batch` for each decode. The batched scheduler
used to send the entire remaining prompt in one call and hit
`GGML_ASSERT(n_tokens_all <= n_batch)`. It now chunks prefill by `n_batch`, caps
the total budget across all active sessions, and the C bridge returns an error
instead of aborting the process. On load, `n_batch` is raised to at least the
slot count (`n_seq_max`), so even a generation step can include one token per
active session.

Operator rule: **a long prompt is fine as long as it fits the slot window**. It
must not be limited by `batchSize`; if prompt plus output reserve exceeds the
window, increase the profile or compact history, not `n_batch`.

### What llama.cpp already provides (and what it does not)

R909 checked the pinned `c/llama.cpp` sources:

* `llama_context::decode()` contains `GGML_ASSERT(n_tokens_all <= cparams.n_batch)`
  (`src/llama-context.cpp`). `llama_process(..., DECODE, ...)` goes through the
  same `decode`, so **llama.cpp does not split an oversized input batch by
  `n_batch` itself**.
* The internal `llama_batch_allocr` splits an accepted batch into **ubatches** by
  `n_ubatch`; that does not replace the `n_batch` check.
* The C++ common library has `common_batch` and `common_batch::get_sub_batch`
  (`common/common.h`, `common/common.cpp`). Its comment says entries can exceed
  `n_batch`, use `get_sub_batch()` to decode them in chunks. Examples
  `examples/parallel`, `tools/batched-bench`, `tools/perplexity` do exactly that:
  they manually loop over `min(n_batch, remaining)`.
* The official C API `llama_batch_ext` is context-bound and capped by `n_batch`:
  `add_token` returns an error on overflow. It still accepts only one chunk; it
  has no cross-session scheduling.

So the mechanical C++ helper `get_sub_batch` is not a replacement for our
`BatchedScheduler`: llama.cpp knows nothing about independent sessions,
generation-first policy, positions, or sampling after every chunk. The scheduler
stays; the C bridge no longer uses the hand-built deprecated `llama_batch`
builder — `bridge_batched_decode` now uses the official `llama_batch_ext` +
`llama_process`. The old `build_batched_batch` is kept only for C tests/external
callers.


## 8. R1093: persisted limit, auto, and long prefill

* **Persistence.** The operator limit lives in
  `runtime-overrides/capacity-limits.json` (writable volume) and is reapplied
  after startup/re-registration/heartbeat. Resetting to 1 after an image update
  was loss of the operator decision, not a physical model limit.
* **Auto.** `0 = auto` is an explicit operator decision; a node heartbeat with
  `n_parallel=1` must not turn it into 1. The node claim remains a fallback only
  when model slots are unknown. In the archive, two one-slot models had
  `RuntimeMaxConcurrentRequests=1` as a node-owned value, but the legacy
  resolver labelled it `operator` and collapsed two slots to one.
* **Source.** When model slots are known, node-owned runtime is not a total
  cap; the API source must be `model_slots`, not `operator`.
* **Single resolver.** Compose defaults `LB_CAPACITY_SINGLE_SOURCE=on`;
  shadow/off remain emergency diagnostic choices only. The legacy branch for
  `slots > 0` also ignores node-owned runtime as an operator cap.
* **Long prefill and health.** An empty
  `LB_FIRST_BYTE_TIMEOUT_DEFAULT_SEC` in compose uses the R498 size estimate
  (22 GB → 1800 s), not a hard 180 s. An explicit value is an intentional hard
  bound. `LB_FIRST_BYTE_WARN_SEC` (default 120) only logs a warning and cancels
  nothing. A first-byte/request timeout returns 504, does not mark the backend
  unhealthy, does not fail over and does not duplicate generation; `/health`
  owns backend status.
* **Logs and diagnostics.** `AdoptCapacityFromNode` logs INFO only when the
  claim/ownership changes (not on every heartbeat) and outside
  `p.mu/state.mu`. `/api/v1/diag/bundle` collects backends in parallel with a
  short per-backend timeout and writes the ZIP in deterministic order.
