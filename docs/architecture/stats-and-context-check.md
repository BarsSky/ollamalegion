# Token speed, context size and "thoughts in content": analysis (2026-11-12)

Operator complaint (A10 ×2 stand, Qwen3.8-27B): the agent receives **token speed
and context size values that differ greatly from reality**, and **model thoughts get into `content`**
instead of `reasoning_content`.

Analysis rule: first the cause with numbers and a place in the code, then the fix, and only
after verifying that it does not break other paths. Therefore here — what was found, how
it is proven, and what must be confirmed from the stand before changing behavior.

---

## 1. Token speed: two independent distortions

> **STATUS 2026-11-12: BOTH DISTORTIONS FIXED (R493-12a).** Below — how it was and
> why. Formulas after the fix and checks — in §1.4; code:
> `internal/balancer/stats_time_window.go`, tests
> `stats_windows_r493_test.go`, `stats_characterization_r493_test.go`,
> `stats_windows_wiring_r493_test.go`.

The statistics for the client are assembled by `translateUsageChunkToOllama`
(`internal/balancer/llamacpp_translate_resp.go`). The formulas **were** like this:

```
total_duration        = now − streamStart
prompt_eval_duration  = firstContent − streamStart      (if present)
eval_duration         = total_duration − prompt_eval_duration
tokens_per_second     = completion_tokens / eval_duration
```

`streamStart` is `llamaStartTime` (`llamacpp_transport.go:111`), set
**before preflight n_ctx**. And preflight can synchronously reload the model — on 27B
that is minutes.

### 1.1 Waiting and loading get into "prompt time"

`prompt_eval_duration` = (queue + model load + prefill). "Prompt speed" that
the agent sees = `prompt_tokens / prompt_eval_duration` — underestimated
proportionally to waiting time. Recorded by test
`TestR493_StatsDilutePromptSpeed`: with 120 s of waiting and 4000 tokens the client sees
**40 t/s**, although prefill was ~20 s (real ~200 t/s).

### 1.2 Reasoning time does not get into "generation time"

`firstContentTime` is set on the first **content** chunk
(`llamacpp_transport.go:1135, 1454`); reasoning deltas do not move it. So all
reasoning time goes into `prompt_eval_duration`, while `tokens_per_second` is counted
only over the visible answer — although `completion_tokens` includes reasoning tokens too.

Recorded by test `TestR493_StatsReasoningTimeInflatesCompletionSpeed`:
500 reasoning tokens in 60 s + 20 answer tokens in 5 s → the client sees
**104 t/s**, over the whole output time it is **8 t/s** — a distortion of **13 times**.
This is exactly what the operator calls "values that differ greatly".

### 1.3 What was proposed (and done in 12a)

- count windows from the moment the request is sent to the worker, not from the start of processing:
  `upstreamSent = time of client.Do`, `prefill = firstDelta − upstreamSent`,
  `eval = usageArrival − firstDelta`;
- `firstDelta` — the first ANY non-empty delta chunk (including reasoning), otherwise
  reasoning tokens remain without their own time;
- leave the full request time in `total_duration`, and return waiting/loading time
  in its **own** field `load_duration` (before it was always zero, and
  waiting was hidden inside "prompt evaluation").

### 1.4 How it is computed now

```
RequestStart → UpstreamSent : load_duration        (queue + autoload + preflight)
UpstreamSent → FirstDelta   : prompt_eval_duration (prefill only)
FirstDelta   → End          : eval_duration        (generation, INCLUDING reasoning)
RequestStart → End          : total_duration       (all request time)
tokens_per_second            = completion_tokens / eval_duration
```

Guarantees:

- the sum of the three segments equals `total_duration` (otherwise the client sees three numbers
  that do not add up — that is "values from another world");
- negative durations do not happen even on a clock jump;
- no first delta chunk (answer in one done chunk) — we do not allocate generation,
  all time goes into `prompt_eval_duration`, and `eval_duration = 0`: nothing to divide by,
  and an invented number is worse than a missing one;
- old calls without a send moment (`legacyWindowsR493`) keep the old
  behavior: `load_duration = 0`, prefill from the request start.

Historical numbers (to see the magnitude of the fix):

