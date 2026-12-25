# Availability first: why a request queues even with free backends (R493 analysis)

**Date:** 2026-11-11 · **Basis:** two archives of the second stand
(`2026-11-11 09:05` and `10:23`) + repository code and documentation.

This is an analysis, not a list of patches: first — what the documentation promises, then —
where the implementation diverges from the promise, then — what must change so that the
divergence disappears in substance.

---

## 1. What the documentation promises

`docs/architecture/balancing-guide.ru.md` §2.1 ("Backend selection algorithm v2")
describes four priorities and four stages:

| Priority | Condition |
|---|---|
| **P1 LOADED** | model in memory, `loadRatio < triggerLoadThreshold` |
| **P2 WARMING** | model is loading |
| **P3 FREE** | free slots, model not loaded — **loading starts here** (stage 3, `SyncModelLoad.Enabled`) |
| **P4 FALLBACK** | any healthy backend by score |

Plus a separate mechanism §2.1.2 `dispatchWithModelLoad()`: "initiates loading of the
model on a free backend with the most free VRAM" — that is, **by design** the
balancer itself raises the model on a free machine instead of putting the client in the queue.

`docs/architecture/request-lifecycle-guide.md` §2 fixes the order of steps:
`choice backend + admission` → `preflight` → `if model is not loaded → load`.
The key thought: **admission (queue) is "no capacity", not "no decision"**.
If capacity exists on another machine (a free slot + the model fits + the file exists),
the request must go there and load, and the queue is only the last option.

## 2. What actually happened on the stand (measured)

From `summary.json` and `logs.txt` of both archives:

| Backend | GPU | VRAM free | Model | Active requests |
|---|---|---|---|---|
| `cppworker-gpu-bundled-agent` | A10 23028 MB | **2471 MB**, utilization 91 %, 88 °C | `Qwen3.8-27B…` **loaded** | 1 generation running |
| `A10-126` | A10 23028 MB | **20490 MB**, utilization 0 % | — | 0 |
| `ASTRA-I9` | 8192 MB | 5034 MB | — | 0 |
| `WIN-I9` | 8192 MB | 6673 MB | — | 0 |

- **All** backends have `maxConcurrentRequests = 1` (cluster in the archive), i.e.
  `loadRatio = ActiveReqs / MaxConcurrentReqs` at the busy master = **1.0**.
- `flags.txt`: `LB_MODEL_AFFINITY=true`, `LB_SESSION_STICKINESS=true`,
  `LB_ADMISSION_WAIT_SEC=300`, `LB_AUTO_LOAD_WAIT_SEC=900`.
- In the logs of `ASTRA-I9` / `WIN-I9` / `A10-126` — **zero** mentions of the model and
  **zero** load attempts: the balancer did not even try to raise it there.

The result the operator saw: the second request queued for the **busy**
master for 300 s, although nearby stood `A10-126` with 20 GB of free VRAM (the only
machine where 27B physically fits: 8-gigabyte `ASTRA-I9`/`WIN-I9` — no).

## 3. Where the implementation diverges from the design

Three places, and they add up to the observed behavior.

### 3.1 Session-to-backend binding acts as a lock, not as a preference

`internal/balancer/proxy.go:1614-1623`:

```go
sessionFromBackend := ""
if sessionKey != "" && p.config.Balancing.SessionStickiness && p.sessionMgr != nil {
    if s, ok := p.sessionMgr.GetSnapshot(sessionKey); ok {
        sessionFromBackend = s.BackendID        // ← backend of the session
    }
}
unifiedBackend, ... := p.waitForInferenceBackendWithMoveR480(ctxWithRID, model, bt, sessionKey, sessionFromBackend)
```

`waitForInferenceBackendWithMoveR480` is the R480/P1-7 rule: the queue **does not
give** the request a slot on a "foreign" backend if the session is bound to a warmed copy
("R139 rule": moving to a narrow copy would break the context window). The meaning of the rule
is correct, but it is applied **without an availability check**: the busy master has
no free slot, and instead of deciding "raise the model on a free machine" the request
waits for the master. This is exactly what the operator described as "the marker to a
backend is set immediately on the session, availability is not checked, and the session goes to
the queue while other backends are free".

