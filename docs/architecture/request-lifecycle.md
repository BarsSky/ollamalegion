# Request lifecycle: the normative scheme (R417)

**Status:** current normative scheme. Any change to the request/response path must update this
file in the same commit (see §14).

**Why this document.** A series of ad hoc fixes (R394–R401) treated symptoms but did
not establish the contract: where the context window is computed, who changes it and when,
which fields go to the client and in what order, and exactly where the finish decision is made.
As a result, the same class of defect kept surfacing on another route (native
`/api/chat` was fixed in R394, while the OpenAI stream kept lying about `finish_reason`).
This document records **all** routes, their responses and decision points, tied to code.

**How to read.** §0 — invariants (a violation is a defect). §1 — units of measurement
(the main source of confusion). §4–§9 — the pipeline by stage. §10 — the refusal registry.
§11 — the "symptom → where to look" table. §12 — the code map.

**Second document:** `request-lifecycle-guide.md` — the same content in human-readable form, with
Mermaid/UML diagrams. Interactive version — WebUI → Settings → Help →
"Request lifecycle: request, window, response".

---

## 0. Invariants

| # | Invariant | Where enforced |
|---|---|---|
| I1 | **Exactly one terminator** per response: native `done:true` chunk, OpenAI `choices[0].finish_reason` + `[DONE]`, non-stream — final JSON. Duplicating the terminator is forbidden. | `cmd/cppworker/handlers_chat.go` (`writeChatStreamResponse`), `handlers_openai.go` (`writeOpenAIChatStream`), `internal/balancer/llamacpp_transport.go` (`stripNativeDoneContent`) |
| I2 | **The client window is per sequence (slot).** The model's total window = slot window × number of slots (`parallel`). The client's `num_ctx` is compared with the slot window. | `internal/balancer/preflight_nctx.go` (`perClientToTotal`), `internal/cppbackend` (`resolveNParallel`, `ContextPerSlot`) |
| I3 | **Client ceiling** = `min(GGUF_max, max(contextLengthMax, contextLength), env_ceiling)`. If `contextLengthMax` is not set (0), the profile does not constrain it (R68); the declared window is not capped by an outdated maximum (R400). | `internal/balancer/preflight_helper.go` (`resolvePhysicalMaxContext`, `profileCapCtx`), `nctx_reload_handlers.go` (`resolveModelMaxContext`) |
| I4 | **Window policy:** a cold request loads the model for the request window; an idle copy grows to the request window if the hardware allows; a busy copy does not grow (the client receives 503 with numbers); **the window never grows downward** for a smaller request. | `internal/balancer/preflight_nctx.go` (branches (3)–(5)), `nctx_reload.go` (`RunPreflight`), `internal/balancer/stream_growth.go` |
| I5 | **Usage is honest:** `eval_count`/`completion_tokens` include all generated tokens, including reasoning; `prompt_eval_count`/`prompt_tokens` cover the entire request prompt. | `cmd/cppworker/handlers_chat.go`, `handlers_openai.go` (`buildUsage`, `emitOpenAIUsageChunkSafe`) — fixed in R402 |
| I6 | **The finish reason is honest:** hitting the output budget or leaving a reasoning block unclosed yields `length`/`finish_reason=length`, not `stop`. It is counted by the tokenizer on the raw output, **not** by the number of callbacks. | `handlers_chat.go` (`toolsBudgetExhaustedR394`), `handlers_openai.go` (R402), `handlers_generate.go` (R402) |
| I7 | **Every refusal carries numbers and a code:** `requested/loaded/ceiling/limited_by` + a machine-readable `error`. No "try again later" without a reason. | `nctx_reload.go` (`makeRejectPlan`), `preflight_nctx.go` (`makeWindowTooBigReject`), `internal/balancer/nctx_ceiling_source.go` |
| I8 | **The `primary` flag has no effect** (R401): growth, `num_ctx` substitution, and AutoTune decisions do not depend on it. | `internal/balancer/primary_model_policy.go` (`isPrimaryModel` → false) |

---

## 1. Units: per-slot and total window

The main source of mistakes in client reports is conflating the two numbers.

| Quantity | Meaning | Set by | Used in |
|---|---|---|---|
| `num_ctx` / `options.num_ctx` (client) | window of **one** sequence | client | `ResolveNumCtx`, preflight |
| profile `contextLength` | declared model window (for loading) | operator | `applyProfileLoadParams`, `declaredWindowTotal` |
| `contextPerSeq` | slot window at load time | load | `model_management.go`, cppworker `loadWithParams` |
| `contextSize` (total) | `contextPerSeq × slots` | cppworker | `/api/models`, `/api/show` (field `context_size_total`) |
| `parallel` / `num_parallel` | number of slots | profile / `CPPWORKER_N_PARALLEL` (default **1**, R403) | loading, preflight |
| GGUF training context | model maximum (total) | GGUF header | ceiling |
| `LB_NCTX_RELOAD_MAX_N_CTX` | safety ceiling for AUTO-growth | env | `effectiveAutoReloadCeiling` |

