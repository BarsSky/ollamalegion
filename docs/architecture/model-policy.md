# Model parameters and chat ownership (R910)

The map and rules of R910: what a client request applies when auto-loading a
model, which chat owns a loaded copy, how the operator capacity limit relates to
the node claim, and where all of this is visible in diagnostics.

Interactive version: the **Model parameters and ownership** tab on the page
`webui/scheme.html#scheme-model-policy`. The tab structure is the single source
of cases and lives in `webui/docs/scheme-model-policy.json`; the link between the
map, code and documents is held by
`webui/tests/scheme-model-policy-r910.test.js`.

Neighbouring documents: [request lifecycle](request-lifecycle.md) and
[balancer behaviour map](balancer-behavior-map.md).

This document describes only behaviour that is actually implemented. Anything
not yet done in R910 is listed in §8 and is not presented as working behaviour.

> **R1100 (2026-12-22):** the `parallel=1` rule for client auto-load has been
> superseded. Auto-load now honours the pinned/default profile `parallel`, and
> operator `maxConcurrentRequests`/`maxModels` are no longer ceilings for actual
> llama.cpp slots. See [parallelism.md](parallelism.md); the R910 nodes below are
> retained as historical contract.

## 1. What R910 covers

- Client auto-load: explicit request load fields, the per-slot window,
  `parallel=1` and an explicit `enableBatchedParallel` decision.
- Chat identity separate from the internal `sessionID`; the owner of a copy is a
  chat, not a user and not a session.
- Owner lease and owner-default reasoning without reloading the model.
- The operator capacity limit as the `operator` source, and dropping the startup
  rewrite of the runtime value (R71/R501 as amended by R910).
- Selecting a suitable model copy, queueing instead of a second load, and idle
  reclaim.
- Diagnostics: `recent_model_requests`, `model_ownership` and session chat fields.

## 2. Client request and identity

### 2.1. Explicit request load fields

**Map case: "Explicit request load fields" (`req-load-fields`).**

`ResolveRequestLoadSpec` builds a `ModelOpRequest` with `LoadOrigin=request`.
Values come from `ExtractRequestLoadParams` (Ollama `options.*` and the
OpenAI/generic root): `batch_size`, `gpu_layers`, `kv_cache_type`, `flash_attn`,
`use_mmap`, `advanced`; `num_ctx` is taken via `ExtractNumCtxFromBody`. Explicit
`false` and `0` are preserved as values, not as "not set".

`parallel` is read from the body and reaches diagnostics, but is not carried into
the load: `ResolveRequestLoadSpec` forces `Parallel=1`. The sources of the initial
fields go into `LoadSources` so that `finalize` does not label a profile fallback
as `request`.

### 2.2. User, chat and identity candidates

**Map case: "Identity candidates in the request" (`req-identity-diag`).**

The user is looked up in the `X-User-Id`, `X-OpenWebUI-User-Id`, `X-User-Email`
headers and then in the body (`user`, `user_id`, `metadata.*`). The chat is looked
up in the `X-Chat-Id`, `X-Conversation-Id` headers and then in the body/`metadata`
(`chat_id`, `conversation_id`, `session_id`).

The diagnostic record keeps the candidates separately: `client_ip`,
`client_name`, `client_fingerprint`, `x_client_id`, `user_id`, `user_source`,
`chat_id`, `chat_key`, `chat_source`, `client_key`, `session_key`,
`session_source`. Message texts and prompts do not enter diagnostics.

### 2.3. Chat key and session storage

**Map case: "Chat key: user+chat, conversation start, sessionID" (`chat-key`).**

Chat identity source order:

- an explicit `chat_id` from a header, then from the body or `metadata`;
- the start of the conversation (`conversationFingerprintFromRequest`) for Cline
  and OpenWebUI without `chat_id`;
- the resolved `sessionID` as the last resort.

The chat key is a hash of `chat|conv|session` plus the client key plus the value.
It does not include the model, the endpoint, `X-Request-ID` or `X-Tab-ID`. The
client key is built in order: `user+client@ip`, `user`, `client@ip`,
`fingerprint`, `ip`. The human-readable `ChatID` for derived variants has the form
`conv:<hash>` or `session:<hash>`, while `Source` is `header`, `body`,
`conversation` or `session`.