| scenario | before | after |
|---|---|---|
| 2000 prompt tokens, 5 s waiting/loading + 5 s prefill | prompt ≈21 t/s | prompt ≈400 t/s, `load_duration` = 5 s |
| 520 output tokens, 60 s reasoning + 5 s answer | 104 t/s | ≈8 t/s |

**Not verified on a live stand:** the formulas are verified by tables and connection
guards; compare against the archive from §5.5.

### 1.5 Native path: live measurement and the second half of the fix

The first live measurement on the stand (2026-11-12, `/api/chat` through the balancer,
Qwen3-4B, the model was loading after idle):

```
client: first frame 60.14 s, total 62.30 s
load_duration        = 0.00 s      ← waiting/loading lost
prompt_eval_duration = 0.74 s
eval_duration        = 1.41 s
total_duration       = 2.15 s      ← the human waited 62 s
tokens_per_second    = absent
```

This is the NATIVE path (`/api/chat` → cppworker returns its own NDJSON), and there the balancer
did not edit the frame before: the client saw the worker's countdown, which knows neither the queue
nor autoload. Fix: `applyStatsWindowsNativeR493` supplements the done frame with what
ONLY the balancer sees — `load_duration` (processing start → sending
to the worker) and `total_duration = load + prompt + eval`; the `prompt`/`eval` segments
remain the worker's (they are measured inside generation); when they are absent (old
build), the windows from §1.4 are used; `tokens_per_second` is computed from `eval_count` and
`eval_duration` if it is missing.

The "sum = total" contract now holds on BOTH paths: on SSE→NDJSON it is
ensured by `statsWindowsR493.Durations()`, on the native path — by this function.

### 1.6 Where model load time comes from

The second live measurement (after deploying the frame fix, but BEFORE the worker fix): the model
is unloaded before the request, `/api/chat` through the balancer:

```
client: first frame 40.12 s, total 41.49 s
load_duration        = 0.00 s      ← 40 seconds are still lost
total_duration       = 1.37 s
tokens_per_second    = 48.66       ← appeared (the frame fix worked)
sum of segments == total             ← invariant holds
```

Cause of the remainder: lazy loading (`ensureModelLoadedWithNCtx`) runs
INSIDE the request and ALREADY AFTER `client.Do`, so the balancer does not see it: it sent
the request and waits for an answer. Only the worker knows it. Therefore:

* cppworker measures `ensureModelLoadedWithNCtx` and puts `load_duration` into
  the done frame (`cmd/cppworker/load_duration.go`; the cell lives in the request
  context — handler signatures were not changed);
* the balancer in `applyStatsWindowsNativeR493` adds ITS OWN waiting in
  queue/preflight to the worker's `load_duration`, and writes the sum into the frame;
* along the way, the semantics in the non-streaming `/api/ollama/generate` response were fixed:
  `load_duration` there was `time.Since(LoadedAt)` — "model age", that is
  the stand uptime instead of load time.

Finally, the third cause: the windows were built from `llamaStartTime`, and it is set INSIDE
`proxyRequestLlamaCpp` — already after backend selection, autoload and slot
waiting. Waiting happened BEFORE the start of timing. Now the request entry (`Proxy.ServeHTTP`)
marks the arrival moment in the context (`withRequestStartR493`), the transport reads it
(`requestStartR493`) and builds windows from it.

### 1.7 Live check after deployment (2026-11-12, final measurement)

The model is unloaded, then one `/api/chat` through the balancer:

```
client: first frame 32.05 s, total 33.42 s
load_duration        = 32.04 s   ← matches the client's wait
prompt_eval_duration = 0.15 s
eval_duration        = 1.22 s
total_duration       = 33.41 s   ← 33.42 at the client: discrepancy 10 ms
sum of segments      = 33.41 s   ← invariant holds
tokens_per_second    = 49.14     ← 60 tokens / 1.22 s
```

Before the fixes, in the same scenario the client got `total_duration` 1.37–2.55 s and
`load_duration=0`: the numbers differed from reality twentyfold. Now
"how long it waited" and "how long it computed" are one time segment.



---

## 2. Context size: the arithmetic is correct, the PAIRS of numbers diverge

The per-client window rule is implemented correctly and repeats llama.cpp:
`n_ctx_seq = GGML_PAD(n_ctx / n_seq_max, 256)` —
`internal/cppbackend/backend.go:906` (`ContextPerSlot`), plus
`EffectiveContextSize` (reverse translation per-client → total).

