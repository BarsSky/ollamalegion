# Context numbers: three kinds, who reports what, and what the client reads (2026-11-16)

An analysis of debt **12c** (`debts.ru.md`) based on the live archive of the second stand
`ollamalegion-diag-…-20261116-145334.zip` (captured `2026-11-16T14:53:34Z`).
Images in the archive: balancer `r261115-1635` / commit `e98c26c9` (`identity.json`),
workers `gpu-r261115-1637` / commit `e98c26c9`, llama.cpp `b1b770d90`
(2026-11-13). The model is the same on both nodes: `Qwen3.8-27B-UD-Q4_K_M`, `parallel=1`,
`max_slots=1`, `kvCacheType=q4_0`, GGUF ceiling `262144`.

The date in the entry is the day of the archive. The numbers in the text are taken from the archive and from the code; anything
not proven by the archive or the code is marked with the words "not verified" or "estimate."

**Bottom line.** The three quantities are not a defect: they answer different questions
("how much in total", "how much for one client", "how much the client asked for"), and on
this stand with `parallel=1` the total and per-slot values matched to the token
(`180224/180224`, `188416/188416`). The defect is in the **chain**: one archive contains
two different values for the same ceiling, the `/api/models` surface loses the per-slot
window field, the "upgrading" log describes an action that did not happen, and the
window-growth decision is computed from a prompt estimate inflated by exactly 1.9–2.0×.
Therefore 12c is **not closed** but narrowed to four specific items (§5).

---

## 1. Nine numbers all called "context"

| Quantity | What it is | Where it is computed / where it comes from |
|---|---|---|
| **total n_ctx** | total instance window; slots share it | `internal/cppbackend/backend_context.go:64` (`EffectiveContextSize`), at load — `internal/cppbackend/backend_context.go:33` (`ContextPerSlot`) for the reverse conversion |
| **context_per_seq** | window of ONE slot (`n_ctx_seq` in llama.cpp) | worker: `cmd/cppworker/handlers_model.go:1529` (`context_per_seq`), recalculation — `internal/cppbackend/backend_context.go:33` (`ContextPerSlot`) |
| **client num_ctx** | what the client asked for in the body (`options.num_ctx` / `num_ctx`) | `internal/balancer/num_ctx_resolver.go:50` (`ExtractNumCtxFromBody`) |
| **declared (profile)** | window declared by the operator in the model card | `profile.contextLength` / `profile.contextPerSeq` / `contextLengthMax`; see `summary.json` → `model_profiles.*.profile` |
| **growth ceiling** | the maximum window to which AUTO-growth is allowed | `internal/balancer/nctx_declared_r255.go:139` (`effectiveAutoReloadCeiling`) = `max(env, declared)` |
| **effectiveContextLength** | the same number in profile terms (for the WebUI) | `internal/balancer/nctx_ceiling_r267.go:87` (`ProfileEffectiveWindow`) |
| **GGUF max** | physical ceiling of the model from metadata | `cmd/cppworker/handlers_model.go:1505` (`gguf_context_length`), mirrored in the balancer — `internal/balancer/llamacpp_metrics_poller.go:518` |
| **feasible / max_vram_n_ctx** | how much window fits in VRAM under the current layout | `cmd/cppworker/nctx_feasibility.go:347` (`nctxModeFields`), `internal/cppbackend/backend.go:2154`; **for a model being loaded this number is computed by the bridge** — `c/bridge/kv_budget.c` (`kv_budget_per_token`, called from `bridge.c` before `llama_init_from_model`), formula and defect history — `c/bridge/kv_budget.h` |
| **needed (growth)** | "how many tokens the request needs" = prompt estimate + output budget, but no less than what the client requested | `internal/balancer/growth_needed_rule_r330.go:33` (`neededWindowTokensR330`) |

The llama.cpp rule everything rests on:
`n_ctx_seq = GGML_PAD(n_ctx / n_seq_max, 256)`, the step of 256 is `ContextPadStep`
(`internal/cppbackend/backend.go:879`), alignment is `PadContext`
(`internal/cppbackend/backend.go:892`). The arithmetic is verified by tests in
`internal/balancer/context_math_guard_r493_test.go`; in this archive it was **never
violated** (with `parallel=1` there is nothing to divide).

Why so many different numbers? These are not "one number in three forms" but four
independent answers: model physics (GGUF), operator policy (profile), auto-growth
policy (ceiling), and the need of a specific request (needed). The error begins where
one of them is passed off as another.

### 1.1 The window is per-slot, while the client request has one channel

Three facts without which the table above is read incorrectly:

- **The window is set PER SLOT.** `n_ctx_seq = GGML_PAD(n_ctx / n_seq_max, 256)`, that
  is, the total `contextLength = context_per_seq × slots`; the reverse conversion is
  `ContextPerSlot` (`internal/cppbackend/backend_context.go:33`), and the "window per
  client" is set explicitly through `EffectiveContextSize` (`:64`):
  `total = PAD256(perSeq) × slots`. With `slots=1` these numbers coincide; with
  `slots>1` they do not. Therefore client surfaces (`/v1/models.context_length`,
  `X-Model-Context-Length`, `/api/show.context_size`) report the window PER SLOT, while
  the total is reported only by `/api/show.context_size_total` and the `/api/v1/backends`
  aggregate.
- **The client request is one field in the request body:** `options.num_ctx` (Ollama) or
  `num_ctx` (OpenAI/generic); it is read by `ExtractNumCtxFromBody`
  (`internal/balancer/num_ctx_resolver.go:50`). This is the only place where the client
  says which window it needs; the model profile and the backend default are fallback
  steps of the resolver, not a request.