**Map case: "SessionManager stores ChatKey for sessionID" (`chat-store`).**

`attachChatIdentityR910` returns the chat key already stored for `sessionID`, or
computes and stores it otherwise. `resolveInferenceKeysR378` and
`bindSessionChatR910` put the identity into the request context and extend the
lease if this chat already owns the model.

`SessionManager` keeps a separate `chat` map and carries `chatId`, `chatKey`,
`chatSource` into `types.Session`. The key is reused while R252 reuses
`sessionID`; when the conversation changes and a new `sessionID` is created, the
owner is not carried over. This is a stage limitation.

## 3. Client auto-load policy

### 3.1. Window source precedence

**Map case: "Window sources: request > pinned > default > builtin" (`policy-sources`).**

| Layer | What it gives | `source` in provenance |
|---|---|---|
| Explicit request `num_ctx` | per-slot window equals `num_ctx` | `request` |
| Pinned profile | `ContextPerSeq` or `ContextLength / Parallel` | `profile` |
| Default profile | the same, unless pinned asks for `IgnoreDefaults` | `default_profile` |
| Built-in fallback | `32768` | `builtin` |

`clientAutoloadPerSeqWindowR910` does not use the worker env or the backend
default. `IgnoreDefaults=true` on the pinned profile only suppresses the default
profile. The transitional case where the profile was already resolved in
`ResolvedNumCtx` allows the `profile` source, but in production the window is read
from the profiles above. Pinned/default values are applied to empty load fields
through `applyProfileLoadParams`; explicit request fields are not overwritten.

### 3.2. Per-slot window and parallel=1

**Map case: "Per-slot window: num_ctx, profile and P=1" (`policy-window`).**

`profilePerSlotWindowR910` computes the window of one slot: first `ContextPerSeq`,
then `ContextLength`. If the profile specifies a total window and `Parallel>1`, it
is divided by the profile slot count; with `Parallel<1` the divisor is 1.

Client auto-load always uses `Parallel=1`. The client `num_ctx` is the window of
its session, and on the backend that is the window of one slot; the total window
equals that same value, and a profile total window does not inflate the load.
`ResolveRequestLoadSpec` ignores the client
`parallel`, and `normalizeClientAutoLoadR910` forcibly sets `Parallel=1` and
`EnableBatchedParallel=false` after the profile layers.

If there is no window in the request or in the pinned/default profile, the
built-in window `32768` remains. The compiled defaults for the other client
auto-load fields are `batch=512`, `gpuLayers=-2` (AUTO), `flashAttn=-1` (auto),
`useMmap=true`, `kvCacheType=q8_0`, reasoning `false`, `placementPolicy=auto`,
`offload_kqv=true`, `rope_scaling_type=none`, and YaRN factors `1/1/32/1`.
They are applied by
`applyClientAutoloadBuiltinDefaultsR910` after the R900 plan, so R900 still picks
an explicit GPU layer count for `partial_cpu`/`multi_node`; `-2` is only the
fallback for `full_gpu`/unknown geometry and is not read from env. Profile and
explicit values are not overwritten. For R659/R876b the defaults are added to the
warmup payload through `applyBuiltinLoadFieldsToWarmupPayloadR910` after profile
hints, and the window still comes from the queue plan. The R900 plan
(`resolveAutoLoadPlanParamsR909`) must also see `parallel=1` for request origin,
otherwise the KV estimate diverges from the fact. Extended advanced fields and
`placementPolicy` still fall back to worker config when neither a profile nor the
request provides them.

### 3.3. Batched and parallel finalization

**Map case: "Batched and parallel: explicit policy" (`policy-batched`).**

For every balancer-managed load, `finalizeBalancerLoadDefaultsR910` explicitly
passes `parallel` and `enableBatchedParallel`: worker env
`CPPWORKER_N_PARALLEL` and `ENABLE_BATCHED_PARALLEL` no longer decide for that
load. Client auto-load always yields `P=1` and batched `false` with the
`autoload_policy` source. Manual load keeps profile values; if batched is not
set, it is derived from the final `parallel > 1`.

## 4. Manual load

### 4.1. How it differs from auto-load

