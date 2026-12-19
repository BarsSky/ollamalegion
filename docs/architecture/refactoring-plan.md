# Refactoring: two brains, four windows, four queues (plan)

**Date:** 2026-11-09. **Status:** plan, code does not change.
**Reason:** live complaints after the R459–R476 series of fixes — "OpenWebUI stopped working",
"load distribution is lost", "work with different model types is lost". A code audit (four
independent passes: streaming, distribution, backend types, architecture) showed: this is not
"one place broke", but **several parallel implementations of one path** that diverge in behavior.

---

## 1. What is confirmed by code (not guesses)

| Observation | Where | Consequence |
|---|---|---|
| `/api/chat` goes through the generic path, while `/v1/chat/completions` and `/ollama/api/chat` — through the handler path | `proxy.go:800-807`, `router.go:113`, `llamacpp_router.go:78` | for one and the same JSON — two different machines: different queue, different window, different features |
| `LlamaCppRouter.handleChat/handleGenerate` are unreachable via `/api/chat` | `llamacpp_handlers_inference.go:824/1042` | features living only there (R86 image-tools, R403 queue) do not work on bare `/api/chat` |
| Three different answers to "is this a stream?" | `proxy.go:2129`, `proxy_request.go:1130`, `llamacpp_translate_req.go:285` | a request without `stream` goes to non-stream, while the log says `stream=true` |
| The window is decided by four mechanisms with different rules | `growth_stream_guard_r301.go`, `context_growth_r288.go`, `preflight_nctx.go`, `model_copy_window_r118.go` | `R447/R466` are accounted only in one of them: a short prompt is served on `/api/chat` and gets 503 on `/v1` |
| 39 backend-selection functions, 4 "queues", 8 stream loops in the balancer | `backend_selector.go`, `model_copy_window_r118.go`, `unified_queue_r73.go`, `backend_wait_queue_r403.go`, `queue_manager.go`, `streaming.go`, `proxy_request*.go`, `llamacpp_transport.go` | "load distribution" behaves differently depending on the route |
| 11 stream writers in the worker, only 3 via `safeStreamWriter`; no "exactly one terminator" guarantee | `cmd/cppworker/handlers_chat.go`, `utils.go` | "tokens went, the answer did not arrive" — possible on any path without a common writer |
| `/v1/*` is hard-bound to `llama_cpp` | `proxy.go:800-807` + `llamacpp_backend_helpers.go:62` | the Ollama pool is unreachable on the OpenAI surface (`503 no llama.cpp backend available`) |
| The `/ollama/*` prefix is normalized only by `LlamaCppRouter` | `llamacpp_router.go:78` vs `ollama_router.go:35` | `/ollama/api/tags` on an Ollama-only cluster is empty |
| `/api/show|copy|push|delete` looked for the model in a field that is not filled in production | `ollama_router.go:130` + `proxy.go:1846` | the request went to a random node or 404 |
| The `proxyRequest` error in admin endpoints was ignored | `ollama_router_admin.go:25,30,35,105,121` | an empty `200` instead of an error — exactly the symptom "the answer did not arrive" |
| `R459` rejected an Ollama candidate ALWAYS (we have no slot window for Ollama in metrics) | `session_move_window_r459.go:44` | a live session never migrated to a live Ollama copy |
| `R470` (reasoning gate) was in the COMMON function, not on the tools path | `handlers_chat.go:1315-1328` | on ordinary `/api/chat`, reasoning models lost the visible answer (OpenWebUI) |

Already fixed in R478 (see CHANGELOG 0.7.237); the rest is the subject of the plan.

## 2. Why this is not "rewrite everything"

The window formulas are already consolidated in one point and covered by tests; tool-call parsers
are DIFFERENT model formats, not duplication; `pkg/types`, `internal/settings`,
`pkg/logger`, i18n are stable. The problem is in **routing and duplication of the request path**,
not in the math.

## 3. Stages (each — a separate commit with a flag and rollback)

First, safety tests (there are none now; **T1 and T5 are done 2026-11-11**,
see below and `debts.ru.md` item 11-star):

- **T1 route matrix** — for (surface 18080/18079, path from
  `/api/chat`, `/ollama/api/chat`, `/v1/chat/completions`, body
  `stream:true|false|absent`, `tools:yes|no`) assert which stages
  were called and that the response format is the same in the absence of `stream`.
- **T2 golden bytes** of NDJSON/SSE for six combinations + "exactly one terminator".
- **T3 window**: table (needed, loaded, requested, active streams, reload) →
  verdict, the same on all paths.
- **T4 queue**: identical `X-Queue-*` and `/queue` on both paths.
- **T5 steward**: every stage R477 has a prod call; `w.(http.Flusher)` only
  in `safe_stream_writer.go`.

### What is already done from the safety tests