- **`X-Cpp-Ctx` is an outgoing upper bound, not a request.** The balancer sets this
  header itself when calling the worker (`internal/balancer/num_ctx_resolver.go:1099`,
  `internal/balancer/nctx_reload_handlers.go:316`) and does NOT read it on input: there
  is not a single `Header.Get("X-Cpp-Ctx")` in the balancer code. The worker applies the
  header as an UPPER bound (`cmd/cppworker/nctx_clamp.go`): it raises `NCtxOverride` only
  when there is no `num_ctx` in the body, and leaves a smaller value from the body
  untouched.

Practical consequence for the operator: the "declared window" is found only in the
request body (`options.num_ctx`); "which window the client will get" is in `context_per_seq`
or `X-Model-Context-Length`; and `X-Cpp-Ctx` in the worker dump is what the balancer
allowed, not what the client requested (R493-12c(3)).

---

## 2. What each surface reports

| Surface | Field | Which quantity it carries | Code |
|---|---|---|---|
| `/api/ps` | — | **nothing**: there is no window field in the response at all | `internal/balancer/llamacpp_handlers_readonly.go:710`, structure `OllamaProcess` — `internal/balancer/ollama_router_tags.go:32` |
| `/api/tags` | — | **nothing**: name, size, digest, details | `internal/balancer/llamacpp_handlers_readonly.go:163`; worker — `cmd/cppworker/handlers_model.go:2873` |
| `/api/show` | `model_info.context_size` | window **per slot** (R402) | worker `cmd/cppworker/handlers_model.go:3263` |
| `/api/show` | `model_info.context_size_total` | total n_ctx | `cmd/cppworker/handlers_model.go:3272` |
| `/api/show` | `model_info.parallel` | number of slots | `cmd/cppworker/handlers_model.go:3272` |
| `/api/show` | `model_info.<arch>.context_length` | GGUF ceiling | `cmd/cppworker/handlers_model.go:3278` |
| `/api/show` | `parameters` = `num_ctx N` | window **per slot** (like the Modelfile in Ollama) | `cmd/cppworker/handlers_model.go:3287` |
| `/v1/models` | `context_length` | window **per slot** of the loaded copy | `internal/balancer/llamacpp_handlers_readonly.go:917` |
| `/v1/models` | `max_context_length` | `max(maxContext, ggufMaxContext)` | `internal/balancer/llamacpp_handlers_readonly.go:920` |
| inference response | `X-Model-Context-Length` | window **per slot** (`min(ContextLength, ContextPerSeq)`) | `internal/balancer/capabilities_headers.go:57`, `:90` |
| inference response | `X-Model-Max-Context` | effective serving ceiling **per slot** (R469 + R505) | `internal/balancer/capabilities_headers.go:45`, `internal/balancer/effective_window_advertise_r469.go:35` |
| inference response | `X-Model-Max-Context-Total` | the same ceiling **in total** (window×slots), set when `slots>1` (R505) | `internal/balancer/capabilities_headers.go:48` |
| inference response | `X-Model-Gguf-Max-Context` | GGUF ceiling, only if it is higher than the effective one | `internal/balancer/capabilities_headers.go:48` |
| worker response | `X-Model-Context-Warning` | `ok/approaching/overflow/impossible`, `nCtx` = **effective request window** (client override, if present) | `cmd/cppworker/nctx_clamp.go:247`, `:260`, `:342`; forwarding — `internal/balancer/llamacpp_native_path.go:124` |
| worker `/api/models` | `context_size` | total n_ctx | `cmd/cppworker/handlers_model.go:1504` |
| worker `/api/models` | `context_per_seq` | window per slot | `cmd/cppworker/handlers_model.go:1529` |
| worker `/api/models` | `parallel`, `max_slots` | slots configured / slots actually serving | `cmd/cppworker/handlers_model.go:1521`, `:1557` |
| worker `/api/models` | `gguf_context_length`, `feasible_max_context`, `max_vram_n_ctx`, `n_ctx_degraded`, `n_ctx_headroom` | GGUF / physics / offload flag | `cmd/cppworker/handlers_model.go:1505`, `:1677`–`:1694`, `cmd/cppworker/nctx_feasibility.go:353` |
| worker `/api/info` | `models[].contextSize`, `contextPerSeq`, `parallel` | the same total and per-slot values | `cmd/cppworker/utils.go` (model snapshot), archive: `backends/<id>.info.json` |
| balancer `/api/models` (aggregate) | `contextSize` | **total only**; `context_per_seq`, `parallel`, `max_slots`, `gguf_context_length` do NOT appear in the response | `internal/balancer/llamacpp_handlers_readonly.go:609` (response structure), `:662` |
| `/api/v1/backends`, `diag/summary` | `llamaCpp.loadedModels[].contextLength`, `context_per_seq`, `parallel`, `maxSlots`, `maxContext`, `capabilities.maxContext`, `capabilities.loadedContextSize` | total + per-slot + GGUF + fact | poller `internal/balancer/llamacpp_metrics_poller.go:493`–`:539` |
| `/api/v1/backends` | `loadedModels[].parameters` | provenance of LOAD parameters (`request`/`profile`/`backend`) | `internal/balancer/load_provenance_r119.go:161`, `:211` |
| profile API | `profile.contextLength`, `effective.effectiveContextLength`, `effective.limitedBy`, `effective.limitReason` | operator-declared value and auto-growth ceiling | `internal/api/handlers_cppworker_profiles.go:64`, `:70` |
| worker dump | `last-prompt.json` → `n_ctx_override`, `n_ctx_loaded` | what the client requested and what total window the request ran with | `cmd/cppworker/debug_last_prompt.go:58` |

Two conclusions from the table that are not obvious:

1. **`/api/ps` and `/api/tags` do not answer the window question at all.** A client that
   "looked at the models" through the usual ollama endpoints did not learn a single
   context number. This is not a defect (that is how the protocol works), but it explains
   why the client takes the window from its own setting.
2. **The total window is reported by exactly three endpoints** (worker `/api/models`,
   `/api/show.context_size_total`, `last-prompt.n_ctx_loaded`) and by two more in
   aggregates (balancer `/api/models`, `/api/v1/backends`). The remaining surfaces say
   "per slot". Confusion between "total vs per-slot" is possible only where
   `parallel > 1`.

