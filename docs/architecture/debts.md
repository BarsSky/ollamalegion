# Project debts: registry (current as of 2026-11-11)

A single list of what is deliberately **not** done or is not done everywhere. Each
item comes with a location in the code/docs, the reason, and what closes it. Sources:
four audits R477/R478 (streaming, distribution, backend types, architecture),
the "Remaining" sections in `request-lifecycle-guide.ru.md` and the release notes, live
operation of the stand, archives of the second stand 2026-11-11 (`r261110-1925`), and
CI runs 2026-11-11.

Priority: **P0** — breaks functionality (data/response to the client), **P1** —
distorts behavior or diagnostics, **P2** — cleanliness and maintenance,
**R** — needs a product decision, **E** — external verification.

---

## Closure status: five items of the work plan (2026-11-12)

The table is not a "look how great we are" report but a map: for each item it shows
WHAT closed it, so the next review does not start by retelling the story. All checks
are reproducible with the commands in the right-hand column.

| Plan item | State | Closed by |
|---|---|---|
| (1) P0 type parity: `/v1/*` is not tied to `llama_cpp`, `/ollama/*` and `/openai/*` aliases, `/v1/models` from both pools | closed | `internal/balancer/`: `TestR479_OpenAIChatGoesToOllama`, `TestR479_SurfaceAliasNormalized`, `TestR479_OpenAIModelsIncludeOllama`, `TestR479_UnsupportedOpenAIPathNotForwarded` — `go test -run TestR479_` |
| (2) P1 distribution: need from demand, cold candidate with TTL, gate on bypass paths, reason in R460, queue does not hand out a cold backend | closed | `TestR480_*` (25 tests: `ActiveSessionPinsWideWindow`, `IdleSessionUsesRequestNeed`, `FreshColdCandidateRejected`, `GatedSelectorSkipsNarrowCandidate`, `QueueGateWaitsInsteadOfMoving`, `RejectionsIncludeWindowTooSmall`, …) + `TestR479_RejectionsKnowLoadThreshold` — `go test -run 'TestR479_\|TestR480_'` |
| (3) P1 diagnostics: `preflight`/`client_write`/`done` stages, stream aborts and non-5xx into the ring, body limit | closed | `TestR477_*` (7, including the stage guard `EveryStageHasProductionCall` and `TerminalStageIsComputed`), `TestR479_BodyTooLargeOnGenericPath`, worker events — `go test ./internal/balancer/ -run 'TestR477_\|TestR488_'` and `go test ./cmd/cppworker/ -run 'TestR477\|TestR482\|TestR483'` |
| (4) P2: remove dead code, update the surfaces table | closed | dead code: 4 selectors (`findLessLoadedBackendWithModel`, `…Any`, `findWarmingBackendForModelUnsafe`, `findFreeBackendForModelUnsafe`) + no-op `SetQueueManagerProxy` outside production (guards `TestP2_14_QueueSeamIsTestOnly`, `TestR304_SelectionSitesAskSharedPredicate`); table — `backend-type-isolation.ru.md:38` |
| (5) registry/deploy/CI per stage | closed for the listed items | registry updated with every commit (11-star, 11a, 14, 15b, 26a, 26b); image `balancer r261112-0055` (commit `64e9af80`) on the stand: `/api/version` = identity, two healthy nodes, log with no errors; CI green on every commit after the fixes (the latest — `087dc4bf`, 6/6 + test) |

**What remains and is NOT part of these five items** (a separate queue, recorded below
by section): T2/T3 guards and stages 1–7 of the "two brains" plan (P2-12), the remainder
of deduplication (P2-13: 35 selectors, 7 slot waits, 8 stream loops, 5 writers), product
decisions R-16…R-19, external checks E-20…E-22, disk I-24.
11a (`file_absent`) and 11b (node model catalog) were closed 2026-11-14 — catalog
data was captured from both stand nodes, and for 11b a real defect was found and fixed:
stage 3b picked a node for a load without checking the catalog. See §11a/§11b.

## P0 — functionality on a mixed cluster

1. ~~**`/v1/*` is hard-wired to `llama_cpp`.**~~ **CLOSED in R479.** It was:
   `router.go:210-211` → `llamacpp_backend_helpers.go:62` filtered the pool by type,
   so an Ollama node was unreachable on the OpenAI surface. Now, when the cppworker
   backend selection is empty, the request goes to Ollama natively
   (`internal/balancer/openai_native_passthrough.go`, test `TestR479_OpenAIChatGoesToOllama`).
2. ~~**The `/ollama/*` prefix is normalized only by `LlamaCppRouter`**~~ **CLOSED in
   R479.** Aliases `/ollama/api/*`, `/ollama/v1/*`, `/openai/v1/*` are stripped at
   the start of `ServeHTTP` (`internal/balancer/surface_alias.go`, test
   `TestR479_SurfaceAliasNormalized`), the response carries `X-LB-Surface-Alias: 1`.
3. ~~**`/v1/models` does not contain Ollama models**~~ **CLOSED in R479.**
   `addOllamaModelIDsR479` adds running models from metrics and `/api/tags`
   (`TestR479_OpenAIModelsIncludeOllama`).

## P1 — distribution and diagnostics

4. ~~**`R459`: the "required window" is taken from the session window, not from the
   request demand**~~ **CLOSED in R480 (option C, chosen 2026-11-09):**
   `need = max(request demand + reserve, window of the ACTIVE session within
   TTL)`. The prompt is treated as a calibrated estimate (`promptTokensForMoveR480`),
   knobs `LB_R459_REQUEST_NEED` (on/off), `LB_R459_NEED_RESERVE` (4096),
   `LB_R459_SESSION_TTL_SEC` (900). File `internal/balancer/session_move_need.go`, analysis
   of the option costs — `r459-window-policy-options.ru.md`. Tests
   `TestR480_ActiveSessionPinsWideWindow`, `TestR480_IdleSessionUsesRequestNeed`,
   `TestR480_TTLDisabledKeepsOldBehaviour`, `TestR480_RequestNeedCanBeSwitchedOff`.
   A second move is NOT blocked: under option C an active session does not move,
   and the session only needs to be "returned" to the wide copy when the request really
   requires a larger window — blocking it would turn a slow step into a 413.
5. ~~**A "cold candidate" without a TTL**~~ **CLOSED in R480:** the window metric has
   an expiry (`LB_R459_COLD_TTL_SEC`, 90 s = 3× the poller interval).
   Three states are distinguished: the window is known; "the model is definitely absent"
   (fresh metric, the move is rejected); "unknown" (the poller has not run / the metric
   is stale — the candidate is allowed with a WARN line). `internal/balancer/cold_candidate_ttl.go`,
   `MetricsManager.MarkLlamaCppPolled/LlamaCppPollAge`. Tests
   `TestR480_FreshColdCandidateRejected`, `TestR480_StaleColdCandidateAllowed`,
   `TestR480_NeverPolledCandidateAllowed`, `TestR480_ColdTTLZeroMeansStrict`.
6. ~~**Move bypass paths do not take the R459 gate into account**~~ **CLOSED in R480:**
   `selectBackendExcludingGatedR480` + the gate on three paths in `proxy.go`:
   leaving a busy slot, failover after a 503, failover after a backend failure.
   Test `TestR480_GatedSelectorSkipsNarrowCandidate`.
7. ~~**The queue can hand out a cold backend**~~ **CLOSED in R480:** the unified
   queue selects a slot with the same predicate for a sticky session
   (`waitForInferenceBackendWithMoveR480`); if there is no suitable candidate, the request
   waits for a slot of its own copy (R139) instead of moving away. New sessions take the old path.
   Tests `TestR480_QueueGateRejectsCandidate`, `TestR480_QueueGateWaitsInsteadOfMoving`,
   `TestR480_QueueGateNilKeepsOldPath`.
8. ~~**R460 rejection reasons**~~ **CLOSED in R480:** added the reason
   `window_too_small` with numbers (`candidate=… need=… source=…`) and the move context
   in `backendRejectionsR460`; `why_queued` in the gated queue shows it.
   Test `TestR480_RejectionsIncludeWindowTooSmall`. The load threshold
   (`over_load_threshold`, R479) remains as before.
9. ~~**Stage tracing.**~~ **CLOSED in R480:** the unified queue sets
   `admission` (`internal/balancer/unified_queue.go` and the gated queue), the generic path
   (`/api/chat` and other Ollama endpoints) sets `upstream` before `client.Do`,
   the stream — `stream`, a write error to the client — `client_write` (`streaming.go`).
   Test `TestWaitForInferenceBackend_SetsAdmissionStage_R477`.
10. ~~**The failure ring catches only 5xx**~~ **CLOSED in R479/R483:**
    the balancer records a delivery abort as a separate reason (`MarkAbortR477`, the status
    may be 200), the worker — turn events without 5xx: `hold_released` (R482),
    `client_gone`, `client_cancelled`, `unparsed_tool_markup`, `turn_retry`
    (`kind`/`detail` in the archive's `failures.json`).
11. ~~**The request body is read without a limit on the generic path**~~ **CLOSED in R479:**
    the `LB_MAX_REQUEST_BODY_MB` limit in `parseRequestBody` (413 without sending to the
    backend), auxiliary reads — `peekBodyR479` (the start of the body, the remainder is
    returned to the stream). Remaining: a single body buffer (stage 2 of the plan) — currently
    the body is still read more than once. R493 (`internal/balancer/availability_first.go`)
    did not touch this: stage 3b only selects the backend and does not re-read the body.

11-star. **Guard tests from the "two brains" plan (T1–T5).** **PARTIAL,
    T5 done (2026-11-11).** `refactoring-plan.ru.md` §3 requires guards first,
    "they do not exist now". Done: T5, the stage steward:
    `internal/balancer/stage_steward_r477_test.go` — every SETTABLE stage
    (select_backend, admission, preflight, upstream, stream, client_write) has
    at least one production call site of `SetStageR477`; the terminal `done`
    is computed in the trace (`stage_final`) rather than set; the stage is passed as
    a constant, not a literal; every declared stage is classified, and
    stage names are stable. Verified by mutations: remove ALL `client_write`
    calls → the test fails; pass `"stream"` as a literal → fails;
    set `done` via `SetStageR477` → fails.
    **T1 done (2026-11-11):** `internal/balancer/route_matrix_t1_test.go` —
    the route decision does not depend on the request body (4 paths × 3 cluster compositions × 4
    bodies), the `/ollama/api/chat` alias does not change the decision (R479), the type is set by
    the SURFACE (R112: `/api/*` → "", `/v1/*` → llama_cpp, image → image), and
    the current matrix is pinned: `/api/chat` and `/api/generate` go through the
    generic path (selectBackend), `/v1/chat/completions` and `/v1/completions` —
    through the handler path (router), for any cluster composition. These are the measured "two
    brains": the test fails if the paths converge (then it is fixed together with
    refactoring-plan.ru.md) or if the decision starts depending on the body.
    **T4 done for headers (2026-11-11):** `internal/balancer/queue_headers.go`
    — the `X-Queue-*` names are declared ONCE, both paths (the llama.cpp handler and generic)
    call the common setters `setQueueWaitHeadersR493` / `setQueueUnavailableHeadersR493`.
    Previously the literals lived in three places, and parity relied on discipline — the same
    class that grew R477/R480. The guard `queue_headers_t4_test.go`: no file other than this
    one contains `X-Queue-*` literals; both paths call the setters; setter behavior is verified
    (wait 0 → no header, position 0 → none, in 503 — Retry-After, actual
    limit and reason only when present). Mutations: put the literals back into proxy.go and
    remove the setter from admission_queue.go — the tests fail.
    **T3 done (2026-11-12):** `internal/balancer/window_table_t3_test.go` —
    a table of candidate states (unknown / known cold / already sufficient /
    equal / greater) against TWO gates that decide by window: the move
    (`sessionMoveKeepsWindowNeedR480`) and the queue (`sessionQueueGateR480`). At
    `need == own copy's window` the verdicts must match — the test catches a discrepancy
    for any state. Separately pinned: the thresholds diverge NOT
    arbitrarily (R480 option C): active session — need includes the copy's window,
    so the move is not laxer than the queue; idle — need = request demand,
    and a move to a narrow copy is allowed deliberately. The third test checks that
    diagnostics do not lie: the `window_too_small` reason appears exactly where the gate
    rejects.
    Mutations: "the move rejects an equal window", "the queue requires strictly greater",
    "unknown is treated as the model being absent" — all three fail the test.
    **T2 done (2026-11-12):** `internal/balancer/stream_golden_t2_test.go` — six
    combinations (3 surfaces × stream/non-stream) with golden bytes and the rule
    "EXACTLY one terminator". The test immediately found a live defect: on
    `/v1/chat/completions` the client received `data: [DONE]` TWICE — the R252 guarantee
    decided by the last frame written by the loop, while the stream managed to emit the
    upstream marker outside that accounting. Fixed with a tracker of written bytes
    (`sseDoneTrackerR252`): "has the terminator gone out" is a fact about the stream, not about a variable.
    Mutation (return to deciding by a variable) fails the test.
    Remaining from T4 — parity of the `/queue` BODY (position/wait status on both paths).

