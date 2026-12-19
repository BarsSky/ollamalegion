# R909 follow-up closeout plan (2026-12-17)

Goal: `goal-49292509-bffe-4fc1-a29a-34f1680a764c`.

This plan closes the defects left open after the 2026-12-17 R908/R906/Qwen4/R909
sessions. Work is ordered so that the request path stops losing client load
parameters first, then the capacity-plan/RPC race is closed, then the live stand
is verified with the active donor (`cppworker-cyborg-bundled-agent`), and only
then are the remaining R908/R909 rollout items completed.

## 1. Request-driven auto-load (in progress)

Contract:

`explicit request load field > pinned profile (fallback) > default profile > cppworker env`

- Parse `num_batch`, `num_gpu`, `parallel`, `kv_cache_type`, `flash_attn`,
  `use_mmap`, `advanced` and `num_ctx` from both Ollama `options.*` and the
  OpenAI/generic root.
- Keep `LoadOrigin=request` for client auto-load and preserve the pinned-profile
  override only for manual loads (`LoadOrigin` empty/manual).
- Use one `ResolvedLoadSpec` for the request fields; seed provenance from it so
  a profile/backend resolver fallback is not reported as `request`.
- R900/R902 planning must use the same effective `parallel`/`kv_cache_type` as
  the final load body.
- Done in code: extractor, `ResolvedLoadSpec`, `LoadSources`, profile fallback
  branch, R900 plan parity, handler/generic wiring, provenance for
  `placementPolicy`, tests.
- R659/R876b cold-load pre-start paths now also receive the request spec; warmup
  uses the queue plan window but preserves the request's other load fields, with
  profile hints filling only missing keys.
- Live OpenAI path verified on `r909.1`; R659/R876b cold-load paths are
  unit-tested; full Go suite and WebUI suite are green on `e9062ca0`.

## 2. RPC layout / capacity-plan race (done)

- Build the R900/R902 capacity plan only after `EnsureRPCLayout` has applied the
  current composition.
- If a stale plan still exists when the guard degrades the layout, drop
  `plan_id` instead of sending a doomed lease.
- R870 actual-layout logging was verified live on the 9B RPC load:
  `layout actual ... local_layers=19, remote_layers=15` (not the old 4/38).
- Crash evidence is now persisted by cppworker: periodic snapshot of llama.cpp
  tail, RPC-server status/log, load failures and Go-log tail in
  `/app/config/cppworker-crash-evidence.json` (the `/app/.cache` volume is
  root-owned and not writable by appuser); after restart the prior file is
  `.previous`. Added `GET /api/v1/cppworker/crash-evidence` and both files are
  included in the diagnostic bundle.
- Crash-evidence live: after loading Qwen3-4B, `docker restart` of the worker
  moved the prior snapshot to `.previous`; `GET /api/v1/cppworker/crash-evidence`
  returned previous `llamaTail` with 100 lines, and the diagnostic bundle
  contained both `crash-evidence-current.json` and
  `crash-evidence-previous.json`.
- **Forced-degrade live (2026-12-17, balancer r909.5 / worker r909.3):** after
  unloading Qwen3-4B, the master→donor binding was temporarily set to an
  explicit empty donor list (donor process stayed healthy). The balancer layout
  guard logged `раскладка выключена (самодостаточный режим)`; the worker
  capacity plan was `source=local, rpc_ready=false`. A follow-up 9B auto-load
  with `parallel=2, num_ctx=32768` returned HTTP 200/`Blue` (109.9 s), with
  R906 `partial_offload`, `local_ram_units=4`, `remote_ram_units=0`, and R870
  actual `local_layers=30, remote_layers=0, cpu_layers=4,
  rpc_servers_requested=[]`; no `409 capacity plan is no longer active` was
  present in the body or logs. The original binding was restored; after model
  unload the donor was re-enabled in 12 s. Stand is clean (no model loaded,
  binding restored).

## 3. R908 leftovers (closed for the current stand)

- R909 implemented `on` for both cold-load paths (3b and 3c): potential
  recommendation now applies among all hard-eligible candidates, not only tied
  ones. `off`/`shadow`/`soft` semantics are unchanged. `LB_POTENTIAL_PLACEMENT=soft`
  is enabled; after the v2 calibration review, `on` remains disabled by
  decision (Qwen3-4B ctx 1024 mismatch, noisy prefill).