**Map case: "Manual load: pinned profile overrides parameters" (`manual-load`).**

A manual load (WebUI, admin API, profile apply, reload) arrives with `LoadOrigin`
empty or `manual`. For it, the pinned profile overrides load parameters through
`applyPinnedProfileLoadParamsR901`; for client auto-load the same profile is
applied through `applyProfileLoadParams` as a fallback and only fills empty
fields. If the pinned copy already lives on another node, the profile is not
applied.

Manual load keeps profile `parallel` and batched. If the operator did not set
`parallel`, `finalizeBalancerLoadDefaultsR910` sets 1; if the profile set
`parallel > 1` without an explicit batched value, `applyProfileLoadParams` enables
batched, while an explicit `false` in the profile is preserved.

## 5. Chat ownership and reasoning

### 5.1. When and to whom ownership is assigned

**Map case: "Ownership is assigned on a load initiated by a chat" (`owner-claim`).**

The owner is a chat (`ChatKey`), not a whole user and not a `sessionID`.
In `ensureModelLoadedOnBackend`, `claimModelOwnershipR910` is called only after a
confirmed successful load: a chat that loses deduplication does not overwrite the
owner, and a failure leaves no ghost record. On the R659/R876b cold paths ownership
is passed through `ResolvedLoadSpec.Owner` taken from the stored chat identity and
is fixed when the asynchronous warmup starts; there a failed warmup can still leave
a record until the lease expires.

An already loaded copy does not change its owner: on readiness confirmation only
the lease is extended if the chat already owns that copy. If another chat starts
a new load of the same backend+model pair, it becomes the owner and the reasoning
state is reset; the same chat on reload keeps `Since` and reasoning. The record is
serialized separately to `model-owners.json` next to state.json (see §5.2), so
ownership survives a balancer restart.

### 5.2. Lease of 30 minutes

**Map case: "The 30 minute lease is extended by the owner" (`owner-lease`).**

`modelOwnershipLeaseR910` is a product default of 30 minutes, not env. `claim`
sets `LeaseUntil`, and `touchOwnerForChatModelR910` and
`touchModelOwnershipIfOwnedR910` extend the lease on owner requests and on
confirmation of a loaded copy. Explicit reasoning by the owner also extends the
lease.

The lease already participates in idle reclaim: `reclaimableIdleModelsForBackendR910`
does not evict a copy whose `LeaseUntil` is still in the future, even with zero
active queries. After expiry the copy is a normal reclaim candidate again. A
successful unload through `executeLlamaCppUnload` and an idle unload remove the
ownership record (`ReleaseModelOwnershipR910`). The lease still is not a separate
evictor and gives no copy-selection priority.

The ownership snapshot (including reasoning, shape history and lease) is written
atomically to `model-owners.json` next to `state.json`: claim/assign/release,
owner-reasoning and shape changes save immediately; ordinary lease extensions are
saved at most once per minute; graceful shutdown adds a final save. At startup
`LoadModelOwnershipsFromFile` loads the file; a record already present in process
memory takes priority over the file. A write error is logged and does not break
in-memory ownership. A failed asynchronous load can still leave a record (now on
disk as well) until release or owner replacement.

### 5.3. Explicit reasoning and OpenAI aliases

**Map case: "Owner explicit reasoning: think and OpenAI aliases" (`owner-reasoning`).**

`clientReasoningR910` parses the explicit signal the same way as worker R777/R778:

| Field | Surface | Off | On |
|---|---|---|---|
| `think` | both | `false`, `""`, `none`, `off` | `true` and other strings |
| `chat_template_kwargs.enable_thinking` | OpenAI only | `false`, `0`, `off`, `no`, `none` | `true`, `1`, `on`, `yes` |
| `reasoning_effort` | OpenAI only | `none`, `minimal` | `low`, `medium`, `high` |

Precedence is `think`, then `enable_thinking`, then `reasoning_effort`; on the
native `/api/chat` surface only `think` is considered. `null` and an absent field
mean "the client did not specify". The owner's explicit signal is stored in the
ownership record together with its source; an explicit signal from another chat
does not change the owner's state and does not replace the request body.

### 5.4. Injection without reload

**Map case: "Owner-default reasoning without a reload" (`owner-inject`).**