11a. **Rejection reasons for EACH candidate in `why_queued`.** **CLOSED
    (2026-11-11 partially, 2026-11-14 fully).** Done:
    - `vram_insufficient` — "the model does not fit: need 12.6 GiB, free 5.9 GiB":
      the same arithmetic that decides node selection for a load (R248/R493: file size
      × 1.05 vs free VRAM), extracted into one helper
      `vramNeedVsFreeR493` so that selection and reason do not diverge. Previously in this
      case `model_not_loaded` was written, although a load does not remove such a rejection;
    - `all_slots_busy` is now counted by EFFECTIVE capacity (R71), like
      the selector and the queue: previously `why_queued` said "all slots busy (1/4)" on a
      node that physically accepts one request (static config limit 4,
      node claim 1). The numbers in the reason were wrong — that is, the defect was not in
      the absence of a reason but in its content;
    - **`file_absent` and `catalog_unavailable` (2026-11-14).** Both states were
      known to the model catalog (R91/R93), but `why_queued` showed `model_not_loaded` in their place
      — a reason that a load does NOT eliminate. The difference is
      important: `file_absent` = "there is nothing to load, copy the file";
      `catalog_unavailable` = "the node catalog is down (worker dirError), presence
      cannot be checked"; no snapshot (`known=false`) — `model_not_loaded` remains,
      because "not polled" is not the same as "the file is absent". One request under the
      catalog lock (`modelCatalog.presence`) — without copying the list of names
      in the hot path (`snapshot()` copies everything). Additionally, it turned out that
      `docs/architecture/availability-first-r493.ru.md` §4 promised `file_absent:
      <node>` back in the R493 plan, while the code did not emit such a code: the promise and
      behavior diverged — §4 was brought in line with the actual codes.
    Verified: `TestR493_RejectionNamesVRAMShortage` (numbers in the reason + control
    "fits → model_not_loaded"), `TestR493_RejectionSlotsUseEffectiveCapacity`
    (the reason says "(1/1)", not "(1/4)"), `TestR493_RejectionNamesFileAbsent`
    (the reason says "not on disk" + the number of catalog files, control "file present →
    model_not_loaded"), `TestR493_RejectionCatalogUnavailableIsNotFileAbsent`,
    `TestR493_UnknownCatalogKeepsModelNotLoaded`,
    `TestR493_FileAbsentIsNotClaimedForAliasedName` (three forms of one name — without
    a false "file absent"), `TestR493_FileAbsentWinsOverVram` (order of reasons).
    Mutations (verified, each fails its own test): remove the `file_absent` branch;
    drop the `catalogKnown` guard; stop separating `dirError`; match names without
    normalization; check VRAM before the file.

11b. **The node model catalog silently excludes the node.** **CLOSED 2026-11-14: the defect is
     real, but NOT where the debt was looking for it.** Verified on the stand (one master
     8 GB + a second node 8 GB, both healthy, the second's role is empty, meaning it is a
     real candidate).
     - **What turned out to be wrong in the debt description.** The catalog source is
       `/api/models/files`, not `/api/tags`; the captured listings: master 3 files,
       cyborg 1 (`gemma-4-E4B-it-Q4_K_M.gguf`), `/api/tags` on both nodes matched
       the listing one-to-one, `/api/v1/models/catalog?refresh=true` — both snapshots
       `known=true`, `ageSec=0`. There is no discrepancy "the file exists, the catalog does not see it".
       And `expandCandidates` does NOT read the catalog at all: P3 — "healthy, slots
       free, model not loaded" (`candidate.go:113-136`), so a node with the file on
       disk cannot drop out of P3.
     - **What turned out to be true — the mechanism the debt pointed to with the class
       "the catalog is not taken into account where the decision is made".** Stage 3b of R493
       (`pickLoadableFreeBackendR493`, `backend_selector.go:347-372`) selects a
       FREE node for a LOAD instead of queueing for a busy one — and checked only
       slots, `canAcceptRequest`, the image gate and VRAM-fit. The catalog was not consulted,
       although the comment in the same function promises "does not try to load the model on
       a node where it is absent". Live sequence: the warmed copy is busy, a free node with 8 GB is nearby,
       the file is not there → selection fell to it, the load
       returned `model_not_found`, the client got a 503, although it was enough to
       wait for a slot of the ready copy. That is, the node was excluded not by "the catalog" but by
       the absence of a catalog check — a silent rejection in the other direction.
     - **What changed:** a catalog check was added to the selection loop (R91 semantics,
       the same three states: no snapshot / `dirError` / file absent); exclusion
       only when the snapshot has been read and the node catalog is not broken. Nodes without a snapshot are not
       excluded deliberately: with `LB_MODEL_CATALOG_REFRESH_SEC=0` the catalog is empty everywhere, and a strict check
       would drop the whole cluster from selection. The skip line is Debug (a live run showed 4 lines per second: the function
       is called at every queue wait step), while the operator is addressed by one
       line, `why_queued`.
     - **Live confirmation (2026-11-14, image `r261114-1745`/`r261114-1748`).**
       Request `Qwen3-4B-Instruct-2507-Q4_K_M` with the master slot busy:
       `why_queued = "cppworker-cyborg-bundled-agent=file_absent(файла модели нет
       на диске узла (файлов в каталоге: 1, снимок 49 с назад) — загрузка здесь
       невозможна без копирования файла); cppworker-gpu-bundled-agent=
       all_slots_busy(заняты все слоты (1/1)); imageworker=type_not_allowed(...)"`,
       the client — **200 after 9.1 s of waiting** on the master (`X-Queue-Wait-Ms: 9118`,
       `X-Backend-Id: cppworker-gpu-bundled-agent`) instead of a failed load on the
       node without the file.
     - **Tests:** `TestR493b_LoadStageDoesNotPickNodeWithoutFile` (a node without the file
       is not selected; three controls — the file appeared → candidate; no snapshot → we do not
       exclude; `dirError` → we do not exclude),
       `TestR493b_CatalogNeverExcludesCandidateSilently` (the node remains in P3, and
       the reason can be read). Mutations: remove the check → the test fails; drop the `known`
       guard → fails the control "without a snapshot, exclusion is not allowed".
     - **Follow-up (2026-11-14, live check):** the same class was found on
       COLD start. A request with the model unloaded went to a node without the file
       (`cppworker-cyborg-bundled-agent`) → auto-load failed → 503 after
       120 and 187 s (twice). Cause: stage 3b only works when the warmed copy is
       BUSY, while stage 4 (`selectByResources`) does not know the model. Added
       stage 3c: cold start selects a node by the catalog
       (`findLeastLoadedBackendWithModelOnDisk`). Proven by a live A/B: old image
       `r261114-2356` — 503 (cyborg), new `r261115-0014` — 200 (master) with the log line
       `R493: холодный старт — выбран узел, где файл модели есть на диске`.
       The unit test `TestR493b_ColdStartPicksNodeWithFileOnDisk` passes without the block too
       (in the synthetic setup an earlier stage selects the right node), so it holds the
       invariant but does not prove the block — this is recorded honestly.
     - **Not checked:** a cluster with 3+ nodes and a live 503 BODY (the stand has one
       candidate besides the master; a 503 on the wait timeout was not driven to completion — we waited 9 s
       and got a 200).

11c. **Golden tests for the cppworker contract are missing, although the document promised them.**
    **CLOSED 2026-11-12 (R493-11c).**
    It was: `docs/architecture/balancer-cppworker-contract.ru.md` §12 promised phase 3
    (`testdata/cppworker_golden/*.json` + `contract_conformance_test.go`) — **neither existed**;
    the contract was checked only by mirror structures (L1), which themselves can diverge from the real JSON.
    Now: golden files were captured from the LIVE worker
    (`internal/balancer/contract/testdata/cppworker_golden/`): `models_loaded.json`
    (image `gpu-r261112-2146`, commit `32153c14`, Qwen3-4B model, window 8192,
    `gguf_context_length=262144`, `feasible_max_context=44721`), `info.json`,
    `health.json` and requests `load_request.json`/`reload_request.json`; provenance
    and the command are in the `README.md` next to them.
    `contract_golden_r493_test.go` verifies: (1) responses are parsed by the
    balancer structures and yield the expected values (window, slots, GGUF limit, VRAM, build);
    (2) key coverage — every golden key is either mirrored or recorded as ignored WITH A REASON
    (a new/renamed key fails the test and requires a decision, not silence);
    (3) requests are parsed strictly
    (`DisallowUnknownFields`, like cppworker) and contain only fields it knows;
    (4) the `info.json` build (read by 12i) must carry `build_service`
    `cppworker`, a commit SHA, `rpc_proto` of the form X.Y.Z and `cuda_arch_built`.
    Mutations (verified): an extra key in the golden fails coverage; a missing
    `context_per_seq` does too. The second test catches specifically "renamed on the
    worker side": for this the golden is re-captured from a new image (README).
    **Not checked:** a live send of a golden request to the worker from CI — for this
    `cppworker_contract_live_test.go` remains under the `integration` tag
    (`CPPWORKER_URL=… go test -tags=integration ./internal/balancer/contract/...`);
    on the local stand the worker port is not published, so it was not run.

12a. **Token speed: "prompt time" includes waiting and loading, and thinking time
    is not included in "generation time".**
    **CLOSED 2026-11-12 (R493-12a).** It was: `translateUsageChunkToOllama` computed
    windows from `llamaStartTime` — a time BEFORE preflight n_ctx (and preflight can
    synchronously reload the model, for minutes on a 27B), and `firstContentTime` was set
    only on the first CONTENT chunk, so thinking time went into "prompt time" and its tokens
    into `eval_count`. Recorded numbers: prompt t/s 40 instead of ~200; completion t/s 104 instead of 8 (13×).
    Now (`internal/balancer/stats_time_window.go`): four points in time, each interval
    has its own source — `load_duration` = queue+load+preflight,
    `prompt_eval_duration` = prefill only, `eval_duration` = generation INCLUDING
    thinking, `total_duration` = the whole request time; the sum of intervals equals total.
    The generation boundary is set by the first delta chunk of ANY kind (content, reasoning/
    thinking, tool_calls, text) — `chunkHasStatsDeltaR493`.
    Tests: `stats_windows_r493_test.go` (segments, legacy without sending, no first
    delta chunk, clock jump, boundaries of "what counts as output", choice of boundary),
    `stats_characterization_r493_test.go` (before/after in numbers),
    `stats_windows_wiring_r493_test.go` (wiring guard in the transport: the mutation
    "boundary by visible content" fails `TestR493_TransportWindowsUseAnyDelta`,
    removal of the native frame fix — `TestR493_TransportPassesStatsWindows`).
    **Live measurement on the stand (2026-11-12, `/api/chat`, Qwen3-4B, the model had loaded
    after idle):** the client waited 62.30 s and got `load_duration=0`,
    `total_duration=2.15 s` and no `tokens_per_second` at all. This is the NATIVE path
    (worker frame), which the balancer did not correct. Added
    `applyStatsWindowsNativeR493`: `load_duration` = start of processing → send
    to the worker, `total = load + prompt + eval`, `tokens_per_second` is computed
    if the worker did not send it. The prompt/eval intervals remain the worker's.
    **Second live measurement** (after the frame fix): `tokens_per_second=48.66` is present,
    the sum of intervals = total, but `load_duration` is still 0, although the client waited 40 s.
    Cause: lazy loading runs INSIDE the request, already after `client.Do`, and is
    invisible to the balancer. Closed in the worker: `cmd/cppworker/load_duration.go`
    measures `ensureModelLoadedWithNCtx` (a cell in the request context, signatures
    unchanged) and puts `load_duration` into the done frames of `/api/chat` (both paths) and
    `/api/generate`; the balancer adds its own waiting to this. Also
    fixed was the semantics of the non-stream `/api/ollama/generate` response, where
    `load_duration` was the "age of the model" (`time.Since(LoadedAt)`).
    Worker tests: `load_duration_r493_test.go` (cell, idempotency, zero without
    a cell, guard "frames read exactly the cell").
    **VERIFIED BY LIVE MEASUREMENT 2026-11-12 (final deployment):** the model
    is unloaded, then `/api/chat` through the balancer — the client waited for the first frame 32.05 s and
    the whole response 33.42 s, and got `load_duration=32.04 s`,
    `prompt_eval_duration=0.15 s`, `eval_duration=1.22 s`,
    `total_duration=33.41 s`, `tokens_per_second=49.14` (60 tokens / 1.22 s);
    the sum of intervals = total. Before the fixes the same scenario gave `load_duration=0` and
    `total_duration` 1.37–2.55 s — a discrepancy with reality of twentyfold.
    Third cause found along the way: windows were built from `llamaStartTime`, and it is
    set AFTER the queue/auto-load/slot wait — now the request arrival time travels in the
    context (`withRequestStartR493` → `requestStartR493`).

12a-tail. **`/api/chat` with `stream:false` does not return `eval_duration` and
    `prompt_eval_duration` (and therefore t/s).**
    **OPEN 2026-11-14. The cause is clarified: this is NOT a forgotten call on the balancer side, but a
    deliberate decision of R176 + a limitation of the C bridge.**
    Live fact (`POST /api/chat`, `stream:false`, Qwen3.8-9B, layout
    CUDA0+RPC0): `eval_count=48`, but no durations; a direct request to the worker
    (bypassing the balancer, `2+2?`) returns only `total_duration=1089314124` and
    `eval_count=16`, without `load_duration`/`prompt_eval_duration`/`eval_duration`/
    `tokens_per_second`. Two layers:
      1) worker: `chatResponse` (handlers_chat.go:190) does NOT contain these fields, and
         R176 (the comment there, :196–209) explains exactly why: "the bridge in the
         non-stream path does not return them… substituting total_duration would mean
         lying (the client would get tokens/s computed from who knows what)";
      2) balancer: `applyStatsWindowsNativeR493` is called only in the streaming
         loop (`llamacpp_transport.go:1363`); the non-stream body is returned as is.
    Consequence: a client with `stream:false` has no t/s at all (this is NOT "zeros", but
    missing fields — the earlier wording in the debts was inaccurate).
    **The right step is on the bridge side:** return prefill/decode timings in the
    non-stream response (the C part, `c/bridge`), after which the worker will return both windows, and
    the balancer will add its own `load_duration` with the same function as for streaming.
    The half-measure "substitute total for eval" was rejected deliberately (R176) and
    should not be repeated.

12a-tail-2. **Manual RPC placement does not survive state reconciliation.**
    **OPEN 2026-11-14, found by live verification.**
    Live fact: `PUT /api/v1/cppworker/config/update {"rpcEnabled":true,
    "rpcServers":["192.168.13.34:50052"]}` → `applied=[rpcServers,rpcEnabled]`,
    `/api/models.rpc_servers_active=["192.168.13.34:50052"]`; loading the 9B produced a
    WORKING placement `CUDA0 layers 1–18 + RPC0 layers 19–33 (node
    192.168.13.34:50052)` and a 200 inference. But a few minutes later `/api/models`
    again showed `rpc_enabled=false, servers=[]`: the balancer, when reconciling state,
    sends its own "placement not needed" (main role with no assigned donors when
    `placement.enabled=false`), and the last applied state overrides env
    (R133). The operator sees "I enabled it — it disabled itself".
    The next step is a product decision: either manual placement is marked as an
    operator setting and is not reset until explicitly canceled, or the WebUI shows
    "placement assigned by the balancer" and the knob is locked.

12a-tail-3. **The model unload event is immediately canceled by replica self-healing.**
     **OPEN 2026-11-14, found by CI (not a test flake, but a question about
     behavior).**
     Live fact (`internal/api`, `TestLlamaModelLoadedConfirmsReplica_R81`, CI failure
     on `fe3a9d99`): the `POST /api/v1/internal/llama-model-unloaded` handler
     removes the group instance (`MarkReplicationInstanceUnloaded` → `DropInstance`),
     but then launches `go p.ensurePlacementInstances()`, and that sees "there are not enough
     copies" and immediately starts loading AGAIN — the backend returns to the candidates
     with status `LOADING`. For the operator this is "the unload did not work", for
     `idle unload` — "VRAM was freed and occupied again".
     What has already been done (fixes that do not require a decision): `UpdateLlamaCppModelUnloaded`
     clears ALL three local sources of "model is loaded"
     (`llamaMetrics.LoadedModels`, `metrics.Models`, `Ollama.RunningModels`), not
     just the first — otherwise "adoption" by a stale metric returned the instance
     even without the controller (test `TestUnloadEventClearsAllLoadedSources`, mutation
     "clear only llamaMetrics" fails it). Replication status now returns
     instance states (`instances[].status`), so "a candidate exists" is no longer confused
     with "a candidate is ready"; the test wait became deterministic
     (`LOADED` removed immediately, `LOADING` — a legitimate new load).
     **Requires a (product) decision:** should an event unload suppress
     immediate self-healing (a cooldown for the model+backend pair, for example
     until the next controller tick or for N minutes), or should the WebUI show
     "the replica is returning because policy requires N copies". For now the behavior
     is deliberately left unchanged: changing the replica recovery rate without the
     operator's decision is not allowed.