### 3.2 Loading on a free backend (P3) does not participate in the queue decision

P3 lives only inside `selectBackend` (`internal/balancer/backend_selector.go:321-355`)
and triggers **before** the admission wait and **independently** of it. If selection already
returned a backend (or the session is bound to it), the path "wait for a slot → see that
nearby there is a free machine → raise it there" is absent from the code. That is, the promised
`dispatchWithModelLoad()` (§2.1.2) is not connected to the queue: it may happen at the
selection stage, but never — as a reaction to "I am queued while a suitable machine is idle
nearby".

### 3.3 "A suitable machine" is not checked in substance anywhere

The decision needs three facts: (a) a free slot, (b) the model file exists on the node,
(c) the model fits in free VRAM with a reserve. Now:

- (a) is checked as `loadRatio < 0.8` against the **declared** `MaxConcurrentReqs`, not
  as "the slot is free right now";
- (b) is checked by the model catalog (`model_catalog_r91`), and when a record is absent
  the node silently drops out of P3 — without a reason in the queue;
- (c) VRAM is considered only inside P3 (`orderCandidatesByVramFit`, R248), but not
  in the migration decision.

Separately: **loading a 27B model on an 8-gigabyte card is pointless**, and the migration
decision has no card class — only "free/busy".

## 4. How it should be (in substance, not with patches)

One-sentence rule: **the queue is acceptable only when no node can serve the request now
and cannot start serving it through a load.** Implementation of this rule — four connected parts.

1. **Availability is a predicate, not a coefficient.** A candidate is "available now" if
   `tryAcquireSlot` succeeded (a real slot), not if `ActiveReqs/MaxConcurrent`.
   `MaxConcurrentReqs` is the node's claim about parallelism; with `=1` the coefficient
   is always 1.0 and stops distinguishing anything (exactly so in the archive).
2. **Session binding is a preference.** First try the session backend; if it cannot
   accept now — re-selection by the full rule, including loading on a
   free node. The warmed copy remains the **first** candidate and wins
   when a slot is free; it does not block migration when there is none.
3. **Load instead of queue.** If no loaded node accepts now, and
   there is a node with (file present) AND (VRAM with reserve ≥ need) — initiate
   loading there (P3/`dispatchWithModelLoad`), and only then proxy. Choice of
   node — by VRAM-fit with card-class priority (A10 24 GB before RTX4000 8 GB),
   not "the first free".
4. **Reason for the queue — per candidate.** If the request still queues, in
   `why_queued` there must be refusal reasons for **all** candidates. Format in the body and in the
   log — `backend=<code>(<numbers>)`, stable codes:
   `all_slots_busy(all slots busy (1/1))`, `over_load_threshold`,
   `vram_insufficient(model does not fit: need 21.0 GiB, free 5.9 GiB)`,
   `file_absent(model file is absent on the node disk (catalog N files, snapshot M
   ago))`, `catalog_unavailable(node model catalog unavailable…)`,
   `window_too_small(<numbers and window source>)`, `model_not_loaded`,
   `disabled_by_operator`, `donor_or_group_worker`, `not_healthy`,
   `type_not_allowed`, `no_metrics`, `resource_limit`, `no_slots_configured`.
   The distinction `file_absent` / `catalog_unavailable` / `model_not_loaded` is not
   cosmetic: the first means "there is nothing to load here, copy the file", the second —
   "the node catalog is down, there is nothing to check", the third — "the file may exist, but
   loading takes minutes". Without this, "why queued" would again have to be found out
   from worker logs.

## 5. What NOT to do (and what I already did for nothing)

- **Sessions on different ports must not be merged into one.** R490 (`05bb89af`) removed
  `endpointType` from the session key, assuming that "one conversation goes through
  two APIs". A conversation cannot physically be one and the same, and merging the key
  makes it worse: two independent conversations of one client start being counted as one
  session, and the backend binding gets stronger. The change was reverted (`R490 revert`), and the
  documentation keeps the previous semantics: a session = a conversation.
- **The "sessions=1" counter is not the cause.** Both ports are served by ONE `Proxy`
  (`cmd/balancer/main.go:240,515`), so slots and the queue are shared; the cause is not in
  split state, but in decision 3.1.

