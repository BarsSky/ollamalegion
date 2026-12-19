# WebUI: rendering and refresh architecture (R909)

## What was wrong

Before R909, page updates worked like this:

1. `fetchQueue`, `fetchQueueDetails`, `fetchQueueHistory` (and similar
   sources) updated the shared `data` object and **themselves** called
   `refreshPage(...)`. In one 5-second tick a page could be redrawn
   several times.
2. Renderers (`backendsPage`, `sessionsPage`, `renderLogs`, `queuePage`, etc.)
   assigned `innerHTML` wholesale. Row nodes, expanded panels, `<details>`,
   scroll and entered values all disappeared.
3. Row state was tied to the index (`be-row-${idx}`), and server lists
   (`/api/v1/cluster`, agents, sessions) traversed a map without sorting.
   So on the next poll rows could jump, and expanded state could move to
   another entity.
4. Point defences (`RefreshGuard`, `FormDirty`, `SafeForm`, GGUF state
   snapshots) treated individual fields but did not change the contract:
   a new widget or a new page broke again.

Conclusion: the problem is not polling frequency, but that **server data,
UI state and DOM were coupled through markup recreation**.

## Target architecture

- **Server state** — Query cache (TanStack Query): resource keys, background
  refetch, `isFetching` separate from `isPending`, structural sharing of
  responses, request cancellation/versioning. The WebUI bundle includes Preact
  and `@tanstack/preact-query`.
- **UI state** — separate from the server: expanded row/section IDs, tab,
  sorting, filter, selected item, scroll. The queue page does not need it yet;
  backends and system logs use keyed Preact islands with external stores (logs
  are a WebSocket stream, backends are a snapshot already filtered by the
  legacy layer). Queue, agents and sessions are fully on the Query layer;
  models, logs, backends and the GGUF left backend list are keyed Preact
  islands.
- **View layer** — Preact components keyed by stable entity ID
  (`backend:<id>`, `queue:<session/position>`, `log:<id>`). Polling updates
  only changed values; the DOM row and its state are not recreated.
- **System events** — the legacy shell publishes `ollama:app-ready`,
  `ollama:page-change`; the new runtime reports which pages it owns. The old
  `refreshPage` leaves those pages alone.
- **Server lists** — deterministic order and stable IDs. In R909 the cluster
  backend list, agents and sessions are sorted.
- **Polling** — one Query per resource; the interval depends on the active page
  and the global auto-refresh toggle; a hidden tab is not polled. `DataRefresh`
  publishes `ollama:auth-change`, and Query pages disable
  `enabled`/`refetchInterval` when the session is expired so there is no
  401 storm. Backend `ws-message` events invalidate active
  `agents`/`queue`/`sessions` immediately; polling remains the fallback. Legacy
  `backends`/`models` pages also get a debounced refresh on backend WebSocket
  events instead of waiting for the periodic timer; logs remain event-driven via
  `addLog`/`addProxyLog`. The cluster snapshot revision and content ETag are in
  place; the WebUI sends `If-None-Match` and handles 304 without dropping the
  config enrichment path.

## Stages

### Stage 0 — stop the cause of long-prompt crashes (done)

- `BatchedScheduler` chunks prefill by `n_batch`, accounts for the total budget
  of active sessions, and samples only on the final chunk.
- The C bridge checks `batch.n_tokens > ctx_n_batch` and returns an error
  instead of `GGML_ASSERT`/SIGABRT.
- Tests: a 25 057-token prompt with `n_batch=1024`; two concurrent sessions;
  a small prompt and an unused budget remainder.

### Stage 1 — WebUI runtime foundation (done)

- Build `scripts/build-webui-modern.js` → `webui/js/modules/modern-ui.js`
  (Preact + TanStack Query). The Docker image stays offline.
- `webui/src/modern/runtime.js`: event bridge, `QueryClient`,
  `usePageRuntime`, `usePageQuery`, interval policy.
- `window.ModernUI`: `ownsPage`, `refreshPage`, shared `queryClient`.
- Legacy shell: `ollama:app-ready`, `ollama:page-change`, no redraw of migrated
  pages, forwarding of the Refresh button.

### Stage 2 — queue, agents, sessions, models, logs and backends (done)

- One Query for `queue/stats`, `queue/details` only for legacy mode.
- Stable row keys, no page-wide `innerHTML`.
- Legacy `fetchQueueDetails`/`fetchQueueHistory` are disabled for the migrated
  page; `fetchQueue` does not duplicate the request while the queue is active.
- Agents moved to a Query page: `['agents','stats']` is the only source, Preact
  owns `#agentsTableBody` and the three card counters, legacy `fetchAgents()` is
  disabled. The table shell and agent detail modal remain legacy.
- Sessions moved to a Query page `['sessions','list']`: Preact owns
  `#sessionsTableBody`, updates dashboard metrics and mirrors `data.sessions`
  for the not-yet-migrated dashboard. Legacy `fetchSessions()` is disabled on
  the open sessions page; search remains a DOM filter and is re-applied after
  each commit.