Practical consequence: with `parallel=2` and training context 131072, **one** client
can get at most 65536 per slot; for one session (Cline) to get all
131072, the model must be loaded with `parallel=1`. This is not a balancer defect but a
consequence of slot policy; §10 explains what the client sees.

---

## 2. Entry points (client routes)

| Route | Response protocol | First byte/final | Terminator |
|---|---|---|---|
| `POST /api/chat` | Ollama NDJSON | stream `message.content`/`message.thinking` | `done:true` + `done_reason` |
| `POST /api/generate` | Ollama NDJSON | `response` | `done:true` + `done_reason`, `context[]` |
| `POST /v1/chat/completions` | OpenAI SSE / JSON | `data: {...delta...}` | `finish_reason` → `data: [DONE]` |
| `POST /v1/completions` | OpenAI SSE / JSON | `text` | `finish_reason` → `[DONE]` |
| `POST /v1/messages` | Anthropic SSE/JSON | `content_block_delta` | `message_stop` (translation to Anthropic) |
| `POST /api/embeddings`, `/v1/embeddings` | JSON | — | one JSON |
| `POST /api/show`, `/api/tags`, `/api/ps` | JSON | — | one JSON |
| `/api/image/*` | JSON/SSE | — | imageworker |

The balancer proxies a route by path; native paths preserve the client format
(`internal/api/api_v1_forward*.go`, `internal/balancer/llamacpp_transport.go`).
The Anthropic route is translated into OpenAI internally (`internal/balancer/anthropic_api.go`) and back.

---

## 3. Stage A — ingress and admission (balancer)

1. **Request parsing** `extractRequestMeta` (`internal/balancer/preflight_helper.go`):
   model, `num_ctx`/`contextPerSeq`, `num_predict`/`max_tokens`, tools, images,
   prompt estimate. The result is `RequestMeta`.
2. **Backend selection** (`internal/balancer/admission_queue.go`, `internal/balancer/unified_queue.go`,
   `a`-selectors): model/type/labels/donor role, free slots, admission queue.
3. **Occupancy**: if no slots are free, the request waits in the **admission queue**
   (`LB_ADMISSION_WAIT_SEC`, default 300 s; FIFO by session), or receives 503
   with `X-Queue-*`.
4. **No suitable backend at all** (all offline/disabled/donors) — the request
   waits in the **separate backend wait queue** (`LB_BACKEND_WAIT_SEC`,
   default 120 s; FIFO by model, R403). This is not the same as the slot queue:
   there the backend is already selected, whereas here it does not exist yet. After the
   timeout — 503 `no_backend`
   with `Retry-After`, `X-Backend-Queue-Position`, `X-Backend-Queue-Wait-Ms`.
   The "do not use backend" toggle (R250) also applies to llama.cpp paths
   (R403.1/R403.2): a disabled node is not selected by router handlers, by
   "copy for the window" selection, or by the R303 live probe, and the request joins this queue.
   In mixed mode (`mode=standard`), the unified
   admission queue (`internal/balancer/unified_queue.go`) serves the same purpose:
   it waits for "any backend + slot" with a budget of
   `max(LB_ADMISSION_WAIT_SEC, LB_AUTO_LOAD_WAIT_SEC)`; the separate
   R403 queue applies on the llama.cpp-router path (engine-locked) and in its
   handlers.
5. **preflight** (§5) — before proxying: it may refuse (413/503), reload the
   model (202/asynchronously), or pass it through unchanged.

**Boundaries:** the balancer does not count model tokens; it makes the decision on window and
memory, but actual generation and honest counters come from cppworker.

### 3.1 In-flight visibility (R1108)

R1108 removed three independent views of activity (`recentClients` with a 60 s TTL,
`SessionManager.HasActiveStream` for SSE only, and agent metrics) and introduced one
in-flight registry for live inference requests in `internal/balancer/inflight.go`:

- an entry is created in `serveHTTP` for every inference request before backend
  selection (stream and non-stream) and removed in `defer`; `SetStageR477` updates its
  `phase`;
- `sessionID`, chat identity, `clientKey` and the model are filled in as they become
  known; while the entry exists, `SessionManager.cleanup` does not delete the session
  by idle TTL;
- `recentClients`, `/api/v1/sessions` (`activeRequests`/`activeStreams`/`phase`) and
  `/api/v1/cluster` (`activeRequestList`) read the same snapshot;
- `/api/v1/sessions` also returns chat identity, so the monitor shows several chats of
  one client and shows a non-stream request as active rather than idle;