---

## 3. Live numbers from the stand (archive 2026-11-16T14:53:34Z)

| Quantity | `cppworker-gpu` (master) | `A10-126` |
|---|---|---|
| total n_ctx (`context_size`, `n_ctx_loaded`) | **180224** | **188416** (before 14:47:30 — 180224) |
| `context_per_seq` | 180224 | 188416 |
| `parallel` / `max_slots` | 1 / 1 | 1 / 1 |
| GGUF (`gguf_context_length`) | 262144 | 262144 |
| `feasible_max_context` | 230058 | 262144 |
| `max_vram_n_ctx` | 162247 | 0 (`vram_known=true`) |
| profile: `contextLength` / `contextPerSeq` / `contextLengthMax` | 131072 / 131072 / 131072 | the same |
| profile: `effective.effectiveContextLength` | **262144** (`limitedBy=env`) | the same |
| auto-growth ceiling (runtime) | 262144 | the same |
| `summary.json → nctx_reload.auto_reload_max_n_ctx` | **131072** | the same |
| client: `options.num_ctx` (request body) | 131072 | 131072 |
| worker: `n_ctx_override` (`last-prompt.json`) | 131072 | 131072 |
| worker: `prompt_tokens` (`last-prompt.json`) | 89794 | 103031 |
| `loadedModels[].parameters.contextPerSeq` | `{source: request, value: 131072}` | `{source: profile, value: 131072}` |

What the client got out of this (from the code and these metrics, at 14:53):

- `X-Model-Context-Length: 180224` (master) and `188416` (A10) — that is, the same
  model name returned a **different** window from different copies (class 12e, but for
  the copy window, not for the ceiling);
- `X-Model-Max-Context: 262144` (`min(GGUF 262144, maxContext 262144, ceiling
  262144)`), `X-Model-Gguf-Max-Context` was not set (GGUF is not higher than
  the effective one);
- `/v1/models`: `context_length` 180224 / 188416, `max_context_length` 262144;
- `/api/show`: `context_size` = `context_size_total` = 180224 / 188416,
  `parameters = "num_ctx 180224"` / `"num_ctx 188416"`,
  `qwen35.context_length = 262144`;
- balancer `/api/models`: `contextSize` 180224 / 188416 (there is no per-slot field — §5.3);
- `/api/ps`, `/api/tags`: no context numbers.

The pair that made up the "discrepancy" in record 12c: **the profile and the body
say 131072, while 180224 is loaded**. This is not a field error: the profile is a HINT
for the initial load (R43/R68, `internal/balancer/num_ctx_resolver.go:749`), and the window
grows on demand up to the 262144 ceiling. The worker confirms this verbatim:

```
14:47:30.086 handleLoadModel: applied model profile (R364) ctxSize=188416
           gpuLayers=-2 kvCacheType=q4_0 parallel=1 profile_ctx=131072
14:47:30.086 reloading model because parameters changed changed=["contextSize 180224→188416"]
```

`profile_ctx=131072` and `ctxSize=188416` on the same line is the normal picture of
"hint vs fact", not two opinions about one limit.

---

## 4. Who read what: facts from the logs

| Who | Requests | What they read about context |
|---|---|---|
| agent (`192.168.151.151`) | 58 × `POST /api/chat` | **nothing**: neither `GET /api/tags`, nor `/api/ps`, nor `/api/show`, nor `/v1/models` appear anywhere in the log buffer (2 h 51 min, 12:01:12→14:52:55) |
| WebUI (`172.19.0.1`) | 2 × `/api/tags`, 2 × `/api/ps` | these two endpoints carry no context numbers (§2) |

The agent's request body (from `backends/cppworker-gpu-bundled-agent.bundle/request-last.json`):

```json
"options": {"temperature": 0, "num_predict": 0, "num_ctx": 131072, ...}
```

That is, **131072 is the client's own policy**, not a number it read from us:
our surfaces at that moment returned 180224/188416 and 262144. It matches the window
declared in the profile (131072) — a likely source (client config or the model card
in the WebUI), but the archive cannot prove it: there is no client dump in the
archive. **This remains unclear** (see §5.6).

All 58 requests arrived with `num_ctx=131072`: 57 of them while 180224 was loaded,
one while 188416 was loaded. `num_predict=0`, so the output budget in window calculations is 4096
(`internal/balancer/preflight_agent_window_r253.go:85`,
`LB_AGENT_OUTPUT_RESERVE_TOKENS=4096`).

---

## 5. Answer to question 12c: semantics or defect

### 5.1 What is NOT a defect

1. **The three quantities exist simultaneously** — that is how it should be: they are
   different questions (§1).
2. **`contextLength=180224 ≠ profile.contextLength=131072`** — hint vs
   fact; this is exactly what R43/R68/R385 require (the profile is not a serving limit).
3. **`effectiveContextLength=262144` is above the profile** — it is `max(env, declared)`
   with `env=262144` (`internal/balancer/nctx_ceiling_r267.go:104`–`:110`),
   the AUTO-growth ceiling, not a window promise. The field name is unfortunate, but the number is correct.
4. **Different windows on copies** (180224 vs 188416) after growth is a consequence of
   independent growth per node; this is 12e/12d, already recorded.

### 5.2 DEFECT 1: one archive contains two auto-growth ceilings, and both are passed off as truth

`summary.json` contains two blocks:

- `nctx_reload` is the **raw config section** (`internal/api/diag_summary_r476.go:113`
  puts `s.config.Balancing.NCtxReload` there): `auto_reload_max_n_ctx=131072`,
  `preflight_enabled=false`, `preflight_async_reload=false`;
- `nctx_ceiling` is the **effective value** (`:121` → `ClusterNCtxCeiling` →
  the coordinator config after env override,
  `internal/balancer/nctx_reload_config_bridge.go:126`): `envCeiling=262144`.