- **T5 — stage guard** (`internal/balancer/stage_steward_r477_test.go`): every
  settable stage has a prod point `SetStageR477`; the terminal `done` is
  computed in the trace (R479), not set; the stage is passed as a constant;
  every declared stage is classified; stage names are stable.
  Mutations (remove all `client_write` settings, pass a literal, set
  `done`) fail the test.
- **T1 — route matrix** (`internal/balancer/route_matrix_t1_test.go`):
  - the path decision does NOT depend on the body (`stream:true|false|none`, `tools`): 4 paths ×
    3 cluster compositions × 4 bodies;
  - the `/ollama/api/chat` alias does not change the decision (R479);
  - the type seen by the dispatcher is set by the SURFACE (R112): `/api/*` → "",
    `/v1/*` → llama_cpp, image path → image;
  - the current matrix is recorded: **`/api/chat` and `/api/generate` go
    through the generic path (selectBackend), `/v1/chat/completions` and `/v1/completions` —
    through the handler path (router)**, for any cluster composition. This is the measured
    "two brains": the test fails if the paths unexpectedly converge (then it must be
    updated together with this document), and fails if the decision starts depending
    on the request body.

- **T4 — queue headers** (`internal/balancer/queue_headers_r493.go` +
  `queue_headers_t4_test.go`): the names `X-Queue-*` are declared once, both paths
  (handler llama.cpp and generic) call common setters; literals bypassing this file
  are forbidden by a guard; setter behavior is verified (zero wait/position →
  no header; in 503 — Retry-After, the actual limit, the reason if present).
  Mutations (return literals to proxy.go; remove the setter from admission_queue.go)
  fail the tests.

- **T3 — window table** (`internal/balancer/window_table_t3_test.go`): candidate states
  (unknown / known cold / already needed / exactly / larger)
  versus the migration gate and the queue gate; with equal thresholds the verdicts must
  coincide. Thresholds diverge only by the R480 rule (an active session includes the copy's
  window; an idle one does not), and this is recorded by a separate test.
  Diagnostics (`window_too_small`) is consistent with the gate verdict.
  Mutations: equal window rejected on migration; queue requires strictly more;
  "unknown" is treated as "no model" — all fail.

- **T2 — stream golden bytes** (`internal/balancer/stream_golden_t2_test.go`):
  six combinations (3 surfaces × stream/non-stream), golden bytes and "exactly one
  terminator". The test found a live defect: double `data: [DONE]` on
  `/v1/chat/completions` (the R252 guarantee decided by the last frame of the loop, while the
  upstream marker went unaccounted); fixed by a written-bytes tracker.

What remains of T4 — parity of the `/queue` BODY (position/wait status) on both paths.
R493-12o (2026-11-13) closed the HEADERS: the backend wait queue (the second entry into the
handler path) sets canonical `X-Queue-*` both on refusal and on successful
waiting; previous `X-Backend-Queue-*` are left as aliases, the T4 guard is extended to
them. The `/queue` body still returns different things on different paths.

| Stage | What | Readiness criterion | Flag | Status |
|---|---|---|---|---|
<!-- `LB_WINDOW_UNIFIED` is already in the code (R493-12n). The other flags in the table are
     PLANNED: they are not in the sources, this is checked by scripts/check_docs_claims.py. -->