- shutdown waits for all in-flight entries, not only SSE (`activeStreams.Wait`); the log
  contains real `active_requests_remaining`/`active_streams_remaining`;
- a failed lock probe in `/api/v1/ping` and `/api/v1/health` logs `lock_stuck`, the wait
  duration and the number of in-flight requests.

Diagnostic consequence: `activeRequests` and `totalRequests` must not diverge because of
different code paths. `totalRequests` is incremented in the common `defer` after a
successful inference response (except read-only/mgmt endpoints), not only in the generic
proxy path.

### 3.2 Copy ownership modes (R1109)

- Ownership is not always one chat. The mode follows the load plan:
  `exclusive` — one slot/class without a mixed `slotPlan`; `shared` — a mixed
  `slotPlan` with several slots/classes. Legacy `parallel>1` without a plan stays
  exclusive for R910 compatibility.
- In `exclusive`, the chat owner gets R910 rights only while its lease is live:
  shape, owner-window, owner-reasoning, and reclaim protection.
- In `shared`, `Chat*` is only `loadInitiator` (observability), not an owner.
  `configAuthority=operator`: window/shape/reasoning/reload are controlled by the
  pinned/default profile, not by a client chat. A client preflight cannot reload
  a shared copy, and `assign owner` is rejected for it.
- A manual `apply/reload` or manual load operation clears the old chat owner:
  an operator configuration must not inherit ownership from a previous request.
- Cold-load R659/R876b records `loadInitiator` only after the load is confirmed:
  immediately on `200`, or after the real `state=loaded` for `202`. Before that
  the initiator is not written, so a failed async load cannot leave a ghost owner.
- Monitor/API expose `ownershipMode`, `configAuthority`, `loadInitiatorChat*`;
  a shared copy is shown as “shared copy”, not as one chat's owner badge.

For request-origin auto-load, R900 no longer pins partial-plan GPU layers when
neither the operator nor the request specified a positive layer count and no
RPC/donor is involved: the worker gets AUTO and chooses the actual fit via live
memfit. With RPC/donors, the R900 layer plan is still preserved.

---

## 4. Stage B — where the model is and in what state

- `backendStatus`/`models` — the `/api/models` poller (30 s) + pushed load facts.
- For each copy, the following are known: `contextSize` (total), `contextPerSeq`, `parallel`,
  `kvCacheType`, `reasoning`, `feasibleMaxContext`, `ggufMaxContext`, `loadedAt`.
- An "idle copy" = `activeQueries == 0` and no active streams for the model
  (`growthBlockersR288`, `beginClientStreamR271`).
- Window sources: `loadedWindowNCtx` (metrics + coordinator), `nctxReload.LastKnownNCtx`
  (lives on the backend, not used for per-model decisions — R398.1).

---

## 5. Stage C — window decision (the heart of the scheme)

The order of checks in `preflightNCtxReloadIfNeeded`
(`internal/balancer/nctx_reload_handlers.go`) and `RunPreflight`
(`internal/balancer/nctx_reload.go`):

```
(0) model absent on the backend               → 404 + available_models (R119)
(1) primary                                   → DISABLED (R401)
(2) client did not report a window:
      window inferred from the prompt (R253/R294)   → growth candidate
      otherwise                                     → NoOp
(3) model not loaded                          → NoOp: cppworker loads for the request window
(4) slot window >= request                    → NoOp (no downward reload)
(5) growth required:
      target_total = per_seq × slots
      target_total > physical_ceiling         → 413 (numbers + reason)
      target_total > effective_ceiling        → 413 (env/profile, limited_by)
      otherwise                               → async reload (202/503), client waits/retries
```

**Ceiling formulas** (single source — `preflight_helper.go`):

```
profile_cap       = contextLengthMax, but not below contextLength (R400); 0 = profile does not constrain
env_cap           = LB_NCTX_RELOAD_MAX_N_CTX (0 = no limit)
physical_ceiling  = min( GGUF_max, max(profile_cap, env_cap) )
effective_ceiling = max(env_cap, declared_window)          // for auto-growth (R255/R267)
client_cap        = min( physical_ceiling, effective_ceiling )
```

**Window growth decisions:**

| Situation | Action | What the client sees |
|---|---|---|
| model not loaded | load for the request window (auto-load) | wait/202, then 200 |
| loaded, slot window < request, copy is idle, hardware allows | async reload to the request window | 503 + Retry-After with numbers; retry → 200 |
| loaded, slot window < request, there is an active stream | growth deferred | served within the current window or 503 with numbers |
| loaded, slot window >= request | no reload | 200 |
| hardware does not allow | 413 refusal (`n_ctx_infeasible` / `prompt_exceeds_context`) | numbers: requested/loaded/ceiling/limited_by |
| no slots | queue/503 | `X-Queue-*`/Retry-After |