What actually happened is proven by lines from the same archive:
`preflightNCtxReload(async): starting reload … target_n_ctx=188416` — that is,
preflight was working, was asynchronous, and raised the window **above** 131072. Three fields of the
`nctx_reload` block contradict the behavior visible in the same archive, and none of
them is labeled "this is config.json before env-override."

Cost: an operator reading the archive concludes "auto-growth is limited to 131072" and
looks for the reason for growth elsewhere. This is exactly the class from which
R267/R469 grew ("two opinions about one ceiling").

### 5.3 DEFECT 2: the balancer's `/api/models` loses the per-slot window

The worker reports `context_size`, `context_per_seq`, `parallel`, `max_slots`
(`cmd/cppworker/handlers_model.go:1504`–`:1569`). The balancer's aggregate
`/api/models` (`internal/balancer/llamacpp_handlers_readonly.go:609`–`:622`)
lists only `contextSize` — the remaining fields are **neither parsed nor returned**.
On this stand it is invisible (`parallel=1`, total = per-slot), but with
`parallel=2` the same surface will return the total window and pass it off as the model window —
literally defect R83 (`ContextPerSlot` was introduced precisely against it), only on a
different endpoint. It cannot be verified live: there is no node with
`parallel>1` in the archive. This is **not verified**, but the code reads unambiguously.

### 5.4 DEFECT 3: "ResolveNumCtx … upgrading" does not reach the request

The log contains 58 lines of the form:

```
ResolveNumCtx: R60.37 — body num_ctx < loaded, upgrading
  body_n_ctx=131072 loaded_per_seq_n_ctx=180224
```

The word "upgrading" promises that the request will go out with 180224. The worker fact on both
nodes: `n_ctx_override=131072` (`last-prompt.json`), meaning the request ran with
the client's number. The reason is twofold:

1. the generic path (`/api/chat`) uses the resolver value **only for
   autoload** (`internal/balancer/proxy_request.go:260`); the `X-Cpp-Ctx` header
   is not set there at all (the only two places are
   `internal/balancer/num_ctx_resolver.go:1006` and
   `internal/balancer/nctx_reload_handlers.go:314`, both on the handler path);
2. even on the handler path, `X-Cpp-Ctx` is an **upper bound**, not a
   prescription: `cmd/cppworker/nctx_clamp.go:106`–`:114` raises
   `NCtxOverride` only when there is no `num_ctx` in the body, and leaves a smaller value from the body
   untouched (this is locked in by the test
   `cmd/cppworker/nctx_clamp_internal_test.go:105` "body n_ctx not raised by
   header").

Consequence in numbers: the effective request window = `min(client, loaded)`, while
the balancer counts and logs that it served with the loaded one. For this archive
there is no harm (a prompt of 89–103k fit into 131072), but for a 150k prompt with 180224
loaded the client will hit its own 131072 — and the log will claim that the window
was raised. A second consequence: `X-Model-Context-Warning` computes percentages from
`n_ctx_override` (`cmd/cppworker/nctx_clamp.go:260`–`:265`), that is, also from the
client's number.

### 5.5 DEFECT 4: the growth decision is computed from an estimate inflated 1.98×

The only 503 in the archive (1 of 63 traces; 62 responses 200):

```
14:47:30.085 R385: стриминговый запрос требует большего окна backend=A10-126
             needed_tokens=184100 target_per_client=188416
14:47:30.717 proxyRequestLlamaCpp: preflight triggered async n_ctx reload, returning 503
             msg="needs 184100 tokens of context; the loaded window is 180224"
```

The arithmetic is reconstructed from the code to the token:
`184100 = 180004 (prompt estimate) + 4096 (output budget)` by
`neededWindowTokensR330` (`internal/balancer/growth_needed_rule_r330.go:33`);
`184320 = PAD256(184100)`, `188416 = 23 × 8192` — the growth step
`nctxGrowthStepR493` (`internal/balancer/nctx_growth_target_r493.go:44`).

And the fact is in the log 3 seconds later: `prompt tokens: … estimated_tokens=180004
exact_tokens=93891`. This is the retry line for the same turn (the client repeated the request
after 2 s), and its estimate matched the refusal's estimate — **180004 to the token**, that
is, the text is the same. So **the estimate 180004 vs. the fact 93891 (×1.917)**, and by
the fact the request needed `97987` with `180224` loaded — the window covered it with
a 1.84× margin, so growth was not required at all.

Why the decision took the estimate: exact counting goes through
`POST /api/tokenize` with a hard **1.5 s** limit
(`internal/balancer/exact_prompt_tokens_r473.go:55`), and on timeout/error
the function returns `false` **silently** (`:217`–`:223`): no log line, no
counter. Across the whole archive there are 40 exact-count lines for 58 requests; 18
have no line at all, and the archive cannot distinguish "timeout" from "cache" (the cache is written at Debug, while
`LB_LOG_LEVEL=info`).

How systematic the overestimate is (all 40 measurements in the archive):

| | value |
|---|---|
| estimate/fact ratio | 1.917 … 2.010 |
| average | 1.979 |
| examples | 132508/67009 = 1.977; 192426/95778 = 2.009; 180004/93891 = 1.917 |

Cost of the error in this specific case: a reload of the 27B on the A10 (accepted 14:47:30.215,
`model loaded` 14:47:33.594 — 3.38 s; with `useMmap=true` weights are not reread
from disk, the KV-cache is recreated), while the load proceeded with the warning
`R83 n_ctx выше VRAM-границы … max_vram_n_ctx=0 … stage=degraded` and with
`gpuLayers=62` out of 64 (the master has 65 layers on GPU for the same model,
`offloadDegraded` not set). That is, the extra growth not only "cost a reload", but also
left the copy in partial offload.

The client retried the request **2 s** after the 503 (with `Retry-After: 60`); the retry
ran 246 s and ended in a client-side disconnect (`tokens_sent=0`,
`reason=client_cancel`). Claiming that these 246 s are a consequence of the new window is
not possible: the master served a turn in 244.9 s over the same interval (this is already 12p, prefix cache).

### 5.6 What remains unclear

- **Where the client got 131072 from.** It is only proven that this is its own
  number (it did not read our surfaces in this window). The match with
  `profile.contextLength` is a hypothesis.
- **Why 18 of the 58 requests have no exact-count line** — 1.5 s timeout
  or cache; the log does not distinguish (Debug is not written).
- **Behavior with `parallel>1`** — there are no such nodes on the stand; §5.3 is verified
  only by reading the code.
- **How the client reacts to `X-Model-Context-Warning`** — there is not a single
  request in the archive where the level was not `ok` (at 103031/131072 = 78.6 % the 80 %
  threshold is not reached).

### 5.7 All refusal paths follow ONE rule (R447, 2026-11-17)

Addendum to §5.5. Defect 4 was analyzed as "the decision is computed from an inflated
estimate", but it had a second half: **the wrong mechanism was refusing**. Rule R447 ("the window is too small" ≠ "the window must be grown") lived in only
two places — the streaming verdict (`internal/balancer/growth_stream_guard.go:317`) and the
preflight gate of the agent window (`preflight_nctx.go:770`). The "refuse/wait"
decision in the other four was computed by comparing `needed > loaded` (or
simply from "growth needed"), where `needed = estimate + 4096`:

| place (before the fix) | condition | what it did |
|---|---|---|
| `internal/balancer/growth_guard.go:88` | `needed <= loaded` → do not intervene; otherwise, on stream/reload → refuse | 503 "cannot grow right now" before preflight |
| `internal/balancer/context_growth.go:114` | `needed > loaded` + busy | 503 instead of enqueuing into the admission queue |
| `internal/balancer/growth_stream_guard.go:330` | "growth needed" (R447) + busy, non-streaming | 503 "… cannot grow right now (active streams=1 …)" — exactly the text from the archive (`proxy.go:1577`, `nctx_reload_handlers.go:798`) |
| `internal/balancer/window_decision.go:174` | growth needed + `Active>0`/`ReloadPending` | kind `defer` (503 on the non-streaming path) |

Numbers of the live case (this same archive): window **180224**, prompt estimate **180200**,
needed **184296** = 180200 + 4096, someone else's stream, the client did not ask for a window (in
the §5.5 variant it asked for 131072, which is less than the loaded one and therefore does not
require a window change). The prompt fit, and the worker would have served the request with a shortened response.