- System logs moved to a keyed Preact island: `renderLogs()` passes a snapshot
  to `logs-store`, rows get a stable content-based key, and the expanded message
  and `<details>` fields survive new entries and filter changes. Tabs, filters
  and export remain legacy page elements.
- Backends moved to a keyed Preact table: `backendsPage()` passes the
  filtered/sorted snapshot to `backends-store`, `Renderers.backendsRow` remains
  the only source of cell HTML, and expanded row IDs and `<tr>` DOM nodes
  survive the next poll. If `modern-ui.js` is unavailable (old cache or script
  failure), the legacy fallback still shares the
  `ollamalegion.ui.v1.backends.expanded` state key and renders the expanded
  assessment row and arrow after a redraw; the browser smoke covers both paths.
  The legacy header and filters are unchanged.
- Models moved to a keyed Preact grid: `modelsPage()` passes the
  `{models, backendMap}` snapshot to `models-store`, cards are keyed by
  `backend + model`, and content is built by `Renderers.modelCardData`. After
  each commit the component re-applies legacy sorting, search and the bulk
  toolbar; selected models and the card DOM node survive polling.
- Browser smoke checks queue row DOM identity after polling, the agents Query
  page refresh without losing `<tr>` rows or counters, polling pause on an
  expired session and WS invalidation of agents, sessions rows and search
  survival, backend row expansion survival, and log message plus fields
  survival after a new entry is inserted. For models it checks keyed cards,
  selection, sorting, search and their restoration after F5.

### Stage 3 — GGUF, settings and forms (in progress; left backend list is keyed, detail/settings/forms remain)

Goal: remove panel/field recreation and lost expanded state/scroll on the
remaining pages where the complaint reproduces literally.

- GGUF left backend list is now keyed by backend ID (`gguf-backends-list.jsx`
  + `gguf-backends-store.js`); `updateBackendsList()` feeds visible backends to
  the island, while the legacy `renderBackendsList()` stays as the fallback
  without ModernUI.
- GGUF detail form drafts (per backend, fields changed by the operator) persist
  in `UIState` under `gguf.formDraft` via `gguf-form-drafts.js`; successful saves
  clear the backend draft. The R688/R689 special snapshot/restore module is
  removed, so GGUF no longer depends on `RefreshGuard`, `FormDirty` or
  `SafeForm`; only the draft/open-section helper remains.
- The hot-settings registry now renders keyed Preact rows and keyed input/select
  controls (`hot-settings-panel.jsx` + `settings-registry-store.js`);
  SettingsRegistry keeps the data/actions and calls
  `ModernUI.settingsRegistry.refresh()`. The no-ModernUI fallback renders rows
  directly and restores UIState drafts (`settings.drafts`); no focus/dirty guard
  remains.
- The GGUF backend settings form now renders top-level `<details>` sections
  keyed by `data-acc` and, inside each section, keyed `.gguf-acc-body` rows
  (`gguf-settings-form.jsx` + `gguf-settings-form-store.js`). The loading
  spinner/status lives separately from the form, so reloading/auto-refresh no
  longer wipes already-rendered sections; operator-opened sections survive
  keyed re-renders and buttons are rebound after updates.
- A shared keyed GGUF detail shell now exists (`gguf-detail-shell.jsx` +
  `gguf-detail-store.js`): it owns `#ggufDetailPanel` persistently, receives the
  header/tabs from the legacy renderer and the content through a keyed payload.
  Migrated panes are `about` (two columns of `donor/gpu/host/worker/models/access`
  sections), `downloads` (keyed `active/history/orphans` sections), `hf` (the
  search input is rendered by Preact and synced with legacy state; results/files
  are keyed `results/files` sections), `reexport` (keyed `#ggufReexportHost` for
  the optional re-export module), `models` (keyed disk-model cards with a stable
  model-params host; typed values survive auto-refresh and the open editors
  persist in `gguf.modelCardsOpen`), `loaded` (keyed loaded-model cards; the
  read-only active-values blocks and hints refresh without replacing input nodes)
  and `settings` (keyed pane skeleton; backend-options form and profiles initialize
  once per fresh DOM through `afterModernSettingsMountR910`). Auto-refresh updates
  only changed sections and chrome is re-rendered inside the island. On legacy
  states (loading/error/unknown pane) the shell unmounts before the legacy
  renderer takes over. The backend refresh button uses delegated click handling
  so it survives header rebuilds.
- Per-model profile cards are keyed by model name via
  `cpp-profiles-list.jsx` + `cpp-profiles-store.js`; CppWorkerParams keeps
  ownership of data/actions and uses a delegated click handler over the list.
- AutoTune per-model overrides are keyed by model name via
  `autotune-per-model-list.jsx` + `autotune-store.js`; the operator's local
  select choice survives server refreshes without the legacy focus gate.