Refusal codes — §10. The message must contain numbers and a code (I7), not a generic suggestion.

---

## 6. Stage D — load/reload

- **Cold load**: `ensureModelLoadedOnBackend` → `loadWithParams`
  (`internal/balancer/model_management.go`): the profile fills only the missing fields
  (R397); the request window takes priority.
- **Window reload**: the `nctxReload` coordinator; `reloadDedup` prevents a second one
  from starting; the reload body is assembled from profile hints (`reloadHintsFor`): kvCacheType,
  parallel, reasoning, gpuLayers, useMmap, override tensors.
- **Asynchrony**: `LB_NCTX_RELOAD_ASYNC` → 202/503 + `progressUrl`; the client either
  waits inside the balancer (`LB_AUTO_LOAD_WAIT_SEC`), or retries.
- **Gates**: memfit (`internal/cppbackend/memfit_adapter.go`, `internal/memfit`),
  R297 `WindowFeasibility` (before a destructive unload), R383 layout heal, R380/R382.
- **A refusal must not leave the stand without a model** (R297): the check runs before unload.
- **AutoTune reload (R412).** The unload in `ApplyAutoTunePlan` must carry THIS
  backend's token. Before R412, in `ModelManager.executeLlamaCppUnload` the third argument was the
  model name instead of `backendID`: `workerAdminToken()` could not find the backend, the
  `X-API-Token` header was not set, the worker replied `401 invalid or missing API token`, and
  `kv_cache q4_0 → f16` was not applied, repeating on every request. "Busy" (409)
  and "broken" (401) are distinct: the former is deferred with backoff
  (`internal/balancer/autotune_defer.go`), the latter is a configuration error.
- **AutoTune does not reload the model without a reason (R416/R416b/R416c/R416d).**
  The analysis builds the "optimal" KV cache from free VRAM, so after every
  reload the opposite state resulted: `q8_0 → q4_0 → q8_0 …`, unload+load
  on every request. Now: (R416) an explicit profile `kvCacheType` is not contested,
  and the KV type changes no more than once per 30 min per backend+model pair; (R416b)
  `layers=-1` is not a reason to reload if the model is already entirely on the GPU; (R416c)
  a window recommendation is not built when the actual `n_ctx` is unknown (0 in
  the metrics); (R416d) a plan in which only the "saved" `ContextSize` (== the current window)
  remains after the guards is not applied. Code:
  `internal/balancer/autotune_kv_guard.go`.
- **The KV cache is not changed automatically (R419).** By default
  `LB_AUTOTUNE_KV_MODE=recommend`: AutoTune only recommends the KV type (panel,
  `POST /api/v1/admin/autotune/{id}/apply` — manually), and no automatic reload
  is performed for KV. `auto` restores the previous behaviour (with the profile and
  the R416 hysteresis). Reason: changing KV is a quality choice, while "free VRAM"
  changes after every reload and makes the recommendation self-contradictory.
  Code: `internal/balancer/autotune_kv_mode.go`.

---

## 7. Stage E — generation and response composition (cppworker)

1. `handleChat`/`handleV1ChatCompletions` → `bridge.GenerateStream*`.
2. The stream parser `FinalizeForStream`/`rsParser` splits the output into `thinking` and `content`,
   tracks an unclosed reasoning block (`Unclosed`) and its length (`ReasoningChars`).
3. Tools: buffering, `parseToolCallsFromOutput`, marker holdback
   (`toolsStreamHoldback`), terminal `tool_calls` chunk.
3a. **Structured response parsing (R867, 2026-12-09).** The boundaries of
   `reasoning_content` / `content` / `tool_calls` on the tools path are set by
   **the model's chat template**, not by our text parser. The bridge creates
   `common_chat_session` (llama.cpp auto-parser), the worker feeds it text fragments and
   receives ready-made channels: `content` goes to the client **immediately** (holdback and
   `contentSealed` are not enabled on this path), `reasoning_content` goes to
   `message.thinking` (only with `think:true`, R470), `tool_calls` goes as a structure
   in the terminal chunk. Holdback/sealing (R414/R482/R827) remains a
   **fallback**: no template, the template does not describe calls
   (`supports_tool_calls=false`), does not describe a reasoning block with reasoning
   enabled, or the session's generation prompt did not match the tail of the actual
   prompt. The fallback reason is visible in the turn summary (`chat_parse=false` +
   `chat_parse_fallback`); a successful parse shows `chat_parse=true` and channel bytes.
   Metric invariant: `streamed_content_bytes + final_content_len` = all visible
   text; on the structured path `content_sealed` is always `false`. Live archive A10
   (2026-12-09, Qwen3.8-27B): 33 turns with `final_content_len=0`, 8 of them delivered
   ~2 bytes to the client while 1.1–1.6 KB of text had accumulated. Code:
   `c/bridge/csrc/chat_parse.cpp`, `cmd/cppworker/handlers_chat_parse.go`;
   test: `c/bridge/tests/test_chat_parse_r867.cpp` (CI job `test-c-bridge`).
   If the model did not close the call block (`</function>` without `</tool_call>`),
   markup does not enter the content stream: the tail is held back within a small window,
   emission stops at the marker, and the call is reconstructed by the text
   parser (the arguments in the block are complete). If it cannot be reconstructed, the client gets
   an explanation, not the call body.