## 6. What needs confirmation on the stand (two facts)

1. `balancing.syncModelLoad.enabled` in the stand's `config/config.json` (in
   `config/config.example.json:162-165` — `true`). If they have `false`, P3 does not
   work at all, and that is the first thing to enable.
2. `/api/tags` of each node — is `Qwen3.8-27B-UD-Q4_K_M` present in the node catalog.
   The operator says the file is always there; if the node catalog does not show it,
   the balancer considers the node unsuitable silently — this is a separate defect (3.3-b).

## 7. Implementation order (R493)

| Step | What | Check |
|---|---|---|
| 1 | Slot availability: a candidate passes only if `tryAcquireSlot` succeeded (or `canAcceptNow`); `loadRatio` remains for warmup/scoring | test: a loaded node with `MaxConcurrent=1`, `Active=1` → it is NOT a P1 candidate |
| 2 | Session binding as a preference: the sticky node is tried first; if busy — normal selection | test: sticky node busy, a free one exists → the request goes to the free one |
| 3 | "Load instead of queue": if loaded nodes are busy and a free node fits (file+VRAM+class), initiate loading and serve | test: 1 busy A10 + 1 free A10 → load on the free one, no queue created |
| 4 | Refusal reasons per candidate in `why_queued` | test: a queue due to VRAM/file/window — the reason is named |
| 5 | Do not load a model that does not fit (8 GB and 27B) — a refusal with numbers, not "the first free" | test: RTX4000 8 GB is not selected for 27B |

Items 1–3 are exactly "do not queue if there are free machines"; items 4–5 are so that
the next analysis does not start with reading worker logs.

## 8. What is implemented (and how it is proven)

Items 1–3 and 5 are closed by code; item 4 (reasons per candidate in
`why_queued`) remains open — it is about diagnostics, not the decision itself.

| What | Where | Proof |
|---|---|---|
| Occupancy in P1 uses **effective** capacity (`EffectiveMaxConcurrentRequests`, R71), not the static config limit | `backend_selector.go`, stage 1 | `TestR493_P1UsesEffectiveCapacity`: static limit 4, node claim 1, `Active=1` → node not selected. Mutation "return `MaxConcurrentReqs`" → test fails |
| Session binding is a preference: the sticky node is passed to the queue only if it has a free slot | `proxy.go` + `stickyBackendIfAvailableR493` | `TestR493_StickyBackendNotPinnedWhenSaturated`, `TestR493_StickyReleaseWiredInProxy` (by AST of `proxy.go`: exactly one helper call, no direct `GetSnapshot`). Mutation "return `GetSnapshot`" → test fails |
| Load instead of queue: if no loaded node accepts, a free node is selected and the model is raised there | `backend_selector.go`, stage 3b + `pickLoadableFreeBackendR493` | `TestR493_SelectorSkipsSaturatedLoadedBackend` (the busy master is BETTER by score, but the request goes to the free one) — without stage 3b the test fails |
| Stage 3b does not bypass the autoload switch | same stage, gate `lbAutoLoadAsync \|\| SyncModelLoad.Enabled` | `TestR493_NoAutoloadNoFreeNodeLoad`. Mutation "remove the gate" → test fails |
| Stage 3b works ONLY if a warmed copy exists somewhere and is busy | `modelLoadedSomewhereR493` | `TestR493_NoLoadedCopyNoFreeBackendHijack` + CI regression `TestReplication_Scenario_LiveRequestReplicated` |
| A model is not loaded where it does not fit | `pickLoadableFreeBackendR493` (VRAM-fit) | `TestR493_LoadableFreeBackendRespectsVram`: 12 GiB → node with 20 GB, not 6 GB; 40 GiB → "no one to choose". Mutation "remove the filter" → test fails |
| A node for loading is not taken if image generation is running on the host (Phase 6) | `pickLoadableFreeBackendR493` | existing `TestImageLockWaitCap_SoleBlockerCapsWait`. Mutation "remove the image gate" → test fails |