- Calibration v2 closed for the current two-node stand: 5/6 groups match
  Score-vs-decode; Qwen3-4B ctx 1024 is inverted (Score 37.1 vs 32.7, decode
  61.1 vs 65.4); two-node rank correlation of ±1 is arithmetic, not proof.
  No coefficient changes; `on` waits for independent third-node/second-stand
  data. NVML `GetNumGpuCores` fallback is implemented and tested.
- R909 safe fallback: unknown-geometry `memfit` verdict now sets
  `LoadModelOpts.PlanUnknown` and the load drops RPC servers in non-legacy
  layout modes, so the legacy tensor split cannot allocate RPC CPU/RAM layers
  blindly. Tests cover both the decision and the invalid-GGUF path.
- R909 error semantics: `require_full_vram` refusals from sync load,
  load-with-params and reload now return HTTP 422 instead of 500; tests cover
  the classifier and wiring.
- `LB_POTENTIAL_PLACEMENT=soft` is enabled in `deployments/.env`; `on` is
  implemented and tested but stays disabled by the calibration decision above.
- Partial-offload VRAM-shortage live run closed by the forced-degrade 9B load:
  R906 plan `partial_offload` (30 GPU units, 4 local RAM units, 0 remote),
  R870 actual `local_layers=30, cpu_layers=4, remote_layers=0`; request
  200/`Blue`, no 409.

## 4. Live stand and donor verification

- **Deployed 2026-12-17:** images `balancer:r909.10` from commit `158acc7a`,
  `webui:r909.39` from commit `a5e5cca5`, and `cppworker:gpu-r909.3` from commit
  `7b013f8f` (crash-evidence fix); all three containers healthy, WebUI
  `/identity.json` reports `r909.39` / `a5e5cca5`. The stack carries R906.3 +
  R909 + the request-driven/R908/RPC follow-ups plus crash evidence, the
  empty-output error propagation fix, legacy backends expansion persistence,
  the legacy UI-state store for logs, GGUF tabs, the backend-merge advanced
  block, hot-settings drafts and sessions search, cluster snapshot revision
  with stale-response guard and content ETag/If-None-Match, legacy
  backends/models WS invalidation, keyed GGUF backend list, main settings-form
  drafts, GGUF detail form drafts, keyed GGUF settings sections/rows, keyed
  per-model profile cards, keyed AutoTune overrides/drafts, keyed backend-limits
  rows and drafts, keyed hot-settings rows/fields, Reference editor drafts and
  filter state, backend-merge role and binding drafts, virtual-model and
  training form drafts, visual thermal-host grouping and sessions WS
  invalidation.
- **Request-driven auto-load live:** OpenAI request with `num_ctx=2048`,
  `num_batch=512`, `num_gpu=-1`, `parallel=2`, `kv_cache_type=q8_0`,
  `flash_attn=1`, `use_mmap=true`, `advanced.n_ubatch=256` produced 200 and a
  loaded model with `contextPerSeq=2048`, `batchSize=512`, `parallel=2`,
  `max_slots=2`, `n_ubatch=256`. `/api/v1/gguf/backends` provenance reports
  `source=request` for `batchSize`, `contextPerSeq`, `gpuLayers`, `parallel`,
  `kvCacheType`, `flashAttn`, `useMmap` and `n_ubatch`.
- **Two slots:** two concurrent non-stream OpenAI requests both returned 200
  with content; BatchedScheduler ran with `n_parallel=2`.
- **Donor layout live:** `Qwen3.8-9B-Distill-uncensored-heretic.Q4_K_M` was
  loaded at `parallel=2`, `num_ctx=32768` per slot; after the 4B model was
  unloaded the worker placed **19 layers on CUDA0 and 15 layers on RPC0**
  (`192.168.13.34:50052`). Worker log: `R906 layout plan source=memfit
  stage=exact_fit`, `layout actual ... local_layers=19, remote_layers=15,
  layout_degraded=false`. Two concurrent requests on that RPC-backed model both
  returned 200/`Blue`. This verifies donor use and R870 actual-layout logging.
- **Long prompt / R909 prefill:** a 4073-char, 918-prompt-token request above
  `n_batch=512` returned 200/`OK` in 1.24 s.
- **Layout plan:** worker logged `R906 layout plan source=memfit stage=exact_fit`
  and `BatchedScheduler started ... n_parallel=2`; the active donor
  `cppworker-cyborg-bundled-agent` is healthy but was not needed for this
  small model.
- Empty-output error propagation fixed: the worker's explicit error chunk
  (`finish_reason=error` + `error=...` from an EOG-first empty model response)
  is now surfaced by the balancer as `upstream_stream_error` with the worker
  reason. A stream with no error chunk still returns the R220
  `empty_upstream_stream` error.