Now there is one rule for all four places — `windowServeAsIsR447`
(`internal/balancer/window_serve_as_is.go`):

- refusal/waiting is justified only if **the prompt does not fit** into the slot window;
- or the client **explicitly asked for a window larger than the loaded one** (otherwise the worker will reject a foreign `num_ctx`: "requested n_ctx=16384 exceeds … n_ctx=8192", live defect
  R301);
- otherwise the request is served with the loaded window, even when "growth is needed."

The GROWTH rule did not change: it is still computed by `growthNeedR447`
(a margin for the response of 256 tokens is a reason to grow, not a reason to refuse).

Verified by tests (all without a live stand, `&Proxy{}` + `httptest`):
`TestR447_ServeAsIsRule` (rule table), `TestR447_LiveDefectNoRefusalWhenWindowServesAsIs`
(window 180224: estimate 180200 → NO refusal either at the guard or at the R301 verdict
(streaming and non-streaming); estimate 200000 → refusal remains),
`TestR447_ShortPromptSmallWindowNoGrowthNoReload` (prompt "hi" with window 2048:
needed 4098 > 2048 — neither growth nor refusal), `TestR447_UnifiedDecisionAgreesWithGuard`
(the unified R493 decision and the guard give the same kind), `TestR447_BlockerServesAsIs`
(R288 blocker). File — `internal/balancer/window_serve_as_is_r447_test.go`.
Four mutations (one per place) fail their test; analysis —
`docs/plans/archive/2026-11-17-window-growth-unification.md`.

**Residue not closed by this fix:** when nothing prevents growth, the window
is still grown if less than 256 tokens remain for the response (`growthNeedR447` item 3,
R253) — and this decision still relies on the ESTIMATE when the tokenizer did not finish in time (§5.5). That is, the "extra reload" from §5.5 remains possible, and
the "false 503" no longer is.

---

## 6. How the operator should read the numbers

| Question | Where to look | Where not to look |
|---|---|---|
| how many tokens the model has IN TOTAL | worker `/api/models` → `context_size`; `/api/show` → `context_size_total`; worker dump → `n_ctx_loaded` | `/v1/models`, `/api/show.context_size` (this is per slot), `/api/ps` |
| how much ONE client will get | `/v1/models` → `context_length`; `X-Model-Context-Length`; `/api/show` → `context_size`; `/api/v1/backends` → `context_per_seq` | the total window (with `parallel>1` it is larger) |
| which window the client EXPLICITLY REQUESTED | request body `options.num_ctx`; worker dump → `n_ctx_override` | `X-Model-Context-Length` (this is an instance fact, not a request) |
| how much window is ALLOWED to grow | model profile → `effective.effectiveContextLength`; `X-Model-Max-Context` | `summary.json → nctx_reload` (this is config.json, not the effective value — §5.2) |
| physical limit of the model | `gguf_context_length`, profile → `<arch>.context_length` | `feasible_max_context` (this is about VRAM now, not the model) |
| how much fits in VRAM now | `max_vram_n_ctx` + `vram_known`; `n_ctx_degraded` | `0` without `vram_known` — these are two different "0"s (`pkg/types/llama_cpp_metrics.go:84`) |
| why the client got a 503 | log: `R385 … needed_tokens/target_per_client`; body: `requiredTokens`/`loadedWindowTokens` | the phrase `upgrading` in `ResolveNumCtx` — it does not guarantee that the request will go out with that number (§5.4) |