**A regression found along the way (and why the rule above appeared).** The first version of
stage 3b triggered on any free node and selected it by score. CI failed
`TestReplication_Scenario_LiveRequestReplicated`: two nodes WITHOUT metrics, 10 requests
round-robin — with equal scores (both `computeNoMetricsScore` = 1), the first in map order
always won, and one node got all 10 requests while the second got 0, that is
the balancer again "did not distribute load". Verified by comparison: on the commit before
R493 the test passed 10/10, with the first version of 3b it failed. Therefore now stage 3b
is enabled only when a warmed copy exists (`modelLoadedSomewhereR493`): if the
model is not loaded anywhere, the usual algorithm decides, not "load instead of queue".

Separately, what is **deliberately absent** from the implementation:

- **P4 (`selectByResources`) was not changed.** The first attempt "first among free"
  broke resource-aware selection: with two nodes having free slots, an arbitrary
  (map-order) winner beat the more suitable one, and `TestBalancerResourceAware` failed
  ("ollama-1 chosen instead of ollama-2"). The right place for "free instead of
  queue" is stage 3b, where the node is selected for loading anyway; there the order
  is set by VRAM-fit, and the choice is by ordinary score.
- **`hasFreeSlotNowR493` is not needed in P1.** The threshold `loadRatio < 0.8` from effective
  capacity is strictly stronger than the predicate "a slot exists" (at `threshold ≤ 1`), so a
  duplicate check would be a rivet without its own observable effect.
  The predicate remained where it decides: session binding and choosing a node for loading.

### Open items

1. **Refusal reasons per candidate** (`no_slot`, `vram_insufficient: need 21
   GiB, free 5 GiB`, `file_absent`, `window_smaller`) — `backendRejectionsR460`
   already collects some reasons, but the VRAM reason is not in it.
2. **Node model catalog.** Item 3.3-b: if the node catalog does not show the file,
   the node silently drops out of P3. A stand check is required (`/api/tags` of each
   node) and, if confirmed, a separate fix — now `pickLoadableFreeBackendR493`
   honestly degrades only for nodes WITHOUT metrics, while "the catalog exists but the file is
   not in it" looks like "the model is not loaded" and is treated with loading.
3. **Live stand verification was not performed**: a run "master busy, nearby
   free A10" with the new image and confirmation in selection logs is needed
   (`R493: free node selected for model loading` / `R493: session binding is not
   active`).

---

## 9. R659 (2026-11-20): why "load instead of queue" did not work on the live stand

Section §3.2 was right, and this was confirmed by a new archive: the path "I am in the queue →
I see a free machine → I raise the model there" was absent from the code. Stage 3b selected
a node, but worked **only at the backend selection stage**, that is, before the queue; and a request
bound to a busy copy got into the queue by another path (`proxy.go` →
`waitForInferenceBackendWithMoveR480`), where the R459 gate rejects a cold
candidate. Result on the stand: **304 selections of free A10-126 per run** (every
250 ms, one per wait step), **zero** `POST /api/models/load` on that node,
the request was canceled by the client after 300 s.

What changed (R659, `internal/balancer/cold_load_placement.go`):

| What | Where | Proof |
|---|---|---|
| A request that did not take a slot on any warmed copy **starts loading** on a free node | `proxy.go` (ServeHTTP, after R301 and before the queue) + `unified_queue_gate.go` (before enqueueing and in the wait loop) | `TestR659_QueueAttemptsLoadWhileWaiting`, `TestR659_ServeHTTPStartsColdLoadBeforeQueue` (AST: the call is BEFORE the queue) |
| The request **does not migrate**: it waits in the queue and is served by what becomes ready first (its own copy or a new one) | same place | `TestR659_RequestServedFromNewCopyAfterLoad`: after loading, the queue gives the request to the NEW node, rather than holding it until timeout |
| The node is selected by "does the **needed window** fit": weights + KV(window, KV type) + reserve versus free VRAM (the same arithmetic R230/R498; KV — the memfit formula) | `coldLoadWindowFitR659` | `TestR659_PlanChoosesFreeNodeByWindowFit` (KV 512 MB for window 131072), `TestR659_WindowDoesNotFitNoLoad` (window 1048576 does not fit → do not start loading) |
| A model is not loaded onto a card where it does not fit: 27B does not go to an 8-gigabyte node | `canLoadModelNowR493` (shared predicate with stage 3b) | `TestR659_NarrowCardRejectedForBigModel` |
| The window travels as `contextPerSeq` (window PER CLIENT, R83), not only as `contextSize` (total) | `warmupOptions.ContextPerSeq` → `warmupLlamaCppModel` | `TestR659_StartLoadSendsPerSeqWindow`, `TestR659_ColdLoadKeepsWindowRule` |
| One load per node, not one per waiting request | `coldLoadStateR659` (TTL 120 s) | `TestR659_DedupSingleLoadPerNode` |
| The autoload switch is not bypassed | `coldLoadAutoLoadAllowedR659` | `TestR659_AutoloadDisabledNoLoad` |
| In `why_queued` — the real reason: `model_loading` (loading in progress), `window_does_not_fit` (with numbers), `window_fit_unknown` | `backend_rejections.go` | `TestR659_WhyQueuedNamesLoadStarted`, `TestR659_WhyQueuedNamesWindowDoesNotFit` |