A check on live layouts was added (`context_math_guard_r493_test.go`):
65536 with 4 slots → the client gets 16384; 65536 with 3 → 22016 (padding 256
up); 8192 with 2 → 4096; 1000 per-client with 2 → total 2048 (the client gets
1024, not 1000).

So "wrong context size" is not arithmetic, but **what exactly is returned**:
the same window travels in three forms (total `n_ctx`, per slot, declared
by the client `options.num_ctx`), and different places show different ones. What to check:
`/api/models` (context_length + max_slots), `/api/show`, the agent dump. An archive is needed:
which field the agent reads and which value it received.

**ANSWER 2026-11-16** (second stand archive `2026-11-16T14:53:34Z`,
`docs/architecture/context-numbers.ru.md`): the three forms are semantics, not an arithmetic
error; on the stand `parallel=1` and the total window matched the per-slot window to the
token (180224/180224, then 188416/188416), the agent over the whole log buffer (2 h
51 min) did not read a single one of our context surfaces (58 × `POST /api/chat` with its own
`options.num_ctx=131072`), and defects were found in the chain: two auto-growth ceilings in
one dump, loss of the per-slot window in the `/api/models` aggregate, "upgrading" in the log with no
effect in the request, and a growth decision based on an estimate inflated by 1.98 times.

---

## 3. Thoughts in content: the mechanism is found, the default must not be changed without confirmation

The analysis follows markers (`cmd/cppworker/reasoning_content.go:509`,
`SplitReasoningContent`; pair table — `thinkTagPairs`, including `<think>`,
`<|think>…<think|>`, `<|channel>thought`). For a stream, two hold mechanisms work:

- `startsWithReasoningMarker(buf)` (`handlers_chat.go:2152`) — holds if the output
  STARTS with an opening marker;
- `reasoningStartHoldR471` (`cmd/cppworker/reasoning_start_hold.go:35`) — holds the start
  if the reasoning channel was opened by the **template** (no marker in the text), and the client
  did not ask for reasoning.

Both release the hold on the **closing** marker
(`reasoningBlockEnd`, `handlers_chat.go:2122`). If the model does not emit any
closing marker, the hold is released by timeout
(`releaseHoldIfOverdue`, line 2108), and **all text goes to content in deltas**;
the final `SplitReasoningContent` also finds no tags — there is nothing to move.

Indirect confirmation from the second stand archive (2026-11-11): the worker failure
ring is filled with `hold_released` events (50 of 50), there are no
`client_cancelled` events. So on the stand the hold is indeed released without a
closing marker — the mechanism coincides with the symptom.

What is needed to choose a fix (and not break other models):

1. A `/api/v1/diag/bundle` archive from the 27B stand at the moment of "thoughts in content",
   or a raw worker response `/api/chat` (curl) to the same prompt.
2. From it, see: the marker is absent entirely / the marker has a different form (then this is
   the pair table) / reasoning arrives in a separate native API field (then it is
   cut in the wrong place).

Fix candidates based on the result:

- **if there is no marker and the client did not ask for reasoning** — disable thinking at
  the prompt level (do not guess where thoughts ended, do not enable them at all);
- **if the marker has a different form** — add a pair to `thinkTagPairs` (pointwise, with
  a test on a live sample);
- **if reasoning arrives in a native field** — use it instead of parsing
  text.

I do not propose heuristics "cut at an empty line/length": this is the class of fixes
that have already broken other models.

---

## 4. What has already been done and how it is verified

| Artifact | What it records |
|---|---|
| `internal/balancer/stats_characterization_r493_test.go` | current stats formulas and the distortion magnitude: prompt t/s 40 instead of ~200; completion 104 t/s instead of 8 (13×) |
| `internal/balancer/context_math_guard_r493_test.go` | live window layouts: 65536/4 → 16384, 65536/3 → 22016, per-client → total, consistency of the pair of numbers |
| this document | causes, places in the code, what to confirm before the fix |

The tests are characterizing: they are green (they record current behavior) and must
change together with the fix. Debts are entered in `debts.ru.md` (12a, 12b, 12c).

---

## 5. Confirmed by a stand archive (2026-11-12T11:21, balancer r261112-0055)

Archive `ollamalegion-diag-bea03d051c09-20261112-112121.zip` (A10 ×2, Qwen3.8-27B).
Below — what is visible in it verbatim and what follows from it.