4. **Reasoning on the tools path (R404).** `thinking` is not a tool call,
   so it goes to the client **immediately as deltas** (`message.thinking`, `done:false`),
   without waiting for the block to close. Holdback remains only for `content`: that is where
   tool-call markup can actually begin. Before R404, the start of a reasoning block
   enabled holdback of the entire output: when the budget was exhausted INSIDE the block,
   the client received not a single byte for minutes, then received an empty final chunk and
   an R188 retry with the same budget. The retry is now not started if
   the client has already received at least one frame (thinking or content).
5. **Budget consumed by reasoning (R406).** If the client's `n_predict` is exhausted and
   there is no visible text (only thinking), **one** retry is made with
   `enable_thinking=false` in the chat template (the same request and budget). Otherwise,
   `done_reason=length` on an empty response makes Cline treat it as an "output token limit"
   and start overflow recovery: compacting → compacted → losing part of the
   conversation and "text part … not found". `eval_count` after the retry is the sum
   of both attempts (the client saw the first attempt's thinking and the second attempt's answer).
6. **The `n_predict` policy is ONE for both protocols (R411).** Order:
   the client's explicit `num_predict`/`max_tokens` → `ResolveNPredict` (a reasoning model
   without an explicit value gets 8192 or `CPPWORKER_DEFAULT_N_PREDICT_REASONING`)
   → the bridge default of 4096. The upper bound `max_output_tokens` can only
   reduce the result. Before R411, native `/api/chat` left 4096 even for
   reasoning models, while `/v1/chat/completions` gave 8192: gemma-4 cut off at
   token 4096 in mid-response, Cline received `done_reason=length` and started
   overflow recovery with `inputTokens≈1700` — that is, it compacted an almost empty
   history (live session 1793704404258_l9pcu). R415 added `qwen3.8` to
   `ReasoningArchPrefixes`: without that, 9B/27B Qwen3.8 on `/api/chat` again received
   4096 and cut off mid-response.
7. **Service markers do not go into `content` (R414).** On the tools path, the stream
   is sliced as a raw buffer (`buf[emittedLen:cut]`) and does not pass through
   `ReasoningStreamState`, so gemma-4's closing channel marker
   (`<channel|>`) leaked into the visible response. Now, before emitting a delta,
   any tail that could be the start of a marker is held back
   (`toolsStreamMarkerPrefixHoldbackR414`), and the first complete marker
   is skipped (`toolsStreamMarkerScanR414`).
8. **Worker slot (R413).** `SlotManager.Acquire` blocks on the slot; a client
   cancellation at the moment the slot is released must not lose the slot: a waiter that
   received the reservation but has already been canceled must return the slot to the pool.
   Violating this rule locks up the worker forever (`active_queries=1`, the GPU is idle,
   no new `stream response summary` entries appear), rather than merely "delaying" the request.
9. **A tool call is the turn's answer (R417).** If `tool_calls` are recognized,
   the explanation "the model generated only reasoning" is NOT inserted into `content`:
   the client stores `content` as the assistant message and receives a warning next to
   a valid call (live case: Qwen3.8-9B + `read_files` on native `/api/chat`,
   stream:false). For the case with no tool_calls, the behaviour is unchanged
   (R314/R394.1).
10. An empty visible answer with non-empty reasoning → an explanation to the client
    (`emptyAnswerNoticeForNativeR314`) or an `error` terminator.

---

## 8. Stage F — finish-reason matrix

| Path | Field | `stop` | `length` | `tool_calls` | `error` |
|---|---|---|---|---|---|
| native `/api/chat` non-stream | `done_reason` | model finished | budget/unclosed think | — | empty output |
| native `/api/chat` stream | `done_reason` | model finished | budget (`toolsBudgetExhaustedR394`) or `Unclosed` | — | empty output |
| OpenAI `/v1/chat/completions` stream | `finish_reason` | model finished | budget (R402: tokens, not callbacks) or `Unclosed` | tool calls | empty output/cut-off |
| OpenAI non-stream | `finish_reason` | finished | budget | tool_calls | error |
| `/api/generate` stream | `done_reason` | finished | budget/Unclosed (R402) | — | empty output |