- The backend-limits table (`#backendLimitsBody`) is keyed by backend id via
  `backend-limits-rows.jsx` + `backend-limits-store.js`; local input edits
  survive settings refreshes and no longer depend on `RefreshGuard` in modern
  mode. All GGUF detail panes (`about/models/loaded/downloads/hf/settings/
  reexport`) now belong to the keyed shell, and the special GGUF
  snapshot/restore module (`gguf-form-drafts.js` only keeps drafts/open sections)
  together with guard-era `gguf-refresh-status.js` is removed. The legacy guards
  `SafeForm`/`FormDirty`/`RefreshGuard` are deleted from the WebUI: main Settings
  fields own their values through `settings-form-drafts.js` + `settings.formDraft`,
  legacy tables fall back to direct/keyed rendering, and no page-wide focus/dirty
  refresh gate remains in `app-data.js`.
- Models already use keyed cards and preserve selection/sorting/search; agents
  and sessions are already on Query; logs and backends keep HTML list rendering
  only as a fallback without ModernUI.

### Stage 4 — forms, tables and UI-state store

- Form drafts keyed by entity; a server response must not overwrite a dirty
  field.
- Expanded rows/logs, open log fields, model selection (sessionStorage) and
  model sorting/search (localStorage) already survive F5. Legacy pages now have
  `window.UIState` with the same `ollamalegion.ui.v1.` prefix; it persists the
  active logs tab, search/level filters, the active GGUF detail tab, the GGUF
  show-unhealthy filter, the GGUF HF search query, the expanded backend-merge advanced block, unapplied
  hot-settings drafts, the sessions search, the main settings-form draft
  (fields read by `saveSettings`, cleared on save/reset) and the Reference
  tab/search/model filter, the backend-merge role draft and the binding
  master/donor draft, the virtual-model creation form draft, the training
  form/manifest/log-lines state, backend-limit drafts, the Reference
  recommendation/template editor drafts, the selected reference
  template/model/backend/mode and AutoTune per-model override drafts, the
  Image-models active tab, HF search query and HF task filter, the settings
  section accordion, the collapsed diagnostics blocks, the Image-test form draft
  (`imageTest.formDraft`), the per-model profile wizard draft
  (`cppWorker.profileWizardDraft.<model|__new__>`), the image-profile editor
  draft (`imageProfile.draft.<name>` / `.new.<name|__new__>`), the image backend
  form draft (`imageBackends.editorDraft.<id|__new__>`), the image-resources
  policy draft (`imagePolicy.formDraft`), the Media form draft
  (`media.formDraft`, including backend/model/format), the GGUF re-export form
  draft (`gguf.reexportDraft`), the Monitor backend-table sort/filter
  (`monitor.backendsSort`, `monitor.backendsFilter`), target/overwrite choices
  in "Share model" (`modelShare.formDraft.<backendId|model>`) and the Tests page
  selected backend/history filters (`tests.selectedBackend`,
  `tests.historyProblems`, `tests.historySession`) and the Animation page
  backend/model/asset choices (`unimate.selectedBackend`,
  `unimate.selectedModel`, `unimate.selectedAsset`). The main Settings form
  uses stable field ownership and `settings.formDraft`; known tabs, filters and
  form drafts are now in this layer.
- Live metrics update cells without changing order; sorting by metric only on
  explicit operator choice, with hysteresis.
- Dependency of correctness on `RefreshGuard`, `FormDirty`, `SafeForm` removed:
  the modules are deleted and the main Settings fields/settings UI use
  `settings-form-drafts.js` + stable DOM ids; keyed islands own their rows.

### Stage 5 — query invalidation and server versions

- WebSocket/SSE events invalidate Query keys, polling is the fallback.
  Backend events (`backend_add`, `status_change`, `limits_change`,
  `reconfigure_request`, AutoTune reload) invalidate `agents`/`queue`/`sessions`
  with a debounce. Legacy backends/models pages refresh on WebSocket
  (`scheduleLegacyPageRefresh`), logs stream over `/ws/logs`; polling remains the
  fallback when WebSocket is unavailable.
- Backend `/api/v1/cluster` returns a monotonic `snapshotRevision` assigned
  together with the snapshot read; the WebUI drops older responses before
  enrichment and again before applying, including stale errors. The response
  also carries a content `ETag` (excluding the revision and top-level
  timestamp); `Api.cluster()` caches the body and sends `If-None-Match`, and a
  304 returns the cached body while still refreshing `/api/v1/backends`
  configuration. `X-Snapshot-Revision` ordering remains the stale-response
  guard, not the cache validator.
- One request per resource; if needed, a combined snapshot for the dashboard.

## Acceptance criteria

- An open row/section stays open after 3–5 polling cycles; an expanded log and
  its scroll survive.
- Input field text, focus and caret are not lost; the server updates the other
  fields.
- When source order changes, DOM rows keep their identity; order changes only
  by UI rules.
- A stale response does not roll back newer data.
- One tick does not trigger several full redraws of one page.
- `go test -tags llama_stub ./...` and `npm run test:webui` are green.

## Files

- `webui/src/modern/` — runtime and pilot sources.
- `scripts/build-webui-modern.js` — bundle build.
- `webui/tests/modern-runtime-r909.test.js` — runtime contract.
- `scripts/verify-modern-ui-r909.js` — browser smoke (queue, agents, sessions, models, backends, logs).
- `webui/src/modern/README.md` — short guide and rules for new pages.