### 5.1 Thoughts in content — CAUSE FOUND (and fixed)

- `backends/.../last-prompt.json`: `prompt_tail` ends with
  `<|im_start|>assistant\n<think>\n` — the qwen35 template **opens the reasoning
  channel in the prompt**;
- `failures.json`: `kind=hold_released`, `detail="hold_timeout held_ms=20061
  held_bytes=1137"` — the hold was released by timeout, what was accumulated went to content;
- `last-stream.json`: `tokens_sent=0`, `write_errors=1`, `context canceled` after
  28.8 s — the client did not wait for output and cancelled the request.

Cause: `reasoningStartHoldR471` checked only the list of enabling markers
(`thinkingEnableMarkersR471`), while in this prompt the marker is an open `<think>` block,
which is not in the list. The hold did not enable → R482 released it after a 20-second
timeout → reasoning went to the client as content. The final
`SplitReasoningContentFromPrompt` could no longer save it: the client received it in deltas.

**Fixed:** the hold condition was supplemented with `PromptOpensReasoning(prompt)` — by the
same parser that cuts the output (a fact, not a heuristic by words). Tests:
`cmd/cppworker/reasoning_prefilled_hold_r493_test.go` (prompt from the archive, closed block,
echo=true, previous markers, "think step by step" does not enable the hold).
Mutation (remove the new condition) fails the test.

### 5.2 The archive lost numbers — fixed

In `balancer-logs.txt` every line was without structured fields: "request
trace" without `request_id/path/status/duration_ms`, "free node skipped" without
`backend/model/need_mb/free_mb`. Cause: the export printed only `e.Message`,
although the fields are in `e.Fields`. Fixed: fields are printed in a stable key
order, values with spaces — in quotes. Tests:
`internal/api/diag_log_fields_r493_test.go` (fields in the file, key order,
quotes), mutation returns the loss of fields.

### 5.3 Distribution: two copies with DIFFERENT windows + repeated loads

From `summary.json`:

| Node | Model | Loaded copy window | Free VRAM | Active |
|---|---|---|---|---|
| cppworker-gpu-bundled-agent (master) | 27B | **198656** | 3008 MB | 1 |
| A10-126 | 27B | **131072** | 2745 MB | 0 |
| WIN-I9 / ASTRA-I9 | — | — | 7135 / 3975 MB | 0/0 |

Balancer logs step by step (11:14:05–11:14:08): `session re-stick: the bound copy
does not cover the client window` → three rejections `R459: candidate for rebalancing
rejected` → `no available backends with exclusions` → `R493: session binding is not
active` → `unified queue: slot acquired` → `ensureModelLoadedOnBackend:
concurrent load already in progress, waiting`. At 11:13:53 an `/api/chat` request
failed **503 at the `select_backend` stage** after
`ensureModelLoadedOnBackend: async auto-load not finished in time`.

That is: there is a free machine with a live copy of the model (A10-126), but its window is
SMALLER than the session window (131072 < 198656), so R459 does not let it in; the master is busy
(one slot); loads go to 8-gigabyte nodes where 27B does not fit; result — 503
instead of service. Additionally `A10-126.info.json` shows
`modelsLoaded=7, modelsUnloaded=6` and `loadedAt=11:17:32` with `loadingProgressPct=93`
— the copy on A10-126 reloads in a loop.

**Operator decision (2026-11-12, verbatim):** "if the copy is not occupied by a session, take
the alignment decision; if it is occupied, and there is a backend with the needed window —
queue to it for processing." Implemented (debt 12d closed): the window source for
the R459 gate is ALWAYS the session backend (regardless of a free slot), and
"preference" (fast path) is a separate check. Result: a busy copy with the needed
window does not release the request, a free copy with a smaller window does not get it, and a
free copy with a sufficient window serves immediately. Tests —
internal/balancer/queue_window_decision_r493_test.go.

### 5.4 "Context size": the same model returns different maxContext

- master: `contextLength=198656`, `context_per_seq=198656`,
  `capabilities.maxContext=262144` (from GGUF);
- A10-126: `contextSize=131072`, `contextPerSeq=131072`,
  `capabilities.maxContext=131072` (from the loaded window).

The agent, reading `capabilities.maxContext`, gets 262144 on one node and
131072 on the other — with the same model and the same file. That is "context size
differs greatly". One rule is needed: `maxContext` — always
`ggufMaxContext` (the physical model limit), and the loaded copy's window returned
in a separate field. Entry in the registry (12e).