Rule: the "budget cap" is counted **by the tokenizer on the raw output**
(`countTokensSafe(modelName, fullOutput)`), because there are fewer callbacks than
tokens (live fact R394: `num_predict=16` → `eval_count=17`, 14 callbacks).

---

## 9. Stage G — output and usage

### 9.1 Usage fields

| Field | Meaning | Source |
|---|---|---|
| `prompt_eval_count` / `prompt_tokens` | tokens of the entire prompt | `countTokensSafe(model, prompt)` |
| `eval_count` / `completion_tokens` | all generated tokens, **including reasoning** | `countTokensSafe(model, fullOutput)` (R402 — native stream and generate) |
| `total_tokens` | prompt + completion | `handlers_openai.go` |
| `eval_duration`, `prompt_eval_duration` | generation time / TTFT | measured in the handler |

Clients (Cline/OpenWebUI) compute "context fill" from these fields; therefore
understating `eval_count` (without reasoning) led to overflowing the real window and
to the error "increase the context manually".

### 9.2 `/api/show`

| Field | Meaning | R402 |
|---|---|---|
| `context_size` | window available to **one client** (per slot) | fixed: `total/parallel`; it used to return the total |
| `context_size_total` | total window of the loaded model | added |
| `parallel` | number of slots | added |
| `model_info.<arch>.context_length` | training context from GGUF | unchanged (the model's physical maximum) |
| `model_info.context_size` | same as `context_size` | for compatibility |
| `parameters` | Modelfile parameters: `num_ctx <window>` | R403: previously the model size ("3.3B") sat here, and clients reading `num_ctx` from `parameters` did not get a window at all. `details.parameter_size` remains the size |

### 9.3 Transformations

- OpenAI→Ollama: `translateUsageChunkToOllama`, `stripNativeDoneContent`
  (`internal/balancer/llamacpp_transport.go`): one terminator, usage from the OpenAI chunk.
- Ollama→OpenAI: `llamacpp_translate_resp.go`; Anthropic — `internal/balancer/anthropic_api.go`.
- The egress filter `filterAssistantEgressForClient` strips service tokens without losing text.

---

## 10. Refusal registry

| Code / HTTP | When | Body (required fields) | Where built |
|---|---|---|---|
| 404 `model_missing` | model is absent from the backend | `available_models` | `nctx_reload_handlers.go` |
| 413 `n_ctx_infeasible` | window above the physical limit/ceiling | `requested_n_ctx`, `current_n_ctx`, `max_vram_n_ctx`, `safe_max_n_ctx`, `suggestion`, `limited_by` | `makeRejectPlan` (`nctx_reload.go`) |
| 413 `prompt_exceeds_context` | prompt + output > current window, nowhere to grow | the same + an explanation naming "history/tools/system prompt" | same place |
| 413 `auto_reload_ceiling_reason` | window above `effective_ceiling` | `auto_reload_max_n_ctx`, `limited_by` | `preflight_nctx.go` |
| 503 `reload_pending` | window growth is in progress | `estimated_prompt_tokens`, `loaded_window_tokens`, `required_tokens`, Retry-After | `nctx_reload_handlers.go` |
| 503 `no_free_slots` / queue | no slots | `X-Queue-Wait-Ms`, Retry-After | `admission_queue.go` |
| 503 `no_backend` | no suitable backend at all (offline/disabled/donor), and the wait has expired | `waited_ms`, `position`, `X-Backend-Queue-*`, Retry-After | `internal/balancer/backend_wait_queue.go` |
| 400/413 `params_mismatch` | client requests parameters incompatible with the loaded copy (tools/reasoning/vision) | `differences` | `makeParamMismatchReject` |

**R402 rule:** a growth refusal message must explain **the units**: the per-slot
window, `parallel`, the total window, and the training context. A generic "save the profile and
reload manually" suggestion is forbidden if the balancer could have grown by itself (I4/I7).

---

## 11. Diagnostics: symptom → evidence

| Client symptom | What to look for in the balancer log | Files |
|---|---|---|
| "response truncated but marked complete" | `finish_reason`, `done_reason`, `budget_exhausted`, `generated_tokens`, `tokens_sent` | `handlers_openai.go`, `handlers_chat.go`, `handlers_generate.go` |
| "client receives no Think markers, then the stream breaks" | `tools_reasoning_split` → did `message.thinking` deltas appear; `retry skipped — stream already started (R404)`; `thinking_len` in the summary | `handlers_chat.go` (`writeChatStreamResponseWithTools`), `cmd/cppworker/tools_stream_reasoning.go` |
| "wrong context size" | `prompt_eval_count`/`eval_count`, `/api/show.context_size`, `parallel` | `handlers_chat.go`, `handlers_model.go` |
| "won't let me raise the window" | `physical_ceiling`, `limited_by`, `auto_reload_max_n_ctx`, `context_per_seq`, `slots` | `preflight_nctx.go`, `nctx_reload.go` |
| "window does not grow" | `growth_blockers`, `active_streams`, `reload_pending`, `WindowFeasibility` | `internal/balancer/growth_guard.go`, `internal/balancer/growth_stream_guard.go` |
| "model did not load" | `memfit` verdict, `feasible`, `stage`, `reason` | `internal/memfit`, `memfit_gate.go` |
| "primary gets in the way" | `primary is deprecated and ignored (R401)` | `primary_model_policy.go` |
| "worker hangs: active_queries=1, GPU idle" | `inference: all slots busy, request will wait` (R413) → did `inference: slot acquired after waiting` appear; no `stream response summary` while HTTP requests have completed | `internal/cppbackend/slot_manager.go` (`Acquire`, `releaseInternal`), `backend.go` (`GenerateStreamWithAbort`) |
| "AutoTune reload: 401 invalid or missing API token" | `autotune reload failed … unload failed: cppworker error (HTTP 401)`; `unload` has no `X-API-Token` | `internal/balancer/autotune.go` (`executeLlamaCppUnload`), `internal/balancer/worker_admin_token.go` |
| "`<channel\|>` / `</think>` is visible in the response" | `streamed_content_bytes`, raw delta tail; on the tools path look for `toolsStreamMarkerScanR414` | `cmd/cppworker/tools_stream_markers.go`, `handlers_chat.go` |
| "Cline compacts at low usage" / "response cut off at 4096" | `budget_exhausted`, `n_predict` in the summary; compare with the request's `max_output_tokens` | `handlers_generate.go` (`buildGenerationParams`), `reasoning_content.go` (`ResolveNPredict`) |
| "model reloads after every response" | `autotune: triggering async reload … kv_cache q8_0 → q4_0` (and back); `loaded_at` changes | `internal/balancer/autotune_kv_guard.go`, `autotune.go` (`triggerAutoTuneReload`, plan builder) |
| "content = an explanation, but tool_calls are valid" | `terminalContentR417`/`nonStreamContentR417`; content explanation next to the call | `cmd/cppworker/tools_terminal_reason.go`, `handlers_chat.go` |
| "tool not called, yet its body / raw JSON appears in the response" | `tool_calls=0` with `raw_len` ≫ `streamed_content_bytes`; `flushed held tail before done` + `call_start`; `markup_unparsed` / `markup_stripped` (R427/R430) | `cmd/cppworker/visible_tail.go`, `cmd/cppworker/escaped_call_markup.go`, `cmd/cppworker/declared_tool_filter.go`, `handlers_chat.go` |
| "which raw output exactly was not recognized" | `GET /api/v1/cppworker/debug/unparsed` (R427): `reason`, `raw_len`, `raw_file`; the file `$CPPWORKER_UNPARSED_CAPTURE_FILE` | `cmd/cppworker/unparsed_capture.go` |
| "`streamed_content_bytes` does not match what the client received" | R429: the field = bytes actually emitted as deltas; alongside it, `emitted_len` = the parsing position in the buffer (it shows where the deltas were stopped) | `handlers_chat.go` (summary `/api/chat stream response summary`) |

---

## 12. Code map

| Block | File (package) | Key functions |
|---|---|---|
| Request parsing | `internal/balancer/preflight_helper.go` | `extractRequestMeta`, `collectPreflightState`, `profileCapCtx`, `resolvePhysicalMaxContext` |
| Window decision | `internal/balancer/preflight_nctx.go` | `RunPreflight`, `perClientToTotal`, `makeWindowTooBigReject` |
| Window reload | `internal/balancer/nctx_reload.go`, `nctx_reload_handlers.go`, `nctx_reload_adaptive.go` | `RunPreflight`, `preflightNCtxReloadIfNeeded`, `makeRejectPlan` |
| Ceilings | `internal/balancer/nctx_ceiling_source.go`, `internal/balancer/nctx_ceiling_cluster.go`, `internal/balancer/nctx_declared.go` | `effectiveAutoReloadCeiling`, `ReloadCeiling` |
| Stream growth | `internal/balancer/stream_growth.go`, `internal/balancer/growth_stream_guard.go` | `streamGrowthCheckR385`, `growthVerdictR301` |
| Load/profile | `model_management.go` | `applyProfileLoadParams`, `resolveDeclaredWindow` |
| Memory | `internal/memfit/*`, `internal/cppbackend/memfit_adapter.go`, `memfit_gate.go` | `Evaluate`, `Ceilings`, `Policy` |
| Generation (native) | `cmd/cppworker/handlers_chat.go` | `handleChat`, `writeChatStreamResponse*` |
| Generation (OpenAI) | `cmd/cppworker/handlers_openai.go` | `handleV1ChatCompletions`, `writeOpenAIChatStream`, `emitOpenAIUsageChunkSafe` |
| Generation (`/api/generate`) | `cmd/cppworker/handlers_generate.go` | `handleGenerate`, stream branch |
| Terminal reasons | `cmd/cppworker/tools_terminal_reason.go` | `toolsBudgetExhaustedR394`, `toolsTerminalReasonR394` |
| Worker slots | `internal/cppbackend/slot_manager.go`, `backend.go` | `Acquire`, `releaseInternal`, `GenerateStreamWithAbort` |
| Stream markers | `cmd/cppworker/tools_stream_markers.go` | `toolsStreamMarkerScanR414`, `toolsStreamMarkerPrefixHoldbackR414` |
| n_predict policy | `cmd/cppworker/reasoning_content.go` | `ResolveNPredict`, `DefaultNPredictReasoning`, `ReasoningArchPrefixes` |
| AutoTune: lower window bound | `internal/balancer/autotune.go` | `autoTuneMinContextR425`, `PlanApplyAutoTuneWithMinContext` |
| Model profiles (lock) | `internal/balancer/model_profiles_guard.go`, `internal/api/model_profiles.go` | `profilesSnapshotR423`, `ReplaceModelProfiles`, `UpdateModelProfile`, `SwapConfigContentR423` |
| AutoTune: KV/layer/window guards | `internal/balancer/autotune_kv_guard.go`, `autotune.go` | `guardAutoTuneKVPlanR416`, `autoTunePlanHasRealChangeR416d`, `PlanApplyAutoTuneWithMinContext` |
| Terminal content with tool_calls | `cmd/cppworker/tools_terminal_reason.go` | `terminalContentR417`, `nonStreamContentR417` |
| Model metadata | `cmd/cppworker/handlers_model.go` | `handleOllamaShow`, `writeOllamaShowLoadedResponse` |
| Transport/translation | `internal/balancer/llamacpp_transport.go`, `llamacpp_translate_resp.go`, `internal/balancer/anthropic_api.go` | `stripNativeDoneContent`, `translateUsageChunkToOllama` |
| Queue/admission | `internal/balancer/admission_queue.go`, `internal/balancer/unified_queue.go` | admission, `X-Queue-*` |
| Backend wait | `internal/balancer/backend_wait_queue.go` | `waitBackendR403`, `waitForLlamaCppBackendR403` |
| Token statistics | `internal/balancer/stats*.go`, `llamacpp_transport.go` | `recordTokenUsage` |

---

## 13. Open decisions (require an explicit operator choice)

1. **Total-window semantics.** Currently: the client `num_ctx` is per slot, total =
   slot × `parallel` (as in Ollama at load time), but `/api/show` and some calculations
   return the total as the "client window". Options:
   (a) keep it and communicate "per slot" to the client (done in R402 for `/api/show`);
   (b) move to "`num_ctx` = per slot, the total is not limited by training context"
       (like Ollama) — this would require recalculating memfit and checking VRAM.
2. **`parallel` defaults to 1** (R403). A higher value is set by the operator in the panel
   (model profile `parallel`) or in `CPPWORKER_N_PARALLEL`; the slots share the window.
3. **Window semantics per protocol.** Decided: switching the semantics (per-seq as
   in Ollama vs. total as now) must not be global — it is isolated by
   protocol (ollama path / openai path), so a change to one does not alter the other's
   decisions, and new routes choose the semantics explicitly. Mechanism: a separate
   semantics resolver per `request path`; **implementation is the next step**; until then,
   both paths run on the current (total) semantics.
4. **Automatic lowering of `parallel`** for one client's request (if there are no other
   sessions) — not implemented; under discussion.
5. **The "no free backend" queue** — implemented in R403
   (`internal/balancer/backend_wait_queue.go`, `LB_BACKEND_WAIT_SEC`).
6. **The `n_predict` ceiling for reasoning models.** R411 gives 8192
   (`CPPWORKER_DEFAULT_N_PREDICT_REASONING`). On a weak GPU, 8192 tokens means
   tens of minutes for one turn; the alternative is 4096 and regular cut-offs
   with `done_reason=length` and overflow recovery in Cline. The operator chooses
   with the env value (or the profile); the server-side value must not silently
   understate the budget declared by the client.

---

## 14. Checklist for changing the request/response path

1. Find the stage (§4–§9) and the function in §12; do not change the formula in two places.
2. Update the invariant/table in this file and the diagram in `request-lifecycle-guide.md`.
3. Update `webui/docs/scheme.json` (node/edge/fields) if the contract changes.
4. Tests: native + OpenAI + generate (at least three paths), plus a regression test for the units
   (per-slot vs. total).
5. Live check: `/api/show`, a stream with a small budget, a window-growth request.
6. Only after that — deploy and report.