- Backends “Оценка” panel persistence (operator report): the modern keyed
  island already kept the detail row open through auto-refresh and F5. With
  `modern-ui.js` blocked, the legacy fallback reproduced the reported collapse
  (`display:none`, arrow `▶`) after a redraw. The fallback now shares
  `ollamalegion.ui.v1.backends.expanded`; live and browser-smoke checks keep
  the row open (`display:table-row`, arrow `▼`) after both redraw and refresh.
  WebUI r909.3 carries the fix and a new content-cache token.
- Logs UI state (R909 follow-up): selected «Прокси» tab, search
  `r909-ui-state-check` and level `error` were written to
  `ollamalegion.ui.v1.logs.tab` / `.logs.filters`; after F5 all three were
  restored (`tabProxy/panelProxy=true`, input values intact). WebUI r909.4
  carries `window.UIState`; WebUI suite 198/198 and browser smoke are green.
- **Forced RPC degradation:** empty master→donor binding (donor process kept
  healthy) produced `capacity plan ... source=local, rpc_ready=false` and a
  9B auto-load `partial_offload` with `remote_layers=0`; the request returned
  200/`Blue` and no `409` occurred. Binding restored and layout re-enabled in
  12 s; evidence in `artifacts/r909-forced-degrade-*`.
- **Qwen4:** per operator note, Qwen4 runs on the second stand, which is offline
  and unreachable from this host. Qwen4-specific layout and real
  Cline/OpenWebUI long-prompt runs are therefore explicitly deferred to that
  stand; their absence from the local model volumes is expected. The local
  balancer r909.5 / cppworker r909.3 stack verifies the same code paths with
  Qwen3-4B and RPC-backed Qwen3.8-9B instead.
- Remaining local item: forced layout degradation (409). Crash evidence is
  implemented and restart-verified (see stage 2).

## 5. R909 staged WebUI items

- Legacy `window.UIState` (same `ollamalegion.ui.v1.` prefix as the modern
  store) added; the active logs tab and search/level filters, the active
  GGUF detail tab, GGUF show-unhealthy filter, the GGUF HF search query, the
  expanded backend-merge
  advanced block, unapplied drafts in the hot-settings registry, the main
  settings-form draft (fields read by `saveSettings`), GGUF detail form drafts
  (per backend, cleared on save), the sessions search, the Reference
  tab/search/model filter, the backend-merge role draft (cleared on apply) and
  the binding master/donor draft, the virtual-model creation form draft, the
  training form/manifest/log-lines draft, backend-limit drafts, the Reference
  editor drafts, the selected reference template/model/backend/mode and AutoTune
  override drafts now survive F5 and auto-refresh; save/reset clear the
  settings draft.
  `ui-state.js` is loaded before its load-time consumers (`backend-merge.js`,
  `gguf-renderer-state.js`, `settings-registry.js`); the script-order test in
  `ui-state-r909.test.js` guards this. Remaining: other tabs/filters, other
  form drafts and the GGUF/settings/forms migration.
- GGUF left backend list is now keyed by backend ID via a Preact island and
  store; legacy list rendering remains the no-ModernUI fallback.
- Hot-settings registry rows and their input/select controls are now keyed by
  setting name via a Preact island and revision store; `SettingsRegistry` keeps
  ownership of data/actions. With the island mounted the `RefreshGuard` focus
  gate is skipped because focused fields survive refresh; `swapPanel` + guard
  remain the no-ModernUI fallback.
- GGUF backend settings form sections are now keyed by `data-acc`, and rows
  inside each section by their control/class, via a Preact island and store;
  loading/status lives outside the form, so reload and auto-refresh no longer
  wipe rendered sections and operator-opened sections survive.
- Per-model profile cards are keyed by model name via a Preact island/store;
  CppWorkerParams keeps data/actions and uses delegated clicks.
- AutoTune per-model overrides are keyed by model name via a Preact island/store;
  the operator's select choice survives server refreshes without the legacy
  focus gate (the legacy list and guard stay as fallback).
- Backend-limits rows are keyed by backend id via a Preact island/store; local
  input edits survive settings refreshes and the modern path skips the legacy
  focus gate. Remaining: other GGUF detail panes, per-model params forms and the
  rest of the persistent UI-state store for tabs, filters and form drafts.
