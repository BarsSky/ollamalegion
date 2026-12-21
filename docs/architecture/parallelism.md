# Concurrency: model slots, balancer limit and effective admission

> **Version:** 1.0 (2026-12-17)
> **Applies to:** cppworker, balancer, WebUI (`GGUF Models`, Settings → Backend Limits)
> **Related:** [`layout-plan.md`](layout-plan.md),
> [`../api/env-vars.md`](../api/env-vars.md),
> [`../features/cppworker-model-params.md`](../features/cppworker-model-params.md)

## 1. Admission boundaries: model and backend-wide ceiling

Parallelism has **three distinct layers**, and they must not be confused:

| Layer | What it is | Where it is set | When it applies |
|---|---|---|---|
| **Model slots** (`parallel`) | the worker's physical limit: how many sessions the loaded model really holds (`max_slots`) | model profile (`parallel`), otherwise cppworker `defaultNParallel` | after loading/reloading the model |
| **Backend-wide ceiling** | optional operator throttle; does not replace model capacity | Settings → Backend Limits / `PUT /api/v1/backends/{id}/limits` | **immediately**, without reloading the model |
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
| Cap balancer admission below the slots | Settings → Backend Limits → “Balancer limit” | **no**, applies immediately |
| Return to automatic admission by slots | set the limit to `0` in Settings → Backend Limits | **no** |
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
* `maxConcurrentRequestsSource` — `model_slots` | `model_slots_unknown` | `operator` | `node` | `static`.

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

* Settings → Backend Limits:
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
3. In Backend Limits set `0` (auto) or the desired limit; no reload is needed.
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