Three rules so as not to redo the analysis from scratch:

1. **Total and per-slot are different fields, not different truths.** If `parallel=1`,
   they are equal; if not, compare what needs to be compared: a client request
   is always compared with the window PER SLOT.
2. **The profile is a hint, not a ceiling.** The discrepancy "profile 131072, loaded
   180224" is normal.
3. **`needed` in a refusal is a prompt estimate, not a fact.** Before concluding "the window
   was too small", check the `prompt tokens: … exact_tokens=` line nearby in time;
   if it is absent, the number could have been inflated twofold.
4. **The profile/operator ceiling applies only to a LOADED model (R545).**
   It is about auto-growth of the window of an already running model (R83/R255). For the initial load
   (the model is not yet on the node) the client window is not lowered: physics is checked by the worker
   (`gguf`/`max_vram_n_ctx`) and the R522 window gate, and a refusal/lowering comes WITH NUMBERS
   ("weights + KV + buffers > VRAM"). Before R545, both the resolver and the 413 fired earlier than
   the state was determined — hence the live "client asks for 200k, gets 131k" on an empty
   node. Checks: `internal/balancer/nctx_admin_cap_r545_test.go`.

---

## 7. Next step (in descending order of error cost)

1. **Honest diagnostics for `nctx_reload`** (§5.2). The cheapest and the most
   harmful: in `diag/summary`, label the source (`nctx_reload_config` —
   as in the config, `nctx_ceiling` — as it actually operates) or return the effective
   value in both blocks. Check: a new archive in which
   `nctx_reload.auto_reload_max_n_ctx` matches `nctx_ceiling.envCeiling`
   with `LB_NCTX_RELOAD_MAX_N_CTX` set.
2. **The resolver and the request must say the same thing** (§5.4): either the resolver does not write
   "upgrading" when the value does not go anywhere, or the value reaches the request (a
   body/header patch with explicit semantics "raise to the loaded one"). A guard is needed: "if the log says `upgrading`, then `n_ctx_override` in `last-prompt.json`
   equals the raised number." First — a decision on semantics: raise the request
   window to the loaded one or let the client limit itself.
3. **Exact counting must not lose silently** (§5.5): on
   timeout/failure of `POST /api/tokenize`, write Info/Warn with
   `estimated_tokens`, and/or do not make a window-growth decision from the estimate
   until the fact is obtained (at the limit — increase the 1.5 s limit or cache by
   prefix). Check: in a new archive, exactly one `prompt tokens` line per request
   with an explicit `source`/`fallback`.
4. **The balancer's `/api/models` — return `context_per_seq`/`parallel`/`max_slots`**
   (§5.3). Test: with `parallel=2`, `contextSize` must not be read as the client
   window. The cost is low, but the change touches a surface used
   both by the WebUI and by external clients; do it after 1–3.

Go code was not changed in this task — this is a decision for the next step, not the current one.
The exception is §5.7 (R447, 2026-11-17): the refusal rule was moved into one function
`windowServeAsIsR447` and applied in four places; item 3 above remains valid
only for the "grow" decision.

### 5.8 What from §7 is already done (R493, 2026-11-17)

| Item in §7 | What was done | How it was verified |
|---|---|---|
| 3 — exact counting must not lose silently | (a) R493-12c(4): tokenization retry on timeout + Warn with the reason. (b) **R493 (this fix):** exact counting NO LONGER depends on the calibration store — in `applyPromptCalibration` the early exit on `p.promptCalib == nil` stood BEFORE the `applyExactPromptTokensR473` call, so without calibration (tests, lightweight build, proxy without state) all decisions went by the estimate ×1.92–2.01 | `internal/balancer/exact_tokens_without_calibration_r493_test.go`: two tests (without calibration and with it), mutation "restore the early exit" → red |
| 2 — the resolver and the request say the same thing | R493-12c(3): the window-raise log became honest (`X-Cpp-Ctx` is an upper bound), fields `effective_request_n_ctx`, `header_role` | guard `autoload_window_source_r127_test.go` |
| — (new, from the second stand archive) | **A reload does not start while someone else's response is in progress on the backend.** Busy checks stand in the deciders BEFORE the decision, but between the decision and unload+load the client manages to start a turn. Live fact: reload at 06:24:53 and 06:25:43 while Cline turns were in progress, node at 06:25:02 with `partial offload 62/64` | `internal/balancer/reload_busy_guard_r493_test.go`: hook refusal = NoOp and 0 reload requests to the worker; permission = reload starts (positive control). Mutation "condition disabled" → red |
| — (new) | **A profile contradiction is named on save**: `contextLength > contextLengthMax` produces `warnings[].code=context_length_exceeds_max` in the PUT response and a Warn in the log. R400 still gives priority to the declared window, but there is no silent save anymore | `internal/api/profile_window_conflict_r493_test.go`: case table (live 194296/131072 → warning, equal → none, zeros → none) + guard "branch is alive." Mutation "branch is dead" → red |
| — (new) | **`bridge_info` no longer passes zeros off as a fact**: the block got `known:false` + `note` when the numbers did not come from the C bridge (previously the client saw `current_n_ctx: 0, required_n_ctx: 0` next to a real `code` and read this as "window 0") | `cmd/cppworker/error_bridge_info_r493_test.go`: `known=false`, `note` non-empty, numeric keys preserved. Mutation "remove known" → red |

### 5.9 Decode refusal: "zeros as fact" and comparison with the total window (R493, 2026-11-17)

The user brought a new archive (`…-4c13682715b5-20261117-145351.zip`) with the same
text as before:

```
stream inference failed with code 1: llama_decode failed for prompt batch
(likely n_ctx overflow, prompt too long, or n_batch > n_ctx)
(current_n_ctx=0, required_n_ctx=0, max_vram_n_ctx=218989)
```

Three separate causes, all reproduced from the archive:

1. **The visible refusal text is assembled NOT by `cmd/cppworker`.** The previous fix
   (`bridge_info.known=false`, see §5.8, last row) closed the JSON error of the synchronous path,
   but the streaming refusal arrives as a string in the done chunk, and it was
   formed by `c/bridge/bridge.go` (`stream inference failed with code %d: …`).
   There the numbers were printed unconditionally: `current_n_ctx`/`required_n_ctx` — from fields
   that the bridge does not fill in at all on a generic decode error, and
   `max_vram_n_ctx` — from the "last known" `g_max_vram_n_ctx` (218989 has
   nothing to do with the request). That is, a zero and a foreign number were passed off as
   a measurement, and the operator looked for the cause in the window for the third time. Live fact:
   `A10-126/last-prompt.json` — `prompt_tokens=80878`, `n_ctx_loaded=131072`, that
   is, **the request fit into the window** and the cause was different (59/64 layers on GPU with
   2025 MB of free VRAM, `n_batch=512`).
2. **Classification went by the total window, not by the slot window.** With
   `parallel>1`, `llama_n_ctx` is the window per slot. A request that fits into the total
   window but not into the slot window reached decode and was returned as a
   generic code 1 with no chance of a correct decision (reload/413).
3. **`n_batch` was not clamped to the slot window**, although the error text itself
   names `n_batch > n_ctx` as one of the three causes.

**Done:** the pure logic was moved to `c/bridge/window_fit.{c,h}` and covered by
ctest — `c/bridge/tests/test_window_fit.c`, 16 checks:

- `bridge_window_effective_seq(n_ctx, n_ctx_seq)` — the slot window (`llama_n_ctx_seq`)
  or the total one if there is one slot;
- `bridge_window_fit_kind(...)` → `OK` / `RELOAD` (the client asks for more than the slot
  window, even if less than the total) / `TOO_LONG`;
- `bridge_window_suggest_batch(...)` — `n_batch` no greater than the slot window;
- `bridge_decode_failure_message(...)` — text with real numbers
  (`prompt_tokens`, `n_predict`, `n_batch`, `n_ctx`, `per slot`) and a direct
  conclusion: if the request fits by the numbers, the text says "the cause is not the window but
  memory/layout; check VRAM and reduce n_batch (e.g., 128)."

`c/bridge/bridge.c`: `bridge_check_ctx_capacity` classifies by the slot window;
both places (streaming and non-streaming prefill) clamp `n_batch` to the slot window;
both decode-failure places take the text from `bridge_decode_failure_message`.
`c/bridge/bridge.go`: `formatBridgeNumbers` prints only non-empty numbers, and
when there are none — "(numbers not measured: the error is not about the window…)". The balancer
(`internal/balancer/llamacpp_error.go`) in `NCtxError.Error()` prints only measured
`current_n_ctx`/`required_n_ctx`, otherwise — "window numbers not measured."

**How it was verified (mutations):**

| What was checked | Mutation | Result |
|---|---|---|
| Slot window in classification | `bridge_window_fit_kind`: comparing with `n_ctx_total` instead of the slot window (exactly the previous behavior) | red: 2 of 16 (`TOO_LONG` and `RELOAD` not recognized) |
| The "cause is not the window" conclusion | `bridge_decode_failure_message`: `fits = 0` (always claim overflow) | red: 1 of 16 |
| Numbers in the balancer text | `NCtxError.Error()`: printing `current_n_ctx=%d, required_n_ctx=%d` without checking for zero | red: the live text `… (current_n_ctx=0, required_n_ctx=0)` reproduced, 3 of 3 subtests |

Mutation checks were run both in Go (`internal/balancer`) and in C (`gcc -std=c11
-I c/bridge c/bridge/tests/test_window_fit.c c/bridge/window_fit.c` + run:
`OK (16 проверок)` before and after restoration; `fc /b` confirmed that the file
returned byte-for-byte).

**What remains uncovered:** `c/bridge/bridge.c` itself (embedding the helpers into
decode paths) is not covered by a unit test — it is checked by the build (CI c-bridge job,
cppworker image) and a live run. This is recorded in `debts.ru.md` (12u).

**Live check (2026-11-17, image `cppworker:gpu-r261117-r493d` = commit
43f0c9aa, RTX 3070, `Qwen3-4B-Instruct-2507-Q4_K_M`, loaded window 4096):**

```
POST /api/generate {"options":{"num_ctx":8192,"num_predict":64}}
→ HTTP 400
  error: generate failed: inference failed: code=2 requested n_ctx=8192 exceeds the
         per-slot window=4096 (n_ctx=4096, slots derived from it) …
         (current_n_ctx=4096, required_n_ctx=8192, actual_tokens=15,
          n_predict=64, max_vram_n_ctx=63996)
  bridge_info: known=true, code=2, current_n_ctx=4096, required_n_ctx=8192
```

The same request as a stream gives exactly the same text in the done chunk
(`stream inference failed with code 2: …`) — that is, in the line where previously
`current_n_ctx=0, required_n_ctx=0` stood. There are no zero fields in any response,
"slot window" is named in words, and `n_batch` (512) is present in the text.

It was also verified that the Go-level guard does not let the request reach decode unnecessarily:
a prompt of 33600 characters (8411 real tokens) with a window of 4096 and `num_predict=256`
→ **413** with `actual_prompt_tokens=8411` and `deficit_tokens=4828` (this is the
`prompt exceeds n_ctx even with minimum n_predict floor` path, it worked before as well).

**Not verified live:** the generic decode refusal (code 1) — it cannot be triggered
deliberately without breaking the stand; its text is covered by `test_window_fit` and a Go test.

**Separate stand defect found in the same archive:**
`A10-126/info.json` — `llama_build_env=0eadefebd` against `llama_build=b1b770d90`,
`llama_build_mismatch=true`. The cause is in the second stand's `.env`:
`CPPWORKER_LLAMA_BUILD=0eadefebd`. In the repository `deployments/.env.example`
has been fixed to `b1b770d90` with a comment explaining why the mismatch is dangerous (the variable
ends up in the image as the build label, and any "is it the same build" guard starts
lying). The stand's `.env` itself is not managed by the repository — its owner edits it.