- WS invalidation now covers `agents`/`queue`/`sessions` for backend events;
  browser smoke confirms a sessions refetch without polling. Server-side
  `snapshotRevision` is now returned by `GET /api/v1/cluster`; the WebUI drops
  stale responses before enrichment and before applying (including stale
  errors). `GET /api/v1/cluster` also returns a content `ETag` (revision and
  top-level timestamp excluded); `Api.cluster()` sends `If-None-Match`, caches
  the body and handles 304 while still refreshing backend configuration. Legacy
  `backends`/`models` pages now get a debounced refresh from the same WebSocket
  events; logs stay event-driven through `addLog`/`addProxyLog`. Still open:
  removing legacy guards once those pages move to Query.

## 6. Verification and hygiene

- Keep `go test -tags llama_stub ./...`, `node scripts/run-webui-tests.js
  --quiet`, browser-smoke and asset checks green.
- Windows atomic-write flakes fixed with `internal/fsutil.RenameReplace`
  (image-resources, image-model-profiles, profiles.json), and the new
  `CPPWORKER_CRASH_EVIDENCE_FILE` env var is documented for the R499 guard.
  Admission/image-lock test fixtures now stop the live llama.cpp poller and
  reset `RuntimeModelSlots`, so a real `max_slots=2` model on 127.0.0.1:18092
  cannot change test capacity. Full `go test -tags llama_stub -p 1 -count=1 ./...`
  passes on `158acc7a` (the known `TestLlamaModelLoadedConfirmsReplica_R81`
  flake is fixed by the group revision guard in `syncLoadedInstances` and by
  clearing `metrics.LlamaCpp.LoadedModels`/`LoadingModels` on unload; stress
  500x and the deterministic `unload_race_r909_test.go` are green).
- Documentation/i18n gates: `verify-doc-pairs.py` now reports zero NEW
  PROBLEMS (added English `unimate` and `worker-update-webui`, reconciled
  `history-and-repetition` and `stand-performance-r892`, shrunk the baseline
  from 35 to 32 known entries). `verify-docs-complete.py` reports no new gaps.
  The untranslated log/error budget is now **463 / 471** (was 586), after
  moving the trainrun, backend-bindings, mediaengine, reference and
  unimate-error messages into new i18n catalogs. `check_docs_claims.py` now
  reports no discrepancies: the README index rows for `webui/image` and
  `webui/monitor` point to the real `docs/webui/...` paths while the Markdown
  links remain valid relative links.
- Update `CHANGELOG.md` and the staged rollout document after each stage.

## 7. Follow-up backlog (operator note, 2026-12-17)

- **Host-centric grouping in WebUI/API.** Different worker types on one physical
  host (e.g. cppworker and imageworker) are currently shown as separate machines;
  the registry distinguishes backends by ID/agent, not by host. Add a host-level
  view/grouping keyed by the real node (NodeAddr or equivalent) while keeping
  per-worker-type cards and per-type potential evaluation.
- **Consistent host resource telemetry.** Workers of different types on the same
  host report different CPU/RAM/GPU usage in common/dashboard cards. Audit the
  agent/worker collectors (cppworker, imageworker, sdworker/mediaworker) against
  one host-level contract; do not use task-specific potential formulas as a
  substitute for shared host facts. This can affect balancer scoring/placement
  and needs an explicit source/age marker.
- **Thermal-hosts module functional rework** is future development, outside
  this goal. The module currently has no reliable host identity, host-level
  collector or control target; see
  [2026-12-17-thermal-hosts-rework.md](../2026-12-17-thermal-hosts-rework.md).
- **Qwen4 live validation** stays on the second stand (offline from this host);
  run the Qwen4/Cline/OpenWebUI acceptance there when it is back.

## 8. Current-goal visual fix — «Обдув по хостам»

- The «Обдув по хостам» card must show one card per host, with worker chips
  inside, instead of one card per worker.
- Transitional visual grouping: API groups whose backend hosts are local
  Docker service names (no IP/dots/colon) are merged into one «Локальный хост»
  card; IP-addressed remote groups (for example `192.168.13.34`) stay separate.
  The representative group keeps its `host` key for existing actions.
- The functional thermal module (real host identity, host collectors, command
  targeting) is explicitly not part of this goal; see the future plan above.
- Live WebUI check (r909.5): the section renders two cards — «Локальный хост»
  with chips `cppworker-gpu-bundled-agent`, `imageworker`, `mediaworker`,
  `trainer`, and the separate `192.168.13.34` donor card. The legacy
  `imageworker:18092` thermal error remains inside the local card; fixing it is
  the future module rework, not this goal.