| 1 | `request_plan.go`: one decision about stream/model/limits in the context | a request without `stream` is identical on all paths | — | **foundation ready 2026-11-16**: inventory of all 8 entry points (table §2) and design `requestPlanR493` — `docs/architecture/request-plan-r493.md`. Established: of the four decisions in the context, two already exist (stream — `streamFlagFromBodyR484`; window — `parsedRequest.NumCtx`, `proxy.go:2229`), limits are decided by no surface (read in 3 places, final clamp — in the worker), `ExtractNumCtxFromBody` is called directly 17 times bypassing `parsedRequest`, the "slot→window→load→Cpp-Ctx" pipeline is duplicated 5 times, and on `/v1/*` the transport decides the upstream response type (`stream_openai_sink_r493.go:240-244`), not the client's `stream`. Migration order: `/v1/chat/completions` first |
| 2 | one body buffer in the context, one limit | body is read ≤1 time; 413 is the same | — | **verified 2026-11-14**: R479/R480 already did this — on each path exactly one read (`parseRequestBody` for generic, `readRequestBodyLimited` for handlers), one limit `LB_MAX_REQUEST_BODY_MB` and one 413 builder (`sendBodyTooLarge`, form by client surface); recorded by `body_single_read_r493_test.go`. Repeated buffering of an already restored body is NOT observed by this method (the counter is at the source) — the limitation of the check is recorded in the test |
| 3 | one `decideWindow()` (R288+R447+R466 inside) | T3 on all paths | `LB_WINDOW_UNIFIED` | **done 2026-11-13 (R493-12n)**, flag default 0 |
| 4 | one `Admitter` behind an interface | T4 | `LB_UNIFIED_ADMISSION` | **done 2026-11-13 (R493-12p)**, flag default 0; 2026-11-15 live soak: the queue accepted all 18 requests, wait 0.54–40.16 s, no 503 |
| 5 | one `runInference()` for chat/generate/OpenAI | R86/R403 parity on three surfaces | `LB_ONE_INFERENCE` | **started 2026-11-13 (R493-12q): R86 parity on `/api/chat`**; a unified transport/stream does not exist yet; 2026-11-15 live soak with flag=1 — no regressions on three surfaces; **2026-11-16 foundation**: `docs/architecture/request-plan-r493.md` §6 — found that the real surface differences are frame format and field names (adapters), and 5 copies of the "slot→window→load→Cpp-Ctx" pipeline (`llamacpp_handlers_inference.go:117/482/736/912/1157`), 4 SSE loops and R258 auto-stream are history and subject to consolidation |
| 6 | one stream pipeline, hijack as inner-writer | T2 byte-for-byte | `LB_STREAM_PIPE` | **started 2026-11-13 (R493-12r): one frame sink (rule, counter, flush) + NDJSON and hijack-SSE on it, T2 byte-for-byte; 2026-11-14: one decision per line for both /v1 SSE loops (`stream_line_plan_r493.go`) + golden bytes of the hijack path, then ONE loop and the transport decision in the sink (`stream_openai_sink_r493.go`); 2026-11-15: live soak of four flags — 18/18 200, exactly one terminator per stream; NDJSON/auto-stream/preflight and the worker remain |
| 7 | worker: all writers via `safeStreamWriter`, one terminator, summary on all surfaces | T5 | `CPPWORKER_STREAM_SAFE` | **done 2026-11-15**: all ten inference/SSE writers go through one `safeStreamWriter` (seven were migrated by this step, three already used it); the flag is NOT introduced — client bytes do not change (golden + contract tests), rollback = `git revert` of one commit. Model-load progress streams and the diagnostic probe are deliberately left out (rationale — in the stage 7 section) |
| 8 | remove dead code (`executeWithFallback`, `acquireSlotWithRetry`, `bindSession`, `SetQueueManagerProxy`, duplicate `/health`) | tests green | — | **done 2026-11-15**: three items from the list were already removed earlier, two turned out not dead (see the stage 8 section); found by tool and removed 5 functions + 1 type |

Rollback of any stage — remove the flag or `git revert` of one commit; data do not
migrate.

### Stage 3 done (R493-12n, 2026-11-13): what exactly is in it and what is not

Done (`internal/balancer/window_decision_r493.go`,
`window_decision_paths_r493.go`):

- `decideWindowR493` — a pure function: input numbers and facts, output a
  verdict kind (`noop` / `serve` / `defer` / `grow` / `refuse`) with a target, repeat
  time and reason. Inside — R288, R447, R466, R385 and the rule "the window never
  shrinks" (R493-12h). Cluster, metrics and HTTP are not needed by it.
- The verdict became ONE in kind on all paths: the path difference is the INPUT
  (`GrowBlockedBy`: growth switch, donor role), not a second rule set.
  "Who presses the reload button" remained with the path: a non-streaming request
  gives reload to the preflight engine (it can choose a free node instead of
  reloading), a streaming one reloads itself and answers 503+Retry-After.
- All entry points call it: guard before the admission queue (`growthVerdictR301`),
  transport preflight entry (`growthDeferR299`), R385 growth plan
  (`streamGrowthPlanR385` — with a unified decision the target comes from the verdict, a second
  calculation does not run).
- Flag `LB_WINDOW_UNIFIED` (hot setting, group `nctx`): `0` —
  historical behavior (default), `1` — unified decision, `2` — "shadow":
  the unified one is computed and divergences from the historical one are written as a WARN line
  `R493-12n shadow divergence`, behavior remains historical.
- T3 on all paths: `window_decision_t3_r493_test.go` — the "input →
  verdict" table, entry parity (difference only `GrowBlockedBy`), verdict-kind parity on
  three paths, rollback at `0` (verdict equals the historical one), "shadow" at `2`.
  Mutations (remove R288 / R447 / R466 / path capability / target alignment /
  prohibition "non-streaming path prescribes 503") fail the tests — verified.

What is NOT in the stage (these are next stages, not "done"): a common `Admitter` (4),
common `runInference` (5), common stream pipeline (6). The preflight engine still
calculates the concrete load window itself (`DecidePreflight` → `reloadTargetForState`):
the unified decision names the VERDICT KIND and the growth target on a stream, while load planning
on a node remained with the engine. This is a deliberate stage boundary: it allows
turning on the unified decision without rewriting the load scheduler.

### Stage 4 done (R493-12p, 2026-11-13): one entry into the queue

Done (`internal/balancer/admission_admitter_r493.go`):