If the request has no explicit reasoning and the owner has a stored
`ReasoningOverride`, `applyOwnerReasoningR910` injects top-level `think` into the
body through `injectTopLevelThinkR910`. This works for any chat reaching that
copy, but an explicit client choice always wins. No model reload is required; only
the request body changes.

Injection is enabled only for `/api/chat` and `/v1/chat/completions`;
`/api/generate` and `/v1/completions` are untouched. The body is rebuilt as a JSON
object, other fields and types are preserved, key order is not guaranteed. The
hooks sit after `ensureModelLoadedOnBackend`, so the owner is already fixed for
the first request.

### 5.5. Owner shape parameters through reload

**Map case: "The owner changes batch/KV/flash/mmap/advanced and gpu_layers" (`owner-shape`).**

`applyOwnerShapeParamsR910` runs after preflight and applies only differences in
`batch_size`, `kv_cache_type`, `flash_attn`, `use_mmap`, `gpu_layers` and
`advanced`. Values come from `ExtractRequestLoadParams` (Ollama `options.*` or the
OpenAI root). Current state is read from `GET /api/v1/cppworker/config/runtime`
(batch/KV/flash/mmap/batched/window/gpu_layers), while `advanced` comes from
`/api/models` metrics (the poller preserves it since R910).

- Only the chat whose `ChatKey` matches the backend+model owner may change fields.
  Explicit shape fields from a non-owner are ignored and its request runs as before.
- Before reload the code checks `activeStreamsOnModel` and other recent sessions on
  the copy; the current session and the same chat are not considered foreign. If
  busy, it returns a structured 409 `owner_shape_busy` with `blocking[]`
  (`active_streams`, `other_active_sessions`, preferred=0) and the session list.
- The change set is minimal: equal fields are not sent. The reload body carries
  `name`, `force=true`, changed fields and the preserved `enableBatchedParallel`;
  `parallel` and `num_ctx` are not sent. `gpu_layers` is accepted only as an
  explicit non-negative number (`-1`/`-2` mean "all layers"/"auto" and are not
  compared with the actual count or sent). `advanced` is merged with the current
  value (only supplied fields change).
- For `gpu_layers` the worker may reduce the requested value because of memory.
  The owner record then keeps the last **requested** value (`shapeGpuLayers`) and
  the actual value after reload (`shapeGpuLayersEffective`), and repeating that
  same value while the actual stays at that effective difference is skipped with header
  `X-LB-Owner-Shape: gpu_layers_requested_<N>_effective_<M>` to avoid a reload loop.
  A different requested value is applied again.
- Reload is synchronous: `POST /api/models/reload?wait=true&waitTimeoutSec=300`.
  On success the model cache is refreshed from the response
  (`updateOwnerShapeMetricsR910`) and the ownership record gets `shapeChangedAt` and
  `shapeParams` and (for GPU) `shapeGpuLayers`/`shapeGpuLayersEffective`. A worker error returns a structured refusal with `blocking[]` and
  `preferred`; 202 means "reload is still running" (503 + Retry-After). If current
  parameters cannot be read (no runtime config), the change is skipped with a log
  entry and `X-LB-Owner-Shape: ignored_current_unavailable`, and the inference
  request proceeds as before.

**Monitor adapter.** `POST /api/v1/model-ownership` with `action=shape`,
`backendId`, `model` and `options` (the same fields as Ollama `options.*`) applies
the current owner's shape through `ApplyOwnerShapeFromMonitorR910`. The adapter
substitutes the owner into the chat context and calls the same
`applyOwnerShapeParamsR910`, so the owner-only rule, `owner_shape_busy`, diff,
synchronous reload and `X-LB-Owner-Shape` remain single-source. Without an owner
the API returns 409 `no_owner`; without `options`, 400.

The owner chat's Monitor row has a `shape` button: it opens a form for `batchSize`,
`gpuLayers` (>= 0 only), `kvCacheType`, `flashAttn`, `useMmap` and `advanced` JSON.
An empty field means "keep". The form builds `options` and calls the same
`action=shape` with a separate 300 s fetch timeout (the reload is synchronous and
may take minutes). On error the form stays open with the reason; on success Monitor
refreshes the snapshot.

