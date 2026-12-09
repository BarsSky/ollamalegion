# Context window: "wait and answer" instead of 503 (R771)

**Audience.** An operator and cluster user who saw `503` with the text "retry in
30/50/60 seconds" on a request to an already loaded model - simply because the
model was loaded with a smaller window than the request needs.

## In short

Previously, on "needs a bigger window" the balancer unloaded the model, started a
reload with a larger window and **immediately** answered the client
`503 + Retry-After`. The client repeated the request after the indicated time. If
the reload took a second, the client still waited 30 seconds.

Since R771 the balancer **holds the incoming request** until the reload finishes
and returns the answer to that same request. The `503` refusal remains only for
cases where waiting is useless or longer than the budget:

| Situation | What the client sees |
|---|---|
| The window grew during the wait | a normal model answer (as if there was no reload) |
| The window ALREADY covered the requirement (a reload would not change it) | a normal model answer: since R864 a skipped reload is success, not `503` |
| The wait budget is exhausted | `503` with numbers and `Retry-After` (previous behaviour) |
| The client closed the connection itself | nothing: waiting stops, no work into the void |
| The window grew but the prompt still does not fit | `413` with numbers (`required`/`loaded`/`requested`) - a terminal refusal, no new reload cycle |

## Where it is visible in the logs

```
nctx_reload: holding the request until the window reload finishes (R771)  required_per_seq=8037 wait_budget_sec=120
nctx_reload: reload finished while the client waited - serving the same request (R771)  waited_ms=1105 known_n_ctx=8192
```

If the wait did not help:

```
nctx_reload: wait budget exhausted - answering as before (R771)  waited_ms=120003
nctx_reload: reload finished, but the reload never reached the required window - answering as before (R771)
nctx_reload: request still does not fit after the reload - refusing instead of reloading again (R771)
```

## R864: "a reload would not change anything" is success, not 503

The live A10 archive (2026-12-07) showed a refusal that should not exist: the
worker reported `loaded_n_ctx=131072` with `required=131072`, the reload was
correctly skipped ("the window would not change"), but `nctx_reload_do.go`
returned an ERROR. The coordinator did not learn the actual window
(`known_n_ctx=0`), the R771 wait could not prove coverage - and the client got
`503 + Retry-After` for a turn that was already serviceable. The client repeated
the turn, which looked from the outside like "the model answers the same thing".

Now a skipped reload records the actual window in the coordinator
(`SetLastKnownNCtx`; the per-slot window is recomputed from the total via
`perSeqFromTotal`), and the waiting request is replayed:

```
nctx_reload: окно уже покрывает цель - перезагрузка не нужна, запрос будет обслужен (R864)
  backend=... model=... plan_target_n_ctx=... effective_target_n_ctx=... loaded_n_ctx=...
```

Reading rule: `503` with `Retry-After` for a request whose requirement is already
covered by the loaded window is a defect, not the norm. Regression test:
`TestR864_WindowCoversTargetIsServedNot503`. The full analysis of "the model
repeats the answer" causes - [history-and-repetition.ru.md](history-and-repetition.ru.md).

## Configuration

| Variable | Default | What it does |
|---|---|---|
| `LB_NCTX_RELOAD_WAIT_SEC` | `120` | how long to hold the request. `0` - previous behaviour (immediate `503`, the client retries); garbage and negative values = default |

It is passed into the balancer container via `deployments/docker-compose.stack.yml`
(`LB_NCTX_RELOAD_WAIT_SEC=${LB_NCTX_RELOAD_WAIT_SEC:-120}`). Like any `LB_*`, it
must be set in `.env.bundled-with-agent` (the file compose passes into the
container), not only in `.env` - the latter only serves `${VAR:-...}`
interpolation.

## Why the wait is silent, without "keepalive" frames

The temptation is to write client comments every 5 seconds so it sees activity.
That must not be done: before the reload the answer is **not started**, and the
first frame would send `WriteHeader(200)`. After that the real answer (status and
body) can no longer be rewritten - the client would get a comment and emptiness.
Therefore the wait is silent, and the client's own context protects against "the
client left": if the connection closed, the wait aborts.

That is why the streaming dialogues `LB_PREFLIGHT_STREAM_DIALOG` (R253) are a
**different** mechanism: there the operator/client sees "reload in progress" via
legitimate SSE frames, because the stream has already started and its content is
the dialogue itself. R771 works on paths where the stream has NOT started yet: the
answer will be a normal model answer, and service frames cannot be mixed into it.

## What was broken before R771 (live chronology)

Stand 2026-11-26, `ASTRA-I9`, `Qwen3.8-9B-Distill-uncensored-heretic.Q4_K_M`,
window 2048 (the model had no profile, so the backend default was taken):

| Time | What happened |
|---|---|
| 07:49:51 | first request -> `413` from the worker -> the balancer started reload 2048->4096 and **immediately** returned `503 + Retry-After: 30`; the reload took **1.1 s** |
| 07:51:26 | second request: the prompt grew to 3854 tokens -> `413` -> `503` again; reload 4096->8192 took **1.1 s** |
| 07:51:27 | third request -> `503` "the loaded window is 4096, retry in 60 seconds", although the worker was already at 8192: the balancer cached the **target** (4096), not the **fact** (8192) |
| 07:54:42 | fourth request passed: `200` |

Total: the client made four attempts in 3 minutes where the work was two reloads
of a second each. R771 closes all three causes: waiting instead of refusal,
exactly one retry instead of a cycle, and recording the **actual** window from the
worker's response.

## Related documents

- [context-numbers.ru.md](../architecture/context-numbers.ru.md) - where the
  window numbers come from.
- [window-align-r494.ru.md](../architecture/window-align-r494.ru.md) - aligning the
  windows of copies of one model.
- [feature-switches.ru.md](../architecture/feature-switches.ru.md) - the switch
  registry (including `LB_NCTX_RELOAD_WAIT_SEC`).
- [gpu-temperature-r757.ru.md](gpu-temperature-r757.ru.md) - why 89-90 °C and
  `sw_power_cap` on the same stand made generation slow (2.5 tok/s), so the
  agent's prompt had time to grow between attempts.