**Boundaries of the rule (deliberate).**

- **A live session does not migrate.** Loading is initiated, but the request's backend does not
  change: R139 remains in force (moving to a cold node in the middle of a session cost a live
  agent turn — pi-ai idle timeout 300 s). The request will be served by a new copy
  only when it is actually ready and passes the window gate.
- **No window shrinking.** The new copy's window — `max(window of the current session copy,
  request need, window named by the client)`; loading does not start below any of them
  (R294/R459).
- **Not a "cold start".** If there is no warmed copy in the cluster at all, ordinary
  selection decides (stage 3b/3c): otherwise the R493 regression would repeat, where "choose a
  free node" took requests away from normal distribution.
- **The unknown is not invented.** No model geometry or VRAM metrics — the decision
  is made with `verified=false` (like stage 3b with "VRAM unknown"), and this is visible in
  the log. A node whose window metric is stale is **not** considered a candidate:
  reloading a node where the model is already raised with a wide window would be exactly that
  shrinking under a live client.

### 9.1. R660: why the window check was first "unverified"

A live R659 check (local stand: balancer from R659 + real worker r658 +
free stub node) showed: the loaded model in `/api/models` had
`n_layers` and `n_embd`, but **not** `n_kv_heads`/`head_dim_k`/`head_dim_v` — while
`max_vram_n_ctx` is computed by the worker using exactly them. The balancer got empty
geometry and went into `verified=false`, that is, loaded onto the free node WITHOUT
checking "will the window fit".

R660 fixes this by publishing three fields (`cmd/cppworker/handlers_model_list.go`):
the names are exactly those parsed by the balancer poller
(`llamacpp_metrics_poller.go`), so geometry reaches `coldLoadGeometryR659`
without a new contract. Verified by `TestR660_ListModelsExposesKVGeometry` (values, not
only keys). A practical consequence: **the nearest release must include cppworker**,
otherwise the window check on the stand will remain unverified.

### 9.2. R664 (2026-11-20): window growth — after the client's turn, refusal without a request — with numbers

Both halves of the fix are about one thing: window growth was triggered not by the client's
request but by OUR prompt estimate, and was triggered at the wrong moment. Step A changes the moment,
step B — the basis.

**What it was (step A).** Request: 15 prompt tokens, `options.num_ctx=16384` with
8192 loaded per slot, `stream=true`. Response 200, but the first byte — after
**46.9 s** (`load_duration=46.925 s`): the model unloaded and loaded UNDER THAT
SAME request; the client paid for the reload with its first byte. The log meanwhile
claimed the opposite: "proactive client request — raising the window in the background, the request
is served now".

**Why it came out this way.** The decision "grow in the background" was made by preflight
(`growth_stream_guard.go` → `triggerBackgroundGrowthR664`) and checked only
`active_streams`/`reload_pending`. The current streaming turn was not counted yet:
`beginClientStreamR271` is in the transport, after admission and after the upstream
response. The counter was 0, no locks were seen — unload+load proceeded immediately.

**Step A — what changed.** Preflight only queues the request
(`deferGrowthAfterTurnR664`); the client's turn is counted BEFORE preflight
(`beginClientTurnR664`), and the queue is drained on TURN COMPLETION
(`drainDeferredGrowthR664`) — when no turn is running on the backend:

| Where | What it does |
|---|---|
| `growth_deferral.go:101` | `deferGrowthAfterTurnR664` — a request in the queue; it reloads nothing and waits for nothing. The goal is EXACTLY the window declared by the client, not a prompt estimate |
| `growth_deferral.go:143` | `beginClientTurnR664` — turn accounting starts BEFORE preflight (covers the interval in which the stream is not registered yet); returns a completion function, idempotent |
| `growth_deferral.go:240` | `drainDeferredGrowthR664` — queue processing in the background at turn completion: no turns, no active streams and no reloads (R271/R288), the goal is still above the loaded window; one request per processing |

Why without a timer and a background loop: growth is needed BETWEEN turns (the next turn
must already get the new window), while "someday by timer" is the same promise without a
deadline. The "turn finished" point is the only moment when it is known that the
model is free.

**Step B — what changed.** The basis for growth is one — the client's request
(`options.num_ctx` in the body, R83/R68). The data does not fit, and there is no request — the answer
is final and with numbers: HTTP 413, `code=context_window_exhausted_no_growth_request`, while `error`/`message` are human-readable text with the same numbers.
The model is NOT reloaded. The body (`preflight_nctx_reject.go:267`):
`prompt_tokens`, `loaded_window_tokens`, `required_window_tokens`
(prompt + output lower bound + slack, aligned to 256), `requested_n_ctx`
(0 — not requested), `available_context_tokens` (per-client ceiling),
`physical_ceiling_tokens`, `gguf_max_context`, `auto_reload_max_n_ctx`, `slots`,
`context_per_seq`, `what_to_do`. `Retry-After` is not set: the window will not grow by
itself, and "retry later" would be read by the client as "it will work tomorrow".

Example from tests (numbers as in the live case): prompt 13023 with loaded
8192 → 413; the same 13023 with a 16384 request → growth to 16384 and service; request
400000 with ceiling 262144 → the previous ceiling refusal (`makeWindowTooBigReject`),
not the step B code. The refusal code is one for both paths — the preflight engine (`:155`, `:306`)
and the R301 streaming verdict (`window_decision.go:248`); body parity is checked by
`context_window_reject_parity_test.go`.

**Which rules are followed.**

| Rule | How it is followed here |
|---|---|
| **R294** — do not shrink the window, do not break another's turn | the deferred request's goal is not lowered by a later one (`growth_deferral.go:116`, `:307`); on 413 the model is not reloaded |
| **R447** — "growth is needed" ≠ "refusal is allowed" | refusal only if the loaded window really does not serve the request (`windowServeAsIsR447`); refusal numbers — from the same decision snapshot |
| **R448/R330** — one formula of numbers for all paths | `neededWindowTokensR330` = prompt estimate + output budget, but not less than the client's request; `required_window_tokens` is computed by it too |
| **R301** — verdict "grow/serve/refuse" before the network, one for streaming and non-streaming | the deferred request is set from the same verdict (`growth_stream_guard.go:191`, `:380`), the 413 refusal — from it too; no second "brain" was introduced |
| **R385** — stream growth switch | `LB_NCTX_GROW_FOR_STREAM` acts on deferred execution too: `streaming` travels in the request, the check — `background_growth.go:51` |

**Boundaries (deliberate).** Immediate growth remains immediate where the data
does not fit AND the client requested a covering window (`growthRequiredR664`): the request is
not served anyway, and there is nothing to wait for. A request that cannot be executed
(another's turn, reload) is not lost — it stays in the queue and is retried at the
next turn completion. The queue lives in process memory: a balancer restart loses it, but by that moment the client's turn is already finished.

**How it is proven.** `window_growth_policy_r664_test.go` (step A: the request is not
executed during a turn and is executed after), `window_refuse_no_growth_request_r664_test.go`
(step B: 413 with numbers and without reload; the request grows and is served; a request
above the ceiling — the previous refusal), `growth_deferral_test.go`,
`growth_deferral_queue_test.go` (the request is not lost and not lowered),
`context_window_reject_parity_test.go` (refusal bodies of the two paths match).