### 5.6. Someone else's window: a new copy instead of reload

**Map case: "The window belongs to another chat: a new copy instead of reload" (`owner-window`).**

If preflight is about to grow the window (`DecidePreflight` -> reload) while the
loaded copy belongs to another chat, `interceptNonOwnerWindowReloadR910` forbids
reloading that copy. If another loaded copy already covers the required window, the
client gets 503 `owner_window_other_copy_available` and repeats the request.
Otherwise the balancer tries to start a new copy through R659
(`maybeStartColdLoadR659`) with the window from the decision; that copy belongs to
the initiating chat. The client gets 503 `owner_window_new_copy_loading`; once the
copy is ready, a retry can select it. If no new copy can be started, it returns 503
`owner_window_locked` with `blocking[]` (num_ctx requested/available/preferred),
`owner`, `request_chat` and `backend_rejections`.

The legacy path `preflightNCtxReloadIfNeeded` returns 409 with the
`owner_window_locked` JSON under the same condition and does not reload. The
reactive `handleNCtxReload` after an upstream error also refuses (409; NDJSON for
streaming). The owner of the copy still passes regular preflight/reload; explicit
window shrinking through an owner request is not done.

### 5.7. Monitor: assigning and releasing the owner

**Map case: "Monitor: assigning and releasing the owner" (`owner-manual`).**

In the WebUI Monitor session row, an active chat gets an "assign" button when it
does not own the copy and a "release" button when it does. Buttons exist only for a
local copy with known `backendId`, `model` and `ChatKey`; cloud-model rows and chats
without `ChatKey` do not get them.

The actions call `POST /api/v1/model-ownership` with a body of
`{"action":"assign|release","backendId":...,"model":...,"chatKey":...}` (for
`assign`). The route is protected by `AuthMiddleware`; the model is passed in the
body so names containing slashes do not break path parsing. `assign` accepts only
the `ChatKey` of an active session of this `backend+model` copy
(`GetSessionSnapshotsR910`); otherwise it returns 409 `chat_not_active`. Assigning
the same chat again preserves its `ReasoningOverride` and shape history; switching
to another chat starts a new ownership record (without the previous chat's
reasoning/shape). `release` removes the record and is idempotent: 200 with
`released:true|false`.

Manual operations do not replace reasoning/shape control through the owner's
requests; they change the same persistent `model-owners.json` record (see §5.2),
so assignment and release also survive a balancer restart.

## 6. Capacity, copies and reclaim

### 6.1. R71/R501: operator limit

**Map case: "R71/R501: the operator limit outranks the node claim" (`capacity-operator`).**

Since R910, `LB_CAPACITY_SINGLE_SOURCE` defaults to `on`. The single resolver
`ResolveEffectiveCapacityV2WithSourceR501` applies this order:

- actual slots of the loaded model: the operator can only lower it and cannot rise
  above the slots;
- the operator limit (`RuntimeMaxConcurrentRequests`, source `operator`);
- a fresh node claim (`NodeClaimedCapacity`, source `node`);
- the static limit (`MaxConcurrentReqs`, source `static`).

The operator limit may be higher than the node claim. The source is returned in
`/api/v1/backends` as `maxConcurrentRequestsSource`. R910 removed the startup
rewrite: `reconcileNodeCapacity` no longer clamps runtime to the static value, and
`LoadState` preserves the operator value. Registration/heartbeat
(`markCapacityFromNode`, `refreshRegisteredBackend`) do not overwrite an already
set runtime limit and mark a value as node-owned only during initial filling.
`UpdateBackendLimits` clears the node-owned flag. If an old state.json marks
runtime as a node value, the resolver does not treat it as operator-owned. The
`off` and `shadow` modes are kept for rollback and diagnostics.

### 6.2. Unknown slots and node claim TTL

**Map case: "No slots and no limit: 1 slot; an old node claim is ignored" (`capacity-unknown`).**

If a llama.cpp backend has no loaded model, no operator limit and no fresh node
claim, while the static value is greater than 1, `ResolveCapacity` returns 1 slot
with the `model_slots_unknown` source. A node claim older than TTL does not
participate: the TTL is set by `LB_CAPACITY_NODE_CLAIM_TTL_SEC`, default 15
minutes; `0` disables the age check, while a negative value is invalid and falls
back to the default. A missing timestamp is treated as fresh, but `LoadState`
fills it in. Capacity sources in the report are
`model_slots`, `model_slots_unknown`, `operator`, `node`, `static`.