- The `Admitter` interface — the only entrance "give a backend or say why not" — and
  TWO implementations that already existed: `unified-admission` (unified
  admission queue, generic-path reference: sessions, backpressure, slot leasing,
  max budget(`LB_ADMISSION_WAIT_SEC`, `LB_AUTO_LOAD_WAIT_SEC`)) and `probe-wait`
  (historical queue waiting for a backend to APPEAR, R403: FIFO by model, budget
  `LB_BACKEND_WAIT_SEC`). The wait outcome is ONE set of fields
  (`BackendID`/`Lease`/`Waited`/`Position`/`Budget`/`Queued`/`Err`), so the
  transport (503, headers, log) is the same on both paths.
- The handler path (`waitForLlamaCppBackendR403`) gets its mechanism from
  `admitterForR493`: with flag 0 — historical `probe-wait` (behavior does not
  change), with 1 — enters the unified queue (common budget, fairness by
  sessions, one visibility).
- T4 is closed by body: waiters on the handler path are VISIBLE in `/api/v1/queue/stats`
  with a `backend_wait` block (`waiting`, `by_model`, `wait_max_sec`, `unified`) —
  before they were visible to the operator nowhere except the log, and a request "hanging"
  120 s waiting for a backend looked like "queue is empty, nothing is happening".
- Tests: `admission_admitter_t4_r493_test.go` — mechanism choice by flag and by
  probe presence, contract of both implementations (instant backend, disabled
  wait, absent probe), visibility in `/queue` (including `unified=true`
  with flag 1), budget difference as the ONLY difference of paths. Mutations
  (ignore the flag; remove the block from `/queue`; count a disabled wait as
  success) fail the tests — verified.
- Full `./internal/balancer` is green with `LB_UNIFIED_ADMISSION` = 0 and 1.

What is NOT in the stage: a "shadow" mode (deliberately: waiting occupies a slot and changes
state, "compute in shadow" is impossible — checked by tests and the stand); the handler path
with flag 1 enters the unified queue WITHOUT the request window in candidates
(copy selection under the window remains downstream: preflight/R459/R385), and path budgets
are still read from different variables — bringing them to one knob is
a separate operator decision, not code.

### Stage 5 started (R493-12q, 2026-11-13): R86 parity on `/api/chat`

Done (`internal/balancer/one_inference_r493.go`):

- `chooseGenericImageToolR493` — ONE decision "to declare the image tool in
  this body" for the generic path: surface (`/api/chat`), tool target
  (`imageToolDecision`), inject mode (R141: in auto only clients with `tools[]`)
  and the injector itself — the same `injectImageToolOllama` as on `/ollama/api/chat`;
- `genericImageToolLoopR493` — execution of the call by the SAME loop
  (`runImageToolLoopOllama`) as on the handler path. Three outcomes are named explicitly: the answer
  is written; the tool is declared but the loop failed → the ordinary path with the
  DECLARED body (like the handler path); the tool was not declared → the body is unchanged.
  Header `X-Image-Tool` is set only when an executor exists — otherwise it
  would promise a tool that will not be in this request;
- connection — one point on the generic path (`proxyRequest`, before transport
  selection, only for llama_cpp);
- flag `LB_ONE_INFERENCE` (hot setting, group `surface`): 0 — historical
  behavior (default), 1 — R86 parity on `/api/chat`;
- tests: `one_inference_r493_test.go` — gate by flag/surface/inject mode,
  parity by FACT (generic and handler declare the same names on
  one body), a header without an executor is not set, the declared body survives
  a failure of the first loop step. Mutations (remove the flag check; remove the
  surface check; remove the header) fail the tests. Full `./internal/balancer`
  is green with `LB_ONE_INFERENCE` = 0 and 1.

### Stage 6 started (R493-12r, 2026-11-13): one stream sink

Done (`internal/balancer/stream_sink_r493.go`):

- interface `streamSinkR493` — "write a line to the client" — with ONE set of frame
  rules: the newline is added by the sink (`WriteLine`), the byte counter — also the sink
  (`Written()`), flush — in one point; the sign "terminator sent" —
  `TerminatorSent`/`NoteTerminator` (a fact about the stream, not about a loop variable — on
  this divergence R252 appended a second `data: [DONE]`);
- two implementations that already existed in the code: `plainStreamSinkR493` (ordinary
  `http.ResponseWriter`) and `hijackStreamSinkR493` (raw connection after
  `Hijack()`). The loop no longer knows where it writes;
- the NDJSON loop `proxyRequestLlamaCpp` writes via `writeClientLineR493`: one
  write point instead of two (`fmt.Fprintf` + `bytesForwarded.Add` + `Flush` in two
  places), the summary counter is taken from the DIFFERENCE of `Written()`, not from a loop variable;
- flag `LB_STREAM_PIPE` (hot setting, group `streaming`): 0 — historical
  behavior (default), 1 — the sink;
- tests: `stream_sink_r493_test.go` — frame contract (one write, newline,
  flush, counter), terminator as a sink fact, empty sink without panic,
  identical frame shape in both implementations and **T2 byte-for-byte**: enabling the flag does not
  change a single byte to the client in all six T2 combinations (durations
  are normalized by the same helper as in golden). Mutations (forget flush; do not
  add a newline; do not maintain the counter) fail the tests. Full
  `./internal/balancer` is green with `LB_STREAM_PIPE` = 0 and 1 (173 s each).