> **R862:** `CPPWORKER_LLAMA_BUILD` is no longer used — llama.cpp identity
> (commit/date/RPC protocol) is set only at image build time
> (build arguments `LLAMA_BUILD` / `LLAMA_BUILD_DATE` / `RPC_PROTO`), and the env at
> startup is ignored. The paragraph above is a historical archive analysis, not current
> guidance.

---

## 8. How it was verified

```powershell
# архив распакован в .diag12c (в git не попадает); ключевые выписки:
#   summary.json → cluster.backends[].llamaCpp.*, model_profiles.*.effective
#   balancer-logs.txt → ResolveNumCtx / prompt tokens / R385 / preflight
#   backends/*.info.json → models[].contextSize/contextPerSeq
#   backends/*.bundle.zip → last-prompt.json (n_ctx_override/n_ctx_loaded),
#                           request-last.json (options.num_ctx),
#                           logs.txt (contextSize A→B, R83 warning)
```

Archive counters: `ResolveNumCtx` — 58 lines (body `131072` in all, loaded
`180224` in 57 and `188416` in 1); `prompt tokens` with exact counting — 40 lines;
`request trace` — 63 (62 × 200, 1 × 503 at the `preflight` stage); `reloading model
because parameters changed` — 1 line (`contextSize 180224→188416`).

Documentation link check: `python scripts/check_docs_claims.py` →
`расхождений нет`.

Refusal rule check (§5.7, R447):

```
go test -tags llama_stub ./internal/balancer/ -run 'TestR447_' -count=1 -v
#   TestR447_ServeAsIsRule, TestR447_LiveDefectNoRefusalWhenWindowServesAsIs,
#   TestR447_ShortPromptSmallWindowNoGrowthNoReload,
#   TestR447_UnifiedDecisionAgreesWithGuard, TestR447_BlockerServesAsIs
# полный пакет: go test -tags llama_stub ./internal/balancer/ -count=1  → ok
```

Decode refusal check (§5.9, R493):

```
# C: чистая логика окна (ctest в CI, локально — gcc):
gcc -std=c11 -I c/bridge -o test_window_fit c/bridge/tests/test_window_fit.c c/bridge/window_fit.c
./test_window_fit                      # → OK (16 проверок)

# Go: числа в тексте ошибки
go test -tags llama_stub ./internal/balancer/ -run 'TestNCtxError_ErrorPrintsOnlyMeasuredNumbers_R493' -count=1 -v
```

## Memory: VRAM and RAM in the load decision (R512, 2026-11-18)

**Operator's question:** "on balancer r508c and worker r493d available memory is calculated incorrectly,
ignoring RAM — check that this is taken into account in the new versions."

**Answer based on HEAD code:** system memory is taken into account, and here is where:

| Layer | What reads RAM | Where |
|---|---|---|
| Budget | `ProbeRAM()` → `RAMAvail`, `RAMTotal`, `RAMLimit` (cgroup), reserve `RAMReserve=4096 MiB`, share `RAMUtil` | `internal/memfit/budget.go`, `internal/cppbackend/memfit_adapter.go:254-300` |
| Ceilings | `Ceilings()` returns `exactFitCtx` (VRAM only) and `hardCtx` (VRAM + RAM, partial offload via `computeSplit`) | `internal/memfit/fit.go:229-280` |
| Verdict | `Evaluate()` counts how many layers are on GPU/CPU and refuses with a reason like "the CPU part needs X, available Y" | `internal/memfit/fit.go:286+` |
| n_ctx gate at the worker | `MaxVRAMNCtx = v.MaxExactFitCtx`, `MaxRAMNCtx = v.MaxHardCtx` | `cmd/cppworker/memfit_gate.go:126-134` |

**Check against stand numbers** (A10 24 GB: VRAM 22 502 MiB, free 22 268; RAM 21 162 MiB,
available 19 583; model 16 464 440 224 B, 64 layers, 4 KV heads, head_dim 213):

| KV | KV layers | KV per token | VRAM ceiling (`exactFit`) | ceiling with RAM (`hard`) |
|---|---|---|---|---|
| f16 | 64 | 213.0 KiB | 24 356 | 118 147 |
| f16 | 17 | 56.6 KiB | 91 694 | 262 144 |
| q8_0 | 64 | 113.2 KiB | 45 847 | 222 456 |
| **q8_0** | **17** | **30.1 KiB** | **172 603** | 262 144 |
| q4_0 | 64 | 59.9 KiB | 86 599 | 262 144 |

**What this means for the live case.** The load ran with `q8_0` and 17 KV layers → VRAM ceiling
172 603 tokens, the 131 072 window fits; actually occupied ~19.5 GiB of 22, free 2.4 GiB.
`llama_decode` on a 65–71k prompt failed not because of RAM (19.6 GiB free) and not because of the window, but
because of **decode buffers**: the fixed reserve `CPPWORKER_VRAM_OVERHEAD_MB=1500` does not grow with the
window. This is recorded as debt **12z** (`docs/architecture/debts.ru.md`) with a measurement plan.

**What we do NOT claim.** That the cause is proven by a peak-VRAM measurement — it is not: the conclusion follows from the
numbers (2.4 GiB free, failure on a long prompt), but we did not capture a VRAM profile during decode.
Recommendation before measuring: on 24 GB with a 27B Q4, keep the window ≤ 100k or raise
`CPPWORKER_VRAM_OVERHEAD_MB` to ≈ 3000.

**The old image r493d** does not contain this fix: there the gate computed with its own formulas (before
the unification into `memfit`, R498), and the log shows `max_ram_n_ctx=262144` — the "RAM path" claimed
any context up to the training one. That is, the old arithmetic really was running on the stand;
on HEAD the number is computed through `Ceilings` and the table above is its result.