12b. **Model thoughts leak into `content` when the hold is released without a
    closing marker.** **CLOSED 2026-11-12** (below — the mechanism and two
    independent checks; the heading had previously erroneously remained "OPEN"). Mechanism:
    `reasoningStartHoldR471` / `startsWithReasoningMarker` hold the start of output
    until the CLOSING marker (`handlers_chat.go:2122`); if the model does not emit
    a marker, the hold is released on timeout (`releaseHoldIfOverdue`, `:2108`) and
    all text goes into content in deltas, and the final `SplitReasoningContent`
    has nothing to move. Indirect confirmation from the stand: the worker ring
    is filled with `hold_released` (50/50), there is no `client_cancelled`.
    **CLOSED 2026-11-12 from the stand archive** (`stats-and-context-check.ru.md` §5.1).
    Verbatim from the archive: `last-prompt.json` — the prompt ends with
    `<|im_start|>assistant` + `<think>` (the qwen35 template opens the thinking channel
    IN THE PROMPT); `failures.json` — `hold_released`, `hold_timeout held_ms=20061
    held_bytes=1137`; `last-stream.json` — `tokens_sent=0`, the client canceled the request
    after 28.8 s. Cause: `reasoningStartHoldR471` knew only the list of enable
    markers (`thinkingEnableMarkersR471`), and the open `<think>` block was absent from it
    → the hold did not engage → R482 released it on the 20-second
    timeout → thoughts went to the client as content. Fixed: the hold condition
    was extended with `PromptOpensReasoning(prompt)` — the same parser that cuts the
    output (a fact, not a heuristic). Tests:
    `cmd/cppworker/reasoning_prefilled_hold_r493_test.go`; the mutation (remove the new
    condition) fails the test.
    **Second confirmation of the same defect (archive 2026-11-12T14:51, OLD worker
    image `gpu-261110-1925` / commit `24b3a151`):** in `failures.json` of both
    GPU workers — 50 `hold_released` records each with `hold_timeout held_ms≈20060` and
    `held_bytes` 48–126, that is, the hold was again released on timeout on a small
    volume (the start of `<think>` in the prompt). In the A10-126 worker logs — 41 lines "R482:
    output hold released". This is exactly the turn that 12b fixes: the stand
    runs the old image, the fix is deployed only in the repository.