### 6.3. Copy selection: free before busy

**Map case: "A suitable free copy is chosen before a busy one" (`copy-preference`).**

Candidates are collected only among healthy, enabled, type-allowed backends with
the model, not donors and not over limits. Copies whose per-slot window is at
least the requested one are tried first. Within suitable copies the order is lower
load of the requested model (`LoadRatio`; R1096 uses per-model slots when the
worker reports them, otherwise the backend-wide limit), then the main role, then
score, then id. The main role is no
longer more important than a free copy. If no copy covers the window, the copy
with the largest per-slot window is chosen. If the chosen copy still does not
cover the window, R869 looks for placement on another node. The owner and the
lease do not participate in this selection.

### 6.4. Suitable copy: free slot or second copy

**Map case: "Suitable copy: free slot or second copy" (`copy-queue` / `copy-spillover`).**

Before starting a second copy, `startColdLoadR659` checks
`loadedCopyCoversWindowR910`. If the cluster already has a loaded copy with a
suitable per-slot window:

* while that copy has a free slot **of the requested model** (`allCoveringCopiesBusyR1094`
  is false; R1096 evaluates per-model occupancy, not the node's total load), no new
  load is started; the request uses the free slot and the log gets the marker
  "R910: вторая копия не запускается — есть загруженная копия с подходящим окном; заявка ждёт слот";
* when ALL suitable copies are busy, R1094 consults
  `LB_DUPLICATE_COPY_POLICY` through `duplicateCopyAllowedR817`: `fit_only`
  (default) allows a second copy when its weights fit in the selected node's
  free VRAM without partial offload; `always` allows it unconditionally;
  `never` forbids it and keeps the request queued. When allowed, the log records
  "R1094: все подходящие копии заняты — поднимаем вторую копию на свободном узле".

If no window-suitable copy exists, R659 starts a second copy as before. R876b
loads a missing model when it is absent everywhere. The previous R659 safeguards
remain: a breaker after a failed load, 120 second deduplication and refusing to
load an unsuitable window. Live archive 2026-12-22: 4B on busy HOST-RTX-1 (1/1)
with a free `cppworker-gpu-bundled-agent` (A10, 22 GB); before R1094 the request
waited 163 s and then ran on the same RTX.

When the slot wait still times out, the 503 response (`writeAdmissionUnavailable`)
carries `backend_rejections` and a separate `blocking[]`: for each reason —
`param`, `requested`, `available`, `preferred`, `backend_id`, `reason`. For the
window the preferred value is the ready copy's window; for VRAM/disk/RAM it is the
required threshold; for slots it is 0 active queries. The same fields were added to
the preflight 413 refusal and to the context-growth 503.

### 6.5. Idle reclaim

**Map case: "Idle reclaim: unpinned copies without active requests" (`idle-reclaim`).**

`reclaimIdleModelsForLoadR901` runs before a new load when free VRAM is less than
the model size. Only loaded unpinned models whose `ActiveQueries` is known and
equals 0, whose size is known and whose name differs from the target are
candidates. R910 adds active owner-lease protection: a copy whose `LeaseUntil` is
still in the future is not evicted even with zero queries. After the lease expires
it becomes a candidate again. A successful unload removes the ownership record
(`ReleaseModelOwnershipR910`). Candidates are unloaded in descending order of freed
VRAM through `/api/models/unload`; capacity is recalculated after each unload.
Pinned, active and unknown-occupancy copies are untouched. Reclaim uses a planning
snapshot with allowed last-known data.

## 7. Diagnostics

### 7.1. recent_model_requests

**Map case: "recent_model_requests: what the client sent" (`diag-requests`).**

`/api/v1/diag/summary` returns `recent_model_requests`, a per-process ring of the
last 32 records. A record contains `requested` (fields `num_ctx`, `parallel`,
`batch_size`, `gpu_layers`, `kv_cache_type`, `flash_attn`, `use_mmap`, `advanced`,
plus raw `think`, `chat_template_kwargs`, `reasoning_effort`), `reasoning`
(`effective`, `source`), `identity` and the routing result (`backend`, `status`,
`stage`, `duration_ms`). Additionally it records `decision` (for example
`owner_shape_reload`, `owner_window_new_copy_loading`, `preflight_reload`,
`owner_shape_busy`), `load_origin`, `resolved` (final parameter values),
`resolved_from` (parameter sources) and `owner` (the chat owning the copy). Every
field has `present`, so `false` and `0` differ from "not sent". The record is
created at ingress and updated under the same `request_id`; `decision`, `owner`
and `resolved` are written through `updateModelRequestDiagR910Ctx` even when
tracing is disabled, while final `status`/`backend` may be empty without tracing.
Message text is not stored.

### 7.2. model_ownership

**Map case: "model_ownership: who owns the copy and until when" (`diag-ownership`).**

`/api/v1/diag/summary` returns `model_ownership`, a stably sorted list of
`backend|model` records: `backendId`, `model`, `chatId`, `chatKey`, `chatSource`,
`clientKey`, `clientSource`, `since`, `lastSeenAt`, `leaseUntil`,
`reasoningOverride`, `reasoningSource`, `reasoningUpdatedAt`, `shapeChangedAt`,
`shapeParams`, `shapeGpuLayers`, `shapeGpuLayersEffective`. A successful unload (manual or idle reclaim) removes the record; a
claim made before an asynchronous load may remain after its failure. Records are
loaded from `model-owners.json` at startup and survive a restart; the consumer
must still compare them with the actually loaded model.

### 7.3. sessions and chat fields

**Map case: "sessions: chatId, chatKey, chatSource, hasActiveStream" (`diag-sessions`).**

`GET /api/v1/sessions` returns the previous fields plus new `chatId`, `chatKey`,
`chatSource`, `hasActiveStream` for each session. R910 adds
`modelOwnerChatId`, `modelOwnerChatKey`, `modelOwnerChatSource`,
`modelOwnerLeaseUntil` and `isModelOwner` for the owner of this session's
backend+model copy. WebUI Monitor shows an "owner" badge only on the chat whose
`ChatKey` matches the owner; other chats on the same copy do not get it. The same
row also offers manual assign/release buttons (see §5.7). Snapshots
are taken under lock (`GetSessionSnapshotsR910` -> `GetAllSnapshots`) and then
augmented with ownership fields. Chat fields appear both when a session is created
and when the chat identity is stored later. These are grouping identifiers, not
prompt content.

### 7.4. Load provenance

**Map case: "Load provenance: the source of every parameter" (`diag-provenance`).**

`RecordLoadProvenance` stores, for a backend+model pair, a map of
"parameter -> {value, source}". Sources are `request`, `profile`,
`default_profile`, `backend`, and since R910 also `autoload_policy` and `builtin`.
`LoadProvenanceJSON` exposes it to the API/UI, in particular in the parameters of
loaded models. Layers are measured by comparing snapshots before and after
application, so a profile fallback is not labelled `request` and an unfilled field
remains `backend`.

## 8. Current-stage limitations

**Map case: "Stage boundaries: what is not done yet" (`limits`).**

- The owner cannot change `num_ctx` or `parallel` through owner-shape and cannot
  shrink the window: window growth still goes through regular preflight/R385,
  parallelism is operator-managed. `gpu_layers` changes only with an explicit
  non-negative number; `-1`/`-2` (all layers/auto) stay with
  preflight/R900/operator. Non-owner window preflight no
  longer reloads another chat's copy: the primary path starts a new copy or returns
  a structured 503, and the legacy/reactive paths return a structured conflict.
  Automatic parameter selection for a particular free-slot copy still does not
  exist.
- The shape change works through a regular inference request, through
  `POST /api/v1/model-ownership` with `action=shape`, and through the `shape`
  button on the owner row in Monitor; there is no dedicated shape endpoint. For
  `flash_attn`/`use_mmap`/`advanced` the worker must report the current state
  (runtime config and `/api/models`).
- `placementPolicy` and the safe model-level advanced defaults that could
  previously come from worker env (`offload_kqv=true`,
  `rope_scaling_type=none`, YaRN `ext/attn/beta-fast/beta-slow = 1/1/32/1`) now
  receive compiled balancer built-ins on client auto-load when neither a profile
  nor the request provides them. The other advanced fields (`n_threads_batch`,
  `load_mode`, `op_offload`, `kv_unified`, `swa_full`, `no_perf`, `n_rs_seq`,
  `ctx_type`, `pooling_type`, `yarn_orig_ctx`) remain worker decisions without a
  profile/request. Hardware/runtime env (`CPPWORKER_N_THREADS`, `CPPWORKER_NUMA`,
  `CPPWORKER_USE_MLOCK`, `CPPWORKER_MAIN_GPU`, `CPPWORKER_SPLIT_MODE`,
  `CPPWORKER_TENSOR_SPLIT`, `CPPWORKER_RPC_*`) is intentionally not sent by the
  balancer. Worker env for `CPPWORKER_ROPE_FREQ_BASE/SCALE`,
  `CPPWORKER_ROPE_SCALING_TYPE/FACTOR`, `CPPWORKER_NO_KV_OFFLOAD`, and
  `CPPWORKER_RMS_NORM_EPS` is not forwarded by the C bridge; client auto-load
  does not depend on it. Separate pre-existing boundary: the bridge does not
  forward `rope_freq_base/scale`, `rope_scaling_factor`, or `rms_norm_eps`;
  compiled defaults do not address that and it needs separate bridge work.
- WebUI Monitor displays the copy owner as a badge and provides
  "assign/release owner" buttons (see §5.7), and the owner also gets a `shape`
  button with a shape form (see §5.5); lease and unload use the regular mechanisms.
- The lease participates only in idle reclaim, not in eviction or copy-selection
  priority. Ownership records are now persistent (`model-owners.json`) but may
  remain after a failed asynchronous load; lease extensions reach disk at most once
  per minute and again on graceful shutdown.
- A structured `blocking[]` exists for owner-shape (`owner_shape_busy` and reload
  errors), for preflight/context-growth windows and for slot-wait responses
  (`backend_rejections` + blocking). There is still no automatic parameter selection
  for a particular free-slot copy; shape changes go through `action=shape`, the
  Monitor form or an inference request.
- A manually or preloaded copy gets no owner until a chat reloads it; when the
  conversation changes without `sessionID` reuse (R252), a new key is produced and
  the owner is not carried over.
- Owner-default is a boolean `think` only; the effort level is not stored. It does
  not apply to `/api/generate` and `/v1/completions`; an explicit client signal
  always wins.
- `recent_model_requests[].reasoning.effective` is computed by OpenAI alias
  precedence and on the native surface is a candidate rather than a guaranteed
  applied value; owner injection is surface-aware.
- The diagnostics ring keeps the last 32 records and lives in process memory; the
  ownership map is unbounded and serialized to `model-owners.json` (without prompt
  texts), but its on-disk size is not separately capped.

## 9. Checks and links

- Map: [scheme-model-policy.json](../../webui/docs/scheme-model-policy.json).
- Ratchet: [scheme-model-policy-r910.test.js](../../webui/tests/scheme-model-policy-r910.test.js).
- Key Go tests: `internal/balancer/client_autoload_policy_r910_test.go`,
  `internal/balancer/chat_identity_r910_test.go`,
  `internal/balancer/autoload_ownership_r910_test.go`,
  `internal/balancer/session_owner_r910_test.go`,
  `internal/balancer/model_request_diag_r910_test.go`,
  `internal/balancer/model_request_diag_enrich_r910_test.go`,
  `internal/balancer/reasoning_request_r910_test.go`,
  `internal/balancer/owner_shape_params_r910_test.go`,
  `internal/balancer/owner_window_preflight_r910_test.go`,
  `internal/balancer/owner_window_legacy_r910_test.go`,
  `internal/balancer/reclaim_idle_r901_test.go`,
  `internal/balancer/cold_load_placement_r659_test.go`,
  `internal/balancer/model_copy_window_r118_test.go`.
- Running the map: `node webui/tests/scheme-model-policy-r910.test.js`; nearby
  `node webui/js/modules/scheme-canvas.test.js` and
  `python scripts/verify-doc-pairs.py`.
