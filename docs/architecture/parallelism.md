# Concurrency: model slots, balancer limit and effective admission

> **Version:** 1.0 (2026-12-17)
> **Applies to:** cppworker, balancer, WebUI (`GGUF Models`, Settings → Backend Limits)
> **Related:** [`layout-plan.md`](layout-plan.md),
> [`../api/env-vars.md`](../api/env-vars.md),
> [`../features/cppworker-model-params.md`](../features/cppworker-model-params.md)

## 1. Two boundaries, one effective admission

Parallelism has **two distinct layers**, and they must not be confused:

| Layer | What it is | Where it is set | When it applies |
|---|---|---|---|
| **Model slots** (`parallel`) | the worker's physical limit: how many sessions the loaded model really holds (`max_slots`) | model profile (`parallel`), otherwise cppworker `defaultNParallel` | after loading/reloading the model |
| **Balancer limit** (`maxConcurrentRequests`) | optional admission throttle: how many requests the balancer lets through to a backend | Settings → Backend Limits / `PUT /api/v1/backends/{id}/limits` | **immediately**, without reloading the model |

Effective admission:

```
admission = min(loaded model slots, balancer limit)
```

A balancer limit of `0` means automatic: follow the model slots. The limit cannot raise admission above the slots; otherwise the balancer would send more requests than the worker can physically serve.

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

* `runtimeModelSlots` — slots of the loaded model;
* `runtimeMaxConcurrentRequests` — operator balancer limit (0 = auto);
* `effectiveMaxConcurrentRequests` — effective admission;
* `maxConcurrentRequests` — the same effective value (legacy name);
* `maxConcurrentRequestsSource` — `model_slots` | `model_slots_unknown` | `operator` | `node` | `static`.

`GET /api/v1/gguf/backends` also includes these fields on the backend card, so the GGUF page can show `admission` without a second request.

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