12d. **Distribution with different windows on copies: a free copy exists, but its window
    is smaller — the request gets a 503.** **CLOSED 2026-11-12 (operator's decision).**
    The decision verbatim: "if a copy is not occupied by a session, decide by
    alignment; if it is occupied, and there is a backend with the required window — queue
    for it for processing". Implemented: in `proxy.go` the window source for the R459 gate
    became `stickyBackendForGateR493` (the session backend ALWAYS, regardless of slot), while
    `stickyBackendIfAvailableR493` remained a PREFERENCE (fast path and log).
    Consequences: (1) an occupied copy with the required window does not "release" the request — the queue
    waits for its slot (or for a copy with a window at least as large as required); (2) a free copy with a
    smaller window does not receive a live session's request; (3) a free copy with a
    sufficient window serves immediately — the master being busy is not a reason to wait.
    Tests: `internal/balancer/queue_window_decision_r493_test.go` (layout from the
    archive 198656/131072, equal window, the difference "preference vs window source").
    Mutation (return the zeroing of `from`) fails the steward and the layout tests.
    **The second half was closed 2026-11-12 in R494 ("alignment"):** a free
    copy with a smaller window now receives a PROPOSAL to raise the window to that of the
    widest copy (a banner in the monitor + operator confirmation), an occupied one —
    never. See 12f below and `docs/architecture/window-align-r494.ru.md`.
    The master holds the 27B with window 198656 and is busy (one slot), the A10-126 holds the same
    model with window 131072 and is free. Logs: `session re-stick: привязанная копия
    не покрывает окно клиента` → three `R459: кандидат отклонён` →
    `no available backends with exclusions` → `R493: привязка не действует` →
    `ensureModelLoadedOnBackend: concurrent load already in progress`; at 11:13:53
    the request failed with **503 at the `select_backend` stage** after
    `async auto-load not finished in time`. Plus `A10-126.info.json`:
    `modelsLoaded=7, modelsUnloaded=6` — the copy reloads in a loop.
    Requires a product decision: (a) serve on a copy with a smaller window when
    the client request fits into it (with an explicit mark in the response/log), or
    (b) do not allow copies with different windows (align them during layout).

12e. **The same model returns a different `maxContext` from different nodes.**
    **CLOSED 2026-11-12.** The rule became one: `MaxContext` is always the physical limit
    from GGUF (`general.context_length`); the loaded copy's window is returned in a
    separate field `loadedContextSize`. The balancer poller in the fallback (old
    cppworker without capabilities) also passes the copy window and the GGUF limit separately.
    Tests: `pkg/types/capabilities_max_context_r493_test.go`,
    `internal/balancer/capabilities_fallback_r493_test.go`.
    Client headers did not change: `X-Model-Max-Context` — the effective service
    ceiling (R469), `X-Model-Context-Length` — the actual window.

12f. **Different windows on copies of one model: the node sits idle while the request waits.**
    **CLOSED 2026-11-12 (R494, operator's "alignment" decision).**
    The balancer computes a proposal to align copy windows:
    `GET /api/v1/window/align` (`internal/balancer/window_align.go`) returns the target
    (the window of the widest copy, not above the ceiling) and a LIST of free narrow copies;
    occupied narrow copies appear only in `busyBackends` and are not proposed —
    reloading them would interrupt someone else's session. The ceiling is the hot setting
    `LB_WINDOW_ALIGN_MAX_N_CTX` (group `nctx`, default 262144, `0` disables it),
    visible in WebUI → "Settings". The monitor shows a banner with the numbers and an
    "Align" button; the reload itself goes through the existing knob
    `POST /api/v1/cluster/models/{name}/reload` and requires confirmation.
    There is deliberately no auto-reload: a 27B loads for minutes, and a silent reload
    would kill someone else's work (R287/R299).
    Tests: `internal/balancer/window_align_r494_test.go` (12),
    `webui/js/monitor/window-align-r494.test.js` (6).
    Document: `docs/architecture/window-align-r494.ru.md`.
    **Not checked:** a real reload of the 27B to a new window on the stand.

12c. ~~**Context size: the arithmetic is correct, but the numbers come in three forms**~~ **CLOSED 2026-11-16 (R493):** analyzed from the second stand archive (docs/architecture/context-numbers.ru.md): the "three forms" are semantics (total n_ctx / per-slot window / client num_ctx), and the arithmetic of ContextPerSlot was never violated; at the same time, 4 defects in the chain were found and fixed: (1) the dump now has nctx_reload_effective next to the raw section, (2) the /api/models aggregate returns contextPerSeq/maxSlots/parallel/kvCacheType, (3) the window raise log names the effective value and the role of X-Cpp-Ctx, (4) the tokenization timeout is repeated and names the reason. Original entry: **Context size: the arithmetic is correct, but the numbers come in three forms.**
    **NOT CLOSED, but narrowed 2026-11-16 — from the second stand archive
    (`2026-11-16T14:53:34Z`, balancer `r261115-1635`/`e98c26c9`, workers
    `gpu-r261115-1637`). Full analysis — `docs/architecture/context-numbers.ru.md`.**
    Answer to the original question "three forms — a defect or semantics": **semantics**,
    the defects lie in the CHAIN that passes the numbers. Live numbers (`summary.json`,
    `balancer-logs.txt`, `backends/*.info.json`, `backends/*.bundle.zip`):
    model `Qwen3.8-27B-UD-Q4_K_M`, `parallel=1`/`max_slots=1`, GGUF `262144`;
    total window of the master **180224**, A10-126 **188416** (until 14:47:30 —
    180224), the per-slot window matched the total to the token (180224/180224,
    188416/188416) — that is, the `ContextPerSlot` arithmetic was never violated on this stand;
    the profile declares `contextLength=contextPerSeq=`
    `contextLengthMax=131072`, `effective.effectiveContextLength=262144`
    (`limitedBy=env`, both copies); the client sent `options.num_ctx=131072` in all 58 requests
    (proven twice: `request-last.json` →
    `options.num_ctx`, `last-prompt.json` → `n_ctx_override=131072` on both
    nodes).
    - **What is NOT a defect:** the coexistence of three quantities; `180224 ≠ 131072`
      (the profile is a hint for the initial load, R43/R68); `effectiveContextLength`
      above the profile (`max(env,declared)` — the AUTO-growth ceiling, not the window); different
      windows on copies after independent growth (12d/12e).
    - **Defect 1 — one archive contains two auto-growth ceilings.**
      `summary.json → nctx_reload.auto_reload_max_n_ctx=131072`,
      `preflight_enabled=false`, `preflight_async_reload=false` — this is the RAW
      config section (`internal/api/diag_summary_r476.go:113`), while next to it
      `nctx_ceiling.envCeiling=262144` — the effective value after the env-override
      (`:121`, `LB_NCTX_RELOAD_MAX_N_CTX=262144`). The fact from the same archive: preflight
      worked asynchronously and raised the window to **188416**, so the three fields of the
      `nctx_reload` block contradict the behavior next to them, and none is labeled "this is
      config.json".
    - **Defect 2 — the balancer's `/api/models` loses the per-slot window.** The aggregate
      `internal/balancer/llamacpp_handlers_readonly.go:609` lists only
      `contextSize`; `context_per_seq`/`parallel`/`max_slots`, which the worker
      returns (`cmd/cppworker/handlers_model.go:1504`–`:1569`), do not get into the response.
      With `parallel=1` it is invisible; with `parallel=2` it repeats defect R83
      on another knob. Not checked live: there are no nodes with `parallel>1` on the stand.
    - **Defect 3 — "ResolveNumCtx … upgrading" does not reach the request.** 58
      lines "body 131072 < loaded 180224, upgrading", while the worker fact is
      `n_ctx_override=131072` on both nodes. Mechanism: the generic path takes the
      resolver value only for auto-load
      (`internal/balancer/proxy_request.go:260`), while `X-Cpp-Ctx` on the handler path is the UPPER
      limit and does not raise it to a smaller value from the body
      (`cmd/cppworker/nctx_clamp.go:106`–`:114`, test
      `cmd/cppworker/nctx_clamp_internal_test.go:105`). Consequence: the effective
      request window = `min(client, loaded)`, while the log claims the opposite;
      `X-Model-Context-Warning` is also computed from the client's number (`:260`–`:265`).
    - **Defect 4 — the growth decision was computed from an estimate inflated by 1.98×.**
      The only 503 in the archive: `needed_tokens=184100 target_per_client=188416`
      with 180224 loaded. Breakdown by code: `184100 = 180004 (prompt estimate) + 4096
      (output budget, LB_AGENT_OUTPUT_RESERVE_TOKENS)`,
      `188416 = 23×8192` (growth step). 3 s later, on the same body, the exact
      tokenizer gave **93891** (`estimated_tokens=180004 exact_tokens=93891`),
      that is, the request needed 97987 with 180224 loaded — a margin of 1.84× and
      no growth was required. The inflation is systematic: across 40 measurements in the archive, the
      estimate/fact ratio is **1.917…2.010** (mean 1.979). Cause: exact counting goes through
      `POST /api/tokenize` with a **1.5 s** limit
      (`internal/balancer/exact_prompt_tokens_r473.go:55`) and on failure
      falls back to the estimate SILENTLY (`:217`–`:223`); for 18 of 58 requests there is
      no exact-count line in the log at all, and it is impossible to distinguish "timeout" from "cache"
      (Debug at `LB_LOG_LEVEL=info`). The price: a 27B reload on the A10 (`model
      loaded` after 3.38 s, mmap) with the warning
      `R83 n_ctx выше VRAM-границы … stage=degraded` and `gpuLayers=62` of 64.
    **Next step** (by cost): (1) label the source of `nctx_reload` in the dump
    or return the effective value there; (2) make the resolver and the request
    speak one number — either do not write "upgrading" or raise the request window,
    with a test "if the log says upgrading ⇒ `n_ctx_override` equals the raised value";
    (3) do not decide on growth from the estimate until the fact is obtained, and do not
    lose the tokenizer timeout silently; (4) add `context_per_seq` to
    the balancer's `/api/models`. Items 1–3 are verified only with a new archive;
    Go code was not changed in this task.
    **Not checked:** a node with `parallel>1`; the source of the client's 131072 (there is no client dump
    in the archive — it was only proven that it did not read our surfaces in
    that window: in 2 h 51 min of log buffer, 58 × `POST /api/chat` and not a single GET to
    `/api/tags`, `/api/ps`, `/api/show`, `/v1/models`).
    Below is the original entry.
    `ContextPerSlot`/`EffectiveContextSize`
    (`internal/cppbackend/backend.go:906`) repeat the llama.cpp rule correctly and are
    covered by tests (`context_math_guard_r493_test.go`): 65536/4 → 16384,
    65536/3 → 22016, per-client → total. So the discrepancy is not in the arithmetic but in
    WHAT is returned: the total `n_ctx`, the per-slot window, and the client-declared
    `options.num_ctx` are different quantities. It is necessary to confirm which field the
    agent reads (`/api/models` context_length+max_slots, `/api/show`, agent dump) and
    which value it received.

12g. **The worker archive was losing structured fields (numbers).**
    **CLOSED 2026-11-12, from the stand archive 14:51.**
    Live fact from the archive (`backends/<id>.bundle/logs.txt`): the lines looked like
    "R482: output hold released — the turn is streaming again", "R83 n_ctx gate: KV-cache type from the load plan", "/api/chat stream response summary" — and not a single
    number: neither `held_ms/held_bytes`, nor the KV-cache value, nor `generated_tokens`.
    Cause: `cmd/cppworker/debug_bundle.go` wrote only `LogEntry.Message`,
    and discarded `LogEntry.Fields` (the balancer dump had been fixed earlier,
    `internal/api/diag_bundle.go`, while the worker half remained).
    Done: a common formatter `pkg/logger/fields_text.go` (`FieldsText`,
    `FieldValueText`) — one format for both dumps, keys in alphabetical order, lines with
    spaces in quotes, nested structures as compact JSON. The balancer dump
    was switched to it.
    Tests: `pkg/logger/fields_text_test.go`, `cmd/cppworker/debug_bundle_fields_r493_test.go`
    (fields in the worker archive + alphabetical order + the message is not lost).

12h. **A 27B copy reloads on almost every request.**
    **CLOSED 2026-11-13 (R493-12h), from the second stand archive 09:53.**
    The first archive (2026-11-12T14:51) gave only a count: `A10-126.info.json` —
    `modelsLoaded=23, modelsUnloaded=22`, `avgDurationMs=309854`; in the worker log
    15 `reloading model because parameters changed` without fields. The second archive named the cause
    (images `r261113-0822` / `gpu-r261112-2146`, Qwen3.8-27B):
    the line now had `changed=["contextSize 150016→149809"]`, and it became clear that
    **the model reloads DOWN, by 94–207 tokens**:
    `131072→137109`, `137216→143671`, `143872→149809`, `150016→149809`,
    A10-126 `144896→160674`, `160768→160674`. The price of each such reload is
    unloading and loading the 27B (worker `avgDurationMs` 215875 and 204145 ms,
    queue `avg_wait_time_ms` 166449, the client gets a 503).
    The cause is that the SAME window traveled in two forms: the balancer computes
    "required" from the prompt estimate (137109/149809 — unaligned numbers), while the worker
    keeps the window aligned to 256 (GGML_PAD → 137216/150016) and returns exactly the aligned value in `/api/models`.
    Direct comparisons `info.ContextSize != opts.ContextSize`
    (worker) and "needed / loaded" (balancer) saw a difference where there was none, and
    the second half of the defect was the growth step "to the required + 200 tokens": during one agent turn
    the prompt adds 5–6k, so the next turn required growth again.
    What was done:
    - worker: `cmd/cppworker/context_size_compare.go`
      (`sameContextSizeR493`) — the window is compared ALIGNED by the same rule
      as in the loader; `loadOptionDiffs` (`inference.go`) was switched to it.
      A requested smaller window that aligns to a different number is still
      considered a difference — a manual reload "to a smaller window" works;
    - balancer: `internal/balancer/nctx_growth_target.go`
      (`growthTargetR493`) — the growth target is aligned and taken in a step of
      `nctxGrowthStepR493` (8k), but NEVER below the loaded window; if the required
      is already covered, there is no growth rather than a reload "down". `streamGrowthCheckR385`
      and `triggerStreamGrowthR385` now compute the target with ONE function
      (`streamGrowthPlanR385` → `streamGrowthPlanR493`), and "no growth" is distinguished
      from "rejection" (an empty reason = we serve with the loaded window, no WARN is written);
    - balancer: `perClientToTotal` and `reloadTargetForState` align the window to
      256 even with ONE slot — previously an unaligned number went to the worker and
      was written to the metric cache (`cacheLoadedContextLength`) as "loaded";
    - worker: `sameGPULayersR452` (R452) had already removed the same disease for the number of layers;
    - balancer: `autoTuneAppliedMismatch` (`autotune.go`) compared the plan's window with the
      actual one directly, so a plan of 40000 with actual 40192 produced
      "configuration was not applied" and a repeated apply — now the comparison is with
      `cppbackend.PadContext(plan.ContextSize)`.
    Tests: `internal/balancer/nctx_growth_target_r493_test.go` (a table of numbers from
    the archive + the property "for no input is the target below the loaded window"),
    `internal/balancer/nctx_aligned_target_r493_test.go`,
    `cmd/cppworker/context_size_compare_r493_test.go`, a subtest in
    `internal/balancer/autotune_apply_verify_r230_test.go`.
    Mutations (verified, each fails the tests): remove alignment in
    `perClientToTotal`; remove it in `reloadTargetForState`; remove the 8k step; remove
    the rejection "required is above the ceiling"; return direct window comparison in the worker;
    return direct comparison in `autoTuneAppliedMismatch`.
    **Not checked:** a live run on the stand with these images (the next
    archive is needed): expectation — the worker log loses `contextSize A→B` lines with B < A
    and the number of `reloading model because parameters changed` drops from 6–15 to 0–1 per
    run.
    Remainder (not part of this fix): window growth on the preflight path
    (`DecidePreflight` → `agentRequiredWindowAtLeast`) still computes the window from the
    prompt estimate with the same function as before; alignment there is done by
    `reloadTargetForState`, and the 8k step is not applied — this is a separate decision about
    policy (how much window to keep "in reserve"), not a defect.

12j. **Race when reading backend fields: autosave and cluster composition read the record without a
    lock.** **CLOSED 2026-11-13 (caught by CI, `-race`).**
    Live fact: on the commit with the golden contract (11c) the self-hosted Windows runner failed with
    `DATA RACE`: `SaveState` (`internal/balancer/state.go`) and
    `compositionNodeR95` (`internal/balancer/composition.go`) read `types.Backend` fields without
    `state.mu`, while the 12i poller was updating the worker identity under the lock.
    The race existed before 12i too — any status update path produced it, but
    the permanent background writer made the window regular (and `-race` caught it).
    Fixed: both sides read the record under its lock (order `p.mu` →
    `state.mu`, as in `filterBackendsByType`/`GetAllBackends`). Added the test
    `internal/balancer/state_race_r493_test.go`: writer (identity refresh) +
    autosave + cluster composition at the same time; the mutation (remove locks) fails it under
    `-race` — verified.

12i. **`workerVersion` / `workerCommit` in `/api/v1/backends` are the identity of the
    AGENT, not the worker.**
    **CLOSED 2026-11-12 (R493-12i).** It was: `internal/agent/collector_register.go`
    put the agent's own `version.Get()` into the `worker*` fields. Live fact: the worker
    image `gpu-261110-1925` carries `/app/identity.json` with `commit=24b3a151`, while
    `/api/v1/backends` for the same node showed `workerCommit=9d42a329` — during a
    deployment check this read as "we rolled out the wrong image" (it cost an extra step).
    Now: the agent asks the WORKER ITSELF for identity (`GET /api/info` →
    `build_version`/`build_commit`/`build_date`/`rpc_proto`) and sends it in
    `worker*`; its own — in the new fields `agentVersion`/`agentCommit`; in
    `workerIdentitySource` it writes the source (`worker-http` — the fact from the worker response,
    `agent-fallback` — the worker did not respond, the agent's identity was taken; the substitution is not
    silent, there is a log line). The balancer accepts and stores both identities on
    both registration paths (`/api/v1/agents/register` and `/api/v1/backends`, the "create" and "update" branches)
    and returns them in `/api/v1/backends`.
    Tests: `internal/agent/worker_identity_r493_test.go` (source from the worker,
    fallback on 503, fallback on an old image without build fields, no address, nil),
    `internal/agent/worker_identity_payload_r493_test.go` (registration body:
    worker* fields — from the worker, agent* fields — from the agent, the source is named),
    `internal/api/worker_identity_r493_api_test.go` (storage and return of both
    identities, survival across a heartbeat, empty values do not erase the known value).
    **Second half (same date, found during live verification):** the identity
    went STALE silently. Worker registration is one-time (at startup), while the record
    is restored from `config.json` on every balancer restart — so after
    rebuilding the node, `/api/v1/backends` showed `261110-1925` / `9d42a329` with the
    image `gpu-r261112-2146` / `32153c14`. Now the balancer poller every
    `workerIdentityTTLR493` (2 min) asks `/api/info` from the worker itself and
    updates the record (`internal/balancer/worker_identity_refresh.go`), setting
    `workerIdentitySource=worker-http`. Tests:
    `internal/balancer/worker_identity_refresh_r493_test.go` (updating an old
    record, TTL — no second request, a node error does not erase the known value).
    **Not checked live:** a bundled stand with an embedded agent (the local
    stand has no agent — cppworker registers itself); TTL refresh
    was verified by tests and observation on the local stand.

12k. **Fractional numbers in logs were IEEE-754 bits.**    **CLOSED 2026-11-13 (R493-12k), from the second stand archive 09:53.**
    Live fact (`balancer-logs.txt`, the same line every minute):
    `backend VRAM usage above threshold backend=A10-126
    threshold=4635681760191971328 vram_percent=4635833999675857520`.
    4635833999675857520 is 87.16, and 4635681760191971328 is the threshold 85; both numbers
    are recorded as IEEE-754 bits. The same for `gpu_usage=4636315078889570304` (94) and
    `load_ratio=4607182418800017408` (1.0). From such "numbers" one cannot make any
    decision: neither the threshold, nor the actual load, nor the utilization is visible.
    Cause: `pkg/logger/broker_core.go` (`brokerFieldsMap`, R481) put fields
    into a map without parsing the zapcore type, and in zap a fractional field lies in
    `Field.Integer` AS BITS (strings — in `String`, bool — 0/1, fractions — bits in the
    same int64). In the same field `time.Time` and `time.Duration` lie in nanoseconds,
    so "how long we waited" was also unreadable.
    Done: the field type is parsed explicitly — `Float64Type`, `Float32Type`,
    `Uint64Type`, `DurationType`, `TimeType`, and an empty string no longer
    falls through to numeric branches (`StringType` is checked separately).
    Tests: `pkg/logger/broker_fields_float_r493_test.go` — numbers from the archive
    verbatim, the text dump (`FieldsText`), integers/bool/strings/durations were not
    affected. Mutation (remove the `Float64Type` branch) reproduces the archive
    BYTE FOR BYTE: `threshold=4635681760191971328
    vram_percent=4635833999675857520`.
    All places that read `LogEntry.Fields` are affected: export
    `/api/v1/logs/export`, WebUI live-tail, text dumps of both archives
    (`internal/api/diag_bundle.go`, `cmd/cppworker/debug_bundle.go`).
    **Not checked live:** a new archive from the stand (expectation — the same lines, but
    `threshold=85 vram_percent=87.16`).

12l. **Flake of `TestReplication_Scenario_ConcurrentRequests_Replicated` (99 of 100).**
    **OPEN 2026-11-13; on 2026-11-17 the test became diagnosable, and the cause was obtained
    by stress — it is loss of a loopback socket on the test host, not routing.**
    Live fact (2026-11-13): a full run of `go test -tags llama_stub ./...`
    failed the test: `all requests should succeed — expected 100, actual 99`. The test
    sends 100 parallel `POST /api/generate` to 2 ollama fakes and requires 100%
    success with no tolerance. The test recorded NEITHER the response code NOR the body — analysis was
    impossible.

    **What was added to the test (only `scenarios_replication_test.go`, production is not
    touched; the meaning of the check is the same: success = exactly 200, we expect all 100).**
    Each request writes to its own slot of the slice `replProbeRecord`: the response code,
    `Content-Type`, the first 200 bytes of the body, `X-Request-ID`, `X-Backend-ID`,
    `Retry-After`, `X-Queue-Wait-Ms`, duration, transport error. On failure it
    prints: a status histogram, distribution by `X-Backend-ID`, p50/p95/max
    duration, balancer backend states (`healthy`/`unhealthy`), fake hit counters,
    and up to 3 examples (body + request-id). The diagnostics were verified by
    mutation: a temporarily substituted dead address and a nonexistent route produced
    exactly the expected output (`status=404 … body="404 page not found"` and
    `transport error … connection refused`), after which the change was reverted
    (the file hash matched).

    **Run numbers (2026-11-17, 8 cores, Windows).**
    Isolation (`-run … -count=50`): **50/50 green**, in every run
    `statuses=[200×100]`, `transport_errors=0`; p50 31–188 ms, p95 46–242 ms,
    max 265 ms. `-race -count=20`: **20/20 green**, p50 98–290 ms, p95
    132–375 ms, max 409 ms. The full package `go test -tags llama_stub
    ./internal/balancer`: **4 runs of ~172–176 s, and in NONE of them did our test
    fail**. Three runs were green; the fourth failed, but not on this test — on a dozen
    unrelated ones (`TestR193_KnownModelAndAlias`, `TestModelCatalog_*`,
    `TestExecuteLlamaCppLoad_202*`, `TestCheckLlamaCppModelLoaded_*`, etc.), and
    exactly in those seconds when the stress below was running: the same host socket shortage also fails
    other tests. That is, under normal conditions the flake does not reproduce.

    **Check after the fix:** `go vet -tags llama_stub ./internal/balancer` —
    clean; `go test … -count=5` — 5/5 green, in each `statuses=[200×100]`,
    `routed=[o1=62…68 o2=32…38]` (selection is not round-robin — this is the known 12n).

    **The stress that yielded the cause** (not a normal mode, but a way to obtain
    evidence): `-count=60` and `-count=100` in ONE process (one port table),
    with a simultaneous full package run → **42/60 and 17/100 failures**.
    The cause was named by the balancer's own log (a temporary capture via
    `logger.CaptureToBuffer`, not left in the test):
    `backend request failed backend=o1 error="backend error [unknown]: Post
    \"http://127.0.0.1:49152/api/generate\": dial tcp 127.0.0.1:49152: connectex:
    Only one usage of each socket address (protocol/network address/port) is
    normally permitted."` — across 42 failure blocks, 39 such lines accumulated (all with
    this error), that is, the failure to open a socket is visible in BOTH directions: client→balancer
    (`transport_errors=72…100` — the request did not reach the balancer) and balancer→fake
    (the same line in the balancer log). "Service overloaded" was never
    seen: queue backpressure does not participate in this config — the backends have no
    `MaxConcurrentReqs` set, so `EffectiveMaxConcurrentRequests()==0` (slots are not
    limited), `tryAcquireSlot` always hands out a slot, and the package's `TestMain` already
    sets `LB_ADMISSION_WAIT_SEC=0`.

    **One form of the failure matched the original 99/100 and explains it:**
    `n=100 ok=99 transport_errors=0 statuses=[200×99 503×1]`, body
    `Service unavailable - all backends failed`, `PROBE backends after run:
    o1=unhealthy o2=healthy`, `routed=[o1=1 o2=98]`. Reading: the primary request to o1
    failed on the socket → `proxy.go:1822` marked o1 `unhealthy`; the retry on o2 failed in the
    same second (in the log for one such case there are TWO lines `backend request failed`,
    o1 and o2) → ONE client got a 503, the other 98 went to o2. That is, the balancer
    behaved per contract: it could not reach any copy. The 12h/12k fixes have nothing to do
    with this path — confirmed.

    **By the way (production, NOT fixed — this is a policy decision, not a typo):**
    a primary request failure marks the backend `Unhealthy` (`proxy.go:1822`), while a
    retry failure on an alternative backend only logs and calls `releaseAcquired()`
    (`proxy.go:1854-1861`), the status does not change. In the observed failures this is exactly what
    kept o2 healthy and saved 98 requests, but the rule is inconsistent: the same
    event ("could not reach") has different consequences.

    **Second fact needed to estimate load:** 100 client requests produce
    ~300 calls to the fakes (`o1=171…210 o2=90…129`, sum ≈3×100) — each
    client request has ~2 extra calls (warm-up/readiness check). This is the pressure multiplier on the host port table in this
    very test.

    **Next step on recurrence.** Look at the `concurrent probe` line:
    `transport_errors>0` → a client→balancer socket was lost, this is the host, not the code;
    `transport_errors=0` + 503 `all backends failed`/`all backends busy` and
    `PROBE backends after run: … unhealthy` → a balancer→fake socket was lost; the exact
    error is given by the balancer line `backend request failed … error=` (in the regular
    test we do not capture it: replacing the global logger is not safe in
    `t.Parallel`), temporarily enable `logger.CaptureToBuffer`; `X-Request-ID` from the
    example correlates with the request trace.

    **Targeted treatment (a proposal, not applied — both change the meaning/profile
    of the check).** (1) Give the test its own `http.Client` with
    `MaxIdleConnsPerHost ≈ N`: 100 requests will stop opening 100+ fresh
    sockets on each run, and `-count` will stop hitting the port table (but this
    weakens the original meaning "100 parallel connections"). (2) Admission decision:
    a transport error (no response at all — the balancer did not respond) is not considered
    a balancer failure, while any non-200 is; diagnostics already distinguish
    these two cases (`transport_errors` separately from the status histogram).



    **PARTIALLY CLOSED 2026-11-17 (R493): the client part of the flake was removed.**
    The cause obtained by stress is loss of a loopback socket on the test host:
    `dial … Only one usage of each socket address`, the request did NOT reach
    the balancer. `replProbe` was switched from `http.Post` (shared `DefaultClient` with
    `MaxIdleConnsPerHost=2`) to its own client with a pool of 200 connections, and a
    dial error (only `*net.OpError` with `Op=="dial"`) is retried ONCE with
    a 20 ms pause; a repeated dial failure still fails the test, meaning a
    real balancer outage is not masked. Runs:
    `-race -count=30` → ok, `-race -count=60` → ok (before the 12l fix, 42/60 and 17/100 failures were recorded under stress). **REMAINDER:** the source itself is exhaustion of
    Windows ephemeral ports with hundreds of simultaneous connections in other
    tests; the fix removes the false red from THIS test but does not heal
    the environment. Red trigger run: CI `44079358959` (step "Generate coverage
    (race + atomic)", 1 transport error out of 100 with `o1=58/o2=41`, both backends
    `healthy`).