### 5.5 Token speed: closed by fix 12a

Checking the old formulas against this archive was impossible exactly because of 5.2 (fields
were lost). Indirectly: `A10-126.info.json` gives `avgDurationMs=304333` and
`tokenLatencyMs=2149` — with 27B and reasoning effort xhigh, a significant part of
time goes to reasoning, while client stats counted that time as "prompt time" (see §1.2).

**Done 2026-11-12 (R493-12a):** windows are separated (§1.4), reasoning is included in
`eval_duration`, waiting and loading were moved to `load_duration`. Verification with the stand
was performed on the local stand (§1.7): 33.42 s of client waiting versus
`total_duration` 33.41 s.

## 6. Analysis of the archive 2026-11-12T14:51 (the same old images)

The second archive of the same stand: balancer `r261112-0055` / commit `64e9af80`,
workers `gpu-261110-1925` / commit `24b3a151`. That is, this state is BEFORE
today's fixes — useful as "before" and as a source of new facts.

### 6.1 Numbers again did not get into the archive — now in the worker part

`backends/<id>.bundle/logs.txt` contained only texts:

```
R482: output hold released — the turn is streaming again          (no held_ms/held_bytes)
R83 n_ctx gate: KV-cache type from the load plan                 (no value)
/api/chat stream response summary                                (no token counters)
```

Cause: `cmd/cppworker/debug_bundle.go` wrote only `LogEntry.Message`.
The balancer half was fixed earlier (`internal/api/diag_bundle.go`),
the worker half remained — the same class of defect "a fix in one place". Closed 12g:
a common formatter `pkg/logger/fields_text.go`. Live check on the local stand:
balancer dump — 22 lines with fields out of 27, worker dump — **135 of 138** (before
the fix it was 0).

### 6.2 The 27B copy reloads on almost every request (12h, open)

| node | modelsLoaded | modelsUnloaded | avgDurationMs |
|---|---|---|---|
| A10-126 | 23 | 22 | 309854 |
| cppworker-gpu (master) | 28 | 27 | 229296 |

In the A10-126 log for 08:06–14:51: 32 `loading model`, 17 `model unloaded`, **15
`reloading model because parameters changed`**, 17 "auto-adapting GPU layers
(memfit)". Clients ask for `n_ctx=131072`, while copies are raised with
193792/198656 (`last-prompt.json`), and the balancer writes
`ResolveNumCtx: R60.37 — body num_ctx < loaded, upgrading` — so the reload
is NOT because of the client window. What exactly "changed" parameters the old dump did not
report; 12g fixes this, the next archive will name the cause with a number.

### 6.3 Thoughts in content: confirmed again (12b)

`failures.json` of both GPU workers — 50 `hold_released` entries each with
`hold_timeout held_ms≈20060` and `held_bytes` 48–126. In the A10-126 log — 41 lines
"R482: output hold released". This is the same defect: the hold did not enable on a
prompt opening `<think>`, and was released by a 20-second timeout. The fix
is in the repository; the stand has an old image.

### 6.4 Distribution: independent repetition (12d)

```
13:30:55 selectBackend: model copy selected by client window
13:30:55 R480: needed window for session migration
13:30:55 R459: candidate for rebalancing rejected   (×2)
13:30:55 no available backends with exclusions
13:30:58 R493: session binding is not active — the backend has no free slot
13:30:58 R493: free node skipped — model does not fit in free VRAM (×2)
13:30:58 unified queue: slot acquired, continuing without legacy queue
```

The request was served only after 3 seconds and through the R459 dead end — exactly what
`stickyBackendForGateR493` fixes (window source = session backend, not "is there a
slot").

### 6.5 Other items from the archive

* `WIN-I9`: four `POST /api/models/unload` → **503** with `duration_ms=15069` —
  a node without the model received unload commands and answered with an error after 15 s.
* 13:55:45 stream interrupted: at worker A10-126 `duration_ms=284216`, `tokens_sent=0`,
  `write_errors=1`, `reason=ctx_done_on_write`, `last_write_err=context canceled`;
  in the balancer in the same second `streamTimeout fired` → `request failed at stage`.
  The client received not a single token for almost five minutes (the tools path buffers
  output until the call decision).