**Continuation (2026-11-13, same stage): hijack-SSE loop on the same sink.**
The sink got `WriteFrame` — transport framing became its business: an ordinary
ResponseWriter writes as-is, the hijack sink wraps itself in a chunked frame (R32 #16)
and flushes. Six write points of the hijack loop (heartbeat, frames, terminator,
finalization) were consolidated into two helpers `writeFrameR493`/`writeKeepaliveR493`; with flag
0 they call the previous `writeChunkedFrame/String`. Parity is verified BYTE-FOR-BYTE:
`TestR493r_HijackFrameMatchesLegacyChunkWriter` compares sink frames with the
historical writer, `TestR493r_HijackSinkOwnsTransportFraming` — that the counter
counts payload bytes without framing. Mutations (do not write the trailing CRLF; do not
maintain the counter) fail the tests.

**The third loop (OpenAI SSE without hijack) was already "single-line" — this is recorded
by a guard.** It writes via `sseDoneTrackerR252` (`tw.Write`), which writes,
counts and flushes itself; next to it remained FIVE repeated
`if canFlush { flusher.Flush() }` — a second set of flush rules over the same
writer. They were removed (flush lives in the tracker), and guard
`stream_single_write_steward_r493_test.go` forbids the appearance of direct writing
(`w.Write`/`fmt.Fprintf(w,`/`flusher.Flush()`) in the streaming part of the loop — and the
same for the hijack loop (only `writeFrameR493`). The first version of the guard caught
the substring `w.Write(` inside `tw.Write(` — that is, the permitted write itself;
fixed by a regex, and this is recorded in the test itself.

**The fourth step (2026-11-14): the loops THEMSELVES are consolidated — one decision per line.**
Before this, each of the two /v1 SSE loops had its own copy of the rule "what the client sees",
and the divergence was not cosmetic: an upstream error frame closed the stream
ONLY on the hijack path (R294), so a client without `Hijack` (HTTP/2, wrapped
writer) received the cause and kept waiting for EOF. Now
`internal/balancer/stream_line_plan_r493.go` is the only place where the set of
frames per upstream line is decided: reasoning filter (R243/R256), tool-call form normalization
and argument repair (R186/R254), held finish (R261), SSE event boundary
(R277), closure on an error frame (R294). Transport differences are reduced
to one parameter: on chunked transport empty separator lines are not written
(Round 35e), and the event boundary is appended to the frame (Round 32 #17); on ordinary —
the empty line is written as-is. The stream tail (held finish, empty-answer explanation)
is emitted by `finalizeStreamFramesR493` — also one place.

A network that was NOT there before: T2 golden bytes run through
`httptest.NewRecorder()`, and such a writer does not implement `http.Hijacker` — which means all
six T2 combinations went through the legacy loop, and the main live /v1 path (hijack) had no
byte-for-byte contract at all. Added `stream_hijack_golden_t2_r493_test.go`: raw
TCP, its own chunked-frame parsing, and the check "the test really goes through the hijack branch" —
hijack closes the connection itself, legacy would leave keep-alive. Mutations (remove
the synthetic `[DONE]`; remove the chunked terminator; write empty lines as frames)
fail these tests.

Guard `TestR493r_StreamLinePlanIsTheOnlyDecisionPoint` forbids returning into either of
the two loops its own copy of the rule (filter, normalization, held finish,
boundary, error frame, `finalizeFrames`) — verified by mutation: a returned call
`filterAssistantEgressForClient` in the legacy loop fails the guard.

**The fifth step (2026-11-14): one loop and the transport decision — in the sink.**
`proxyRequestOpenAIStreaming` no longer checks `w.(http.Hijacker)`: the transport
opens the sink (`openOpenAIStreamSinkR493`), and it also writes the response headers
(chunked+`Connection: close`+`X-Accel-Buffering` for interception; a copy of upstream headers
and `WriteHeader` for an ordinary writer). The loop became ONE —
`runOpenAISSEStreamR493`, transport diffs reduced to a set of closures
(`sseStreamRunR493`): where to write the frame, how to send keepalive, how to guarantee the
terminator, how to cancel generation, how to catch client departure. At the same time two diverged
branches were closed: the silence watchdog (R297/R298) and the cancel-generation order (R344)
now act on BOTH transports, not only hijack.

Cost and guards: the chunked terminator (`0\r\n\r\n`) on any outcome became the
transport's responsibility (`openedStreamSinkR493.close`) — during the merger it was first
lost, and this was caught by golden tests of the hijack path (EOF instead of frames). The guarantee
"exactly one `[DONE]`" is decided by the fact of writing through the sink
(`TerminatorSent`/`NoteTerminator`, the plan marks the terminator), not by the last
frame: upstream sends an empty separator line after `[DONE]`, and the "by last" decision
appended a second one — T2 caught this on the first run (class R252).

Flag `LB_STREAM_PIPE` remained alive, but its scope narrowed: it switches the sink
only on the NDJSON path (`/api/chat`); the SSE path `/v1` always goes through the sink, and this is
safe because client bytes did not change (golden tests + live before/after measurement). This is recorded
in the setting description too, so the flag does not look "dead".

**The sixth step (2026-11-14): R258 auto-stream on the same decision.**
`streamUpstreamSSEToClient` (clients with `stream:false`, but `Accept: text/event-stream`)
was the FOURTH copy of the rule and managed to diverge from the main path: it did not normalize
the tool_call form (R186 — Cline/Continue did not glue call fragments) and did not close the stream
on an upstream error frame (R294 — the client waited for end of stream). Migrated to
`planStreamLineR493` + `finalizeStreamFramesR493` + the common frame sink; bytes
of an ordinary stream did not change (golden test of this step), both parities obtained.
Guard `TestR493r_StreamLinePlanIsTheOnlyDecisionPoint` now covers this
loop too, so a fifth copy cannot silently appear.

**The seventh step (2026-11-14): the "no silent emptiness" contract on adapters.**
Anthropic adapters (`forwardOpenAISSEToAnthropic`) and Responses
(`forwardOpenAISSEToResponses`) are TRANSLATORS (OpenAI-SSE → their protocol), so the
common frame plan does not apply to them: frames are different. But the R261 contract ("the answer went
entirely into reasoning — the client gets an explanation, not an empty block") did not work on them:
`reasoning_content` was discarded, and the client got an empty text block without
an explanation. Now both adapters count reasoning and visible text characters and
emit `emptyAnswerNotice(...)` (the same text as on the main path) before closing
the stream; on error the explanation is suppressed to avoid duplicating the cause.
Tests: `anthropic_responses_empty_answer_r493_test.go` (4 cases: emptiness → there is
an explanation; a normal answer → there is NO explanation, text preserved) — written before the fix and
failing. Mutations (remove the explanation output in each adapter) fail their tests.

**The eighth step (2026-11-15): live soak of FOUR flags at once.**
Separate steps were verified by tests and one at a time, but the four flags enabled
TOGETHER (`LB_WINDOW_UNIFIED`, `LB_UNIFIED_ADMISSION`, `LB_STREAM_PIPE`,
`LB_ONE_INFERENCE`) had never worked on the stand before. The script —
`scripts/soak-unified-r493.ps1` (turns flags on, runs load, checks
invariants, returns flags to the initial state even on failure).

Run conditions: 2 rounds × 3 parallel clients × 3 surfaces
(`/api/chat` stream, `/api/chat` non-stream + tool, `/v1/chat/completions`
SSE) = 18 requests; the worker was restarted BEFORE the run, so round 1 goes to a
cold model, round 2 — to a warm one.

| What | Number |
|---|---|
| HTTP 200 | **18 of 18** (not a single 503, `error` lines in logs during the run — 0) |
| Cold round (9 requests) | 37.05–40.80 s; slot wait 3.17–40.16 s |
| First request after start | 37.05 s, of which windows 37.04/37.04 s (load+prompt+eval == total) |
| Hot round (9 requests) | 0.76–4.55 s; slot wait 0.54–3.87 s |
| NDJSON `/api/chat` | exactly one `"done":true` and it is last, 18 lines per stream, broken 0 |
| SSE `/v1/chat/completions` | exactly one `data: [DONE]` and it is last, 8 chunks, `finish_reason=stop`, empty answers 0 |
| Tool (non-stream) | `tool_calls=1`, `get_weather {"city":"Москва"}`, `done_reason=tool_calls` in all 6 |
| Sum of window segments | matches `total_duration` in all 6 streams to <1 ms |
| Tokens/s | 34.9 (first, cold) → 50.2–55.8 (hot) |

Independent verification: run bodies/headers are parsed by a SECOND parser (Python),
not the one that wrote the report — 0 violations. Logs: balancer 507 info / 20 warn,
worker 145 info / 0 warn; alarming lines are only of three known kinds —
`force rebalance failed, queueing request` ×10 (with `load_ratio=1` the request goes
into the admission queue, which is the normal path), `autotune: kv-cache change
suppressed (R416)` ×7 (the model profile pins `q8_0`), `no available backends
with exclusions` ×1 (self-limited: `suppressed_since_last=56` out of 60 s).

Be careful with conclusions the run does NOT provide: the stand — one worker and one model,
there was no layout across two nodes or RPC version mixing (the R115/R486 gate with a live OLD
donor is still unverified); 37 s of cold load versus 48.9 s in the 2026-11-15 morning soak —
this is not a code difference but the OS page cache (the GGUF was already in memory after previous
runs); 3 clients are not a load profile, so p95 numbers and "throughput" are not claimed here.

A TOOL defect found along the way (not a stand defect): the first version of the soak wrote
bodies to stdout instead of `-o`, because `Start-Process -ArgumentList` joins
arguments with a space and does not quote them — `-H "Content-Type: application/json"`
fell apart into `-H Content-Type:` and a SECOND URL `application/json`; `-o` went to the
first (broken) address, and `-w` was printed twice (`000;...` before the body and the code
after). Externally it looked like "curl ignored `-o`", and analysis of such a
log could yield a false conclusion about the stand. Now the script quotes all arguments,
reads the body only from `.out` (no file → FAIL, not "empty answer") and
compares the code from `-w` with the code in headers.

**The ninth step (2026-11-15): `preflight_stream_dialog.go` — not a fifth copy of the decision.**
There remained a file that looked like another stream loop (663 lines, its own
chunked response, its own keepalive, its own closing frames). The analysis showed otherwise: it does NOT
build frames from tokens, but proxies upstream bytes through itself (self-proxy) —
the client receives a live stream while the model reloads for the needed window. Its
own part is transport: manual chunked on a hijacked connection,
keepalive in the reload window, terminator by the last written line (the sink counter is unavailable to it: it does not see
the decision, it sees bytes).

Therefore applying `planStreamLineR493` to it is impossible — it would create a second loop with
its own decision. But one copy of the rule was in it after all: `writeEgressFinalizeFrames`
itself called `egress.finalizeFrames()` and itself set the SSE event boundary (R277) —
the same as the common `finalizeStreamFramesR493` does. Now closing frames of the output and
the boundary are taken from the common place, and only "write a frame and remember the last one" remains
in the file. Guard `preflight_dialog_frames_r493_test.go` fails the check
if a copy returns (verified by mutation), and forbids the dialog to call
`planStreamLineR493` — so it does not turn into another loop.
**What is STILL NOT in stage 6:** more than one stream loop remains in the balancer —
NDJSON (`proxyRequestLlamaCpp`), auto-stream (R258), dialog preflight
(`preflight_stream_dialog.go`), Anthropic/Responses adapters; they write through the same
sink and the same terminator tracker, but their own DECISION per line is still their own (NDJSON has a different
frame format — a JSON line, not an SSE frame).

### Stage 7 done (2026-11-15): one stream writer in the worker

`safeStreamWriter` appeared back in 2026-08 and was the answer to the complaint "the answer was cut off
without any error". But only three handlers got it
(`writeChatStreamResponse`, `writeChatStreamResponseWithTools`,
`writeOpenAIChatStream`), while the other nine wrote directly
`fmt.Fprintf(w, ...)` and ignored the write result. Cost: a client break at
`/api/generate`, `/api/ollama/generate`, `/v1/completions`, both image branches and
two static SSE branches got into neither `/api/v1/cppworker/debug/last-stream`,
nor `RecordStreamBreak` (NaN-healer of adaptive loading), nor the log — that is,
exactly the class the writer was made for remained uncovered on SEVEN of ten paths.

**What was done:** one writer-creation point (`newStreamWriterR493` in
`safe_stream_writer.go`) — it checks for `http.Flusher`, sets headers through the writer itself (not directly
in `http.ResponseWriter`, otherwise the byte accounting would diverge from what was sent) and accepts
`contentType` (`text/event-stream` / `application/x-ndjson`). Migrated to it:
`writeToolCallsStream`, `writeStaticTextStream`, `writeOpenAICompletionStream`,
`writeOllamaStream`, `writeStreamResponse`, `writeChatNDJSONFromResult`,
`writeOpenAISSEFromResult`, `writeOpenAIChatStream` (its SECOND writer creation lower in
the code was removed — along with it the direct write `: prefill_started_at` bypassing the writer).
Two copies of the usage chunk (`writeOpenAIUsageChunk` and `emitOpenAIUsageChunkSafe`)
were consolidated into one. Result: ten stream writers, one creation point, one accounting
of bytes/errors/breaks.

**What this does not change:** frame bytes. All contract tests (`R216`, `R219`
writer matrix, `empty_stream_response`, `streaming_byte_format`) passed without
expectation changes. One observable difference exists and is recorded honestly: the image branch of
NDJSON (`writeChatNDJSONFromResult`) got `Cache-Control: no-cache` and
`Connection: keep-alive`, like the main NDJSON path; before they were absent, and a proxy
could buffer the stream. Frame body is the same.

**Deliberately NOT migrated** (and why):
- `handlers_model_sse.go` — model LOAD progress, not inference: the client
  closes such a stream normally (left the page), and marking it a "break" with
  `warn` in the log and `RecordStreamBreak` would be a false signal;
- `handlers_link_probe.go` — a diagnostic bandwidth probe (raw bytes, not SSE),
  the write error is already checked and breaks the loop;
- `writeJSON`/metrics — not a stream.

**Flag `CPPWORKER_STREAM_SAFE` was not introduced.** Reason: the stage does not change client
behavior (proven by contract tests), so a second "as before" path forever would cost more
than rolling back one commit. Rollback — `git revert`.

**Tests (written BEFORE the fix, failing):** `stream_unified_writer_r493_test.go`
(direct calls of static writers + control "without Flusher we write nothing" and
"there is no false break"), `stream_unified_writer_r493_inference_test.go` (live HTTP:
`/api/generate`, `/api/ollama/generate`, `/v1/completions`, `/v1/chat/completions`
through a ResponseWriter wrapper that returns "broken pipe" after N bytes;
checked that the snapshot is recorded with the name of the required writer). Mutation "the writer
ignores the write error" (exactly the old behavior) fails all six tests —
verified.

### Stage 8 done (2026-11-15): dead code — by tool, not by the old list

**The list in the table turned out to be outdated by four items out of five.**
`executeWithFallback`, `acquireSlotWithRetry` and `bindSession` are already
absent from the code (`bindSession` removed in P2-14/R479 — this is recorded in
`session_handler_test.go`). `SetQueueManagerProxy` is not dead: it is
defined ONLY in test files (`internal/balancer/queue_seam_test.go:19`) and
guarded by `queue_seam_steward_p2_14_test.go` — this is a test seam that
must not appear in production, not dead code. `/health` in
`proxy.go:1191` is not a duplicate route, but a proxy to the backend next to
`/api/v1/health` of the balancer.

**How they searched.** `golang.org/x/tools/cmd/deadcode` — and necessarily over ALL
binaries at once:

```bash
go run golang.org/x/tools/cmd/deadcode@latest -tags llama_stub \
  ./cmd/agent ./cmd/balancer ./cmd/cppworker ./cmd/rpcworker ./cmd/sdworker ./cmd/test_auto_continue
```

A run over two binaries (`balancer` + `cppworker`) gave **496** lines — and this is a
trap: the vast majority of "unreachable" are only from the point of view of two mains,
while in fact they are called from `cmd/agent`, `cmd/rpcworker`, etc. Over all binaries —
**436**. The difference of 60 lines is exactly those functions that are easy to delete
"by report" and break another binary's build. Recorded so as not to repeat it.

**What was deleted (unique with zero references across the whole repository, including tests):**

| File | Function | Why dead |
|---|---|---|
| `cmd/cppworker/reasoning_content.go` | `openThinkTagLegacy` | wrapper around `openThinkTag`, no calls |
| `internal/balancer/llamacpp_backend_helpers.go` | `newCppWorkerLastKnown` + `type cppWorkerLastKnown` | constructor and type remained from embedded initialization; `lastKnownModels`/`lastKnownModelsMu` lives |
| `internal/balancer/llamacpp_transport_nonstream.go` | `minLenInt` | helper without calls |
| `internal/balancer/placement.go` | `itoaR74` | wrapper of `strconv.Itoa` without calls |
| `internal/balancer/preflight_nctx.go` | `preflightDecisionFromCfg` | the decision now lives in the window verdict (`decideWindowR493`) |

**What was NOT deleted and why:** the remaining 231 top-level functions are also
"unreachable from main", but they have calls — from tests. This is not dead code, but
test helpers (example: `ResetXForTest`); deleting them would break tests
that use them. The check was strict: for each function, mentions across the WHOLE repository
(including `_test.go`) were counted, and only those with exactly one — the definition itself — were deleted.
Methods (with a dot in the name) were not deleted at all: a method may implement an interface and be called through it.

**How to verify that deletion is safe:** `go build ./... -tags llama_stub`,
`go vet`, `go test -tags llama_stub ./cmd/cppworker ./internal/balancer` — all
three are green after the fix.
**What still is NOT in stage 7:** a single terminator and a summary "on all surfaces"
as ONE code — handlers still write terminators themselves (exactly one, but
with their own hands), and `stats_windows` summaries live on two implementations (this is already
a remainder of stage 5).

**What still is NOT in stage 5 (a remainder, not "done"):** a unified `runInference()` —
the transport (SSE→NDJSON, non-stream, `stats_windows` summaries) still lives
in two implementations; R403 parity on `/api/chat` is achieved because the generic path
is already in the unified admission queue (stage 4), not by common code with the handler path;
`/api/generate` does not get the image tool — it does not exist on the handler path either.



## 4. Verification on two stands (one checklist per stage)

- **9B / partial offload:** a long prefill (>60 s) + heartbeat; a request without the
  `stream` field; a tool-call over three turns; cancellation in the queue; an answer longer than 120 s.
- **A10 / 27B:** two model copies (copy selection under the window, R118.5; migration R459);
  reload for the window (R385); refusal by memory with numbers; four parallel clients.
- Artifacts per stage: `request trace` by `request_id` on three surfaces,
  `recent_failures`, `X-Queue-*`/`X-Backend-ID`, a byte diff of the old/new response.

## 5. What is not in the code yet

- not a single metric with a stage label (only log lines);
- a test recording which internal path serves `/api/chat` versus
  `/v1/chat/completions` (that is why the divergence lives);
- a common queue/selector/transport interface;
- a body limit on the generic path.