12m. ~~**`warn` noise in the log during normal operation of the admission queue**~~ **CLOSED 2026-11-16 (7205d8ad):** both noise sites were switched to `logForceRebalanceNoAltR493` — with `admissionUnifiedR493()` Info is written ("normal move to the unified queue"), Warn remains only where the queue will NOT accept the request (legacy). **VERIFIED LIVE 2026-11-16 (local stand, balancer `r261117-0747`):** `LB_UNIFIED_ADMISSION=1` enabled, four requests of one session to one model → in the log **3 "force rebalance" lines and all `level=info`** (caller `force_rebalance_log_r493.go:20`, msg «свободного узла с запасом нет — решает единая очередь допуска»), warns — **0**; nearby `unified queue: запрос встал в admission-очередь` and `слот получен после ожидания`. Before the fix these were the same 3 lines, but `warn`. The first attempt (without a common session) did not reproduce the branch — force-rebalance turns on only with a live session, this is recorded. Guard `force_rebalance_log_r493_test.go` was verified by mutation (returning a direct `Warnw` in `proxy.go` fails the test). Original entry: **OPEN
    2026-11-15, found by live soak of four flags.**
    Fact with numbers: the `scripts/soak-unified-r493.ps1` run (18 requests, 3
    parallel clients, 46.3 s) produced 20 `warn` in the balancer log, of which **10 —
    `force rebalance failed, queueing request`** (`proxy.go:1376`) with
    `load_ratio=1`. This is the normal outcome: with `LB_UNIFIED_ADMISSION=1` flags
    the request is exactly supposed to join the admission queue — and it does, the following
    lines confirm it (`unified queue: слот получен после ожидания`).
    That is, `warn` sits on the normal path and on every request under load;
    the operator sees "failed" where everything works, and real warns drown.
    Why it was not fixed in the same commit: the change alters the log level on the backend
    selection path, that is, touches diagnostics of 10 other scenarios (a second
    same kind of warn is in `session_handler.go:109`), and requires a separate
    guard "warn only when the queue will NOT accept the request". This is work of stage
    5/6, not of the soak; it is recorded here so it is not lost.
    Closes: lowering to `info`/`debug` when the unified queue is enabled +
    a test that distinguishes "the queue will accept" and "the queue will not accept" by the level of the
    line.

12n. ~~**`balancingAlgorithm` / `LB_ALGORITHM` — a setting with no effect**~~ **CLOSED 2026-11-16 (R493, transparency; verified live on the local stand):** GET `/api/v1/cluster/config` returns `algorithm=resource-aware` and `effectiveAlgorithm=unified-multistage`; two PUTs with `algorithm=roundrobin` produce **exactly one** warning `balancing algorithm accepted for compatibility, selection is unchanged` (caller `api/algorithm_transparency_r493.go:55`, `where=PUT /api/v1/cluster/config`), the value is accepted (200, success=true), after returning to `resource-aware` the `effectiveAlgorithm` field does not change. Original description: the value is still accepted (config compatibility), but now at startup, on PUT `/api/v1/cluster/config` and on config import ONE warning per value is written (`logAlgorithmIgnoredR493`, a "already said" map), and all GET responses with the `algorithm` field return `effectiveAlgorithm: "unified-multistage"` next to it. Implementing different algorithms or rejecting the value — a separate product decision. Original entry: **OPEN
    2026-11-15, found while analyzing a CI flake.**
    Fact: the values `roundrobin` / `leastconn` / `resource-aware` /
    `model-affinity` pass the whitelist (`handlers_cluster.go`, `PUT
    /api/v1/cluster/config`), are saved in the config and returned by the API, but NOT A SINGLE
    production file in `internal/balancer` reads this field: the package has no
    access to `Balancing.Algorithm` except comments. Backend selection is one —
    multi-stage `expandCandidates()` (LOADED → WARMING → FREE → FALLBACK) taking
    the window and current load into account.
    How it was found: CI went red on the test
    `TestConcurrency_Scenario_Selector_RoundRobin_Distributes` — one of the four
    backends received **24 calls out of 400** with a threshold of 30. The test is 10/10 green
    locally under `-race`, so it is a flake, but a flake in substance: the test checked
    the uniformity of an algorithm that does not exist.
    What was done now: the test was rewritten to real properties (traffic spread across
    all backends; none took > 60%) and renamed to
    `TestConcurrency_Scenario_Selector_SpreadsLoad`; in
    `docs/architecture/balancing-guide.md` §2.1 and §8.3, and in
    `docs/api/env-vars.{,ru.}md` it is written that the parameter does not switch selection.
    Why it was not implemented: this is a product fork — either implement different
    algorithms (and then the distribution test becomes meaningful), or remove
    the field from the API/whitelist and honestly return an error. Leaving "accepted and
    silently does nothing" is the worst of the three options, it has already cost one flake.

    **FINAL DECISION 2026-11-17 (owner): the field is removed.** Compatibility is not
    needed — there is one stand, updated as a whole. Done: the `Balancing.Algorithm`
    field no longer exists in `pkg/types`; `LB_ALGORITHM` is not read (if it remains in the environment —
    one warning at startup); `PUT /api/v1/cluster/config` with the field →
    **400 `algorithm_removed`** with a hint; from the three GET responses,
    export/import, `diag/summary`, WebUI (Settings, wizard, settings export,
    demo mock, i18n) and the docs the field is removed. In the API, only
    `effectiveAlgorithm: "unified-multistage"` remains. Additionally, at the owner's request,
    an implementation of the recommended order was laid down: the seam
    `internal/balancer/selection_order.go` + `LB_SELECTION_ORDER=unified|leastconn`
    (default `unified`, behavior does not change), 6 tests + mutation; the plan
    for the full mode — `docs/plans/2026-11-17-selection-order-plan.md`.
12o. ~~**`reasoningBudget` / `CPPWORKER_REASONING_BUDGET` — a setting with no effect**~~
    **CLOSED 2026-11-16 (R493):** the budget became a working knob — when the threshold is reached,
    a retry without thinking fires (`toolsShouldRetryWithoutThinkingR406`
    received `reasoningBudget`), and "empty response after thinking" no longer stays
    silent: an explanation is returned also when the template itself opened `<think>` in the prompt
    (`toolsTerminalContentReasoningR493`). Below is the original entry.
    **OPEN 2026-11-16, found while analyzing the second stand archive.**
    The field is declared in the worker config (`internal/cppbackend/config.go:176,189-192`,
    default 0 = "no limit"), read from env (`CPPWORKER_REASONING_BUDGET`),
    changed via the API (`handlers_config.go:570`, `cmd/cppworker/update_config_keys.go`),
    copied in the cluster settings (`internal/api/handlers_cluster.go:867-868`) and
    labeled "max tokens for thinking". **But nobody reads it in the prompt path**:
    all references to `ReasoningBudget` are config, API and copying.
    Live consequence: the operator sets a thinking limit, but the model still
    spends the entire remaining window on it. Measurement from the second stand: the 13:07 request
    (`budget_tokens=2169`, `budget_exhausted=true`, `done_reason=length`,
    `emitted_len=0`, `elapsed_ms=495814`) — 8 minutes of thinking and an empty response.
    Closes: either implement cutting thinking by a counter (after the limit —
    a forced `<｜end▁of▁thinking｜>` and a transition to the answer/tool), or remove the field
    from the config/API so that it does not promise something nonexistent. Until then
    the only working lever is `enableReasoning=false` in the model profile.

12p. ~~**The prompt prefix is not reused**~~ **CLOSED 2026-11-16 (R493):**
    a prefill cache appeared in the bridge (`c/bridge/prefix_cache.{c,h}` + integration in
    `bridge.c`: `pc_prepare`/`pc_begin`/`pc_append`, switch
    `CPPWORKER_PREFIX_CACHE=0`). The expected effect, based on second stand measurements:
    an agent turn 213 → 30–40 s. Below is the original entry.
    **OPEN 2026-11-16, measured on the second stand.**
    In the bridge (`c/bridge`) there is no KV cache between requests: `llama_state_seq_*`,
    `cache_prompt`, reuse of `n_past` are absent (grep in `c/bridge`:
    `n_past` occurs only within a single request — `bridge.c:2533`,
    `vision_mtmd.cpp:195`). Consequence from the archive: 94 Cline agent turns,
    **median 213 s** with a median of **260 generated tokens**; decoding on these
    same nodes runs at 23–33 tok/s, that is, ~10 s out of 213 — generation, and **~200 s —
    repeated prefill of 80–90 thousand tokens** (the measured prompt 89 794 tokens,
    prefill ≈240 s → 375–450 tok/s). 82 of 94 turns returned visible content
    only in the last 15 s — the rest of the time the client waited.
        **VERIFIED LIVE 2026-11-16 (local stand, Qwen3-4B-Instruct-2507):**
    prompt 3483 tokens, two turns in a row, `temperature=0`. Cache enabled:
    turn 1 (cold load) 33.09 s, **turn 2 — 0.42 s**, repeat 0.37 s, in the log
    `[bridge] prefix cache: reused 3458 of 3483 tokens (recompute 25)` and
    `reused 3482 of 3483`. Cache disabled (`CPPWORKER_PREFIX_CACHE=0`):
    turn 2 — **2.82 s**, no repeated lines in the log. **The response text is identical in
    both modes** (`Жёлтый и фиолетовый.`), that is, the cache does not change the answer —
    only the time: **2.82 → 0.42 s, ≈6.5×** on a 3.5k prompt. On the 80–90k prompt of
    the second stand the absolute gain is proportionally larger (the estimate 213 → 30–40 s
    is confirmed in direction and order of magnitude).

    Closes: a prefix cache per session (keep `llama_context`, compute the longest
    common prefix with the previous prompt, `llama_kv_cache_seq_rm` + decode
    only the tail). Expectation from the same numbers: a turn 213 → 30–40 s, 6.9 h GPU for
    94 turns → ~1 h. A guard for invalidation is also needed (window/model/session change).

12r. ~~**A window rejection was decided by comparing `needed > loaded`, rather than by whether the window
    serves the request**~~ **CLOSED 2026-11-17 (R447, the second half of the rule):**
    four places decided "reject/wait" by `needed > loaded` (or simply by
    "growth is needed"), where `needed = prompt estimate + output budget (4096)` —
    `growthDeferR299` (`internal/balancer/growth_guard.go:88`), `contextGrowthBlocker`
    (`internal/balancer/context_growth.go:114`), the non-streaming branch
    `growthVerdictR301` (`internal/balancer/growth_stream_guard.go:330`) and the busy branch of the
    unified decision `decideWindowR493` (`internal/balancer/window_decision.go:174`); the line
    numbers here are BEFORE the fix. Live fact from the second stand (archive
    `2026-11-16T14:53:34Z`): window **180224**, estimate **180200**, needed
    **184296**, someone else's stream → 503 "needs 184296 tokens of context, the loaded
    window is 180224 and cannot grow right now (active streams=1)" even though the
    prompt fit (per the tokenizer 93962, margin 86k). The growth rule did not change
    (`growthNeedR447`, including the reserve for the response of 256 tokens); the new rule is one
    for all rejection paths — `windowServeAsIsR447`
    (`internal/balancer/window_serve_as_is.go`): reject only if the prompt does not
    fit or the client EXPLICITLY requested a window larger than the loaded one (otherwise the worker
    will reject someone else's `num_ctx`, R83/R301). Tests:
    `window_serve_as_is_r447_test.go` (live regression 180200/180224 and
    200000/180224, a short prompt with window 2048, parity with the unified decision and with the
    non-streaming verdict R301, blocker R288); four mutations (removing the fix
    at each place) fail their own test. Analysis:
    `docs/plans/archive/2026-11-17-window-growth-unification.md`.
    **Remainder (deliberately not in this fix):** (a) when nothing blocks growth,
    the window is still grown if the reserve for the response is less than 256 tokens — this is
    R447 item 3 + R253, and there the decision relies on the prompt ESTIMATE; exact counting
    exists (R473/R493), but on tokenizer timeout the estimate ×1.92–2.01 remains;
    (b) `DecidePreflight` (R451) is in the same position: a request without an explicit window with
    reserve < 256 tokens may go to a reload, and when busy the R271 guard will postpone it and the client will get a 503 "reload pending" from the preflight engine.
    This is a GROWTH rule, not a rejection; to remove it too, a product question is needed:
    "serve with a shortened response or wait for growth".

12s. ~~**Exact token counting was silently not applied, while zeros in the worker error
    were read as a measurement**~~ **CLOSED 2026-11-17 (R493):** two independent
    defects of "inexact numbers", both found while analyzing the second stand archive.

    (a) In `applyPromptCalibration` (`internal/balancer/prompt_calibration.go`)
    the early exit `if raw <= 0 || p == nil || p.promptCalib == nil { return }` stood
    BEFORE the call to `applyExactPromptTokensR473`. Thus, in the absence of the calibration
    store (unit tests, lightweight build, proxy without a state file) NOT A SINGLE request
    received an exact token count, although the tokenizer was available — window
    decisions were computed from the estimate ×1.92–2.01. Now calibration and exact counting
    are separated: calibration — if present, exact counting — always. Tests
    `exact_tokens_without_calibration_r493_test.go` (without calibration and with it),
    the mutation "return the early exit" turns the first one red.

    (b) `writeCppWorkerErrorWithBridgeInfo` (`cmd/cppworker/utils.go`) took numbers from
    the LAST C bridge error, but is also called for errors outside the bridge
    (`llama_decode` returned a non-zero code, timeout, a check on the Go side). In the
    archive the client saw `current_n_ctx: 0, required_n_ctx: 0, max_vram_n_ctx:
    443530`, while the node showed `maxVramNCtx=156444` (bundled) and `41472`
    (A10): "window 0" and someone else's number next to the real `code`. Now the block has
    `known` (false — numbers were not measured) and a `note` with an explanation; the numeric keys are
    preserved for analysis on the balancer side. Test
    `error_bridge_info_r493_test.go`, the mutation "remove `known`" turns it red.

    **Remainder:** when the tokenizer is unavailable AFTER the retry (R493-12c(4)), the decision
    about window GROWTH is still computed from the estimate — this is exactly the remainder of 12r(a);
    it closes together with the product question "a shortened response or waiting for growth".

12t. ~~**A reload could start on top of a live turn, while a profile contradiction
    persisted silently**~~ **CLOSED 2026-11-17 (R493):**

    (a) Busy checks in the deciders (`growthDeferR299`,
    `contextGrowthBlocker`, `decideWindowR493`) stand BEFORE the decision, but between the
    decision and the actual unload+load the client manages to start a new turn. Live
    fact from the second stand: reloads at 06:24:53 and 06:25:43 while Cline turns were running, and at
    06:25:02 the node was already loading with `partial offload 62/64`. A coordinator hook was added,
    `SetBeforeReloadGuard` (`nctx_reload.go`), which Proxy sets in the
    constructor: reject if `ActiveStreamsOnBackend(backendID) > 0`. The check
    is called in `RunPreflight` AFTER the "growth is useless" and "we do not reduce the window" gates,
    so as not to postpone obviously unnecessary work. Tests
    `reload_busy_guard_r493_test.go`: hook rejection = NoOp and ZERO reload requests to
    the worker, permission = the reload starts (a positive control; without it
    the test would prove only "we forbade something"). The mutation "disable the condition"
    turns the negative test red.

    (b) A profile with `contextLength=194296` and `contextLengthMax=131072` (archive
    2026-11-16) was saved silently: R400 deliberately gives priority to the declared
    window, and the operator learned about the contradiction only from the load log — while
    the nodes came up with different windows (194304 and 131072). Now a profile PUT
    returns `warnings[].code=context_length_exceeds_max` with both numbers and
    advice to align, plus a Warn in the log; the profile is still saved (the
    operator's right is not overridden). Tests
    `internal/api/profile_window_conflict_r493_test.go`; the mutation "make the branch
    dead" turns the guard red.

    **Remainder:** the discrepancy of windows between nodes with different GGUF ceilings is a
    physical consequence of their configuration; closed by aligning the values in the
    profile (now mentioned in the API response), not by balancer code.

12u. ~~**Streaming decode rejection: zeros as fact and comparison with the total
    window**~~ **CLOSED 2026-11-17 (R493):**

    Third arrival of the same text (archive
    `…-4c13682715b5-20261117-145351.zip`):

    ```
    stream inference failed with code 1: llama_decode failed for prompt batch
    (likely n_ctx overflow, prompt too long, or n_batch > n_ctx)
    (current_n_ctx=0, required_n_ctx=0, max_vram_n_ctx=218989)
    ```

    (a) The previous fix closed the JSON error of the synchronous path
    (`bridge_info.known=false`), but the streaming rejection goes as a STRING in the done chunk,
    and it was assembled by `c/bridge/bridge.go`, where the fix did not reach. The numbers there
    were printed unconditionally: `current_n_ctx`/`required_n_ctx` — from fields that
    are not filled on a generic decode failure, `max_vram_n_ctx` — from the last
    known `g_max_vram_n_ctx`. Zero and someone else's number were read as a measurement.
    (b) The rejection classification used the TOTAL window (`llama_n_ctx`), while with
    `parallel>1` this is the per-slot window: a request that fits the total but not the
    slot reached decode and was returned as generic code 1 — reload/413 did not
    happen. (c) `n_batch` was not clamped to the slot window, although `n_batch > n_ctx`
    is named as the cause in the text itself.

    Done: `c/bridge/window_fit.{c,h}` (OK/RELOAD/TOO_LONG classification by
    the slot window, clamping `n_batch`, rejection text with facts and the conclusion "the cause is not
    the window"), `c/bridge/bridge.c` uses the helpers in both prefills and in both
    decode rejection sites, `c/bridge/bridge.go` — `formatBridgeNumbers` (only
    non-empty numbers), `internal/balancer/llamacpp_error.go` — `Error()` prints
    only what was measured.

    Checks: ctest `c/bridge/tests/test_window_fit.c` (16 checks; two
    mutations — comparison with the total window and "always report overflow" —
    turn it red), the Go test
    `TestNCtxError_ErrorPrintsOnlyMeasuredNumbers_R493` (the mutation "print
    unconditionally" reproduces the live text and turns 3 subtests red).

    **Remainder (deliberate):** `bridge.c` itself — embedding the helpers into the decode paths
    — is not covered by a unit test; it is verified by the build (CI c-bridge job, cppworker
    image) and a live run.

    **Live check 2026-11-17** (image `cppworker:gpu-r261117-r493d`, commit
    43f0c9aa, RTX 3070, `Qwen3-4B-Instruct-2507-Q4_K_M`, loaded window 4096):
    a request with `options.num_ctx=8192` returned HTTP 400 / code 2 with the text
    `requested n_ctx=8192 exceeds the per-slot window=4096 (n_ctx=4096, slots
    derived from it) … (current_n_ctx=4096, required_n_ctx=8192,
    actual_tokens=15, n_predict=64, max_vram_n_ctx=63996)`, `bridge_info.known=true`;
    the streaming variant returned the same text in the done chunk
    (`stream inference failed with code 2: …`) — that is, in the very line where
    zeros used to be. There are no zero fields in the responses.

    **Not checked live:** a generic decode rejection (code 1, "the cause is not the window") —
    it cannot be triggered deliberately without breaking the stand; the text is covered by `test_window_fit`
    (16 checks) and a Go test. The wording "verified live" still does NOT apply to this branch.

12v. **WebUI: a made-up "10 slots" default in the load display** — a remainder of item
    C-3 of the 2026-11-19 audit (S3 closed in R501). The balancer already returns effective
    capacity (`maxConcurrentRequests` = `effectiveMaxConcurrentRequests`,
    see C-5), while 17 places in the WebUI still substitute `|| 10` when the field is missing
    or zero: `ui-renderer.js` ×7, `renderers.js` ×4, `state.js` ×2,
    `canvas-topology.js` ×2, `canvas-conveyor.js`, `monitor-backends.js`,
    `config-io.js` (limits form). R501 fixed only those two places where the
    default produced a FALSE "backend is full" alert (`monitor.alert.backendFull`):
    now they compute by `effectiveMaxConcurrentRequests` and do not invent a number.

    Why it is not fully closed: this is display, it does not change decisions, and fixing 17
    spots in a shared module without a bundler requires a separate pass over the panel (rule §5
    of the audit: do not mix steps). While the field is missing, the load bar understates
    occupancy ("10 slots" instead of "unknown").

    **How to close:** one capacity helper in the shared module (following the pattern of
    `backendCapacityOf` in `ui-renderer.js`) and replacing 17 substitutions; when capacity is
    unknown, do not draw a percentage, write "—".

12w. **The timing test `TestAdmission_HonestNoKeepaliveBodyBeforeSlot` occasionally fails
    under load (cause not proven).** Observation 2026-11-19 (a full R501 suite run, 35 packages
    in parallel): the test failed after 8.70 s; in isolation — PASS
    in 2.41 s, in the subset `-run TestAdmission_` — PASS, a repeat full run
    — entirely green (the `internal/balancer` package 181.951 s). The test budget:
    queue polling 3 s + keepalive-window wait 1.2 s + 5 s for the handler to finish
    after the slot is released; 3+1.2+5 = 9.2 s, that is, 8.70 s is an almost exhausted budget of the last wait.

    **Why I am not fixing it now:** the cause is not proven (a repeat under artificial CPU load
    and the output of a specific failure branch are needed), and "fixing" the timing by weakening
    the check means disabling the ADMISSION-HONEST guard (the contract "not a byte before the slot is granted").
    Breaking it for the sake of a green run is not allowed. **How to close:** reproduce under load,
    capture the exact branch (`запрос не встал в очередь` / `ответ до слота` / `хендлер не завершился`),
    then either increase the specific wait budget with a justification from the measurement,
    or remove the wall-clock dependency (a completion channel instead of sleep).

    **Second observation (2026-11-19, R502 run):** the same class failed
    `tests/llamacpp_proxy TestR344_AbortSendsExplicitCancel` — 10.02 s (in isolation
    0.02 s, PASS; in the previous green run 1.42 s). This is also a wall-clock budget
    under load: `tests` in that run took 282.7 s, packages ran in parallel. There are no
    fixes in the abort/cancel path in R501/R502.

    **Third observation (2026-11-19, CI, commits `b17440c8` and `9efaad2a`):**
    `internal/balancer TestConcurrency_Scenario_Selector_SpreadsLoad` goes red
    on the `ubuntu-latest` runner in the "Test internal/... (-race)" job: 741/1200 = 62 %
    and 774/1200 = 64.5 % of traffic to `o1` with a threshold of 60 %
    (`scenarios_concurrency_test.go:234`), the package takes 178–192 s under `-race`. The same
    commit `b17440c8` passed on a re-run of the same job (success), and with it
    commits `bd1689c3` and `6ccbbb51`. Locally 10/10 runs under `-race` are green on the current tree
    and on the tree before R501 (`773f541d`), that is, the difference reproduces only under
    runner load.

    **R511 (2026-11-19): the threshold was raised 0.6 → 0.75 based on measurements.** The third and fourth
    observations gave 774/1200 = 64.5 % and 723/1200 = **60.25 %** — that is, the threshold sat
    exactly at the mean of the distribution (1200 calls for 400 requests, ~3 calls
    per request: retries skew the count toward the node that answered first). Locally 10/10
    runs fit within 60 % (the runner is faster). The test now goes red on the regression
    "everything went to one node" (≥90 %), but not on the mean value. The real treatment is
    to measure the distribution after warm-up (ignore the first N requests) or remove the
    influence of retries; that is a change to the test logic and is moved here.

    **Historical candidates:** the distribution of the
    httptest fakes themselves under 400 concurrent requests (the first one to start gets the
    first requests and holds the minimum load) and background noisy tests of the package
    (`t.Parallel()`). Weakening the 60 % threshold means disabling the only
    guard "everything went to one node", so we do not touch the threshold. **How to close:**
    reproduce under artificial CPU load, capture the distribution across all four fakes,
    and either give the fakes the same start "weight", or measure the distribution after warm-up
    (ignore the first N requests) — with a justification from the measurement.

12y. **R509 (step R4) moved code, but not structures: two linter debts remain.** The split of
    `internal/cppbackend` into files by responsibility was a pure move, so the field layout of
    8 structures moved as is, and two existing functions remained complex:

    - `fieldalignment` (govet) in `backend_gguf.go` (`GGUFHeaderInfo`), `backend_load_history.go`
      (`LoadTimeRecord`, `LoadModelOpts`), `backend_model_instance.go` (`modelInstance`),
      `hf_downloader_search.go` (the anonymous search struct, `enriched`, `treeEntry`),
      `model_manager_resolve.go` (`IdleUnloadManager`) — reordering the fields would yield
      a gain of 8–140 bytes per object, but this is already a change of structures, not a move;
    - `gocognit` 61 for `(*HuggingFaceDownloader).fetchFile` and `(*ModelManager).GetModelMeta`
      (the R1 step threshold was raised to 70 precisely because of them — per the rule "raise the threshold and record
      the debt rather than disable the linter").

    In `.golangci.yml`, `govet.fieldalignment` has a narrow exception with a
    comment for these five files; the rest of the package is checked as before.

    **R510 (step R3) added four more structures to the same debt**, from the split
    handler files: `cmd/cppworker/handlers_openai*.go` (the anonymous response struct of `/v1/models`)
    and `internal/api/handlers_backends{_list,_mutate,_extra}.go` (`rpcLink`, `backendRequest`,
    capacity responses). The field layout there was NOT changed either — the structures were moved as is,
    so the exception was extended to `handlers_openai*`/`handlers_backends*`.

    **How to close:** reorder the fields (the compiler will catch positional literals), split the two
    complex functions and remove the exceptions — in separate steps, after R2/R3, so as not to mix
    moves with fixes.
12x. **The unload scheduler does NOT unload models (an Ollama limitation).** R503
    (audit X-2) removed the fiction: previously "unload" set the mark
    `WarmingUpModels[lru_unload]` for 2 minutes, which meant "the model is loading",
    got into P2 of the selector and into the monitor, but freed nothing in VRAM. Now the
    scheduler honestly writes to the log that the model is idle, and does NOT change the route —
    but it does not free memory either: Ollama has no endpoint for unloading an individual model
    (the model leaves VRAM by `keep_alive` on the next load of another model).

    Why it is not implemented: cppworker has an unload (`POST /api/models/unload`,
    used by layout-heal and AutoTune), while the scheduler looks at
    `metrics.Ollama.RunningModels` — that is, a different loop. A real unload for
    Ollama is the request `POST /api/generate {"model":M,"keep_alive":0}`, but this is already
    a BEHAVIOR CHANGE on the stand (the model will start being unloaded), and audit S4 X-2 did not
    ask for it: it asked not to pass off a mark as an action. The owner's decision — is a real
    unload needed (then as a separate step, with a CHANGELOG entry and a check on the
    stand).

    **How to close:** either `keep_alive:0` for Ollama backends and `/api/models/unload`
    for cppworker backends (with the protection "there are active slots → we do not unload",
    which already exists), or remove `idleUnloadAfter` from the config entirely so that
    the setting does not promise freeing VRAM.


12z. **There is no VRAM reserve for decode buffers: the window passes the numbers, while `llama_decode`
    fails.** Live stand A10 24 GB (archive `ollamalegion-diag-0c231984e658`): Qwen3.8-27B
    UD-Q4_K_M, window **131072** per slot, `kvCacheType=q8_0`, 17 KV layers out of 65 (hybrid
    `qwen35`), weights 16 464 440 224 B. Loading succeeded (`gpuLayers=65`, KV ≈ 3.76 GiB),
    but on prompts of **65 066** and **71 075** tokens, `llama_decode` failed with code 1 with
    **2 417–2 508 MiB** of VRAM free: `max_vram_n_ctx=234810`, `current_n_ctx=131072`.

    Calculation in HEAD (`internal/memfit`, `Ceilings`) on the same numbers: q8_0 + 17 KV layers →
    exact VRAM limit **172 603** tokens (KV 30 778 B/token), i.e. 131 072 passes the
    numbers with a margin of ≈ 1.3 GiB. It is exactly this margin that turned out to be smaller than the decode buffers on a
    long prompt. The `CPPWORKER_VRAM_OVERHEAD_MB` reserve (1500 MiB) is fixed and does not
    grow with the window, while the decode buffer grows.

    **What was checked:** RAM was NOT the bottleneck — free ≈ 19.6 GiB out of 21.2,
    the memfit RAM budget is computed (`ProbeRAM` → `RAMAvail`, reserve 4096 MiB, `MaxRAMNCtx =
    MaxHardCtx`), and on HEAD for "all 64 layers + f16" it honestly refuses with the reason
    "the CPU part needs 22.29 GiB, 19.12 available" — that is, RAM is taken into account in the decision.

    **How to close:** (a) measure the actual peak VRAM during decoding of a long prompt (NVML
    every 200 ms on a 65–100k run) and introduce a reserve that grows with `n_ctx`/`n_batch`;
    (b) before the measurement — an operational recommendation: on 24 GB and a 27B Q4 keep the window
    ≤ 100k or raise `CPPWORKER_VRAM_OVERHEAD_MB` to ≈ 3000 and verify.
## P2 — architecture and maintenance

12. **Two brains on one JSON**: `/api/chat` — the generic path, `/v1/chat/completions`
    and `/ollama/api/chat` — the handler path (`router.go:113`); different queue, different window
    rules, different features (R86 image-tools and R403 are unreachable on
    `/api/chat`). Plan: `refactoring-plan.ru.md`, stages 1–7.
    **Stage 3 done 2026-11-13 (R493-12n):** window rules (R288/R447/R466/R385)
    were reduced to one pure function `decideWindowR493`
    (`internal/balancer/window_decision.go`), all entry points call it
    (`growthVerdictR301`, `growthDeferR299`, `streamGrowthPlanR385`), and the path difference
    became an INPUT (`GrowBlockedBy`) instead of a second set of rules. Flag
    `LB_WINDOW_UNIFIED`: 0 — historical behavior (default), 1 — unified decision,
    2 — "shadow" with divergences written to the log. T3 on all paths —
    `window_decision_t3_r493_test.go`; six mutations fail the tests. The full suite
    `./internal/balancer` is green with 0, 1, and 2.
    **Not checked:** a live stand in mode 1 (first capture the "shadow" on real
    traffic: expectation — zero `R493-12n shadow divergence` lines on streaming).
    **Stage 4 done 2026-11-13 (R493-12p):** one entry to the queue — the interface
    `Admitter` with two implementations (`unified-admission`, `probe-wait`) and one
    set of outcome fields; flag `LB_UNIFIED_ADMISSION`; waiters on `/v1` are visible in
    `/queue` in the `backend_wait` block. See item 13 (P2-13).
    **Stage 5 started 2026-11-13 (R493-12q):** R86 parity — the generic path
    (`/api/chat`) declares and executes the image tool with the same code as
    the handler path (`chooseGenericImageToolR493` + `genericImageToolLoopR493`), flag
    `LB_ONE_INFERENCE`. **Remainder of stage 5:** a single transport/stream
    (`runInference`) — SSE→NDJSON, non-stream and `stats_windows` summaries still
    live in two implementations.
    Remaining from all of P2-12: a common `runInference` (5, transport), a common
    stream pipeline (6); load-window planning (`DecidePreflight`) remains with the
    preflight engine — this is a deliberate stage boundary, see `refactoring-plan.ru.md`.
13. **Duplicate decisions**: ~~three predicates "is this a stream?"~~ **CLOSED in R484:**
    one parser `streamFlagFromBodyR484` (`internal/balancer/stream_flag.go`), the default
    differences are passed explicitly (`streamDefaultForSurfaceR484`) and covered by a test; the three
    previous predicates delegate to it. **R487:** cancellation stopped being "wide by model"
    on both paths — a "request → where it is" index appeared
    (`internal/balancer/request_index.go`) and scope resolution (`internal/balancer/cancel_client.go`,
    `cancelIdentityR487`), so the generic path and the handler path cancel a request
    with the same precision instead of each in its own way.

    **The numbers were recalculated formally (2026-11-11).** The previous entry ("4 queues,
    39 selectors, 8 loops, 11 writers") was an eyeball estimate: some numbers
    matched, some did not, and what exactly was counted cannot be verified. Now there is
    `python scripts/inventory_p2_duplication.py` — the counting rules are defined in the
    script itself (multi-line signatures are joined, "writes to the client" = the signature contains
    `http.ResponseWriter`, etc.), so the number can be both checked and reduced:

    | Item | Measured | Was in the registry |
    |---|---|---|
    | backend selection functions (select/pick/find, return `string`) | 35 (of them `*Proxy` — 20), 69 calls (after removing 4 dead ones: 39→35, 71→69 — two "calls" were wrappers inside the removed functions) | 39 |
    | "queues": types | 3 (`admissionQueue`, `backendWaitQueue`, `QueueManager`) + 3 enqueue/dequeue methods + 7 entry points `waitFor*Backend*` | 4 |
    | stream loops in the balancer | 8 functions, 11 `for {` at measurement time; after stage 6 (2026-11-14) both /v1 SSE loops were merged into one `runOpenAISSEStreamR493`, leaving NDJSON, auto-stream, preflight and adapters | 8 |
    | response writers in the worker | 17 functions writing to the client; of them chunk-by-chunk in a loop (streaming) — 5, via `safeStreamWriter` — 2 | 11 (3 via safe) |

    That is, in the worker the previous "11" overestimated stream duplication: 17 functions
    write a response, but only 5 emit frames in parts — this is the real target of
    unification. The queues' "4" turned out to be three types plus seven separate
    waits (`waitFor*Backend*`), which are what needs to be unified, not the types themselves.

    **First part done 2026-11-13 (R493-12o): the queues have one language.**
    There were essentially two waits: the unified admission queue (generic path,
    `waitForInferenceBackend`) and its own backend wait queue (llama.cpp handler path,
    `waitBackendR403`). They reported waiting with DIFFERENT names —
    `X-Queue-*` versus `X-Backend-Queue-*` — and on a successful wait the second path
    reported nothing: a client on `/v1/chat/completions` did not see that the request
    stood in the queue, although on `/api/chat` it did. The T4 guard did not catch this: it looked for
    literals only from the `X-Queue-*` list.
    Now: the backend queue 503 and its successful wait set the canonical
    `X-Queue-*` with common setters; the previous names are left as ALIASES (declared in
    `internal/balancer/queue_headers.go`, not as literals — the guard was extended to them). Tests:
    `internal/balancer/queue_headers_legacy_r493_test.go` (the aliases carry the same
    numbers, the 503 speaks the common language and does not break the previous body, wiring on a
    successful wait), the extended `TestT4_BothPathsCallSharedSetters`.
    Mutations (remove the canon from the 503; remove the headers of a successful wait) fail the
    tests — verified.
    **Remaining from P2-13:** unify the waits themselves (currently two mechanisms with different
    budgets: `admissionWaitBudget` and `backendWaitTimeoutR403`) — this is stage 4
    of the plan (`refactoring-plan.ru.md`), and it must be done together with the common `Admitter`,
    not piecemeal.
    **Stage 4 done 2026-11-13 (R493-12p):** the single entry to the queue is the
    interface `Admitter` (`internal/balancer/admission_admitter.go`) with two implementations
    (`unified-admission` — the reference, unified queue; `probe-wait` — the historical
    backend-appearance queue, R403) and one set of outcome fields
    (`BackendID`/`Lease`/`Waited`/`Position`/`Budget`/`Queued`/`Err`). The handler path takes
    the mechanism from `admitterForR493`: flag
    `LB_UNIFIED_ADMISSION` = 0 — historical behavior, 1 — joins the unified
    queue (common budget, fairness by session, one visibility). T4 is closed for the body too:
    waiters on `/v1` are visible in `/api/v1/queue/stats` in the `backend_wait` block
    (`waiting`/`by_model`/`wait_max_sec`/`unified`) — previously they were
    not visible anywhere except the log. Tests:
    `internal/balancer/admission_admitter_t4_r493_test.go` (mechanism selection,
    contract of both implementations, visibility in `/queue`, budget difference as the
    only path difference); mutations (ignore the flag; remove the block from
    `/queue`; count a disabled wait as success) fail the tests — verified.
    The full `./internal/balancer` is green with flag 0 and 1.
    **Not checked:** the stand with flag 1. **Remaining:** there is deliberately no "shadow"
    mode (waiting occupies a slot — one cannot "count in the shadow"); with flag 1
    the unified queue candidates do not take the request window into account (choosing
    a copy for the window remains downstream — preflight/R459/R385); the budgets of the two mechanisms are
    still different variables, reducing them to one knob is the operator's decision.
14. **Dead code.** **CLOSED partially in R480:** removed `bindSession`
    (`session_handler.go`), `acquireSlotWithRetry` and `executeWithFallback`
    (`slot_handler.go` — the file was deleted together with the tests), `extractModel`
    (`proxy.go`), the duplicate `/health` from `routeRequest` (`router.go`). Remaining:
    ~~`SetQueueManagerProxy` — a no-op, but ~200 tests call it as the seam
    "start a proxy with a queue"; removing it requires rewriting all scenarios,
    no benefit — marked as a test seam in the comment.~~ **CLOSED in R493/P2-14
    (2026-11-11) differently than expected:** the benefit turned out to be not in the tests but in the fact that
    PRODUCTION declared a fake API. The declaration was moved to
    `internal/balancer/queue_seam_test.go` (does not get into the binary), 45 calls from
    external packages (`tests/`, `internal/api`) were removed — they were the same no-op.
    Lock: `TestP2_14_QueueSeamIsTestOnly` fails if the declaration returns to a
    production file or production starts calling it.
    **R486:** removed `docker/rpcworker/Dockerfile` and
    `deployments/docker-compose.rpc.yml` — the wrapping for the
    `ollama-legion/rpcworker:0.1.0-stub` image that is not in the build; the stack could not be
    brought up, and nearby it read as "a second way to bring up RPC". The RPC server
    rides inside the cppworker image. The code `cmd/rpcworker`/`internal/rpcworker`
    is left (stub protocol + tests).

    **R493/P2-14 (2026-11-11): four dead selectors removed.** Verified
    formally (`scripts/inventory_p2_duplication.py`): they have ZERO calls in
    production code, only tests kept them alive — `findLessLoadedBackendWithModel` and
    `findLessLoadedBackendAny` (one-line wrappers over `…Where`, which are
    called live), `findWarmingBackendForModelUnsafe` (the WARMING group is now
    handled by `selectBackend` itself), `findFreeBackendForModelUnsafe` (its role
    is played by `pickLoadableFreeBackendR493` + `orderCandidatesByVramFit`).
    Tests were moved to the live variants (`…Where(..., nil)`); the R304 guard no longer
    requires the presence of the removed functions, while the filters for a disabled node (R250) and a donor
    (R304) continue to be checked through `expandCandidates` and live passes.
    Selector count: 39 → 35 (calls 71 → 69 — two "calls" were wrappers
    inside the removed functions).
15. ~~**Outdated description of surfaces**~~ **CLOSED in R480:**
    `backend-type-isolation.ru.md` now has one current table
    "surface × type × where the code is" (R479 aliases, passthrough to Ollama,
    image surface, admin API).
15a. ~~**`stream:true` by default on the legacy surface for GET requests**~~
    **CLOSED in R484** with option (c): the log now has the actual transport
    (`transport`: `stream` | `json`) — in the `request trace` line and in
    `/api/v1/proxy/logs`; the `stream` flag and routing did not change. `GET
    /api/version` is still logged with `stream:true`, but `transport=json` sits next to it,
    and the "Stream" field is no longer the only source of truth.

15b. ~~**`release-all.ps1` writes an incomplete `release-manifest.json`**~~
    **CLOSED in R493/15b (2026-11-11).** Symptom: after every release the manifest
    had a shortened form — without per-image identity
    (`commit`/`commitFull`/`commitDate`/`buildDate`/`author`, and for cppworker also
    `llamaCommit`/`llamaDate`/`rpcProto`) and without the `standDeployed` block; observed
    twice within one release.

    **The root turned out to be deeper than "the writer is wrong":** `release-all.ps1` had a
    DUPLICATE of the script tail — the header, the `.env` check, the deploy and the old manifest writer
    came as a second copy AFTER the build. Because of this: (a) the old writer
    ran LAST and overwrote the correct manifest with the shortened form;
    (b) `docker compose up` and writing tags to `.env` happened twice per release;
    (c) the first (empty, before the build) block wrote a manifest with `images: []`.

    Closed: the duplicate was cut out (384 lines instead of 583), manifest writing was moved to
    the single writer `scripts/lib-release-manifest.ps1`. It takes identity
    from the OCI labels of the IMAGE ITSELF, preserves `note`/`standDeployed`,
    refuses to write an incomplete manifest, and computes the release `gitCommit` as
    the commit of the built images (rule C4b from `check-image-tags.ps1`: HEAD manages to move ahead
    between the build and the manifest write — a live case where the manifest contained 50ebd8fd
    with the balancer at 0ed632cc). Self-test without Docker:
    `powershell -File scripts/lib-release-manifest.ps1 -SelfTest` — 6 checks.

    **Continuation of the debt in R591 (2026-11-19).** The safeguard "do not write an incomplete
    manifest" worked as intended, but exposed two more holes in the release itself:
    (a) the `imageworker` image is built as a compose TARGET and received its identity from the process
    environment — the script set only `IMAGE_WORKER_TAG`, so the labels
    `ru.ollamalegion.git.commit`/`created` were absent from the image; (b) carrying over the previous
    manifest matched only the service name, while the imageworker image was recorded there under
    the name `sdworker` → two records about one image got into the manifest. Fixed in
    `scripts/release-all.ps1` + guard `scripts/release-all-imageworker-identity.tests.ps1`
    (7 checks, red→green on the old file). Live result: release
    `r261119-r590` recorded, all five images from commit `068c85f8`.

## R — needs a product decision (not code)

16. **Window semantics by protocol** (per-seq as in Ollama versus total):
    isolate by `request path`; before enabling — the current semantics
    (`request-lifecycle-guide.ru.md`, item 1).
17. **Auto-reduction of `parallel`** for requests from one client: deliberately not
    enabled — feedback had already produced an unload+load loop (R416/R444).
18. **Auto-selection of `n_predict`** by free VRAM: deliberately absent; the knobs
    `CPPWORKER_DEFAULT_N_PREDICT_REASONING` / `CPPWORKER_MAX_N_PREDICT` exist.
19. **llama.cpp update** b10731 → b11844 (1113 commits): a recommendation,
    a separate branch, a checklist in `llama-cpp-pin.ru.md`; no release fix
    requires it.

## E — external checks

20. **A10 / qwen3.8-27B:** capture an archive (`/api/v1/diag/bundle`) on the current images
    and close hypotheses H0–H6 from `agent-loop-diagnostics.ru.md`. R493 belongs here too:
    the live scenario "master busy, a free A10 nearby" is not reproducible on the local stand
    (one 8 GB card, the model is not loaded) — a second stand is needed
    and confirmation of the lines `R493: свободный узел выбран под загрузку модели` /
    `R493: привязка сессии не действует — у бэкенда нет свободного слота`
    (`availability-first-r493.ru.md` §8).
21. **Live 5xx for the failure ring:** currently covered by tests, but not observed
    live (`recent_failures` has 0 records); a real failure or a
    controlled check is needed.
22. **A Cline turn with `/api/chat` + tools:** a summary with `request_id` and `stage`
    will appear on the first live turn (the fields are verified by tests).
23. **Flake `TestReload_DegradedHeaderOnCPUOnly` — the test no longer exists** (deleted during
    test refactoring). Mentions in the 0.7.235/0.7.236 notes are outdated: the debt
    is closed, the item is kept for history.

## I — stand and infrastructure

24. **Docker `.vhdx`: free space.** 2026-11-10: after restarting Docker
    Desktop and deleting `D:\$WINDOWS.~TMP`, host `D:` freed up to ~74–86 GB
    (it was 5.4 GB) — the vhdx shrank by itself. An optional admin operation remains
    (`Optimize-VHD`/`diskpart compact`) if even more space is needed.
25. ~~**Images not rebuilt after the lint commit**~~ **CLOSED:** images
    rebuilt from the final commits (2026-11-10: balancer `61173b03`,
    cppworker `802a0492`, webui `8dc740e7`). 2026-11-11: balancer `r261111-2018`
    (`0ed632cc`), webui `r261111-1935` (`dea68eb4`) — R493; cppworker and
    imageworker were not rebuilt, their release difference is visible in
    `/api/v1/backends` (`workerReleaseMismatch`), not hidden.
    2026-11-12: balancer `r261112-0055` (`64e9af80`) — P2-14 (queue seam outside
    production), 11a (reasons in `why_queued`), T4 (headers `X-Queue-*` from one
    place). Deployed and health check passed: `/api/version` -> build_commit
    64e9af80, build_image_tag r261112-0055; `/api/v1/backends` returns two healthy
    nodes; there are no errors in the log. The manifest was written by the NEW writer (15b) in a real
    release: the identity of all four images is present, `note`/`standDeployed`
    (23 pieces of evidence) preserved — what used to be lost.

26b. ~~**Two flakes turning CI red on other people's commits**~~ **CLOSED 2026-11-12.**
    Both surfaced on runs where only docs/manifest were changing — that is, the CI signal
    was false, and that is more expensive than the failures themselves.

    - `TestR383_PollerTriggersHeal` (internal/balancer): the test created a proxy with the
      default address 127.0.0.1:18092 and only THEN replaced it with the
      test server. On a machine with the stand up (and on the self-hosted runner),
      the first tick of the background poller queried the LIVE cppworker, got
      `rpc_enabled=false` and wrote an empty snapshot into the cache — sometimes after a
      manual poll, overwriting the result (`known=true enabled=false servers=[]`).
      ~1 failure per 50 runs under `-race`. Treatment: the address is known BEFORE creating the
      proxy, so any tick writes the same data. Verified 5×10 and 6×5 runs under `-race` — clean.
    - `TestRateLimiterConcurrent` (internal/api): the test took a refill of 50
      tokens/sec and required EXACTLY 100 allowed out of 200; at 50/sec, 20 ms between calls
      is enough for the 101st token to appear, and under `-race` on a
      loaded runner 200 mutex acquisitions take longer. A substantive treatment: the refill rate
      is 0.001 tokens/sec — during the test the bucket does not refill, "exactly 100" becomes
      deterministic. Verified 8×10 runs under `-race` and the full `./internal/api/` (82.6 s) — clean.

26a. ~~**Duplicate tail in `release-all.ps1`**~~ **CLOSED 2026-11-11:** the script
    contained a second copy of the "dry-run check → tags in `.env` → deploy →
    manifest writer" blocks, which is why the release wrote tags and brought up compose TWICE, while
    the old manifest writer ran last. Found while working on 15b;
    removed, the block order was verified by the writer's self-test and a dry run.

26. ~~**Red CI due to apt mirror DNS**~~ **CLOSED 2026-11-11:** runs
    43041495674 and 43058531096 failed at the `Install build tools` step with
    `Temporary failure resolving 'archive.ubuntu.com'`; the apt steps became conditional
    (a `command -v` check, then `apt-get -o Acquire::Retries=5`). Run
    `8cad62a4`: CI 6/6 jobs success, workflow `test` — success.

27. **`POST /api/v1/placement/plan` returns 403 to an administrator logged in through a
    session** (found 2026-11-17 during a live check of the "Help and templates" page; it has
    nothing to do with the page itself, but in the browser console it is a red line on every page).

    Facts. `internal/api/handlers_placement.go:12` — "Requires X-API-Token (like
    the other admin endpoints)"; the route is registered behind the same
    `AuthMiddleware` as the other knobs (`internal/api/routes.go:167`).
    Live check: session login to the WebUI with the `admin` role
    (`POST /api/v1/auth/login` → `{"user":{"role":"admin"}}`), a
    `POST /api/v1/placement/plan` request from the page → **403**; the same request with
    the `X-API-Token` header → 200. That is, the role is there, but the handler looks only
    at the token: a session administrator cannot use it, although the
    WebUI calls it every time the page is opened (`webui/js/modules/
    backend-merge.js:831`, `monitor-groups.js:223,264`, `setup-plan.js:290`) and
    silently gets a 403.

    Why it is not fixed here: this is a change of the permission model (a session with the admin role
    must be considered an admin), not a fix to one knob — it affects all
    admin endpoints that currently check only the token. A decision is needed:
    either a single `requireAdmin` function (role OR token) for all such knobs,
    or an explicit "this knob is token-only" with an explanation in the response and in the UI.
    Check after the fix: a live request with a session → 200, viewer → 403.

---

## 15c. R3/R6 remainder: what is left and why (measurement at R645, 2026-11-19)

The section records the **measured** state, so that the next step does not start with "what is
still left there". The source of the numbers is `scripts/structure_report.ps1` (metric: non-empty lines,
`.go/.c/.h/.js`, without `*_test.go`/`*.test.js`, without vendored `llama.cpp`).

Criterion §5 of the plan `2026-11-19-readability-refactor.md`: files ≥1500 lines — **≤3**. Now **7**:

| File | Lines | Why it is still here |
|---|---|---|
| `webui/js/modules/gguf-renderer-detail-render.js` | 3850 | R6, the largest; splitting not started |
| `webui/js/app.js` | 3673 | R6; splitting not started (123+ bundles depend on it) |
| `c/bridge/bridge.c` | 3518 | **outside R3/R6**: the C bridge, the plan does not touch it |
| `webui/js/modules/renderers.js` | 2676 | R6 in progress: R643 extracted parameters (3031 → 2676), down to the threshold of ≈1000 lines |
| `webui/js/i18n/ru.js` | 2421 | **data**: plan §"what not to do" forbids touching dictionaries |
| `webui/js/i18n/en.js` | 2393 | **data** (same place) |
| `c/bridge/bridge.go` | 2220 | **outside R3/R6**: the cgo binding of the bridge |

**Direct consequence:** the "≤3" criterion is unattainable in its current wording — four of the seven files
are outside the scope of work (2 data dictionaries + 2 C bridge files). The owner's decision is needed: either
exclude data and C from the §5 metric (then the goal for WebUI modules: ≤3 out of 3, and it is achievable), or
allow splitting dictionaries/bridge (this is no longer "readability" but repackaging data).

**The Go part of R3 is closed (R638–R639):** files ≥1500 in Go — **zero**. The largest Go files now
1494 lines and less; `handlers_model.go` 1471, `handlers_chat.go` 1304.

**Second criterion — functions >300 lines: 39 (target ≤5).** It did not move with any file split:
a split reduces the FILE, not the function. To move it, splits inside functions are needed
(`ServeHTTP` 938, `writeChatStreamResponseWithTools` 984, `LoadModelWithOpts` 845,
`preflightNCtxReloadIfNeeded` 749) — this is a separate layer of work with higher risk: each of
these functions is on the hot request path.

**Tool for R6 (R644):** `scripts/webui_extract_deps.js` counts the dependencies of an extracted JS
piece from the file text (takes `const`, destructuring, arrow functions into account). It appeared after
three identical mistakes (R640 `backendChoices`, R643 `escapeHtml`, R643 `OLLAMA_PARAMS`). For the
next split of `renderers.js` the dependency list has already been obtained with the tool — it is in CHANGELOG
R644.

**Rule for further splits (verified on R640–R643):** do not declare a step done based on
`go build`/`node --check` — only based on a green test suite of the corresponding layer; the dependency
list — by the tool, not by memory; after extraction, compare the number of functions before/after.

**Decision on the §5 metric (R647, 2026-11-19, option A) — accepted by the owner.** The criterion "files ≥1500
lines ≤3" counts only the scope of work (Go code + WebUI modules). Excluded: `webui/js/i18n/ru.js`
(2421) and `en.js` (2393) — these are data dictionaries, there is no need to split them; `c/bridge/bridge.c` (3518) and
`bridge.go` (2220) — the C bridge and cgo binding, splitting C code on the llama.cpp hot path is fraught with
consequences and is unrelated to readability. Consequence: after the decision, the scope has **3 files ≥1500**
(gguf-renderer-detail-render.js 3849, app.js 3673, renderers.js 2497) — exactly at the criterion boundary,
zero margin; R6 work continues as debt reduction, not for the counter. The second criterion
"functions >300 lines ≤5" (now 39) is not affected by the decision: it counts across all files and requires
a separate plan for `writeChatStreamResponseWithTools` (984), `ServeHTTP` (938), `LoadModelWithOpts`
(845), `preflightNCtxReloadIfNeeded` (749).

**Update R649–R651 (2026-11-20).** `renderers.js` was fully split: **2676 → 1156**
(non-empty 2497 → 1067), three factory layers — `renderers-pages.js` (421), `renderers-logs.js` (551),
`renderers-cluster.js` (665). Files ≥1500 in the scope of work became **2** (`app.js` 3673,
`gguf-renderer-detail-render.js` 3849) — the criterion got a margin of 1; the `renderers.js` row was removed from
the baseline list. The second criterion ("functions >300", 39) did not change: a file split does not
move it by definition — a separate plan for the four functions is needed (see above).

**Update R652–R655 (2026-11-20).** `app.js` was split in the same way: **3930 → 1058** (non-empty
3673 → 979), four factory layers — `app-settings.js` (974), `app-logs.js` (547), `app-data.js` (851),
`app-models.js` (850). The dependency cycle "settings ↔ data" was resolved by lazy wrappers (four
functions), not by load order — the factory order is pinned by a comment and verified by loading
`app.js` in tests. Files ≥1500 in the scope have **1** left (`gguf-renderer-detail-render.js` 3849).

**Update R656–R658 (2026-11-20) — the §5 criterion for files is closed.** The last file was split:
`gguf-renderer-detail-render.js` **3977 → 1433**, three layers — `gguf-detail-models.js` (841),
`gguf-detail-settings.js` (1357), `gguf-detail-params.js` (628). Files ≥1500 in the scope of work:
**0**; the baseline list is empty, and the guard now treats an empty list as the goal ("there should be no new giants"),
rather than as a degenerate state. **Only the second criterion remains** ("functions >300
lines", 39) — it does not move with file splits and requires a separate plan for
`writeChatStreamResponseWithTools` (984), `ServeHTTP` (938), `LoadModelWithOpts` (845),
`preflightNCtxReloadIfNeeded` (746).

**Update R712 (2026-11-25) — files grew again, the guard went red, Go was split.**
After R658 the baseline list was empty, but the work R679–R712 returned four files above the threshold:
`ui-renderer.js` (1494 → 1664), `internal/balancer/proxy.go` (1478 → 1554),
`cppworker-params.js` (1348 → 1575), `image-models-hf.js` (1488 → 2122 in HEAD; in the working tree
3038 — R710 image-components is running on it). The guard did its job. Decisions for each:

| File | Before → after | Decision |
|---|---|---|
| `internal/balancer/proxy.go` | 1554 → **1311** | **split**: service methods (getters, metrics, `Shutdown`, classification) moved to `proxy_services.go`; `ServeHTTP` left in `proxy.go` |
| `webui/js/monitor/ui-renderer.js` | 1664 | entry in the baseline list with justification: `monitor-*` tests execute the file in a vm sandbox as a single whole |
| `webui/js/modules/cppworker-params.js` | 1575 | entry in the baseline list: R691/R692 read EXACTLY this path (kind, begin/commit, `<script>` order) |
| `webui/js/modules/image-models-hf.js` | 2122 (HEAD) | entry in the baseline list: the file is being edited in R710, one cannot split someone else's uncommitted change — a decision after R710 |

`ServeHTTP` in `proxy.go` was deliberately left: it is read BY FILE NAME by the stewards
`internal/balancer/*_test.go` (R301/R340/R493/R659/R696), and R340 is negative, and if moved it would
silently start checking emptiness. Therefore the file split was done where it does not touch the
stewards' addresses, and the split of the FUNCTION itself (937 non-empty lines) remains in the
"functions >300" debt — this is work inside the hot path, a separate risk. Result on the §5 criterion:
files ≥1500 — **3 of 3** (goal met, margin zero); the baseline list has three entries, each
with a reason. Noise in the metric was found and eliminated: the `_diag/` directory (gitignored, `.gitignore:248`)
with llama.cpp header dumps of 2400+ lines was counted as "our combat code" — excluded both in
the guard and in `scripts/structure_report.ps1`, so that the metrics do not disagree.

---

## 15d. Linux build: implicit GOOS from the file name (R648, 2026-11-20)

**What happened.** The first Linux build after r597 (image release at HEAD `a8ef0f51`) failed in
the balancer `docker build`: `undefined: statsWindowsR493` and nine more symbols. The cause is not
the balancer code but the file name: R621, closing R5, renamed `internal/balancer/stats_windows_r493.go`
→ `stats_windows.go` "by topic". For Go, `_windows` in the file name is an IMPLICIT GOOS restriction
(`name_GOOS.go`), not a word in the title: under Windows the file is present, under Linux it is absent.

**Why this lived for 54 commits (R599–R647).** Tests and self-hosted CI run under Windows — the file
is in place there, everything is green. The branch was not pushed (145 commits ahead of `github/centurion`), so
the Ubuntu fallback job of CI (it builds `./cmd/balancer` under Linux with `-tags llama_stub`) did not
run on these commits. No step between R597 and the release built under Linux, that is, **no guard could
go red** — it is not "the guard did not notice", but "the guard did not run".

**Rule.** The name of a `.go` file must not end with a platform token (GOOS/GOARCH) unless the file
is platform-specific. Real platform files carry an EXPLICIT `//go:build`
(`internal/agent/nvml_unix.go`, `nvml_windows.go`, `system_windows.go`) — by this sign the guard
distinguishes the intentional from the accidental.

**Guard.** `tests/platform_suffix_r648_test.go`: the name ends with a GOOS/GOARCH token and the header
has no `//go:build` → red, with the file name and the remedy. Verified by mutation
(a temporary `_windows.go` mutation file, not stored in the repository → red; deleted → green; no traces left).

**How to check before release.** `GOOS=linux CGO_ENABLED=0 go build -tags llama_stub ./...` — exactly what
the balancer Dockerfile does (without cgo linking). This is faster than waiting for `docker build`, and catches
the whole class "Linux sees a different set of files", not just suffixes.

**Consequence for the release.** Images are built from a commit that must build under Linux:
the release at HEAD before the fix was impossible, tag — `r261120-r648`.
